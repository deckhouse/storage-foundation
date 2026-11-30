---
title: "Кастомные ресурсы"
weight: 30
---

## KernelTrustedCA

Cluster-scoped-ресурс `KernelTrustedCA` добавляет публичные сертификаты в общий storage TLS trust domain.
В `spec.ca` указывайте только сертификаты CA или криптографически самоподписанные trust anchors. Если значение содержит
повреждённый, просроченный, ещё не действующий или несамоподписанный leaf-сертификат, весь объект считается невалидным
и ни один его сертификат не попадает в runtime bundle.

Никогда не сохраняйте приватные ключи в этом ресурсе.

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

Проверьте результат валидации и fingerprints:

```bash
d8 k get kerneltrustedca storage-consumer-example
d8 k get kerneltrustedca storage-consumer-example -o yaml
```

Объект попадает в bundle, только если его условие `Ready` равно `True`, а `status.observedGeneration` совпадает с
`metadata.generation`. После удаления объекта его сертификаты исчезают из следующих runtime snapshots.
