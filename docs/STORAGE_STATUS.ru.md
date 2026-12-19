---
title: "Модуль storage-foundation: статус хранилища"
weight: 60
description: "Ресурсы статуса и проверки томов, StorageClass, дисков и storage-модулей."
---

Проверки статуса хранилища сообщают, работают ли тома, StorageClass, диски и storage-модули. Агент на каждом узле и контроллер статуса записывают результаты в cluster-scoped-ресурсы `storage.deckhouse.io/v1alpha1`. Эти ресурсы создают и обновляют компоненты, а не пользователи.

{{< alert level="warning" >}}
Компонент статуса хранилищ находится в разработке. Он запускается только на сборке Deckhouse для разработки и только при включённом параметре [`storageStatusEnabled`](configuration.html#parameters-storagestatusenabled); на релизной сборке Deckhouse он не запускается. Если в кластере включён модуль `storage-status`, те же ресурсы и проверки предоставляет он, а компоненты `storage-foundation` остаются выключенными, пока этот модуль не отключат.
{{< /alert >}}

## Ресурсы

| Ресурс | Что показывает |
|--------|----------------|
| `VolumeAttachmentAvailability` | Состояние PersistentVolume на узле: storage backend, монтирование, возможность записи, свободное место и inode. |
| `StorageClassNodeAvailability` | Может ли узел создать и использовать том StorageClass. Проверяет probe-под с тестовым PersistentVolumeClaim. Только с `activeProbesEnabled`. |
| `StorageClassAvailability` | Результат по StorageClass по узлам и проверка создания и удаления тома. `Ready` равно `True`, если класс доступен хотя бы на одном узле и проверки создания и удаления не падают; в сообщении перечислены узлы, где он недоступен. Строгий признак «на всех узлах» — условие `StorageClassAvailableOnAllNodes`. Для StorageClass с установленным `skipProbe` не создаётся. Только с `activeProbesEnabled`. |
| `StorageModuleAvailability` | Есть ли готовый под у CSI-контроллера и node-плагина storage-модуля. |
| `VolumeGroupAvailability` | Свободное место в LVM Volume Group. |
| `DiskAvailability` | SMART-состояние физического диска и износ NVMe. |

`StorageClassNodeAvailability` и `StorageClassAvailability` создаются, только
если включены активные проверки StorageClass, см. [Настройка](#настройка).

`VolumeGroupAvailability` и `DiskAvailability` создаются, только если включён
модуль `sds-node-configurator`. После его включения контроллер статусов
подхватывает эти виды ресурсов примерно за пять минут (один раз перезапускается).

Ресурсы читаются командой `d8 k get`, например:

```bash
d8 k get volumeattachmentavailabilities
d8 k get storageclassavailabilities
```

## Проверки

| Проверка | Condition | Примечания |
|----------|-----------|------------|
| Монтирование | `Mounted`, `MountReady` | Том смонтирован, его файловая система читается. |
| Запись | `MountWritable` | `False`, если том, который был доступен на запись, стал read-only. |
| Свободное место | `VolumeSpaceAvailable`, `VolumeGroupSpaceAvailable` | Предупреждение при заполнении 85%, сбой при 95%, по байтам или по inode. |
| Проба узла | `Ready` у `StorageClassNodeAvailability` | По умолчанию выключена, см. [Настройка](#настройка). Под пишет и читает тестовый файл на probe-томе. |
| Жизненный цикл тома | `CreateVolumeAvailable`, `DeleteVolumeAvailable` | По умолчанию выключена, см. [Настройка](#настройка). Создаёт и удаляет реальный том на каждом проверяемом StorageClass, см. [Проверка жизненного цикла тома](#проверка-жизненного-цикла-тома). |
| Диск | `DiskSMARTHealthy`, `NVMeMediaHealthy` | Данные читаются через `smartctl`. |
| Storage-модуль | Одно условие на компонент | Например, `csi-controller` и `csi-node`. |

Причины условий: `Ready`, `Pending`, `Failure`, `Unreachable`, `NearFull`, `Degraded`.

### Проверка жизненного цикла тома

В каждом цикле проверка создаёт PersistentVolumeClaim и под, который пишет на этот том, записывает результат в `CreateVolumeAvailable` и имя PersistentVolume, к которому был привязан claim, удаляет под и claim, а затем ждёт исчезновения этого PersistentVolume (`DeleteVolumeAvailable`). Новый цикл начинается только после того, как удалены под, claim и PersistentVolume предыдущего цикла.

- Начатый цикл всегда завершается и очищается. `reclaimPolicy: Retain` у StorageClass и модуль, у которого не все компоненты готовы, только не дают начать новый цикл. При `Retain` оба условия равны `Unknown`. Пока модуль не готов, `CreateVolumeAvailable` сохраняет последний записанный результат; `Unknown` оно получает, только если результата ещё нет.
- Если у PersistentVolume цикла `reclaimPolicy: Retain` (StorageClass переключили на `Retain` во время создания тома или том изменили вручную), он не удаляется автоматически: `DeleteVolumeAvailable` равно `Unknown`, и проверка ждёт, пока том удалят вручную.
- Если под пробы удалил кто-то другой, уже завершившийся под сохраняет свой результат. Под, удалённый до завершения, переводит `CreateVolumeAvailable` в `Unknown`: результат такого цикла неизвестен. В обоих случаях том цикла по-прежнему отслеживается, и следующий цикл ждёт его удаления.
- Под или PersistentVolumeClaim с именем пробы, созданные не этой проверкой, не используются и не удаляются. Пока такой объект не удалён, `CreateVolumeAvailable` равно `Unknown`.
- Проверка отслеживает том через claim, к которому он привязан, пока этот claim существует, в том числе после запроса на его удаление. Том, создание которого CSI-провижионер завершил уже после исчезновения claim, ни к чему не привязан и не отслеживается. Удалить такой том — задача провижионера.

## Метрики и дашборд

Дашборд Grafana `Storage Status` показывает свободное место, дисковый ввод-вывод, NFS и заблокированные процессы. Панель заблокированных процессов считает процессы в непрерываемом сне (состояние D) только в PID-пространстве имён агента storage-status, который работает без `hostPID`: это не счётчик по всему узлу и не привязан к конкретному тому. Собственных алертов у компонентов статуса нет: о заполнении PersistentVolumeClaim сообщает модуль `extended-monitoring`, о заполнении LVM Volume Group — модуль, который ими управляет.

## Настройка

Параметр `storageStatusEnabled` модуля (по умолчанию `false`) включает компоненты; он действует только на сборке Deckhouse для разработки. Компоненты используют параметр модуля `logLevel`.

Пробы активных проверок удаляет контроллер статуса, а он останавливается вместе с компонентами. Прежде чем выключить `storageStatusEnabled` или перевести кластер на релизную сборку Deckhouse, выключите `activeProbesEnabled` и дождитесь, пока не останется ресурсов `StorageClassNodeAvailability` и `StorageClassAvailability`. Если компоненты уже выключены, а пробы остались, снова включите `storageStatusEnabled` при выключенном `activeProbesEnabled`: контроллер статуса удалит только принадлежащие ему пробы и не тронет другие PersistentVolumeClaim. Не удаляйте PersistentVolumeClaim только по метке `storage.deckhouse.io/storage-class-name`: метка не доказывает, что это проба.

Параметр `activeProbesEnabled` модуля (по умолчанию `false`) включает активные проверки StorageClass: пробу узла и проверку жизненного цикла томов. Остальные проверки и метрики работают и без него. Если параметр включён, модуль:

- держит в пространстве имён `d8-storage-foundation` пробный PersistentVolumeClaim (по умолчанию 1Gi) для каждой пары StorageClass и узла и периодически запускает на узле probe-под, который пишет и читает данные на этом томе;
- периодически создаёт, монтирует, записывает данные и удаляет пробный том для каждого StorageClass.

Проверки занимают место на каждом хранилище и создают на него нагрузку, поэтому включайте их, только если хранилища это выдерживают. Чтобы исключить StorageClass, добавьте ему аннотацию `storage-status.storage.deckhouse.io/skipProbe: "true"`. Аннотации работают для всех StorageClass, включая управляемые `sds-local-volume`; те же ключи поддерживаются и в метках для обратной совместимости. Аннотация `storage-status.storage.deckhouse.io/probePVCSize` меняет размер пробного тома. Если заданы и аннотация, и метка, приоритет имеет аннотация.

После выключения параметра контроллер статуса удаляет созданные им probe-поды и PersistentVolumeClaim, а также все ресурсы `StorageClassNodeAvailability` и `StorageClassAvailability`. Удаляются только объекты, принадлежащие этим ресурсам: под или PersistentVolumeClaim, у которых лишь имя и метки как у пробы, не трогаются. Единственное исключение — PersistentVolumeClaim пробы узла от более ранней версии, у которого ещё нет ссылки на владельца. Тома затем освобождаются по `reclaimPolicy` их StorageClass: при `Retain` PersistentVolume остаются, их нужно удалить вручную. Пример:

```yaml
apiVersion: deckhouse.io/v1alpha1
kind: ModuleConfig
metadata:
  name: storage-foundation
spec:
  version: 1
  enabled: true
  settings:
    storageStatusEnabled: true
    activeProbesEnabled: true
```
