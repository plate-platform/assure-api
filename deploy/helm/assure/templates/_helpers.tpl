{{/* Common naming + label helpers for the assure chart. */}}

{{- define "assure.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "assure.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name (include "assure.name" .) | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "assure.labels" -}}
app.kubernetes.io/name: {{ include "assure.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "assure.selectorLabels" -}}
app.kubernetes.io/name: {{ include "assure.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/*
assure.postgresDSN — the Postgres connection string the container should use.
Precedence: explicit externalDSN > bundled subchart service. The bundled form
targets the Bitnami postgresql service "<release>-postgresql".
*/}}
{{- define "assure.postgresDSN" -}}
{{- if .Values.database.externalDSN -}}
{{- .Values.database.externalDSN -}}
{{- else if .Values.postgresql.enabled -}}
{{- $user := .Values.postgresql.auth.username -}}
{{- $pass := .Values.postgresql.auth.password -}}
{{- $db := .Values.postgresql.auth.database -}}
{{- printf "postgres://%s:%s@%s-postgresql:5432/%s?sslmode=disable" $user $pass .Release.Name $db -}}
{{- end -}}
{{- end -}}

{{/* Name of the secret holding POSTGRES_DSN — either user-supplied or chart-managed. */}}
{{- define "assure.dsnSecretName" -}}
{{- if .Values.database.existingSecret -}}
{{- .Values.database.existingSecret -}}
{{- else -}}
{{- printf "%s-db" (include "assure.fullname" .) -}}
{{- end -}}
{{- end -}}
