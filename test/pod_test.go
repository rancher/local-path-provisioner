//go:build e2e

package test

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kelseyhightower/envconfig"
	"github.com/stretchr/testify/suite"
)

const (
	hostPathVolumeType = "hostPath"
	localVolumeType    = "local"
)

type PodTestSuite struct {
	suite.Suite

	config       testConfig
	kustomizeDir string
}

func (p *PodTestSuite) SetupSuite() {
	err := envconfig.Process("test", &p.config)
	if err != nil {
		panic(err)
	}

	p.T().Logf("using test config: %+v", p.config)

	p.TearDownSuite()

	//kind load docker-image "$image"
	cmds := []string{
		fmt.Sprintf("kind create cluster --config=%s --wait=120s", testdataFile("kind-cluster.yaml")),
		fmt.Sprintf("kind load docker-image %s", p.config.IMAGE),
		// kind ships its own local-path-provisioner: the "standard" default StorageClass and a
		// "local-path-provisioner" Deployment in the "local-path-storage" namespace, both using
		// the provisioner name "rancher.io/local-path" - identical to the provisioner under test.
		// Since the provisioner runs without leader election, kind's built-in provisioner races
		// the test-deployed provisioner and may provision volumes without the features under test
		// (e.g. the custom nodeAffinityKey). Remove it so the test-deployed provisioner is the
		// only one servicing "rancher.io/local-path" claims.
		"kubectl -n local-path-storage delete deployment local-path-provisioner --ignore-not-found",
		"kubectl -n local-path-storage wait --for=delete pod --all --timeout=120s || true",
		"kubectl delete storageclass standard --ignore-not-found",
	}
	for _, cmd := range cmds {
		_, err = runCmd(
			p.T(),
			cmd,
			"",
			p.config.envs(),
			nil,
		)
		if err != nil {
			p.FailNow("", "failed to create the cluster or load image", err)
		}
	}
}

func (p *PodTestSuite) TearDownSuite() {
	err := deleteCluster(
		p.T(),
		p.config.envs(),
	)
	if err != nil {
		p.Failf("", "failed to delete the cluster: %v", err)
	}
}

func (p *PodTestSuite) TearDownTest() {
	err := deleteKustomizeDeployment(
		p.T(),
		p.kustomizeDir,
		p.config.envs(),
	)
	if err != nil {
		p.Failf("", "failed to delete the deployment: %v", err)
	}
}

func TestPVCTestSuite(t *testing.T) {
	suite.Run(t, new(PodTestSuite))
}

func (p *PodTestSuite) TestPodWithHostPathVolume() {
	p.kustomizeDir = "pod"

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)
}

func (p *PodTestSuite) TestPodWithLocalVolume() {
	p.kustomizeDir = "pod-with-local-volume"

	runTest(p, []string{p.config.IMAGE}, "ready", localVolumeType)
}

func (p *PodTestSuite) TestPodWithLocalVolumeDefault() {
	p.kustomizeDir = "pod-with-default-local-volume"

	runTest(p, []string{p.config.IMAGE}, "ready", localVolumeType)
}

func (p *PodTestSuite) TestPodWithNodeAffinity() {
	p.kustomizeDir = "pod-with-node-affinity"

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)
}

func (p *PodTestSuite) TestPodWithRWOPVolume() {
	p.kustomizeDir = "pod-with-rwop-volume"

	runTest(p, []string{p.config.IMAGE}, "ready", localVolumeType)
}

func (p *PodTestSuite) TestPodWithSecurityContext() {
	p.kustomizeDir = "pod-with-security-context"
	kustomizeDir := testdataFile(p.kustomizeDir)

	runTest(p, []string{p.config.IMAGE}, "podscheduled", hostPathVolumeType)

	cmd := fmt.Sprintf(`kubectl get pod -l %s=%s -o=jsonpath='{.items[0].status.conditions[?(@.type=="Ready")].reason}'`, LabelKey, LabelValue)

	t := time.Tick(5 * time.Second)
loop:
	for {
		select {
		case <-t:
			c := createCmd(p.T(), cmd, kustomizeDir, p.config.envs(), nil)
			output, err := c.CombinedOutput()
			if err != nil {
				p.T().Logf("%s: %v", c.String(), err)
			}

			if string(output) == "PodCompleted" {
				break loop
			}

		case <-time.After(60 * time.Second):
			p.FailNow("", "pod Ready condition reason should be PodCompleted")
			break
		}
	}
}

