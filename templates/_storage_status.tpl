{{- /* The storage status component is in development: it runs only when storageStatusEnabled is set, on a
development build of Deckhouse, and never next to the storage-status module, which writes the same resources. */ -}}
{{- define "storage-foundation.storage_status_enabled" -}}
  {{- $settings := .Values.storageFoundation | default dict -}}
  {{- $deckhouseVersion := (.Values.global).deckhouseVersion | default "" | toString -}}
  {{- $devDeckhouse := or (hasPrefix "dev" $deckhouseVersion) (hasSuffix "dev" $deckhouseVersion) -}}
  {{- if and (dig "storageStatusEnabled" false $settings) $devDeckhouse (not (.Values.global.enabledModules | has "storage-status")) -}}
true
  {{- end -}}
{{- end -}}

{{- define "storage-foundation.storage_status_active_probes_enabled" -}}
  {{- if dig "activeProbesEnabled" false (.Values.storageFoundation | default dict) -}}
true
  {{- else -}}
false
  {{- end -}}
{{- end -}}

{{- define "storage-foundation.storage_status_log_level" -}}
  {{- $logLevel := dig "logLevel" "INFO" (.Values.storageFoundation | default dict) -}}
  {{- if eq $logLevel "ERROR" -}}0
  {{- else if eq $logLevel "WARN" -}}1
  {{- else if eq $logLevel "DEBUG" -}}3
  {{- else if eq $logLevel "TRACE" -}}4
  {{- else -}}2
  {{- end -}}
{{- end -}}

{{- define "storage_status_agent_resources" }}
cpu: 10m
memory: 25Mi
{{- end }}

{{- define "storage_status_controller_resources" }}
cpu: 10m
memory: 25Mi
{{- end }}
