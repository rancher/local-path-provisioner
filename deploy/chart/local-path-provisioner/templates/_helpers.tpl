{{/* vim: set filetype=mustache: */}}
{{/*
Expand the name of the chart.
*/}}
{{- define "local-path-provisioner.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "local-path-provisioner.fullname" -}}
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
Create chart name and version as used by the chart label.
*/}}
{{- define "local-path-provisioner.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "local-path-provisioner.namespace" -}}
{{- if .Values.namespaceOverride }}
{{- .Values.namespaceOverride }}
{{- else }}
{{- .Release.Namespace }}
{{- end }}
{{- end -}}

{{/*
Common labels
*/}}
{{- define "local-path-provisioner.labels" -}}
app.kubernetes.io/name: {{ include "local-path-provisioner.name" . }}
helm.sh/chart: {{ include "local-path-provisioner.chart" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- if .Values.commonLabels}}
{{ toYaml .Values.commonLabels }}
{{- end }}
{{- end -}}

{{/*
Name of the SELinux node-setup DaemonSet. The fullname is truncated to 52
characters (and any trailing "-" trimmed) before "-node-setup" (11 characters)
is appended, so the result never exceeds the 63 character DNS label limit.
*/}}
{{- define "local-path-provisioner.nodeSetupName" -}}
{{- printf "%s-node-setup" (include "local-path-provisioner.fullname" . | trunc 52 | trimSuffix "-") -}}
{{- end -}}

{{/*
Value of the app.kubernetes.io/name label for the SELinux node-setup pods.
Capped at 63 characters for the same reason as the DaemonSet name.
*/}}
{{- define "local-path-provisioner.nodeSetupLabelName" -}}
{{- printf "%s-node-setup" (include "local-path-provisioner.name" . | trunc 52 | trimSuffix "-") -}}
{{- end -}}

{{/*
Validate selinuxNodeSetup values. The paths are passed to a privileged
container that runs "chroot /host chcon -R" on them, so refuse anything that
could relabel the host's system directories or that is not a plain, clean,
absolute path.
*/}}
{{- define "local-path-provisioner.validateSelinuxNodeSetup" -}}
{{- $cfg := .Values.selinuxNodeSetup -}}
{{- if not (regexMatch "^[a-z0-9_]+$" (toString $cfg.selinuxType)) -}}
{{- fail (printf "selinuxNodeSetup.selinuxType %q is invalid: it must match ^[a-z0-9_]+$ (for example container_file_t)" (toString $cfg.selinuxType)) -}}
{{- end -}}
{{- $forbiddenTrees := list "/bin" "/boot" "/dev" "/etc" "/lib" "/lib64" "/proc" "/root" "/run" "/sbin" "/sys" "/usr" -}}
{{- $forbiddenExact := list "/home" "/mnt" "/opt" "/srv" "/tmp" "/var" "/var/lib" -}}
{{- range $i, $p := $cfg.paths -}}
{{- if not (kindIs "string" $p) -}}
{{- fail (printf "selinuxNodeSetup.paths[%d] must be a string, got %s" $i (kindOf $p)) -}}
{{- end -}}
{{- if eq $p "" -}}
{{- fail (printf "selinuxNodeSetup.paths[%d] must not be empty" $i) -}}
{{- end -}}
{{- if not (hasPrefix "/" $p) -}}
{{- fail (printf "selinuxNodeSetup.paths[%d] %q must be an absolute path (start with \"/\")" $i $p) -}}
{{- end -}}
{{- if eq $p "/" -}}
{{- fail (printf "selinuxNodeSetup.paths[%d] must not be \"/\": relabeling the whole host filesystem is not allowed" $i) -}}
{{- end -}}
{{- if not (regexMatch "^[A-Za-z0-9._/-]+$" $p) -}}
{{- fail (printf "selinuxNodeSetup.paths[%d] %q contains characters outside [A-Za-z0-9._/-]" $i $p) -}}
{{- end -}}
{{- if ne (clean $p) $p -}}
{{- fail (printf "selinuxNodeSetup.paths[%d] %q is not a clean path (no trailing \"/\", \"//\", \".\" or \"..\" elements); did you mean %q?" $i $p (clean $p)) -}}
{{- end -}}
{{- range $forbiddenTrees -}}
{{- if or (eq $p .) (hasPrefix (printf "%s/" .) $p) -}}
{{- fail (printf "selinuxNodeSetup.paths[%d] %q is inside the system directory %s, which must not be relabeled" $i $p .) -}}
{{- end -}}
{{- end -}}
{{- if has $p $forbiddenExact -}}
{{- fail (printf "selinuxNodeSetup.paths[%d] %q is a top-level system directory and must not be relabeled; use a subdirectory such as %s/local-path-provisioner" $i $p $p) -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Create the name of the service account to use.
*/}}
{{- define "local-path-provisioner.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
    {{ default (include "local-path-provisioner.fullname" .) .Values.serviceAccount.name }}
{{- else -}}
    {{ default "default" .Values.serviceAccount.name }}
{{- end -}}
{{- end -}}

{{/*
Create the name of the provisioner to use.
*/}}
{{- define "local-path-provisioner.provisionerName" -}}
{{- if .Values.storageClass.provisionerName -}}
{{- printf .Values.storageClass.provisionerName -}}
{{- else -}}
cluster.local/{{ template "local-path-provisioner.fullname" . -}}
{{- end -}}
{{- end -}}

{{- define "local-path-provisioner.secret" }}
{{- printf "{\"auths\": {\"%s\": {\"auth\": \"%s\"}}}" .Values.privateRegistry.registryUrl (printf "%s:%s" .Values.privateRegistry.registryUser .Values.privateRegistry.registryPasswd | b64enc) | b64enc }}
{{- end }}