func (p *PodTestSuite) TestPodWithSubpath() {
	p.kustomizeDir = "pod-with-subpath"

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)
}

func (p *PodTestSuite) xxTestPodWithMultipleStorageClasses() {
	p.kustomizeDir = "multiple-storage-classes"

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)
}

func (p *PodTestSuite) TestPodWithCustomNodeAffinityKey() {
	p.kustomizeDir = "pod-with-custom-node-affinity-key"
	kustomizeDir := testdataFile(p.kustomizeDir)

	customLabel := "test.example.com/stable-id"
	customValue := "my-stable-node"

	// Label the kind-worker node with the custom label before deploying
	labelCmd := fmt.Sprintf("kubectl label node kind-worker %s=%s --overwrite", customLabel, customValue)
	_, err := runCmd(p.T(), labelCmd, "", p.config.envs(), nil)
	if err != nil {
		p.FailNow("", "failed to label node", err)
	}

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)

	// Resolve the PV bound to this test's PVC. The shared cluster may hold PVs
	// from other tests, so selecting by index (.items[0]) is not reliable.
	pvNameCmd := `kubectl get pvc local-path-pvc -o jsonpath='{.spec.volumeName}'`
	c := createCmd(p.T(), pvNameCmd, kustomizeDir, p.config.envs(), nil)
	output, err := c.CombinedOutput()
	if err != nil {
		p.FailNow("", "failed to get PV name", err)
	}
	pvName := strings.Trim(string(output), "'")

	// Verify the PV was created with the custom node affinity key
	affinityCmd := fmt.Sprintf(`kubectl get pv %s -o jsonpath='{.spec.nodeAffinity.required.nodeSelectorTerms[0].matchExpressions[0].key}'`, pvName)
	c = createCmd(p.T(), affinityCmd, kustomizeDir, p.config.envs(), nil)
	output, err = c.CombinedOutput()
	if err != nil {
		p.FailNow("", "failed to get PV node affinity key", err)
	}
	p.Equal(customLabel, strings.Trim(string(output), "'"), "PV should use the custom node affinity key")

	// Verify the affinity value matches what was set on the node
	valueCmd := fmt.Sprintf(`kubectl get pv %s -o jsonpath='{.spec.nodeAffinity.required.nodeSelectorTerms[0].matchExpressions[0].values[0]}'`, pvName)
	c = createCmd(p.T(), valueCmd, kustomizeDir, p.config.envs(), nil)
	output, err = c.CombinedOutput()
	if err != nil {
		p.FailNow("", "failed to get PV node affinity value", err)
	}
	p.Equal(customValue, strings.Trim(string(output), "'"), "PV node affinity value should match the custom label value")
}

// The label kubernetes.io/hostname can differ from the name of the node. The
// directory of a volume must be removed from such a node too.
func (p *PodTestSuite) TestVolumeCleanupWhenHostnameIsNotNodeName() {
	p.kustomizeDir = "pod-with-hostname-not-node-name"
	kustomizeDir := testdataFile(p.kustomizeDir)

	setHostname := func(hostname string) {
		cmd := fmt.Sprintf("kubectl label node kind-worker2 kubernetes.io/hostname=%s --overwrite", hostname)
		if _, err := runCmd(p.T(), cmd, "", p.config.envs(), nil); err != nil {
			p.FailNow("", "failed to label node", err)
		}
	}
	setHostname("pool-a2")
	defer setHostname("kind-worker2")

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)

	pvCmd := `kubectl get pv "$(kubectl get pvc local-path-pvc -o jsonpath='{.spec.volumeName}')" -o jsonpath='{.metadata.name} {.spec.hostPath.path}'`
	c := createCmd(p.T(), pvCmd, kustomizeDir, p.config.envs(), nil)
	output, err := c.CombinedOutput()
	if err != nil {
		p.FailNow("", "failed to get the PV", string(output), err)
	}
	pvName, path, _ := strings.Cut(string(output), " ")

	for _, cmd := range []string{
		fmt.Sprintf("docker exec kind-worker2 test -d %s", path),
		"kubectl delete pod/volume-test pvc/local-path-pvc --timeout=120s",
		fmt.Sprintf("kubectl wait --for=delete pv/%s --timeout=120s", pvName),
		fmt.Sprintf("docker exec kind-worker2 test ! -e %s", path),
	} {
		if _, err := runCmd(p.T(), cmd, kustomizeDir, p.config.envs(), nil); err != nil {
			p.FailNow("", "failed to run command", cmd, err)
		}
	}
}

