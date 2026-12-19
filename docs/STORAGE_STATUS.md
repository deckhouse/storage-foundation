---
title: "Module storage-foundation: storage status"
weight: 60
description: "Status resources and checks of volumes, StorageClasses, disks, and storage modules."
---

The storage status checks report whether volumes, StorageClasses, disks, and storage modules work. The agent on each node and the status controller write the results to the `storage.deckhouse.io/v1alpha1` cluster-scoped resources. These resources are created and updated by the components, not by users.

{{< alert level="warning" >}}
The storage status component is in development. It runs only on a development build of Deckhouse and only with the [`storageStatusEnabled`](configuration.html#parameters-storagestatusenabled) setting turned on; on a release build of Deckhouse it does not start. If the `storage-status` module is enabled in the cluster, it provides the same resources and checks, and the `storage-foundation` components stay off until that module is disabled.
{{< /alert >}}

## Resources

| Resource | What it reports |
|----------|-----------------|
| `VolumeAttachmentAvailability` | The state of a PersistentVolume on a node: the storage backend, the mount, the mount writability, and the free space and inodes. |
| `StorageClassNodeAvailability` | Whether a node can create and use a volume of a StorageClass, checked by a probe Pod with a test PersistentVolumeClaim. Only with `activeProbesEnabled`. |
| `StorageClassAvailability` | The StorageClass result across nodes and the create and delete volume check. `Ready` is `True` when the class is available on at least one node and the create and delete checks do not fail; the message lists the nodes where it is not available. `StorageClassAvailableOnAllNodes` is the strict all-nodes signal. Not created for a StorageClass with `skipProbe` set. Only with `activeProbesEnabled`. |
| `StorageModuleAvailability` | Whether the CSI controller and the node plugin of a storage module have a ready Pod. |
| `VolumeGroupAvailability` | The free space of an LVM Volume Group. |
| `DiskAvailability` | The SMART health of a physical disk and the NVMe write endurance. |

`StorageClassNodeAvailability` and `StorageClassAvailability` are produced
only when the active StorageClass checks are on; see [Configuration](#configuration).

`VolumeGroupAvailability` and `DiskAvailability` are produced only when the
`sds-node-configurator` module is enabled. After it is enabled, the status
controller picks these kinds up within about five minutes (it restarts once).

Read the resources with `d8 k get`, for example:

```bash
d8 k get volumeattachmentavailabilities
d8 k get storageclassavailabilities
```

## Checks

| Check | Condition | Notes |
|-------|-----------|-------|
| Mount | `Mounted`, `MountReady` | The volume is mounted and its filesystem is readable. |
| Writability | `MountWritable` | `False` if a volume that was writable becomes read-only. |
| Free space | `VolumeSpaceAvailable`, `VolumeGroupSpaceAvailable` | Warning at 85% used, failure at 95% used, by bytes or by inodes. |
| Node probe | `Ready` of `StorageClassNodeAvailability` | Off by default; see [Configuration](#configuration). A Pod writes and reads a test file on a probe volume. |
| Volume lifecycle | `CreateVolumeAvailable`, `DeleteVolumeAvailable` | Off by default; see [Configuration](#configuration). It creates and deletes a real volume on every probed StorageClass; see [Volume lifecycle check](#volume-lifecycle-check). |
| Disk | `DiskSMARTHealthy`, `NVMeMediaHealthy` | Read with `smartctl`. |
| Storage module | One condition per component | For example, `csi-controller` and `csi-node`. |

The condition reasons are `Ready`, `Pending`, `Failure`, `Unreachable`, `NearFull`, and `Degraded`.

### Volume lifecycle check

Each cycle creates a PersistentVolumeClaim and a Pod that writes to it, records the result in `CreateVolumeAvailable` and the PersistentVolume the claim was bound to, deletes the Pod and the claim, and then waits for that PersistentVolume to disappear (`DeleteVolumeAvailable`). A new cycle starts only after the previous Pod, claim, and PersistentVolume are gone.

- A cycle that has started is always finished and cleaned up. The StorageClass `reclaimPolicy` of `Retain` and a module whose components are not all ready only prevent new cycles. With `Retain`, both conditions are `Unknown`. While the module is not ready, `CreateVolumeAvailable` keeps the last recorded result; it is `Unknown` only if there is none yet.
- If the PersistentVolume of a cycle has `reclaimPolicy: Retain` (the StorageClass was switched to `Retain` during provisioning, or the volume was edited), it is not deleted automatically: `DeleteVolumeAvailable` is `Unknown`, and the check waits until the volume is deleted manually.
- If the probe Pod is deleted by someone else, a Pod that had already finished keeps its result. A Pod deleted before it finished makes `CreateVolumeAvailable` `Unknown`, as the outcome of that cycle is unknown. In both cases, the volume of the cycle is still tracked, and the next cycle waits for it to be deleted.
- A Pod or PersistentVolumeClaim with the probe's name that the check did not create is never used or deleted. Until it is removed, `CreateVolumeAvailable` is `Unknown`.
- The check tracks a volume through the claim it is bound to, for as long as that claim exists, even after its deletion has been requested. A volume that the CSI provisioner finishes creating after the claim is gone is bound to no claim and is not tracked. Deleting such a volume is up to the provisioner.

## Metrics and dashboard

The `Storage Status` Grafana dashboard shows the space, disk I/O, NFS, and blocked-process metrics. The blocked-process panel counts processes in uninterruptible sleep (D state) only in the PID namespace of the storage-status agent, which runs without `hostPID`; it is not a node-wide count and is not tied to a particular volume. The status components ship no alerts of their own: the space of PersistentVolumeClaims is alerted on by the `extended-monitoring` module, and the space of LVM volume groups by the module that manages them.

## Configuration

The `storageStatusEnabled` setting of the module (`false` by default) turns the components on; it takes effect only on a development build of Deckhouse. The components use the `logLevel` setting of the module.

The probes of the active checks are removed by the status controller, which stops together with the components. Before you turn `storageStatusEnabled` off or move the cluster to a release build of Deckhouse, turn `activeProbesEnabled` off and wait until no `StorageClassNodeAvailability` and `StorageClassAvailability` resources are left. If the components are already off while probes are left, turn `storageStatusEnabled` back on with `activeProbesEnabled` off: the status controller removes only the probes it owns and leaves other claims alone. Do not delete PersistentVolumeClaims by the `storage.deckhouse.io/storage-class-name` label alone: the label does not prove that a claim is a probe.

The `activeProbesEnabled` setting of the module (`false` by default) turns on the active StorageClass checks: the node probe and the volume lifecycle check. All other checks and the metrics work without it. When it is on, the module:

- keeps a probe PersistentVolumeClaim (1Gi by default) for every StorageClass and node pair in the `d8-storage-foundation` namespace and periodically starts a probe Pod on the node that writes to and reads from it;
- periodically creates, mounts, writes to, and deletes a probe volume for every StorageClass.

The checks use space on every storage and put load on it, so enable them only if the storage can bear it. To exclude a StorageClass, add the annotation `storage-status.storage.deckhouse.io/skipProbe: "true"` to it. Annotations work for all StorageClasses, including those managed by `sds-local-volume`; the same keys are also supported as labels for compatibility. The annotation `storage-status.storage.deckhouse.io/probePVCSize` changes the probe volume size. If both an annotation and a label are set, the annotation takes precedence.

When the setting is turned off, the status controller deletes the probe Pods and PersistentVolumeClaims it created and all `StorageClassNodeAvailability` and `StorageClassAvailability` resources. Only objects owned by those resources are deleted; a Pod or PersistentVolumeClaim that merely has a probe's name and labels is left alone. The one exception is a node-probe PersistentVolumeClaim from an earlier version that has no owner reference yet. The volumes are then reclaimed according to the `reclaimPolicy` of their StorageClass: with `Retain`, the PersistentVolumes stay and have to be removed manually. Example:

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
