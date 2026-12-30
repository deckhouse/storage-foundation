---
title: "Модуль storage-foundation: использование"
weight: 40
description: "Использование снимков, клонирование томов и передача данных томов по HTTP с помощью модуля storage-foundation."
---

## Использование снимков

Объекты VolumeSnapshotClass создают CSI-модули или администратор кластера. Выберите класс, соответствующий
CSI-драйверу исходного PVC. Посмотреть доступные классы можно командой:

```shell
d8 k get volumesnapshotclasses.snapshot.storage.k8s.io
```

При создании VolumeSnapshot из PVC модуль выбирает VolumeSnapshotClass следующим образом:

- Если поле `volumeSnapshotClassName` не указано, модуль берёт класс из аннотации
  `storage.deckhouse.io/volumesnapshotclass` у StorageClass этого PVC. У StorageClass модулей хранения Deckhouse такая
  аннотация есть, если драйвер поддерживает снимки.
- Если `volumeSnapshotClassName` указан, модуль его не меняет. Можно указать любой класс CSI-драйвера этого PVC,
  например с `deletionPolicy: Retain`. Если вы создаёте такой класс, скопируйте остальные параметры из исходного:
  в них могут быть указаны пул и Secret, которые нужны драйверу для этого тома.

Если класса не существует или он относится к другому CSI-драйверу, создание VolumeSnapshot отклоняется.

У PVC должен быть задан `storageClassName`.

Создайте снимок существующего PVC:

```yaml
apiVersion: snapshot.storage.k8s.io/v1
kind: VolumeSnapshot
metadata:
  name: my-first-snapshot
spec:
  volumeSnapshotClassName: sds-replicated-volume
  source:
    persistentVolumeClaimName: my-first-volume
```

После создания снимка проверьте его состояние:

```shell
d8 k describe volumesnapshots.snapshot.storage.k8s.io my-first-snapshot
```

Пример вывода:

```console {.nowrap-default}
...
Spec:
  Source:
    Persistent Volume Claim Name:  my-first-volume
  Volume Snapshot Class Name:      sds-replicated-volume
Status:
  Bound Volume Snapshot Content Name:  snapcontent-b6072ab7-6ddf-482b-a4e3-693088136d2c
  Ready To Use:                        true
  Restore Size:                        500Mi
```

Чтобы восстановить содержимое снимка, создайте новый PersistentVolumeClaim (PVC) и укажите снимок в качестве источника:

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: my-first-volume-from-snapshot
spec:
  storageClassName: sds-replicated-volume-data-r2
  dataSource:
    name: my-first-snapshot
    kind: VolumeSnapshot
    apiGroup: snapshot.storage.k8s.io
  accessModes:
    - ReadWriteOnce
  resources:
    requests:
      storage: 500Mi
```

### Права на восстановление снимка с томом

При восстановлении снимка неймспейса, например командой `d8 snapshot restore`, манифесты тома читаются из субресурса
`volumesnapshots/manifests-with-data-restoration`. Он доступен субъектам с уровнем доступа `Editor` и выше в текущей
ролевой модели, а в RBACv2 — с ролью `manager` или `admin` в неймспейсе. В Deckhouse Platform ниже 1.78 для RBACv2
нужна явная привязка ClusterRole `d8:use:capability:module:storage-foundation:restore_readable`.

`Editor` и `manager` получают только те объекты, которые могут прочитать в неймспейсе напрямую. Если в снимке есть
другие объекты, запрос завершается с кодом `403` и перечисляет их виды. Проверка не выполняется для субъектов, которым
разрешено скачивать манифесты снимка (`volumesnapshots/manifests-download`), например с уровнем доступа `Admin` или
ролью `admin`.

### Поля VolumeSnapshot, добавленные модулем

Модуль обслуживает CRD VolumeSnapshot с полями, которых нет в исходном CRD. Модуль `state-snapshotter` использует
их, чтобы включить снимок тома в снимок неймспейса. Пользователь задаёт только `spec.mode`, поля статуса заполняют
контроллеры:

- `spec.mode` определяет, как снимок получает содержимое. `Capture` (модуль устанавливает это значение, если поле не
  указано) создаёт CSI-снимок тома из `spec.source`. `Import` помечает снимок, содержимое которого загружается из
  архива снимка командой `d8 snapshot upload`: `spec.source` не указывается, и модуль ничего не захватывает. Изменить
  поле после создания нельзя.
- `status.data` описывает захваченный том: исходный PVC в `sourceRef`, его StorageClass, режим тома, тип файловой
  системы, выделенный размер и сохраняемый артефакт в `artifactRef` (VolumeSnapshotContent). Модуль `state-snapshotter`
  заполняет эту секцию при обработке снимка. Команды `d8 snapshot` определяют том снимка по этой секции. DataExport
  читает те же данные из объекта SnapshotContent модуля `state-snapshotter`, имя которого указано в
  `status.boundSnapshotContentName`. Поэтому экспортировать снимок можно только после того, как модуль
  `state-snapshotter` заполнил `status.boundSnapshotContentName` и данные этого SnapshotContent, а одного
  `status.readyToUse: true` для этого недостаточно. Ожидание помогает, только пока модуль ещё обрабатывает снимок.
  Модуль пропускает VolumeSnapshot, созданный из существующего VolumeSnapshotContent (pre-provisioned), VolumeSnapshot,
  созданный до включения модуля `storage-foundation`, и VolumeSnapshot, у исходного PVC которого есть метка
  `state-snapshotter.deckhouse.io/exclude`. Для такого снимка SnapshotContent с данными не появится, поэтому
  экспортировать его данные через DataExport нельзя.
- `status.conditions` содержит условие `Ready`, которое сообщает о готовности снимка для модуля `state-snapshotter`.
  Оно не совпадает с `status.readyToUse`: это поле сообщает, что CSI-снимок привязан к своему VolumeSnapshotContent.
- `status.captureState`, `status.childrenSnapshotRefs` и `status.sourceRef` — служебные поля обработки дерева снимков.
  VolumeSnapshot является листом дерева, поэтому `status.childrenSnapshotRefs` обычно пуст.

## Клонирование CSI-томов

Чтобы создать копию существующего PVC, укажите его в `dataSource` нового PVC. Клонирование — отдельная возможность
CSI-драйвера, для которой не требуется предварительно создавать VolumeSnapshot.

При клонировании действуют следующие ограничения:

- Исходный PVC должен находиться в состоянии `Bound`.
- Исходный и новый PVC должны находиться в одном неймспейсе и иметь одинаковый `volumeMode`.
- Запрашиваемый размер нового PVC должен быть не меньше размера исходного.
- Тома должны предоставляться динамически через CSI-драйвер, поддерживающий клонирование.
- Другой StorageClass допустим, если оба StorageClass обслуживаются одним CSI-драйвером.
- Если `storageClassName` не указан, используется StorageClass по умолчанию. Его должен обслуживать тот же CSI-драйвер,
  что и исходный PVC.

Чтобы клонировать `my-origin-pvc`, создайте новый PVC и укажите исходный PVC в поле `dataSource`:

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: my-cloned-pvc
spec:
  storageClassName: sds-replicated-volume-data-r2
  dataSource:
    name: my-origin-pvc
    kind: PersistentVolumeClaim
  accessModes:
    - ReadWriteOnce
  resources:
    requests:
      storage: 500Mi
```

## Экспорт и импорт данных томов