func (p *PodTestSuite) TestPodWithCustomPathPatternStorageClasses() {
	p.kustomizeDir = "custom-path-pattern"

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)
}

func (p *PodTestSuite) TestPodWithCustomPathPatternFromPVCAnnotation() {
	p.kustomizeDir = "custom-path-pattern-pvc-annotation"
	kustomizeDir := testdataFile(p.kustomizeDir)

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)

	// The storage class appends the PVC annotation "example.com/sub-dir" to the
	// directory of the PVC. A value that stays inside that directory is allowed.
	pathCmd := "kubectl get pv \"$(kubectl get pvc local-path-pvc -o jsonpath='{.spec.volumeName}')\" -o jsonpath='{.spec.hostPath.path}'"
	c := createCmd(p.T(), pathCmd, kustomizeDir, p.config.envs(), nil)
	output, err := c.CombinedOutput()
	if err != nil {
		p.FailNow("", "failed to get PV path", string(output), err)
	}
	p.Equal("/opt/local-path-provisioner/default/local-path-pvc/data/db", strings.TrimSpace(string(output)), "PV path should be inside the directory of the PVC")
}

func (p *PodTestSuite) TestPodWithUserGroupPermPattern() {
	p.kustomizeDir = "pod-with-perm-pattern"
	kustomizeDir := testdataFile(p.kustomizeDir)

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)

	// The storage class sets userPattern=1000, groupPattern=2000 and permPattern=0700,
	// which the setup script applies to the volume directory via chown/chmod. Inspect the
	// mounted directory from inside the pod to confirm the patterns took effect.
	statCmd := "kubectl exec volume-test -- stat -c '%a %u %g' /data"
	c := createCmd(p.T(), statCmd, kustomizeDir, p.config.envs(), nil)
	output, err := c.CombinedOutput()
	if err != nil {
		p.FailNow("", "failed to stat volume dir", string(output), err)
	}
	p.Equal("700 1000 2000", strings.TrimSpace(string(output)), "volume dir should reflect user/group/perm patterns")
}

func (p *PodTestSuite) TestPodWithSkipPathPatternCheck() {
	p.kustomizeDir = "skip-path-pattern-check"

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)
}

func (p *PodTestSuite) TestPodWithSkipPathPatternCheckByAnnotation() {
	p.kustomizeDir = "skip-path-pattern-check-by-annotation"

	runTest(p, []string{p.config.IMAGE}, "ready", hostPathVolumeType)
}

// A claim whose dataSourceRef names a volume populator (KEP-1495) must be left
// to that populator: the provisioner skips it, so the claim stays Pending even
// after the scheduler has selected a node for its pod.
func (p *PodTestSuite) TestPodWithVolumePopulatorDataSourceRef() {
	p.kustomizeDir = "pod-with-volume-populator"

	cmds := []string{
		fmt.Sprintf("kustomize edit set image docker.io/rancher/local-path-provisioner=%s", p.config.IMAGE),
		fmt.Sprintf("kustomize edit add label %s:%s -f", LabelKey, LabelValue),
		"kustomize build | kubectl apply -f -",
		// A selected node is what makes the provisioner act on a WaitForFirstConsumer claim.
		`kubectl wait pvc local-path-pvc --for=jsonpath='{.metadata.annotations.volume\.kubernetes\.io/selected-node}' --timeout=120s`,
		`timeout 60 bash -c 'until kubectl -n local-path-storage logs deployment/local-path-provisioner | grep -q "skipping claim default/local-path-pvc"; do sleep 2; done'`,
		"kubectl wait pvc local-path-pvc --for=jsonpath='{.status.phase}'=Pending --timeout=10s",
	}
	for _, cmd := range cmds {
		_, err := runCmd(p.T(), cmd, testdataFile(p.kustomizeDir), p.config.envs(), nil)
		if err != nil {
			p.FailNow("", "failed to run command", cmd, err)
		}
	}
}

