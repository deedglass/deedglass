{{/*
Expand the name of the chart.
*/}}
{{- define "deedglass.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "deedglass.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "deedglass.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "deedglass.labels" -}}
helm.sh/chart: {{ include "deedglass.chart" . }}
{{ include "deedglass.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/part-of: deedglass
{{- end }}

{{/*
Selector labels
*/}}
{{- define "deedglass.selectorLabels" -}}
app.kubernetes.io/name: {{ include "deedglass.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
Create the name of the service account to use
*/}}
{{- define "deedglass.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "deedglass.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Render container image reference, preferring immutable digest pinning when provided.
*/}}
{{- define "deedglass.image" -}}
{{- if .Values.image.digest }}
{{- printf "%s@%s" .Values.image.repository .Values.image.digest }}
{{- else }}
{{- printf "%s:%s" .Values.image.repository (.Values.image.tag | default .Chart.AppVersion) }}
{{- end }}
{{- end }}

{{/*
Resolve effective PostgreSQL host, name, and sslmode across external and bundled topologies.
*/}}
{{- define "deedglass.dbHost" -}}
{{- $bp := .Values.bundledPostgres | default dict }}
{{- if or .Values.database.bundled.enabled $bp.enabled }}
{{- printf "%s-postgresql" (include "deedglass.fullname" .) }}
{{- else }}
{{- .Values.database.host | default "postgres.hospital.internal" }}
{{- end }}
{{- end }}

{{- define "deedglass.dbName" -}}
{{- .Values.database.name | default .Values.database.database | default "deedglass" }}
{{- end }}

{{- define "deedglass.dbSSLMode" -}}
{{- .Values.database.sslMode | default .Values.database.sslmode | default "require" }}
{{- end }}

{{/*
Build runtime PostgreSQL URL (references $(PGPASSWORD) when password secret/value is supplied).
*/}}
{{- define "deedglass.databaseUrl" -}}
{{- if .Values.database.url }}
{{- .Values.database.url }}
{{- else if or .Values.database.passwordExistingSecret .Values.database.password }}
{{- printf "postgres://%s:$(PGPASSWORD)@%s:%v/%s?sslmode=%s" (.Values.database.user | default "deedglass") (include "deedglass.dbHost" .) (.Values.database.port | default 5432) (include "deedglass.dbName" .) (include "deedglass.dbSSLMode" .) }}
{{- else }}
{{- printf "postgres://%s@%s:%v/%s?sslmode=%s" (.Values.database.user | default "deedglass") (include "deedglass.dbHost" .) (.Values.database.port | default 5432) (include "deedglass.dbName" .) (include "deedglass.dbSSLMode" .) }}
{{- end }}
{{- end }}

{{/*
Build migrator PostgreSQL URL (references $(PGMIGRATEPASSWORD) when migrator secret/value is supplied).
*/}}
{{- define "deedglass.migrateUrl" -}}
{{- $user := .Values.database.migrateUser | default .Values.database.user | default "deedglass_migrator" }}
{{- if .Values.database.migrateUrl }}
{{- .Values.database.migrateUrl }}
{{- else if or .Values.database.migratePasswordExistingSecret .Values.database.migratePassword }}
{{- printf "postgres://%s:$(PGMIGRATEPASSWORD)@%s:%v/%s?sslmode=%s" $user (include "deedglass.dbHost" .) (.Values.database.port | default 5432) (include "deedglass.dbName" .) (include "deedglass.dbSSLMode" .) }}
{{- else }}
{{- printf "postgres://%s@%s:%v/%s?sslmode=%s" $user (include "deedglass.dbHost" .) (.Values.database.port | default 5432) (include "deedglass.dbName" .) (include "deedglass.dbSSLMode" .) }}
{{- end }}
{{- end }}
