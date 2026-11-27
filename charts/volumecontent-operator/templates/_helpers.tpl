{{- define "volumecontent.name" -}}
{{- printf "%s-volumecontent" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