// A pathPattern written by the storage class author must keep the volume
// inside the directory of the PVC.
func (p *PodTestSuite) TestPathTraversalPrevention() {
	p.kustomizeDir = "security-basic-traversal-path"

	p.deployAndVerifyProvisioningRejected([]string{"security-test-pvc"}, "pathPattern must start with")
}

// A pathPattern can use PVC annotations, which are set by the PVC author and
// not by the storage class author. A parent directory reference in such a
// value must not move the volume out of the directory of the PVC, even when
// the resulting path stays inside the base path of the provisioner.
func (p *PodTestSuite) TestPathTraversalFromPVCAnnotationPrevention() {
	p.kustomizeDir = "security-pvc-annotation-traversal-path"

	p.deployAndVerifyProvisioningRejected(
		[]string{"traversal-to-base-path-pvc", "traversal-to-other-pvc-pvc"},
		"contains a parent directory reference",
	)
}

// deployAndVerifyProvisioningRejected deploys the provisioner together with
// the resources of the test, and checks that the provisioner refuses to
// provision a volume for each of the PVCs.
func (p *PodTestSuite) deployAndVerifyProvisioningRejected(pvcNames []string, expectedError string) {
	kustomizeDir := testdataFile(p.kustomizeDir)

	cmds := []string{
		fmt.Sprintf("kustomize edit set image docker.io/rancher/local-path-provisioner=%s", p.config.IMAGE),
		fmt.Sprintf("kustomize edit add label %s:%s -f", LabelKey, LabelValue),
		"kustomize build | kubectl apply -f -",
		// The pods of the test never become ready, so wait for the provisioner only.
		"kubectl -n local-path-storage rollout status deployment/local-path-provisioner --timeout=120s",
	}
	for _, cmd := range cmds {
		_, err := runCmd(p.T(), cmd, kustomizeDir, p.config.envs(), nil)
		if err != nil {
			p.FailNow("", "failed to run command", cmd, err)
		}
	}

	for _, pvcName := range pvcNames {
		p.verifyProvisioningRejected(pvcName, expectedError)
	}
}

// verifyProvisioningRejected waits until the provisioner reports that it
// refused to provision a volume for the PVC with the expected error. Unlike a
// PVC that is only Pending, this shows that the provisioner saw the PVC and
// rejected it.
func (p *PodTestSuite) verifyProvisioningRejected(pvcName, expectedError string) {
	kustomizeDir := testdataFile(p.kustomizeDir)

	phaseCmd := fmt.Sprintf("kubectl get pvc %s -o jsonpath='{.status.phase}'", pvcName)
	eventsCmd := fmt.Sprintf(
		"kubectl get events --field-selector involvedObject.kind=PersistentVolumeClaim,involvedObject.name=%s,reason=ProvisioningFailed -o jsonpath='{.items[*].message}'",
		pvcName,
	)

	pvcPhase := func() string {
		c := createCmd(p.T(), phaseCmd, kustomizeDir, p.config.envs(), nil)
		output, err := c.CombinedOutput()
		if err != nil {
			p.FailNow("", "failed to get the phase of PVC %s: %v: %s", pvcName, err, string(output))
		}
		return strings.TrimSpace(string(output))
	}

	var lastEvents string
	deadline := time.After(120 * time.Second)
	tick := time.Tick(2 * time.Second)
	for {
		if phase := pvcPhase(); phase != "Pending" {
			p.FailNow("", "PVC %s is %s when provisioning should have been rejected", pvcName, phase)
		}

		c := createCmd(p.T(), eventsCmd, kustomizeDir, p.config.envs(), nil)
		output, err := c.CombinedOutput()
		lastEvents = string(output)
		if err == nil && strings.Contains(lastEvents, expectedError) {
			break
		}

		select {
		case <-deadline:
			p.FailNow("", "no ProvisioningFailed event containing %q for PVC %s, got: %q", expectedError, pvcName, lastEvents)
		case <-tick:
		}
	}

	// The provisioner retries a rejected PVC. It must stay unbound.
	if phase := pvcPhase(); phase != "Pending" {
		p.FailNow("", "PVC %s is %s after provisioning was rejected", pvcName, phase)
	}
}

