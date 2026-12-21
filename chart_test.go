package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"
)

const chartDir = "deploy/chart/local-path-provisioner"

// renderHelperPodYAML renders the chart and returns the helperPod.yaml key of
// the ConfigMap. It skips the test when helm is not installed, unless
// HELM_REQUIRED is set.
func renderHelperPodYAML(t *testing.T, values string, extraArgs ...string) (string, error) {
	t.Helper()

	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("HELM_REQUIRED") != "" {
			t.Fatalf("helm is required but not found: %v", err)
		}
		t.Skip("helm not found in PATH")
	}

	args := []string{"template", "test", chartDir, "--namespace", "test",
		"--show-only", "templates/configmap.yaml"}
	args = append(args, "--values", "-")
	args = append(args, extraArgs...)

	var stdout, stderr bytes.Buffer
	cmd := exec.Command(helm, args...)
	cmd.Stdin = strings.NewReader(values)
	cmd.Env = append(os.Environ(), "HELM_DEBUG=false")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String() + stderr.String(), err
	}

	cm := v1.ConfigMap{}
	if err := yaml.Unmarshal(stdout.Bytes(), &cm); err != nil {
		t.Fatalf("failed to parse the rendered ConfigMap: %v\n%s", err, stdout.String())
	}
	return cm.Data["helperPod.yaml"], nil
}

func TestChartHelperPod(t *testing.T) {
	for name, values := range map[string]string{
		"default":        "",
		"empty contexts": "helperPod: {podSecurityContext: {}, securityContext: {}}",
		"null token":     "helperPod: {automountServiceAccountToken: null}",
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := renderHelperPodYAML(t, values)
			if err != nil {
				t.Fatalf("helm template failed: %v\n%s", err, raw)
			}
			if _, err := loadHelperPodFile(raw, false); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(raw, "securityContext:") || strings.Contains(raw, "automountServiceAccountToken:") {
				t.Errorf("unexpected helper pod security settings:\n%s", raw)
			}
		})
	}

	for name, tt := range map[string]struct {
		values string
		args   []string
		want   bool
	}{
		"true":             {values: "helperPod: {automountServiceAccountToken: true}", want: true},
		"false from --set": {args: []string{"--set", "helperPod.automountServiceAccountToken=false"}},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := renderHelperPodYAML(t, tt.values, tt.args...)
			if err != nil {
				t.Fatalf("helm template failed: %v\n%s", err, raw)
			}
			p, err := loadHelperPodFile(raw, false)
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Spec.AutomountServiceAccountToken; got == nil || *got != tt.want {
				t.Errorf("want automountServiceAccountToken: %t\n%s", tt.want, raw)
			}
		})
	}
}

func TestChartHelperPodSecurityContexts(t *testing.T) {
	raw, err := renderHelperPodYAML(t, `
helperPod:
  automountServiceAccountToken: false
  podSecurityContext:
    seccompProfile:
      type: RuntimeDefault
  securityContext:
    allowPrivilegeEscalation: false
    readOnlyRootFilesystem: true
  resources:
    limits:
      memory: 64Mi
`)
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, raw)
	}
	p, err := loadHelperPodFile(raw, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Spec.AutomountServiceAccountToken; got == nil || *got {
		t.Error("want automountServiceAccountToken: false")
	}
	psc := p.Spec.SecurityContext
	if psc == nil || psc.SeccompProfile == nil || psc.SeccompProfile.Type != v1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("want pod seccompProfile RuntimeDefault:\n%s", raw)
	}
	c := p.Spec.Containers[0]
	sc := c.SecurityContext
	if sc == nil || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation ||
		sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem {
		t.Errorf("want privilege escalation disabled and read-only root filesystem:\n%s", raw)
	}
	if mem := c.Resources.Limits.Memory(); mem.String() != "64Mi" {
		t.Errorf("memory limit = %s, want 64Mi", mem)
	}
}

func TestChartHelperPodKeepsTemplateValidation(t *testing.T) {
	raw, err := renderHelperPodYAML(t, "helperPod: {securityContext: {capabilities: {add: [DAC_OVERRIDE]}}}")
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, raw)
	}
	if _, err := loadHelperPodFile(raw, false); err == nil || !strings.Contains(err.Error(), "must not add capabilities") {
		t.Errorf("expected capability addition to be rejected, got %v", err)
	}
}

func TestChartHelperPodRejectsNonBooleanAutomountServiceAccountToken(t *testing.T) {
	tests := map[string]struct {
		values string
		args   []string
	}{
		"string false": {args: []string{"--set-string", "helperPod.automountServiceAccountToken=false"}},
		"string true":  {args: []string{"--set-string", "helperPod.automountServiceAccountToken=true"}},
		"empty string": {args: []string{"--set-string", "helperPod.automountServiceAccountToken="}},
		"integer":      {values: "helperPod:\n  automountServiceAccountToken: 0\n"},
		"map":          {values: "helperPod:\n  automountServiceAccountToken: {}\n"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			out, err := renderHelperPodYAML(t, tt.values, tt.args...)
			if err == nil || !strings.Contains(out, "helperPod.automountServiceAccountToken must be a boolean or null") {
				t.Errorf("expected boolean validation error, got:\n%s", out)
			}
		})
	}
}