DataExport позволяет экспортировать данные PersistentVolumeClaim (PVC), VolumeSnapshot, VirtualDisk и
VirtualDiskSnapshot. VirtualDisk и VirtualDiskSnapshot всегда используют блочный режим. DataImport загружает данные в
новый PVC или в снимок, см. [раздел «Импорт данных»](#импорт-данных).

### Права доступа

Переносить данные могут субъекты RBAC (пользователи, группы и ServiceAccount) с уровнем доступа `Editor` и выше в
текущей ролевой модели (`ClusterAuthorizationRule` или `AuthorizationRule`), а в RBACv2 — с уровнем доступа `manager`
или `admin` в соответствующем неймспейсе (в Deckhouse Platform ниже 1.78 — с use-ролями `manager` и `admin`). Остальным
субъектам необходима явная привязка встроенной ClusterRole
`d8:namespace-capability:storage-foundation:transfer_volume_data`. Она позволяет создавать, читать и удалять DataExport
и DataImport, а также передавать данные через HTTP API.

Например, привяжите роль к пользователю, работающему с данными в неймспейсе `project`:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: volume-transfer
  namespace: project
subjects:
  - kind: User
    name: <USER_NAME>
    apiGroup: rbac.authorization.k8s.io
roleRef:
  kind: ClusterRole
  name: d8:namespace-capability:storage-foundation:transfer_volume_data
  apiGroup: rbac.authorization.k8s.io
```

Замените `<USER_NAME>` именем пользователя. Для ServiceAccount или группы настройте `subjects` в соответствии с типом
субъекта. В версиях Deckhouse Platform ниже 1.78 используйте прежние имена ролей:

| Назначение | 1.78 и новее | Ниже 1.78 |
|---|---|---|
| Перенос данных | `d8:namespace-capability:storage-foundation:transfer_volume_data` | `d8:use:capability:module:storage-foundation:transfer_volume_data` |
| Агент резервного копирования | `d8:state-snapshotter:backup-agent` | `d8:use:capability:module:state-snapshotter:backup_agent` |

При аудите учитывайте, что доступ к переносу данных также предоставляют уровни доступа `Editor` и выше, уровни
`manager` и `admin` неймспейса и агрегированная роль `backup-agent` при наличии соответствующих привязок. Подробности приведены
[на странице «Интеграция с системами резервного копирования»](/modules/state-snapshotter/backup_integration.html).
Ручная настройка прав для HTTP-клиента описана [на странице «Расширенное использование»](advanced_usage.html).

Объекты DataExport и DataImport могут обслуживать два модуля: `storage-foundation` в API-группе
`storage-foundation.deckhouse.io` и `storage-volume-data-manager` в API-группе `storage.deckhouse.io`. Команды
`d8 data` (версии 0.33.14 и новее) при каждом запуске определяют, с каким из этих модулей работать. Пользователь, у
которого есть права только в группе `storage.deckhouse.io`, работает с модулем `storage-volume-data-manager` без
предупреждения. Проверить права в группе `storage-foundation.deckhouse.io` можно следующей командой:

```bash
d8 k auth can-i get dataexports.storage-foundation.deckhouse.io -n project
```

### Основные параметры

Следующие параметры DataExport и DataImport управляют временем жизни, размещением и внешней доступностью ресурсов
передачи данных. Каждый пункт заканчивается описанием того, как параметр задают команды `d8 data`.

- `ttl` задаёт время простоя после последней передачи данных. Отсчёт `ttl` обновляется при передаче данных в теле
  HTTP-запроса или ответа. Если ни запрос, ни ответ не содержат тела, как при `HEAD`, срок не продлевается. После
  истечения срока DataImport или DataExport получает `Ready=False` с причиной `Expired`, и сервер передачи данных
  останавливается: удаляются его под и сервис, а также Ingress (при `publish: true`). Сам объект DataImport или
  DataExport удаляется автоматически позже. При экспорте исходный PVC снова привязывается к своему PV, данные в нём не
  изменяются. При импорте также удаляется внутренний временный том, поэтому данные незавершённой загрузки не
  сохраняются и передачу нужно начать заново с новым DataImport. В режиме `CreatePVC` целевой PVC после истечения срока
  не удаляется. В `d8 data`: команды `create` и `download` без флага `--ttl` задают `2m`.
- `waitForFirstConsumer` применяется только к импорту в новый PVC (`CreatePVC`). При `true` импорт в StorageClass с отложенной привязкой
  ожидает появления пода, который использует PVC. Том создаётся на узле, выбранном для этого пода. Под остаётся в
  состоянии `Pending` до завершения импорта. При `false` том создаётся без ожидания такого пода. Выбирайте значение с
  учётом StorageClass и способа использования PVC. В YAML-манифесте значение по умолчанию равно `true`. В `d8 data`:
  `d8 data import create` без флага `--wffc` передаёт `false`.
- При `publish: true` сервер передачи доступен извне кластера по адресу из `status.publicURL`. Без этого параметра
  сервер доступен только из сети кластера по адресу из `status.url`. В `d8 data`: без флага `--publish` утилита `d8`
  проверяет, доступен ли сервис `kubernetes` неймспейса `default` по его ClusterIP, и при доступности выбирает прямое
  подключение, иначе опубликованный адрес. Явный `--publish=true` или `--publish=false` переопределяет выбор. Если
  проверка не даёт однозначного результата, команда завершается с ошибкой, см.
  [раздел «d8 не может определить режим публикации»](#d8-не-может-определить-режим-публикации).
  Для публикации нужны кластерный `publicDomainTemplate` и TLS-сертификат для хоста `api`; внутренний экспорт с `--publish=false` работает без них.

DataExport и DataImport создаются в неймспейсе исходного PVC или PVC, который нужно создать. В `d8 data`: без `-n`
команды используют неймспейс текущего контекста kubeconfig, а если в контексте он не задан, то `default`, как kubectl;
`d8 data import create` берёт `metadata.namespace` из манифеста PVC раньше, чем неймспейс контекста. Так работают
версии `d8` начиная с v0.34.8. До v0.34.8 `d8` по умолчанию использует неймспейс `d8-storage-volume-data-manager`,
поэтому с этими версиями всегда указывайте `-n` с неймспейсом PVC.

{{< alert level="warning" >}}
Экспортировать PVC можно только тогда, когда он не смонтирован ни одним подом.
{{< /alert >}}

### Экспорт данных

Для передачи данных используйте `d8`. Справку по аргументам можно получить командой `d8 data export download --help`.
Если аргумент источника начинается с одного из следующих префиксов, `d8` автоматически создаёт DataExport:

| Ресурс-источник | Префиксы CLI | Режим тома |
|---|---|---|
| PersistentVolumeClaim | `pvc/`, `persistentvolumeclaim/` | Filesystem или Block |
| VolumeSnapshot | `vs/`, `volumesnapshot/` | Filesystem или Block, в зависимости от исходного тома |
| VirtualDisk | `vd/`, `virtualdisk/` | Только Block |
| VirtualDiskSnapshot | `vds/`, `virtualdisksnapshot/` | Только Block |

Регистр символов в префиксах не учитывается. Без префикса передаётся имя уже созданного DataExport.

{{< tabs name="export_method" >}}
{{< tab name="Через d8" >}}

Скачайте файл из PVC `data` в неймспейсе `project` одной командой. При `--cleanup=true` команда `d8` создаёт временный
DataExport, скачивает файл и удаляет DataExport после завершения передачи:

```bash
d8 data export download -n project pvc/data mydir/file.txt -o file.txt --cleanup=true
```

Для уже созданного DataExport передайте его имя:

```bash
d8 data export create -n project my-export pvc/data --ttl 5m
d8 data export download -n project my-export mydir/file.txt -o file.txt
```

Если скачивается директория, сначала создайте директорию назначения. Путь внутри тома должен заканчиваться на `/`:

```bash
mkdir -p out
d8 data export download -n project pvc/data mydir/ -o out --cleanup=true
```

В блочном режиме путь внутри тома не указывается:

```bash
d8 data export download -n project vd/my-virtualdisk -o disk.img --cleanup=true
```

Без `--cleanup` утилита запрашивает подтверждение удаления временного DataExport и ждёт до 30 секунд. В неинтерактивном
режиме без этого флага DataExport не удаляется автоматически.

{{< /tab >}}
{{< tab name="Через YAML-манифест" >}}

Создайте DataExport для PVC `data` в пользовательском неймспейсе `project`:

```yaml
apiVersion: storage-foundation.deckhouse.io/v1alpha1
kind: DataExport
metadata:
  name: my-export
  namespace: project
spec:
  ttl: 10m
  targetRef:
    kind: PersistentVolumeClaim
    name: data
```

Если целевой объект — не PVC, укажите также его API-группу в `spec.targetRef.group`:

| `kind` | `group` |
|---|---|
| PersistentVolumeClaim | Не указывается |
| VolumeSnapshot | `snapshot.storage.k8s.io` |
| VirtualDisk, VirtualDiskSnapshot | `virtualization.deckhouse.io` |

Например, чтобы экспортировать VirtualDisk `disk`:

```yaml
  targetRef:
    group: virtualization.deckhouse.io
    kind: VirtualDisk
    name: disk
```

Без группы DataExport не находит целевой объект: в условии `Ready` указаны причина `TargetNotFound` и сообщение с текстом
`CRD not installed?`, даже если CRD установлен. Изменить целевой объект в существующем DataExport нельзя, поэтому удалите
его и создайте новый с указанной группой.

Сохраните манифест в файл `dataexport.yaml`, примените его и проверьте состояние DataExport:

```bash
d8 k apply -f dataexport.yaml
d8 k -n project get dataexports.storage-foundation.deckhouse.io my-export
```

После применения манифеста создаётся DataExport, но данные на локальный диск не сохраняются. Скачивание по HTTP описано
[в разделе «HTTP API: экспорт данных»](advanced_usage.html#http-api-экспорт-данных), сертификаты и аутентификация —
[в разделе «Аутентификация HTTP-клиента»](advanced_usage.html#аутентификация-http-клиента).

{{< /tab >}}
{{< /tabs >}}

#### Экспорт снимка, StorageClass которого больше не существует

Для экспорта данные снимка восстанавливаются во временный том. Он создаётся в StorageClass, записанном в снимке. Если
этот StorageClass удалён, DataExport завершается в фазе `Failed` с причиной `TargetFailed`. Чтобы экспортировать такой
снимок, укажите другой StorageClass в `spec.storageClassName`:

```yaml
apiVersion: storage-foundation.deckhouse.io/v1alpha1
kind: DataExport
metadata:
  name: my-snapshot-export
  namespace: project
spec:
  ttl: 10m
  storageClassName: <STORAGE_CLASS>
  targetRef:
    group: snapshot.storage.k8s.io
    kind: VolumeSnapshot
    name: my-snapshot
```

- StorageClass должен существовать и использовать тот же CSI-драйвер, что и данные снимка. Иначе DataExport завершается
  в фазе `Failed` с причиной `TargetFailed`, а в сообщении указано, что именно не подошло. Сам модуль StorageClass
  не подбирает.
- Хранилище должно уметь восстановить снимок в этот StorageClass. Например, может требоваться, чтобы он относился к тому
  же кластеру хранения.
- Поле доступно только для снимков. Задать или изменить его в существующем DataExport нельзя: чтобы использовать другой
  StorageClass, удалите DataExport и создайте новый.
- Версии модуля без этого поля его не учитывают. Если откатить модуль на такую версию, она удаляет поле из тех DataExport,
  которые обновляет, а экспорт, восстановление для которого ещё не началось, использует StorageClass, записанный в снимке.
  После повторного обновления модуля проверьте `spec.storageClassName` и, если поле пропало, пересоздайте DataExport.

#### Экспорт VirtualDisk, который использует виртуальная машина

VirtualDisk экспортируется из собственного тома, поэтому том должен быть свободен: на время передачи экспорт забирает
его себе. Пока диск подключён к запущенной виртуальной машине, DataExport остаётся в фазе `Pending`, а в его условии
`Ready` указаны причина `TargetNotReady` и сообщение с именем виртуальной машины:

```bash
d8 k -n project get dataexports.storage-foundation.deckhouse.io my-export \
  -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
```

Получить данные можно двумя способами:

- Остановите виртуальную машину. Пересоздавать DataExport не нужно: он проверяет диск каждые 10 секунд и запускается,
  когда диск освободится. Команда `d8 data export download` ждёт ограниченное время, а затем выводит то же сообщение;
  повторите её после остановки виртуальной машины. Не запускайте виртуальную машину, пока экспорт не завершён и
  DataExport не удалён.
- Создайте VirtualDiskSnapshot и экспортируйте его (`vds/<имя-снимка>`). У снимка собственный том, поэтому виртуальная
  машина продолжает работать.

Экспорт также ждёт, пока из диска создаётся образ и пока сам диск не готов. Эти случаи различаются по сообщению условия
`Ready`.

### Импорт данных

DataImport работает в одном из двух режимов, который задаёт поле `mode`. Режим определяет, куда попадают загруженные
данные и кто обычно создаёт объект:

| Режим | Куда попадают данные | Где создаётся том | Кто создаёт DataImport |
|---|---|---|---|
| `CreatePVC` (по умолчанию) | Новый PVC, который остаётся после импорта | Целевой PVC в неймспейсе пользователя и временный PVC в неймспейсе `d8-storage-foundation` | Пользователь, командой `d8 data import` или манифестом |
| `PopulateData` | VolumeSnapshotContent, привязанный к существующему снимку | Временный PVC в неймспейсе `d8-storage-foundation` | Команда `d8 snapshot upload` |

Используйте `CreatePVC`, чтобы загрузить файлы или образ блочного устройства в собственный том. `PopulateData` — этап
передачи данных при переносе снимка между неймспейсами или кластерами.

#### Импорт в новый PVC

При ручном импорте в режиме `CreatePVC` создаётся новый PVC. Подготовьте шаблон PVC для `d8` либо манифест DataImport. В
примерах используется неймспейс `project`. Укажите StorageClass, доступный в кластере.

{{< tabs name="import_method" >}}
{{< tab name="Через d8" >}}

Сохраните шаблон PVC в файл `pvc-template.yaml`, заменив `<STORAGE_CLASS>` на имя класса хранения:

```yaml
metadata:
  name: restored-data
  namespace: project
spec:
  storageClassName: <STORAGE_CLASS>
  volumeMode: Filesystem
  accessModes:
    - ReadWriteOnce
  resources:
    requests:
      storage: 1Gi
```

Создайте DataImport и загрузите файл в том. При `--wffc=false` импорт начинается без ожидания пода, который будет
использовать PVC:

```bash
d8 data import create -n project my-import -f ./pvc-template.yaml --ttl 10m --wffc=false
d8 data import upload -n project my-import -f ./file.txt -d /file.txt
```

Флаг `-d` задаёт путь **внутри тома**, а `-f` — путь к локальному файлу. `upload` самостоятельно завершает импорт, поэтому
отдельный запрос `POST /api/v1/finished` не нужен. Если предыдущий запуск команды прервался, повторите загрузку с
`--resume`, чтобы продолжить с места остановки:

```bash
d8 data import upload -n project my-import -f ./file.txt -d /file.txt --resume
```

Если связь обрывается во время выполнения команды, `d8` автоматически пытается продолжить передачу.

{{< /tab >}}
{{< tab name="Через YAML-манифест" >}}

Создайте DataImport для нового PVC `restored-data` в неймспейсе `project`. Замените `<STORAGE_CLASS>` на существующий
StorageClass:

```yaml
apiVersion: storage-foundation.deckhouse.io/v1alpha1
kind: DataImport
metadata:
  name: my-import
  namespace: project
spec:
  mode: CreatePVC
  ttl: 10m
  waitForFirstConsumer: false
  pvcTemplate:
    metadata:
      name: restored-data
    spec:
      storageClassName: <STORAGE_CLASS>
      volumeMode: Filesystem
      accessModes:
        - ReadWriteOnce
      resources:
        requests:
          storage: 1Gi
```

Сохраните манифест в файл `dataimport.yaml`, примените его и проверьте состояние DataImport:

```bash
d8 k apply -f dataimport.yaml
d8 k -n project get dataimports.storage-foundation.deckhouse.io my-import
```

После применения манифеста создаётся DataImport. Для передачи данных и отправки завершающего запроса используйте
[раздел «HTTP API: импорт данных»](advanced_usage.html#http-api-импорт-данных). В отличие от приведённого примера, при
отсутствии `waitForFirstConsumer` API устанавливает значение `true`.

{{< /tab >}}
{{< /tabs >}}

#### Импорт в снимок

В режиме `PopulateData` DataImport записывает загруженные данные не в новый PVC, а в сохраняемый артефакт снимка.
Режим восстанавливает данные томов из архива снимка, созданного командой `d8 snapshot download`. Объекты этого режима
создаёт сама команда `d8 snapshot upload`: VolumeSnapshot с `spec.mode: Import` и DataImport для него. Порядок действий
описан [в разделе «Перенос снимка в другой неймспейс или кластер»](/modules/state-snapshotter/user_guide.html#перенос-снимка-в-другой-неймспейс-или-кластер)
документации модуля `state-snapshotter`. Ниже описано, что делают созданные `d8` объекты и что проверить, если импорт
не завершается.

DataImport в режиме `PopulateData` содержит следующие поля:

- `snapshotRef` ссылается на существующий снимок в том же неймспейсе, который получает данные: VolumeSnapshot с
  `spec.mode: Import` или VirtualDiskSnapshot.
- `storageParams` описывает временный том, в который загружаются данные: `size`, `storageClassName` и `volumeMode`
  (по умолчанию `Filesystem`). StorageClass должен поддерживать снимки: его аннотация
  `storage.deckhouse.io/volumesnapshotclass` должна указывать на существующий VolumeSnapshotClass. Иначе DataImport
  завершается с причиной `TargetFailed` до загрузки данных.
- `ttl` и `publish` работают так же, как в режиме `CreatePVC`.

Импорт проходит следующим образом:

1. Контроллер создаёт временный PVC с префиксом имени `import-pvc-for-` в неймспейсе `d8-storage-foundation` и
   запускает сервер загрузки. На этот PVC действует квота неймспейса модуля, см. [раздел «Ограничения»](#ограничения).
1. Клиент загружает данные и отправляет `POST /api/v1/finished`. Условие `UploadFinished` получает значение `True`.
1. Контроллер останавливает сервер загрузки, создаёт CSI-снимок временного PVC и устанавливает политику удаления
   полученного VolumeSnapshotContent в `Retain`. Ссылка на него появляется в `status.data.artifactRef`, условие
   `Completed` получает значение `True`.
1. Временный PVC удаляется. Модуль `state-snapshotter` привязывает VolumeSnapshotContent к снимку из `snapshotRef`, и
   снимок получает `Ready=True`.
1. DataImport удаляется по истечении `ttl`. VolumeSnapshotContent остаётся у снимка.

Пример DataImport в режиме `PopulateData` для VolumeSnapshot `data` в неймспейсе `project`. Команда
`d8 snapshot upload` создаёт такой объект с именем `<SNAPSHOT_NAME>-<ID>` и значением `ttl` из флага `--ttl`, по
умолчанию `1h`:

```yaml
apiVersion: storage-foundation.deckhouse.io/v1alpha1
kind: DataImport
metadata:
  name: data-import
  namespace: project
spec:
  mode: PopulateData
  ttl: 1h
  publish: false
  snapshotRef:
    apiVersion: snapshot.storage.k8s.io/v1
    kind: VolumeSnapshot
    name: data
  storageParams:
    storageClassName: <STORAGE_CLASS>
    size: 1Gi
    volumeMode: Filesystem
```

Проверьте состояние импорта по условиям DataImport и полю `status.data.artifactRef`:

```bash
d8 k -n project get dataimports.storage-foundation.deckhouse.io data-import -o jsonpath='{.status.phase}{"\n"}{.status.data.artifactRef}{"\n"}'
```

### Ограничения

При передаче данных действуют следующие ограничения:

- DataExport и DataImport передают данные одного тома или снимка за операцию.
- Один и тот же PVC или VirtualDisk экспортируйте только через один модуль — `storage-foundation` или
  `storage-volume-data-manager`. При одновременном экспорте возникает конфликт владения PersistentVolume. Адрес берите
  из `status.publicURL` **своего** DataExport. Для одинакового источника модули могут формировать совпадающие публичные
  адреса.
- В обоих режимах загружаемые данные сначала попадают во временный PVC в неймспейсе `d8-storage-foundation`, поэтому
  на любой импорт действует ResourceQuota неймспейса модуля. Администратор должен учитывать суммарный объём
  параллельных импортов, число PVC и ограничения конкретного StorageClass
  (`<STORAGE_CLASS>.storageclass.storage.k8s.io/requests.storage` и
  `<STORAGE_CLASS>.storageclass.storage.k8s.io/persistentvolumeclaims`). Для одной передачи квота на объём хранения
  должна быть не меньше размера временного PVC: в режиме `CreatePVC` он равен размеру целевого PVC, а в режиме
  `PopulateData` значению `spec.storageParams.size`. В режиме `CreatePVC` целевой PVC дополнительно учитывается в
  квоте неймспейса пользователя.
- Если DataImport в режиме `CreatePVC` переходит в фазу `Failed`, временные объекты могут сохраняться до удаления
  DataImport или сборки мусора.

## Ограничение StorageClass и VolumeSnapshotClass для проектов

Если включён модуль `multitenancy-manager`, модуль регистрирует в нём гранты (разрешения на использование) двух cluster-wide-ресурсов (ресурсов уровня кластера): `StorageClass` (определение `storageclasses`) и `VolumeSnapshotClass` (определение `volumesnapshotclasses`). Пока администратор кластера не создал `ClusterResourceGrantPolicy` для проектов, ничего не ограничено: по умолчанию каждому проекту доступны все классы. Если `multitenancy-manager` выключен, модуль ничего не регистрирует.

Определение `storageclasses` и ссылку `storageclasses-pvc` поставляет и multitenancy-manager. Версии multitenancy-manager, которые рендерят их независимо от состояния storage-foundation, используют тот же spec; пока установлена такая версия, владельцем этих объектов может быть любой из двух модулей (релиз-владелец указан в аннотации `meta.helm.sh/release-name`), и при обновлении модулей владение может переходить от одного к другому. Spec при этом не меняется, поэтому не меняется и проверка. Более новые версии multitenancy-manager рендерят их, только пока storage-foundation выключен, поэтому при включённом storage-foundation владелец у них один — storage-foundation. storage-foundation и эти новые версии multitenancy-manager помечают оба объекта аннотацией `helm.sh/resource-policy: keep`, поэтому модуль, который перестаёт их рендерить, оставляет их в кластере, а другой модуль забирает их себе. В копии multitenancy-manager нет правила `excluded`, поэтому, пока объектами владеет multitenancy-manager, описанная ниже метка `storage.deckhouse.io/internal` не действует: пока storage-foundation выключен, а с версией multitenancy-manager, которая рендерит их независимо от состояния storage-foundation, — пока релиз storage-foundation снова не применит объекты. В версиях DKP ниже 1.78 storage-foundation тоже не задаёт это правило, чтобы его объекты совпадали с копией multitenancy-manager, и метка там не действует.

Политика со списком разрешённых классов распространяется на объекты модуля в неймспейсах проектов. Проверка применяется к следующим полям:

| Объект | Поле | Ресурс |
|---|---|---|
| PersistentVolumeClaim | `spec.storageClassName` | `storageclasses` |
| DataImport | `spec.pvcTemplate.spec.storageClassName` (класс целевого PVC) | `storageclasses` |
| DataImport | `spec.storageParams.storageClassName` (класс временного тома) | `storageclasses` |
| DataExport | `spec.storageClassName` (класс временного тома, для снимка) | `storageclasses` |
| VolumeRestoreRequest | `spec.pvcTemplate.spec.storageClassName` | `storageclasses` |
| VolumeSnapshot | `spec.volumeSnapshotClassName` | `volumesnapshotclasses` |
| StatefulSet | `spec.volumeClaimTemplates[].spec.storageClassName` и аннотация `volume.beta.kubernetes.io/storage-class` шаблона (DKP 1.78 и новее) | `storageclasses` |
| Pod, Deployment, ReplicaSet, DaemonSet, StatefulSet, Job, CronJob, ReplicationController | `ephemeral.volumeClaimTemplate.spec.storageClassName` и аннотация `volume.beta.kubernetes.io/storage-class` шаблона в томах пода или его шаблона (DKP 1.78 и новее) | `storageclasses` |

Запрос с классом, недоступным проекту, отклоняется при создании с сообщением `[multitenancy] <KIND> "<NAME>" references "<CLASS>" which is not available to project "<PROJECT>"`. Исключение — PersistentVolumeClaim: его класс заменяется классом проекта по умолчанию, а в ответе приходит предупреждение; если у проекта нет доступного класса по умолчанию, claim (заявка на том) отклоняется. В DKP 1.78 и новее класс PersistentVolumeClaim, который восстанавливает VolumeSnapshot или клонирует другой PersistentVolumeClaim (`spec.dataSource` или `spec.dataSourceRef` с `kind: VolumeSnapshot` или `kind: PersistentVolumeClaim`), только проверяется и никогда не заменяется, потому что такой том может создать только CSI-драйвер источника: если класс недоступен проекту, claim отклоняется, а в сообщении сказано указать доступный проекту класс, который обслуживает этот драйвер. Если в таком claim класс не указан, он получает класс кластера по умолчанию и отклоняется, если этот класс недоступен проекту. В более ранних версиях DKP такие claim обрабатываются как остальные PersistentVolumeClaim. В DKP 1.78 и новее PersistentVolumeClaim с аннотацией `volume.beta.kubernetes.io/storage-class` проверяется по классу из аннотации, который Kubernetes использует вместо `spec.storageClassName`: если этот класс недоступен проекту, claim отклоняется, а класс не заменяется. Поля DataImport и VolumeRestoreRequest только проверяются и никогда не заменяются, поэтому том не создаётся в классе, который пользователь не запрашивал.

В DKP 1.78 и новее класс PersistentVolumeClaim, который kube-controller-manager создаёт из шаблона (шаблона тома StatefulSet или эфемерного тома пода), проверяется в шаблоне: такие claim kube-controller-manager создаёт от имени ServiceAccount из `kube-system`, запросы которого не проверяются. Как и Kubernetes, проверка берёт класс из аннотации `volume.beta.kubernetes.io/storage-class` шаблона, если она задана, иначе — из `spec.storageClassName`. Класс шаблона только проверяется и никогда не заменяется: объект с шаблоном, класс которого недоступен проекту, отклоняется. В DKP 1.79 и новее проверяется и том шаблона без класса: он получает StorageClass кластера по умолчанию, поэтому такой объект отклоняется, если этот класс недоступен проекту, с сообщением `[multitenancy] <KIND> "<NAME>" leaves the StorageClass unset where one is expected, so it gets the cluster default StorageClass "<CLASS>", ...`. Если в кластере нет StorageClass по умолчанию, объект допускается. Пустой класс (`storageClassName: ""`) привязывает заранее созданный PersistentVolume и допускается. Объект, в котором шаблон без класса уже был, можно обновлять, пока этот шаблон не меняется. В DKP 1.78 шаблон без класса не отклоняется.

Например, чтобы оставить проектам только класс `fast-ssd` и класс снимков `fast-ssd-snapclass`:

```yaml
apiVersion: multitenancy.deckhouse.io/v1alpha2
kind: ClusterResourceGrantPolicy
metadata:
  name: production-storage
spec:
  projectSelector:
    matchLabels:
      environment: production
  resources:
    - resourceName: storageclasses
      allowed:
        - fast-ssd
    - resourceName: volumesnapshotclasses
      allowed:
        - fast-ssd-snapclass
```

На StorageClass, которые создают модули хранения Deckhouse, стоит метка `storage.deckhouse.io/managed-by` с именем модуля, например `csi-ceph`, `sds-local-volume` или `sds-replicated-volume`. Политика может выбирать классы модуля через `allowedSelector` или `deniedSelector`, не перечисляя их имена. Например, чтобы оставить проектам только классы sds-replicated-volume:

```yaml
apiVersion: multitenancy.deckhouse.io/v1alpha2
kind: ClusterResourceGrantPolicy
metadata:
  name: replicated-only
spec:
  projectSelector:
    matchLabels:
      environment: production
  resources:
    - resourceName: storageclasses
      allowedSelector:
        matchLabels:
          storage.deckhouse.io/managed-by: sds-replicated-volume
```

В DKP 1.78 и новее StorageClass с меткой `storage.deckhouse.io/internal: "true"` никогда не доступен проектам, что бы ни было указано в ClusterResourceGrantPolicy: его нет в `AvailableClusterResource`, а запрос с этим классом отклоняется, даже если политика перечисляет класс в `allowed`. С PersistentVolumeClaim поступают так, как описано выше: его класс заменяется классом проекта по умолчанию, если он у проекта есть. Модули хранения ставят эту метку на классы, которые создают для своих компонентов, например на `sds-elastic-osd` модуля sds-elastic, к которому привязываются тома OSD Ceph. Администратор может поставить её на любой другой StorageClass, которым проекты не должны пользоваться никогда. На неймспейсы вне проектов, где работают компоненты модулей, метка не влияет.

Учитывайте следующее:

- Если в VolumeSnapshot класс не указан, грант его не подставляет, но класс, который выберет для снимка кластер, тоже проверяется:
  - Если у StorageClass исходного PersistentVolumeClaim есть аннотация `storage.deckhouse.io/volumesnapshotclass`, storage-foundation подставляет этот класс при создании снимка, и запрос отклоняется, если класс недоступен проекту.
  - Иначе класс снимков по умолчанию CSI-драйвера записывает в снимок snapshot-controller уже после создания. snapshot-controller работает в неймспейсе `d8-storage-foundation` и из проверки не исключён, поэтому, если класс по умолчанию недоступен проекту, эта запись отклоняется: снимок остаётся без класса и не становится готовым, а в его `status.error` и в событии `SnapshotContentCreationFailed` указано `failed to take snapshot <NAME> without a snapshot class`.
- PersistentVolumeClaim без `spec.storageClassName` получает класс так:
  - В DKP 1.79 и новее он получает класс проекта по умолчанию: `default` из ClusterResourceGrantPolicy, а без него — класс кластера по умолчанию, если он доступен проекту. Класс, который до проверки подставляет встроенный admission-контроллер `DefaultStorageClass`, заменяется, потому что его указал не пользователь. В более ранних версиях DKP класс кластера по умолчанию остаётся, если он доступен проекту, и только недоступный заменяется классом проекта по умолчанию.
  - Класс кластера по умолчанию выбирается так же, как в Kubernetes: класс, у которого `storageclass.kubernetes.io/is-default-class` или `storageclass.beta.kubernetes.io/is-default-class` равна `true`, а из нескольких таких — самый новый. В DKP 1.79 и новее какой это класс, показывает условие `DefaultFromResolved` у GrantableClusterResourceDefinition `storageclasses`. В более ранних версиях DKP учитывается только первая аннотация с любым значением, включая `false`, а при нескольких таких классах класса кластера по умолчанию для гранта нет.
  - В DKP 1.79 и новее PersistentVolumeClaim с `storageClassName: ""` остаётся без класса и привязывается только к PersistentVolume без класса. В более ранних версиях DKP он получает класс проекта по умолчанию.
  - PersistentVolumeClaim, созданный без класса, когда класса по умолчанию нет ни у проекта, ни у кластера, остаётся без класса. Когда в кластере появляется класс по умолчанию, kube-controller-manager назначает его такому PersistentVolumeClaim без проверки, даже если проекту этот класс недоступен. Чтобы этого избежать, задайте `default` в политике.
- Проверяются только поля из таблицы выше. Объекты других модулей, которые указывают класс, проверяются, только если этот модуль сам регистрирует свою ссылку.
- Запросы участников группы `system:masters`, узлов и ServiceAccount из неймспейсов `kube-system`, `d8-system` и `d8-user-authz` не проверяются, поэтому политика никогда не блокирует администратора кластера и контроллеры платформы. Контроллеры этого модуля не исключены: PersistentVolumeClaim, который они создают в неймспейсе проекта, проверяется так же, как созданный пользователем.
- PersistentVolumeClaim, который создаёт DataImport в режиме `CreatePVC` или VolumeRestoreRequest, проверяется ещё раз, когда его создаёт модуль:
  - Если в `pvcTemplate` у DataImport класс не указан, PVC получает класс так же, как любой PersistentVolumeClaim без `spec.storageClassName` (см. выше). Если класса проекта по умолчанию нет, PVC получает класс кластера по умолчанию, и тогда он должен быть доступен проекту.
  - Если проект потерял указанный класс после создания DataImport или VolumeRestoreRequest, PVC получает класс проекта по умолчанию, а если доступного класса по умолчанию нет — отклоняется. DataImport сообщает об отказе в условии `Ready` с причиной `TargetFailed` и текстом отказа, VolumeRestoreRequest — событием `VRRPVCCreateFailed`. Оба повторяют попытку, пока класс снова не станет доступен. Если PVC от VolumeRestoreRequest получил другой класс, VolumeRestoreRequest сообщает об этом событием `VRRStorageClassReplaced`: восстановленный том остаётся в запрошенном классе.
  - Временные тома DataImport в режиме `PopulateData` и DataExport создаются в неймспейсе `d8-storage-foundation`, на который политика не действует. Класс временного тома DataImport проверяется в самом DataImport (`spec.storageParams.storageClassName`), а класс, указанный в DataExport, — в DataExport (`spec.storageClassName`). Если в DataExport класс не указан, класс, записанный в снимке, не проверяется.
- Если отключить storage-foundation при включённом multitenancy-manager, удаляются гранты, которые регистрирует только этот модуль: грант `volumesnapshotclasses` и ссылки из DataImport, DataExport и VolumeRestoreRequest. Пока они не зарегистрированы снова, ClusterResourceGrantPolicy не ограничивает в проектах VolumeSnapshotClass, а поля классов в DataImport, DataExport и VolumeRestoreRequest не проверяются. Чтобы вернуть проверки, снова включите storage-foundation. Грант `storageclasses`, его ссылка из PersistentVolumeClaim `storageclasses-pvc` и ссылки из шаблонов остаются в кластере: у них аннотация `helm.sh/resource-policy: keep`, и их забирает себе multitenancy-manager, поэтому StorageClass в PersistentVolumeClaim и в шаблонах по-прежнему проверяется. Версия multitenancy-manager, которая не поставляет ссылки из шаблонов, оставляет их в кластере без владельца.
- Пользователь проекта видит доступные проекту классы в объектах `AvailableClusterResource`. Для `storageclasses` показаны `provisioner`, `reclaimPolicy`, `volumeBindingMode` и `allowVolumeExpansion` каждого класса, для `volumesnapshotclasses` — `driver` и `deletionPolicy`. Поле `parameters` класса не показывается, потому что в нём могут быть имена секретов. Доступные классы проверяются так:

  ```bash
  d8 k get available volumesnapshotclasses -n <PROJECT_NAME> -o yaml
  ```

## Мониторинг файловых систем томов

Ядро переводит файловую систему тома в режим только для чтения после ошибки файловой системы или ошибки ввода-вывода хранилища, например ext4, смонтированную с `errors=remount-ro`. Том остаётся смонтированным, под продолжает работать, а каждая запись приложения завершается ошибкой. Обратно в режим чтения и записи ядро такую файловую систему само не переводит.

DaemonSet `volume-health-exporter` модуля запускает по одному поду на каждом узле и сообщает о таких томах. Каждые 30 секунд он читает монтирования CSI-томов, которые kubelet публикует в поды, и записывает метрики для textfile-коллектора node exporter (файл `/var/run/node-exporter-textfile/storage-foundation-volume-health.prom` на узле):

| Метрика | Метки | Значение |
|---|---|---|
| `storage_foundation_volume_read_only` | `node`, `persistentvolume`, `driver`, `pod_uid`, `fstype` | `1`, если файловая система тома доступна только для чтения, а её монтирование в поде — на запись, `0`, если файловая система доступна на запись |
| `storage_foundation_volume_filesystem_errors` | `node`, `persistentvolume`, `driver`, `fstype` | Для файловой системы ext2, ext3 или ext4 — число ошибок, записанных в её суперблок с последней проверки `e2fsck` (файл `errors_count` файловой системы в `/sys/fs/ext4/`) |
| `storage_foundation_volume_filesystem_last_error_timestamp_seconds` | `node`, `persistentvolume`, `driver`, `fstype` | Для файловой системы ext2, ext3 или ext4 с записанными ошибками — время последней из них в формате Unix time (файл `last_error_time` файловой системы в `/sys/fs/ext4/`). Для файловой системы без ошибок серии нет. |
| `storage_foundation_volume_filesystem_shutdown` | `node`, `persistentvolume`, `driver`, `fstype` | Для файловой системы XFS — `1`, если она отключилась (shutdown), `0`, если работает. Экспортёр вызывает `stat()` для корня тома: после отключения XFS отвечает на него ошибкой ввода-вывода, не обращаясь к устройству. Вызов, который не завершился за 2 секунды, экспортёр не ждёт, и до его завершения серии нет; следующие сканирования не запускают для этого тома новый вызов. |

Метрики работают для любого CSI-драйвера, со стадией staging и без неё. Серий нет для тома, который CSI-драйвер подключил на стадии staging только для чтения, например PersistentVolumeClaim с `ReadOnlyMany`, для блочного тома (`volumeMode: Block`), для встроенного эфемерного CSI-тома и для тома, который на узле не монтирует ни один под. У тома, который под монтирует с `readOnly: true`, серия есть со значением `0`, пока его файловая система доступна на запись: CSI-драйвер делает такое монтирование доступным только для чтения перемонтированием после bind, а экспортёр, который видит монтирования такими, какими они приходят в его пространство имён монтирования, перемонтирования не видит. Если файловая система такого тома перейдёт в режим только для чтения, метрика станет `1`, как и для любого другого пода.

Модуль отправляет следующие алерты:

| Алерт | Важность | Когда срабатывает |
|---|---|---|
| `PersistentVolumeFilesystemIsRO` | 4 | `storage_foundation_volume_read_only` равна `1` в течение 2 минут. Пропуск метрики до 2 минут, например при перезапуске пода экспортёра, не сбрасывает алерт, поэтому и снимается он в пределах 2 минут после удаления пода. В алерте указаны узел, PersistentVolume, CSI-драйвер и UID пода, а пока их сообщает kube-state-metrics, — также неймспейс и имя пода и имя PersistentVolumeClaim. |
| `PersistentVolumeFilesystemErrors` | 5 или 8 | `storage_foundation_volume_filesystem_errors` больше `0`. Файловая система ext4 нашла ошибки, даже если она ещё доступна на запись: с `errors=continue`, значением `mke2fs` по умолчанию, она продолжает работать после ошибки. Счётчик хранится в суперблоке, поэтому алерт продолжает срабатывать, в том числе на другом узле и после пересоздания пода, пока файловую систему не проверят `e2fsck`. Важность — 5, если последняя ошибка записана за последние 7 дней или её время неизвестно, и 8, если она старше; алерт с важностью 8 показывает время последней ошибки. Новая ошибка снова повышает важность до 5. |
| `PersistentVolumeFilesystemShutdown` | 4 | `storage_foundation_volume_filesystem_shutdown` равна `1` в течение 2 минут. XFS отключается после ошибки ввода-вывода в метаданных или журнале или после обнаружения повреждения и затем отказывает в каждом чтении и каждой записи тома, хотя монтирование по-прежнему выглядит доступным на запись, а `storage_foundation_volume_read_only` остаётся `0`. Файловая система остаётся отключённой, пока её не отмонтируют. |
| `D8StorageFoundationVolumeHealthExporterStale` | 8 | В течение 5 минут файл метрик узла не обновлялся дольше 5 минут или node exporter не сообщает о файле узла, на котором работает под `volume-health-exporter`. Метрики этого узла устарели, и `PersistentVolumeFilesystemIsRO` не может сработать для его томов. |

### Что делать, если файловая система тома доступна только для чтения, в ней есть ошибки или она отключилась

Для `PersistentVolumeFilesystemErrors` выполните те же шаги в окно обслуживания: файловая система может быть ещё доступна на запись, но данные в ней уже могут быть повреждены. Для `PersistentVolumeFilesystemShutdown` выполните их сразу: приложение не может ни читать том, ни писать в него. При повторном монтировании отключённой XFS воспроизводится её журнал, поэтому `xfs_repair` запускайте, только если журнал ядра сообщает о повреждении.

1. Найдите под и PersistentVolumeClaim. Если алерт их не называет, найдите их по меткам алерта:

   ```bash
   d8 k get pods -A -o json | jq -r '.items[] | select(.metadata.uid == "<POD_UID>") | .metadata.namespace + "/" + .metadata.name'
   d8 k get pv <PERSISTENTVOLUME> -o jsonpath='{.spec.claimRef.namespace}/{.spec.claimRef.name}{"\n"}'
   ```

1. Найдите причину в журнале ядра узла из метки `node` алерта. Открыть оболочку на узле можно командой `d8 k debug node/<NODE_NAME> -it --image=<IMAGE>` и `chroot /host` или по SSH:

   ```bash
   dmesg -T | grep -E -i 'EXT4-fs|XFS|I/O error|read-only'
   ```

   Строки вида `EXT4-fs error (device ...)` и следующая за ними `Remounting filesystem read-only` означают, что ext4 нашла ошибку и перевела файловую систему в режим только для чтения. Строки `I/O error, dev ...` перед ними означают, что хранилище не выполнило ввод-вывод. В этом случае сначала устраните неисправность хранилища или путей к нему, например сети до системы хранения или путей multipath, и только потом восстанавливайте файловую систему.

1. Остановите нагрузку, чтобы том не монтировал ни один под, например уменьшите число реплик Deployment или StatefulSet до нуля. Не перемонтируйте файловую систему на запись вручную: запись в файловую систему с ошибками может повредить данные ещё сильнее.

1. Если CSI-драйвер поддерживает снимки, перед восстановлением сделайте VolumeSnapshot тома, чтобы можно было вернуться к текущему состоянию.

1. Проверьте и восстановите файловую систему с помощью `fsck` (`e2fsck -f` для ext4, `xfs_repair` для XFS), пока том нигде не смонтирован. Где доступно блочное устройство, зависит от CSI-драйвера: например, локальный том LVM остаётся доступен на своём узле как логический том, а том системы хранения нужно сначала подключить к узлу. Следуйте документации CSI-драйвера или системы хранения.

1. Снова запустите нагрузку. Когда на узле том не монтирует больше ни один под, новый под заново монтирует файловую систему, и метрика его тома возвращается к `0`. Пересоздание пода без ручного `fsck` тоже заново монтирует файловую систему, но восстанавливает её в лучшем случае автоматической проверкой, которую некоторые CSI-драйверы запускают перед монтированием (`fsck -a`), а она исправляет только простые ошибки.

## Диагностика

В разделах ниже описано, как читать состояние объектов модуля и как устранять типичные ошибки.

### Проверка состояния DataExport и DataImport

Каждый объект сообщает этап жизненного цикла в `status.phase`, а подробности — в `status.conditions`:

- DataExport: `Pending` → `Ready` → `Expired` или `Failed`. Причина указана в условии `Ready`.
- DataImport: `Pending` → `Ready` → `Completed`, `Expired` или `Failed`. Условия `Ready`, `UploadFinished` и
  `Completed` описывают этапы импорта.
- `Terminating` у любого объекта означает, что объект удаляется.

У DataExport с `publish: true` контроллер, прежде чем заполнить `status.publicURL`, проверяет, что запрос по этому
адресу доходит до сервера передачи данных. Если проверить не удаётся, контроллер публикует адрес через 30 секунд, а
причину указывает в сообщении условия `Ready`:

- `The controller got no answer from the Ingress controller` — Ingress-контроллер не ответил, например потому что сеть не
  разрешает такое соединение;
- `The public URL answers, but the controller cannot tell whether it is the server` — ответ приходит, но неизвестно, от
  сервера ли он. Например, прокси перед Ingress-контроллером удаляет заголовки ответа.

Такой адрес может ещё не работать. Пока DataExport остаётся готовым, контроллер не проверяет адрес повторно. Если адрес
не отвечает, немного подождите и повторите запрос.

Посмотрите условия объекта и события неймспейса:

```bash
d8 k -n project describe dataexports.storage-foundation.deckhouse.io my-export
d8 k -n project get events --sort-by=.lastTimestamp
```

Причины условия `Ready` DataExport со `status: "False"`:

| Причина | Значение | Что делать |
|---|---|---|
| `ValidationFailed` | Спецификация или целевой объект не прошли проверку: неподдерживаемый вид цели, ссылка на cluster-wide-ресурс VolumeSnapshotContent, PVC не в состоянии `Bound` или PVC используется. | Исправьте спецификацию или освободите PVC. Причина указана в сообщении. |
| `TargetNotFound` | Целевой объект не существует, его CRD не установлен либо поле `spec.targetRef.group` не заполнено или заполнено неверно. | Проверьте `spec.targetRef`, включая `group`, и целевой объект. |
| `TargetFailed` | Данные снимка нельзя восстановить для экспорта: StorageClass, с которого сделан снимок, больше не существует либо StorageClass из `spec.storageClassName` не существует или использует другой CSI-драйвер. | Создайте новый DataExport с подходящим StorageClass в `spec.storageClassName`. См. [«Экспорт снимка, StorageClass которого больше не существует»](#экспорт-снимка-storageclass-которого-больше-не-существует). |
| `TargetNotReady` | Снимок-цель ещё не привязан к SnapshotContent модуля `state-snapshotter` или у этого SnapshotContent ещё нет данных. | Пока снимок обрабатывается, дождитесь, когда модуль `state-snapshotter` заполнит `status.boundSnapshotContentName`. Если модуль пропускает снимок, экспортировать его через DataExport нельзя. См. [«Поля VolumeSnapshot, добавленные модулем»](#поля-volumesnapshot-добавленные-модулем). |
| `PVConflict` | PersistentVolume уже принадлежит другому экспорту или его аннотации противоречивы. | См. [«Экспорт не публикуется из-за конфликта PersistentVolume»](#экспорт-не-публикуется-из-за-конфликта-persistentvolume). |
| `DeploymentFailed` | Не удалось запустить сервер передачи данных. | Проверьте события и логи контроллера. |
| `PublishFailed` | Не удалось создать Service или Ingress для внешнего доступа, либо Ingress-контроллер отвечает по публичному адресу, но ещё не достигает сервера передачи данных. Контроллер повторяет попытку. | Если в сообщении назван `modules.publicDomainTemplate`, задайте его в глобальном ModuleConfig. Иначе проверьте события и логи контроллера. |
| `CleanupFailed` | Не удалось удалить временные объекты после передачи. | Проверьте события и логи контроллера. |
| `Expired` | Истёк период бездействия из `spec.ttl`. | Создайте новый DataExport. |

Причины DataImport, которые указывают на сбой: `Failed`, `TargetFailed` (не удалось подготовить или передать
целевой PVC или его том), `PublishFailed` и `CleanupFailed`. Причина указана в сообщении условия.

{{< alert level="info" >}}
Для чтения логов контроллера нужны права администратора кластера.
{{< /alert >}}

Посмотрите логи контроллера:

```bash
d8 k -n d8-storage-foundation logs -l app=data-manager-controller -c controller --prefix --tail=200
```

### Создание VolumeSnapshot отклоняется

Модуль проверяет VolumeSnapshot, создаваемый из PVC, на этапе допуска. Причина указана в сообщении об ошибке:

| Сообщение | Причина | Что делать |
|---|---|---|
| `PVC StorageClassName is nil` | У исходного PVC не задан `storageClassName`. | Создавайте снимки только PVC с заданным StorageClass. |
| `VolumeSnapshotClass <NAME> does not exist` | Нет класса с именем из `volumeSnapshotClassName` или из аннотации `storage.deckhouse.io/volumesnapshotclass` у StorageClass. | Укажите существующий класс CSI-драйвера этого PVC. Если имя взято из аннотации, обратитесь к администратору. |
| `VolumeSnapshotClass <NAME> belongs to the CSI driver <DRIVER>` | Класс относится не к тому CSI-драйверу, который обслуживает том PVC. | Не указывайте поле или укажите класс CSI-драйвера, который обслуживает PVC. Он тоже назван в сообщении. |
| `there is no VolumeSnapshotClass for the CSI driver <DRIVER>` | Драйвер не поддерживает снимки, или его модуль выключен. | Обратитесь к администратору. |

### VolumeSnapshot не переходит в состояние готовности

Если `status.readyToUse` остаётся `false`, проверьте снимок, его VolumeSnapshotContent и события:

```bash
d8 k -n project describe volumesnapshots.snapshot.storage.k8s.io my-first-snapshot
d8 k get volumesnapshotcontents.snapshot.storage.k8s.io
d8 k -n project get events --sort-by=.lastTimestamp
```

{{< alert level="info" >}}
Для проверки подов контроллера снимков и чтения их логов нужны права администратора кластера.
{{< /alert >}}

Поле `status.error` VolumeSnapshot содержит сообщение CSI-драйвера. Если сообщения нет, проверьте, что контроллер снимков
запущен, и посмотрите его логи:

```bash
d8 k -n d8-storage-foundation get pod -l app=snapshot-controller
d8 k -n d8-storage-foundation logs -l app=snapshot-controller -c snapshot-controller --tail=200
```

Алерты `D8SnapshotControllerTargetDown`, `D8SnapshotControllerTargetAbsent`, `D8SnapshotControllerPodIsNotReady` и
`D8SnapshotControllerPodIsNotRunning` сообщают о недоступности самого контроллера снимков.

### d8 data не находит модуль или не имеет прав

Перед каждой командой `d8 data` определяет, какой модуль обслуживает DataExport и DataImport. Возможны две ошибки:

- `no module in this cluster serves this resource`: не включён ни `storage-foundation`, ни
  `storage-volume-data-manager`, либо CRD модуля ещё не установлены. Включите модуль или дождитесь завершения
  установки.
- `not authorized to use this resource`: ресурс обслуживается, но пользователь не может выполнять `get` для него в
  неймспейсе ни в одной из групп. В сообщении указаны найденные группы и команда для проверки прав, например
  `d8 k auth can-i get dataexports.storage-foundation.deckhouse.io -n project`. Выдайте права, как описано
  [в разделе «Права доступа»](#права-доступа).

Если объекты, созданные `d8`, не появляются в группе `storage-foundation.deckhouse.io`, значит пользователь может
выполнять `get` только в группе `storage.deckhouse.io`, и `d8` работает с модулем `storage-volume-data-manager`.
Выдайте права в группе `storage-foundation.deckhouse.io`.

### d8 не может определить режим публикации

Команда завершается с сообщением `cannot auto-detect publish mode, specify --publish=true or --publish=false`, если
флаг `--publish` не указан, а проверка сервиса `kubernetes`, описанная [в разделе «Основные параметры»](#основные-параметры),
завершается ошибкой, отличной от недоступности сети или отказа TLS. Укажите флаг явно: `--publish=false` из сети
кластера, `--publish=true` извне.

### Экспорт не начинается, потому что PVC используется

PVC экспортируется только тогда, когда он не смонтирован ни одним подом. Если под использует PVC, условие `Ready`
DataExport получает причину `ValidationFailed` с сообщением
`user's PVC isn't free because it's being occupied by pods <POD_NAMES>` или
`user's PV not free because has volumeAttachments with status True: <ATTACHMENT_NAMES>`, если том ещё подключён к
узлу. Контроллер повторяет проверку каждые 10 секунд. Остановите поды, использующие PVC, или экспортируйте
VolumeSnapshot этого PVC.

### Экспорт не публикуется из-за конфликта PersistentVolume

Если DataExport не переходит в состояние готовности и условие `Ready` содержит причину `PVConflict`, PersistentVolume
уже принадлежит другому экспорту: DataExport этого модуля, указанному в сообщении
`PV <PV_NAME> is already owned by DataExport <NAMESPACE>/<NAME>`, или экспорту через `storage-volume-data-manager`.
Завершите первый экспорт и дождитесь освобождения тома, прежде чем создавать другой. Для обращения к опубликованному
экспорту используйте `status.publicURL` именно созданного вами DataExport.

### После экспорта удалённого PVC остался PersistentVolume

Если удалить PVC во время экспорта, он остаётся в состоянии `Terminating`, пока существует DataExport. После удаления
DataExport исчезает и PVC, а PersistentVolume возвращается к исходной политике: при `Delete` том удаляется вместе с
данными, при `Retain` сохраняется.

Версии модуля до 1.3 включительно могли оставить такой PersistentVolume в состоянии `Released` с политикой `Retain`.
Модуль не удаляет такие тома автоматически. PersistentVolume также сохраняется, если модуль не может подтвердить, что том
принадлежал именно удалённому PVC. Найти и удалить такой том может администратор кластера:

1. Выведите список PersistentVolume, помеченных экспортом:

   ```bash
   d8 k get pv -l storage-foundation.deckhouse.io/data-exporter=true
   ```

1. Для каждого PersistentVolume в состоянии `Released` посмотрите аннотации и `spec.claimRef`:

   ```bash
   d8 k get pv <PV_NAME> -o yaml
   ```

   Исходный PVC указан в аннотациях `storage-foundation.deckhouse.io/original-pvc-namespace` и
   `storage-foundation.deckhouse.io/original-pvc-name`, исходная политика — в
   `storage-foundation.deckhouse.io/original-reclaim-policy`, а DataExport — в
   `storage-foundation.deckhouse.io/storage-manager-namespace` и
   `storage-foundation.deckhouse.io/storage-manager-name`.

1. Убедитесь, что этого DataExport больше нет, исходный PVC удалён, а данные никому не нужны. Если PVC с таким именем
   существует, сравните `metadata.uid` PVC с `spec.claimRef.uid` и проверьте, что `spec.volumeName` PVC указывает на
   другой том.

1. Верните политику `Delete`. Том будет удалён вместе с данными, отменить это нельзя:

   ```bash
   d8 k patch pv <PV_NAME> -p '{"spec":{"persistentVolumeReclaimPolicy":"Delete"}}'
   ```

### Импорт не начинается из-за ограничений ResourceQuota

Если квота превышена, API-сервер может отклонить создание PVC с `403 Forbidden` и сообщением `exceeded quota`. В этом
случае PVC не создаётся. Состояние `Pending` у существующего PVC не доказывает превышение квоты и может быть связано,
например, с нехваткой ёмкости.

Какая квота действует, зависит от режима импорта:

- В режиме `CreatePVC` действуют две квоты. Квота неймспейса пользователя распространяется на целевой PVC, а квота
  неймспейса `d8-storage-foundation` на временный PVC того же размера и StorageClass, в который сначала попадают
  данные, прежде чем том передаётся целевому PVC.
- В режиме `PopulateData` создаётся только временный PVC в неймспейсе `d8-storage-foundation`, поэтому действует
  квота неймспейса модуля.

Проверить и изменить квоту неймспейса `d8-storage-foundation` может только администратор.

Пользователь проверяет условия DataImport, события и квоту в своём неймспейсе:

```bash
d8 k -n project describe dataimports.storage-foundation.deckhouse.io my-import
d8 k -n project get events --sort-by=.lastTimestamp
d8 k -n project get resourcequota
```

{{< alert level="info" >}}
Для следующих проверок в неймспейсе `d8-storage-foundation` нужны права администратора кластера.
{{< /alert >}}

Для режима `PopulateData` администратор проверяет ResourceQuota, временные PVC и события в неймспейсе модуля, а при
отсутствии причины в событиях — логи контроллера импорта:

```bash
d8 k -n d8-storage-foundation get resourcequota
d8 k -n d8-storage-foundation get pvc
d8 k -n d8-storage-foundation get events --sort-by=.lastTimestamp
d8 k -n d8-storage-foundation logs -l app=data-manager-controller -c controller --prefix --tail=200
```

Проверьте общую квоту на хранение, число PVC и квоты по используемому StorageClass. Если ограничение превышено,
администратор корректирует квоту или число параллельных импортов. Отсутствие ошибки в условиях DataImport не исключает
отказ API-сервера.

### DataImport или DataExport остаётся в состоянии Terminating

Удалите DataImport или DataExport штатным способом. Если объект продолжает находиться в `Terminating`, проверьте
события и зависимые объекты и обратитесь к администратору. Удаление финалайзера допускается лишь как крайняя мера после
проверки зависимых объектов: в противном случае временные PVC, PV или поды могут остаться в кластере. Не удаляйте PVC
только на основании его имени или лейбла `app: data-importer`.

### Откат модуля при незавершённом DataImport

В версиях модуля до 1.3 включительно служебные объекты DataImport в неймспейсе `d8-storage-foundation` называются так же,
как объекты DataExport для PVC с тем же именем. В следующих версиях объекты DataImport называются
`<ТИП>-for-import-<ХЕШ>`, и версии до 1.3 включительно таких имён не знают. DataImport, начатый до обновления, сохраняет
старые имена до завершения.

Перед откатом на версию 1.3 или более раннюю дождитесь завершения всех DataImport или удалите их. Это особенно важно,
если у DataExport для PVC и DataImport совпадают имя и неймспейс: после отката DataImport займёт или удалит служебные
объекты DataExport.

Версии до 1.0.1 импортируют данные по-другому и не могут продолжить незавершённый DataImport. Если модуль откатили на одну
из версий 1.0.1–1.3 при незавершённом DataImport:

- Пока работает прежний сервер, загруженные данные остаются во временном PVC, но импорт не завершается: он сообщает
  `Stopping the upload server before ...`, а удалённый DataImport остаётся в состоянии `Terminating`.
- Остановите клиентов импорта и удалите объекты, которых старая версия не знает:

  ```bash
  d8 k -n d8-storage-foundation get deployments,services,ingresses,secrets -o name | grep -- '-for-import-' \
    | xargs -r d8 k -n d8-storage-foundation delete
  ```

- После этого импорт, загрузка которого была закончена, завершится. Остальные загрузки начните заново в новом DataImport.

Если вместо этого модуль снова обновить, он удалит лишние объекты сам. Сервер незавершённого импорта перезапустится,
поэтому дождитесь `Ready=True` у DataImport, заново получите `status.url`, `status.publicURL` и `status.ca` и продолжите
загрузку.

### После неудачного или удалённого восстановления остался том

Если VolumeRestoreRequest (модуль создаёт его и при экспорте снимка) завершился с ошибкой или был удалён, пока хранилище ещё создавало том, модуль не создаёт для этого тома PersistentVolumeClaim и не удаляет сам том: данные могут быть нужны. Том указывается в событии `VRRVolumeKept` объекта VolumeRestoreRequest и в логе контейнера `provisioner` CSI-контроллера:

```shell
d8 k get events -A --field-selector reason=VRRVolumeKept
```

Если для тома уже был создан PersistentVolume и к нему не привязан PVC, политика возврата этого PersistentVolume меняется на `Retain`. Если том никому не нужен, удалите этот PersistentVolume, а затем том на стороне хранилища.

Ограничения:

- События может не быть, если время ожидания создания тома истекло до завершения запроса или если CSI-контроллер в это время перезапустился. Чтобы найти такой том, ищите в хранилище том, на который не ссылается ни один PersistentVolume; у большинства драйверов в его имени есть UID объекта VolumeRestoreRequest.
- Если запрос завершится в короткий промежуток между последней проверкой и созданием PersistentVolumeClaim, PVC всё же появится.