func runTest(p *PodTestSuite, images []string, waitCondition, volumeType string) {
	kustomizeDir := testdataFile(p.kustomizeDir)

	var cmds []string
	for _, image := range images {
		if len(image) > 0 {
			cmds = append(cmds, fmt.Sprintf("kustomize edit set image docker.io/rancher/local-path-provisioner=%s", image))
		}
	}

	cmds = append(
		cmds,
		fmt.Sprintf("kustomize edit add label %s:%s -f", LabelKey, LabelValue),
		"kustomize build | kubectl apply -f -",
		fmt.Sprintf("kubectl wait pod -l %s=%s --for condition=%s --timeout=120s", LabelKey, LabelValue, waitCondition),
	)

	for _, cmd := range cmds {
		_, err := runCmd(
			p.T(),
			cmd,
			kustomizeDir,
			p.config.envs(),
			nil,
		)
		if err != nil {
			p.FailNow("", "failed to run command", cmd, err)
			break
		}
	}

	// Verify a PV of the expected type was provisioned for this test. Resolve PVs through
	// the PVCs that currently exist in the namespace rather than picking the first PV in
	// the cluster (.items[0]), which on the shared cluster may be a leftover PV orphaned
	// by a previous test. Retry to absorb the provisioning delay when the caller only
	// waits for the pod to be scheduled.
	typeCheckCmd := fmt.Sprintf(
		"for pv in $(kubectl get pvc -o jsonpath='{.items[*].spec.volumeName}'); do kubectl get pv \"$pv\" -o jsonpath='{.spec.%s}'; echo; done",
		volumeType,
	)

	var lastOutput string
	deadline := time.After(120 * time.Second)
	tick := time.Tick(2 * time.Second)
	for {
		c := createCmd(p.T(), typeCheckCmd, kustomizeDir, p.config.envs(), nil)
		typeCheckOutput, err := c.CombinedOutput()
		lastOutput = string(typeCheckOutput)
		if err == nil && strings.Contains(lastOutput, "path") {
			return
		}

		select {
		case <-deadline:
			p.FailNow("volume Type not correct", "got: %q", lastOutput)
			return
		case <-tick:
		}
	}
}

func testdataFile(fields ...string) string {
	return filepath.Join("testdata", filepath.Join(fields...))
}

func deleteKustomizeDeployment(t *testing.T, kustomizeDir string, envs []string) error {
	_, err := runCmd(
		t,
		"kustomize build | kubectl delete --ignore-not-found --timeout=180s -f -",
		testdataFile(kustomizeDir),
		envs,
		nil,
	)
	return err
}

func deleteCluster(t *testing.T, envs []string) error {
	_, err := runCmd(
		t,
		"kind delete cluster",
		"",
		envs,
		nil,
	)
	return err
}

func createCmd(t *testing.T, cmd, kustomizeDir string, envs []string, callback func(*exec.Cmd)) *exec.Cmd {
	t.Logf("creating command: %s", cmd)
	c := exec.Command("bash", "-c", cmd)
	c.Env = append(os.Environ(), envs...)
	c.Dir = kustomizeDir

	if callback != nil {
		callback(c)
	}

	return c
}

func runCmd(t *testing.T, cmd, kustomizeDir string, envs []string, callback func(*exec.Cmd)) (*exec.Cmd, error) {
	t.Logf("running command: %s", cmd)

	c := createCmd(t, cmd, kustomizeDir, envs, callback)
	stdout, _ := c.StdoutPipe()
	stderr, _ := c.StderrPipe()

	err := c.Start()
	if err != nil {
		return nil, err
	}

	stopCh := make(chan struct{})
	go func() {
		mergedReader := io.MultiReader(stderr, stdout)
		scanner := bufio.NewScanner(mergedReader)
		scanner.Split(bufio.ScanLines)
		for scanner.Scan() {
			t.Log(scanner.Text())
		}

		close(stopCh)
	}()

	<-stopCh
	err = c.Wait()
	if err != nil {
		return nil, err
	}

	return c, nil
}
