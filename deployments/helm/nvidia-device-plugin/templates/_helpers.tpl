{{/* vim: set filetype=mustache: */}}
{{/*
Expand the name of the chart.
*/}}
{{- define "nvidia-device-plugin.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "nvidia-device-plugin.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Allow the release namespace to be overridden for multi-namespace deployments in combined charts
*/}}
{{- define "nvidia-device-plugin.namespace" -}}
  {{- if .Values.namespaceOverride -}}
    {{- .Values.namespaceOverride -}}
  {{- else -}}
    {{- .Release.Namespace -}}
  {{- end -}}
{{- end -}}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "nvidia-device-plugin.chart" -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- printf "%s-%s" $name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels
*/}}
{{- define "nvidia-device-plugin.labels" -}}
helm.sh/chart: {{ include "nvidia-device-plugin.chart" . }}
{{ include "nvidia-device-plugin.templateLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Template labels
*/}}
{{- define "nvidia-device-plugin.templateLabels" -}}
app.kubernetes.io/name: {{ include "nvidia-device-plugin.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- if .Values.selectorLabelsOverride }}
{{ toYaml .Values.selectorLabelsOverride }}
{{- end }}
{{- end }}

{{/*
Selector labels
*/}}
{{- define "nvidia-device-plugin.selectorLabels" -}}
{{- if .Values.selectorLabelsOverride -}}
{{ toYaml .Values.selectorLabelsOverride }}
{{- else -}}
{{ include "nvidia-device-plugin.templateLabels" . }}
{{- end }}
{{- end }}

{{/*
Optional component label for DaemonSet selector and template labels.
*/}}
{{- define "nvidia-device-plugin.componentLabel" -}}
{{- $root := .root -}}
{{- $componentSelectorLabels := default (dict) $root.Values.componentSelectorLabels -}}
{{- if and (get $componentSelectorLabels "enabled") (not $root.Values.selectorLabelsOverride) -}}
app.kubernetes.io/component: {{ .component }}
{{- end -}}
{{- end }}

{{/*
Full image name with tag
*/}}
{{- define "nvidia-device-plugin.fullimage" -}}
{{- $imageTag := printf "v%s" .Chart.AppVersion }}
{{- /* Not "default": it treats a numeric 0 tag as unset. Numbers from values files are float64 and would print 20260101 as 2.0260101e+07. */}}
{{- if kindIs "string" .Values.image.tag }}
{{- if .Values.image.tag }}
{{- $imageTag = .Values.image.tag }}
{{- end }}
{{- else if not (kindIs "invalid" .Values.image.tag) }}
{{- $imageTag = .Values.image.tag | int64 | toString }}
{{- end }}
{{- .Values.image.repository -}}:{{- $imageTag -}}
{{- end }}

{{/*
Security context for the plugin
*/}}
{{- define "nvidia-device-plugin.securityContext" -}}
{{- if ne (len .Values.securityContext) 0 -}}
{{ toYaml .Values.securityContext }}
{{- else if .Values.compatWithCPUManager -}}
privileged: true
{{- else if eq (include "nvidia-device-plugin.requiresCapSysAdmin" .) "true" -}}
capabilities:
  add:
    - SYS_ADMIN
{{- else -}}
allowPrivilegeEscalation: false
capabilities:
  drop: ["ALL"]
{{- end -}}
{{- end -}}

{{/*
Security context for GFD
*/}}
{{- define "gpu-feature-discovery.securityContext" -}}
{{- if ne (len .Values.gfd.securityContext) 0 -}}
{{ toYaml .Values.gfd.securityContext }}
{{- else if eq (include "nvidia-device-plugin.requiresCapSysAdmin" .) "true" -}}
capabilities:
  add:
    - SYS_ADMIN
{{- else -}}
allowPrivilegeEscalation: false
capabilities:
  drop: ["ALL"]
{{- end -}}
{{- end -}}

{{/*
Check whether the SYS_ADMIN capability should be included.
*/}}
{{- define "nvidia-device-plugin.requiresCapSysAdmin" -}}
{{- $result := false -}}
{{- if ne (include "nvidia-device-plugin.allPossibleMigStrategiesAreNone" .) "true" -}}
  {{- $result = true -}}
{{- else if eq (include "nvidia-device-plugin.deviceListStrategyIncludesVolumeMount" .) "true" -}}
  {{- $result = true -}}
{{- end -}}
{{- $result -}}
{{- end -}}

{{/*
List the flags maps of an embedded config. Keys are matched case-insensitively,
like the plugin's config decoder does. When several keys match, the decoder
applies them in sorted key order, so the last one wins. Helm ranges over map
keys in the same order, so callers keep the last value they see.
*/}}
{{- define "nvidia-device-plugin.embeddedConfigFlags" -}}
{{- $result := list -}}
{{- $config := . | fromYaml -}}
{{- if kindIs "map" $config -}}
  {{- range $key, $value := $config -}}
    {{- if and (eq (lower $key) "flags") (kindIs "map" $value) -}}
      {{- $result = append $result $value -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- toYaml $result -}}
{{- end }}

{{/*
Check if migStrategy (from all possible configurations) is "none"
*/}}
{{- define "nvidia-device-plugin.allPossibleMigStrategiesAreNone" -}}
{{- $result := true -}}
{{- if .Values.migStrategy -}}
  {{- if ne .Values.migStrategy "none" -}}
    {{- $result = false -}}
  {{- end -}}
{{- else if .Values.config.name -}}
    {{- $result = false -}}
{{- else -}}
  {{- range $name, $contents := $.Values.config.map -}}
    {{- $migStrategy := "none" -}}
    {{- range $flags := include "nvidia-device-plugin.embeddedConfigFlags" $contents | fromYamlArray -}}
      {{- range $key, $value := $flags -}}
        {{- if eq (lower $key) "migstrategy" -}}
          {{- $migStrategy = $value | default "none" | toString -}}
        {{- end -}}
      {{- end -}}
    {{- end -}}
    {{- if ne $migStrategy "none" -}}
      {{- $result = false -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- $result -}}
{{- end }}

{{/*
Check if volume-mounts is included in the set of device-list-strategies
*/}}
{{- define "nvidia-device-plugin.deviceListStrategyIncludesVolumeMount" -}}
{{- $result := false -}}
{{- if .Values.deviceListStrategy -}}
  {{- $result = ( contains "volume-mounts" .Values.deviceListStrategy ) -}}
{{- else if .Values.config.name -}}
    {{- $result = true -}}
{{- else -}}
  {{- range $name, $contents := $.Values.config.map -}}
    {{- $strategy := "" -}}
    {{- range $flags := include "nvidia-device-plugin.embeddedConfigFlags" $contents | fromYamlArray -}}
      {{- range $flagKey, $plugin := $flags -}}
        {{- if eq (lower $flagKey) "plugin" -}}
          {{- if kindIs "map" $plugin -}}
            {{- range $key, $value := $plugin -}}
              {{- if eq (lower $key) "deviceliststrategy" -}}
                {{- $strategy = $value -}}
              {{- end -}}
            {{- end -}}
          {{- else if kindIs "invalid" $plugin -}}
            {{- /* A null plugin resets the decoded plugin flags. */ -}}
            {{- $strategy = "" -}}
          {{- end -}}
        {{- end -}}
      {{- end -}}
    {{- end -}}
    {{- if and (kindIs "string" $strategy) (contains "volume-mounts" $strategy) -}}
      {{- $result = true -}}
    {{- else if and (kindIs "slice" $strategy) (has "volume-mounts" $strategy) -}}
      {{- $result = true -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- $result -}}
{{- end }}

{{/*
Check if an explicit set of configs has been provided or not
*/}}
{{- define "nvidia-device-plugin.hasEmbeddedConfigMap" -}}
{{- $result := true -}}
{{- if empty .Values.config.map  -}}
  {{- $result = false -}}
{{- end -}}
{{- $result -}}
{{- end }}

{{/*
Check if there is a ConfigMap in use or not
*/}}
{{- define "nvidia-device-plugin.hasConfigMap" -}}
{{- $result := false -}}
{{- if ne (include "nvidia-device-plugin.configMapName" .) "" -}}
  {{- $result = true -}}
{{- end -}}
{{- $result -}}
{{- end }}

{{/*
Get the name of the default configuration
*/}}
{{- define "nvidia-device-plugin.hasDefaultConfig" -}}
{{- $result := "false" -}}
{{- if .Values.config.default -}}
  {{- $result = "true"  -}}
{{- else if not (empty .Values.config.map) -}}
  {{- if has "named" .Values.config.fallbackStrategies -}}
    {{- if hasKey .Values.config.map "default" -}}
      {{- $result = "true" -}}
    {{- end -}}
  {{- end -}}
  {{- if has "single" .Values.config.fallbackStrategies -}}
    {{- if eq (.Values.config.map | keys | len) 1 -}}
      {{- $result = "true" -}}
    {{- end -}}
  {{- end -}}
  {{- if has "empty" .Values.config.fallbackStrategies -}}
    {{- $result = "true" -}}
  {{- end -}}
{{- end -}}
{{- $result -}}
{{- end }}

{{/*
Get the name of the configmap to use
*/}}
{{- define "nvidia-device-plugin.configMapName" -}}
{{- $result := "" -}}
{{- if .Values.config.name -}}
  {{- $result = .Values.config.name -}}
{{- else if not (empty .Values.config.map) -}}
  {{- $result = printf "%s-%s" (include "nvidia-device-plugin.fullname" .) "configs" -}}
{{- end -}}
{{- $result -}}
{{- end -}}

{{/*
Pod annotations for the plugin and GFD
*/}}
{{- define "nvidia-device-plugin.podAnnotations" -}}
{{- $annotations := deepCopy .local.Values.podAnnotations -}}
{{- if not (hasKey $annotations "checksum/config") -}}
  {{- if eq (include "nvidia-device-plugin.hasEmbeddedConfigMap" .root) "true" -}}
    {{- $_ := set $annotations "checksum/config" (include (print $.root.Template.BasePath "/configmap.yml") .root | sha256sum) -}}
  {{- end -}}
{{- end -}}
{{- toYaml $annotations }}
{{- end -}}


{{/*
Collection of typed options for the device plugin.

We convert this to JSON so that it can be included and converted to an object using fromJson.
*/}}
{{- define "nvidia-device-plugin.options" -}}
{{- $options := dict "" "" -}}
{{- $_ := set $options "hasConfigMap" ( eq ( (include "nvidia-device-plugin.hasConfigMap" . ) | trim ) "true" ) -}}
{{- $_ := set $options "addMigMonitorDevices" ( ne ( (include "nvidia-device-plugin.allPossibleMigStrategiesAreNone" . ) | trim ) "true" )  -}}
{{- mustToJson $options -}}
{{- end -}}

{{/*
Check if any embedded config in config.map enables MPS sharing. This mirrors
the device plugin's logic: MPS is active when any resource has replicas > 1.
*/}}
{{- define "nvidia-device-plugin.configMapRequestsMPS" -}}
{{- $result := false -}}
{{- range $name, $contents := $.Values.config.map -}}
  {{- $config := $contents | fromYaml -}}
  {{- if and $config.sharing $config.sharing.mps -}}
    {{- range $config.sharing.mps.resources -}}
      {{- if gt (int .replicas) 1 -}}
        {{- $result = true -}}
      {{- end -}}
    {{- end -}}
  {{- end -}}
{{- end -}}
{{- $result -}}
{{- end }}
