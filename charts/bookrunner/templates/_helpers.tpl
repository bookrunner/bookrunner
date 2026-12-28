{{/* Protected namespaces: the configured list plus the chart's own namespaces. */}}
{{- define "bookrunner.protected" -}}
{{- concat .Values.protectedNamespaces (list .Values.namespaces.runbooks .Values.namespaces.system) | uniq | toJson -}}
{{- end -}}

{{/* Scheduling and pull settings shared by both Deployments. */}}
{{- define "bookrunner.podSettings" -}}
{{- with .Values.imagePullSecrets }}
imagePullSecrets:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.affinity }}
affinity:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}
