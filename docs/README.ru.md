---
title: "Модуль storage-foundation"
description: "Включает поддержку снимков, клонирования томов и передачи данных томов по HTTP для совместимых CSI-драйверов в кластере Kubernetes."
search: "Unified snapshots, универсальные снимки, снимки неймспейса, резервное копирование, СРК, система резервного копирования, backup, snapshot"
relatedLinks:
  - title: "Unified snapshots"
    url: /modules/state-snapshotter/#unified-snapshots
---

Модуль предоставляет общие возможности работы с хранилищем для совместимых CSI-драйверов в кластере Kubernetes: создание и
восстановление снимков томов, клонирование PersistentVolumeClaim (PVC), а также экспорт и импорт содержимого постоянных
томов по HTTP.

Модуль связан с тремя другими модулями Deckhouse Platform:

- `snapshot-controller` устарел. Модуль `storage-foundation` полностью заменяет его.
- `storage-volume-data-manager` выполняет такую же передачу данных томов. Модуль `storage-foundation` берёт эту функцию
  на себя, при этом оба модуля могут оставаться включёнными. Один и тот же том экспортируется только через один из
  них.
- `state-snapshotter` зависит от модуля `storage-foundation`. При создании снимка неймспейса он захватывает и
  восстанавливает тома через этот модуль. Вместе модули образуют решение
  [Unified snapshots (универсальные снимки)](/modules/state-snapshotter/#unified-snapshots).

Модули Deckhouse Platform, которые поддерживают снимки:

- [cloud-provider-openstack](/modules/cloud-provider-openstack/)
- [cloud-provider-vsphere](/modules/cloud-provider-vsphere/)
- [cloud-provider-aws](/modules/cloud-provider-aws/)
- [cloud-provider-azure](/modules/cloud-provider-azure/)
- [cloud-provider-gcp](/modules/cloud-provider-gcp/)
- [sds-local-volume](/modules/sds-local-volume/)
- [sds-replicated-volume](/modules/sds-replicated-volume/)
- [csi-ceph](/modules/csi-ceph/)
- [csi-nfs](/modules/csi-nfs/)
- [csi-hpe](/modules/csi-hpe/)
- [csi-huawei](/modules/csi-huawei/)
- [csi-yadro-tatlin-unified](/modules/csi-yadro-tatlin-unified/)

## Основные возможности

Модуль предоставляет следующие операции с хранилищем:

- создание точечных снимков постоянных томов с помощью совместимых CSI-драйверов;
- восстановление постоянных томов из снимков;
- клонирование существующих PVC с помощью механизма CSI Volume Cloning;
- экспорт данных PVC, VolumeSnapshot, VirtualDisk и VirtualDiskSnapshot по HTTP;
- импорт данных по HTTP в новый PVC или сохраняемый артефакт снимка;
- возобновление частичной передачи данных с помощью HTTP-механизмов диапазонов и смещений.
- предоставление единого узлового сервиса рукопожатий kernel TLS для модулей хранения и объединение их доверенных
  центров сертификации.

## Как работает модуль

Компоненты модуля работают в неймспейсе `d8-storage-foundation`. Снимок создаётся следующим образом:

1. Пользователь создаёт VolumeSnapshot, который ссылается на PVC.
1. Валидирующий вебхук модуля проверяет запрос и заполняет `volumeSnapshotClassName` из аннотации StorageClass,
   если поле не задано.
1. Контроллер снимков обращается к CSI-драйверу, который создаёт снимок в системе хранения, и связывает
   VolumeSnapshot с VolumeSnapshotContent.
1. VolumeSnapshot получает `readyToUse: true`, и пользователь может восстановить из него PVC. Экспортировать данные
   снимка можно после того, как модуль `state-snapshotter` дополнительно привяжет снимок к объекту SnapshotContent
   и заполнит данные этого SnapshotContent.

Данные тома передаются следующим образом:

1. Пользователь создаёт DataExport или DataImport API-группы `storage-foundation.deckhouse.io` в неймспейсе PVC
   с помощью команд `d8 data` или манифеста.
1. Контроллер передачи данных проверяет объект и запускает для него сервер передачи данных в неймспейсе модуля.
   Если задан `spec.publish`, контроллер также публикует сервер за пределами кластера. Для публикации нужен параметр
   `modules.publicDomainTemplate` глобального ModuleConfig; без него модуль устанавливается и обслуживает доступ из сети
   кластера, а публикуемый объект получает `Ready=False` с сообщением, в котором назван этот параметр.
1. Объект получает `Ready=True`, а поля `status.url` и `status.publicURL` содержат адреса сервера. Клиент скачивает
   или загружает данные по HTTP.
1. По истечении периода бездействия из `spec.ttl` контроллер останавливает сервер, а позже удаляет объект. При
   импорте в новый PVC этот PVC остаётся в неймспейсе.

Модуль расширяет VolumeSnapshot полем `spec.mode` и секциями `status.data`, `status.captureState` и
`status.conditions`. Модуль `state-snapshotter` использует их, чтобы включить снимок тома в снимок неймспейса.
Для этого модуля контроллер также обслуживает агрегированный API субресурсов снимков и обрабатывает объекты
VolumeCaptureRequest и VolumeRestoreRequest. Это служебные объекты, они не предназначены для прямого использования.

Модуль `storage-volume-data-manager` может оставаться включённым одновременно с модулем `storage-foundation`: каждый из них
обслуживает свои объекты DataExport и DataImport в своей API-группе и своём неймспейсе. Команды `d8 data`
(версии 0.33.14 и новее) работают с модулем `storage-foundation` через группу `storage-foundation.deckhouse.io`, если
кластер её обслуживает и у пользователя есть права на чтение её объектов в целевом неймспейсе. Иначе они работают с
модулем `storage-volume-data-manager` через группу `storage.deckhouse.io`. Команды `d8 snapshot` работают только с
модулем `storage-foundation`.

### Сервис рукопожатий kernel TLS

Модуль запускает единственный процесс `tlshd` в сетевом пространстве хоста на каждом поддерживаемом Linux-узле.
Модули хранения публикуют публичные trust anchors в cluster-scoped-объектах `KernelTrustedCA`.
`storage-foundation` проверяет сертификаты, удаляет дубликаты и собирает общий trust bundle. При изменении bundle
`tlshd` не перезапускается: каждое новое рукопожатие читает bundle, который в этот момент есть на узле, поэтому новые
TLS- и mTLS-подключения во время обновления bundle продолжают работать.

Trust bundle общий для всех потребителей хранилища. Если CA добавлен в bundle, его сертификаты могут пройти проверку
в kernel TLS-рукопожатиях любого интегрированного модуля. Проверка идентичности пира и авторизация остаются
ответственностью протокола-потребителя.

Любой CA из bundle может выпустить сертификат на любое имя, и его примут все узлы: доверенный CA способен выдать себя
за пиров любого модуля хранения, а не только того, для которого его добавили. Поэтому создавать, изменять и удалять
объекты `KernelTrustedCA` могут только администраторы кластера (`ClusterAdmin` и выше); остальные роли могут их только
читать.

Условие `TLSHandshakeReady` объекта Module `storage-foundation` становится `True` только после применения текущего
bundle всеми целевыми узлами. Узел без поддержки TLS handshake service в ядре получает метку
`storage.deckhouse.io/tls-handshake=unsupported`, а условие готовности остаётся отрицательным.

## Ограничения

При использовании модуля учитывайте следующие ограничения:

- Возможность создания снимков и клонирования зависит от поддержки в CSI-драйвере и системе хранения.
- PVC можно экспортировать только тогда, когда он не смонтирован ни одним подом.
- Каждый DataImport или DataExport работает с одним томом или снимком.
- Один и тот же PVC или VirtualDisk можно экспортировать одновременно только через один модуль: `storage-foundation`
  или `storage-volume-data-manager`. Одновременный экспорт приводит к конфликту владения PersistentVolume.
