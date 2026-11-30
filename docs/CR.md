---
title: "Custom resources"
weight: 30
---

## KernelTrustedCA

The cluster-scoped `KernelTrustedCA` resource adds public certificates to the common storage TLS trust
domain. Put only CA certificates or cryptographically self-signed trust anchors into `spec.ca`. A malformed, expired,
not-yet-valid, or non-self-signed leaf certificate makes the whole object invalid; none of its certificates enter the
runtime bundle.

Private keys must never be stored in this resource.

```yaml
apiVersion: storage-foundation.deckhouse.io/v1alpha1
kind: KernelTrustedCA
metadata:
  name: storage-consumer-example
spec:
  ca: |
    -----BEGIN CERTIFICATE-----
    <PEM-ENCODED-PUBLIC-CA-CERTIFICATE>
    -----END CERTIFICATE-----
```

Check the validation result and fingerprints:

```bash
d8 k get kerneltrustedca storage-consumer-example
d8 k get kerneltrustedca storage-consumer-example -o yaml
```

The object is included in the bundle only when its `Ready` condition is `True` and `status.observedGeneration` equals
`metadata.generation`. Removing the object removes its certificates from subsequent runtime snapshots.
