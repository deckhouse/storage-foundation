{{- define "storage-foundation.dr_enabled" -}}
  {{- $version := .Values.global.deckhouseVersion | default "" -}}
  {{- if or (hasPrefix "dev" $version) (hasSuffix "dev" $version) -}}
    true
  {{- end -}}
{{- end -}}
