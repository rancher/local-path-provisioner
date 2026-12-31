package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	clientset "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// An empty string in a "paths" list must be rejected with an error, not
// crash the provisioner.
func TestCanonicalizeConfigEmptyPathDoesNotPanic(t *testing.T) {
	data, err := unmarshalFromString(`{
		"nodePathMap": [],
		"storageClassConfigs": {
			"node02-zfs-retain": {
				"nodePathMap": [
					{"node": "DEFAULT_PATH_FOR_NON_LISTED_NODES", "paths": []},
					{"node": "kube-node-02", "paths": [""]}
				]
			}
		}
	}`)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	var cfgErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("canonicalizeConfig panicked on empty path: %v", r)
			}
		}()
		_, cfgErr = canonicalizeConfig(data)
	}()
	if cfgErr == nil {
		t.Fatalf("expected an error for an empty path, got nil")
	}
	t.Logf("got expected error: %v", cfgErr)
}

// A null entry in nodePathMap must be rejected with an error, not crash.
func TestCanonicalizeConfigNullNodeEntryDoesNotPanic(t *testing.T) {
	data, err := unmarshalFromString(`{"nodePathMap": [null]}`)
	if err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	var cfgErr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("canonicalizeConfig panicked on null nodePathMap entry: %v", r)
			}
		}()
		_, cfgErr = canonicalizeConfig(data)
	}()
	if cfgErr == nil {
		t.Fatalf("expected an error for a null nodePathMap entry, got nil")
	}
	t.Logf("got expected error: %v", cfgErr)
}

// README "Reloading": "If the reload fails, the provisioner will log the error
// and continue using the last valid configuration". A reload that introduces
// an empty path instead panics inside the config-watcher goroutine, which
// takes down the whole provisioner (and it then crash-loops on startup).
func TestRefreshConfigKeepsLastValidConfigOnEmptyPath(t *testing.T) {
	p := &LocalPathProvisioner{
		configFile:  `{"nodePathMap":[{"node":"DEFAULT_PATH_FOR_NON_LISTED_NODES","paths":["/opt/local-path-provisioner"]}]}`,
		configMutex: &sync.RWMutex{},
	}
	if err := p.refreshConfig(); err != nil {
		t.Fatalf("initial refreshConfig: %v", err)
	}
	good := p.config

	p.configFile = `{"nodePathMap":[{"node":"DEFAULT_PATH_FOR_NON_LISTED_NODES","paths":["/opt/local-path-provisioner", ""]}]}`
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("config reload panicked (would crash the provisioner): %v", r)
			}
		}()
		err = p.refreshConfig()
	}()
	if err == nil {
		t.Fatalf("expected reload error")
	}
	if p.config != good {
		t.Fatalf("last valid config was not kept")
	}
}

// Claims whose dataSourceRef names a volume populator (KEP-1495) must be left
// to that populator; claims cloned from a PVC or a VolumeSnapshot, and claims
// without a data source, keep being provisioned as before.
func TestShouldProvisionSkipsVolumePopulators(t *testing.T) {
	snapshotGroup := "snapshot.storage.k8s.io"
	populatorGroup := "populator.example.com"
	tests := []struct {
		name string
		ref  *v1.TypedObjectReference
		want bool
	}{
		{"no data source", nil, true},
		{"PersistentVolumeClaim", &v1.TypedObjectReference{Kind: "PersistentVolumeClaim", Name: "src"}, true},
		{"VolumeSnapshot", &v1.TypedObjectReference{APIGroup: &snapshotGroup, Kind: "VolumeSnapshot", Name: "snap"}, true},
		{"volume populator", &v1.TypedObjectReference{APIGroup: &populatorGroup, Kind: "Restore", Name: "restore"}, false},
	}
	p := &LocalPathProvisioner{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pvc := &v1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "data"},
				Spec:       v1.PersistentVolumeClaimSpec{DataSourceRef: tt.ref},
			}
			if got := p.ShouldProvision(context.Background(), pvc); got != tt.want {
				t.Errorf("ShouldProvision() = %v, want %v", got, tt.want)
			}
		})
	}
}

// newNodeClient returns a client for an API server that only lists the given
// nodes, filtered by the label selector of the request.
func newNodeClient(t *testing.T, nodes []v1.Node) *clientset.Clientset {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/nodes" {
			http.NotFound(w, r)
			return
		}
		selector, err := labels.Parse(r.URL.Query().Get("labelSelector"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		list := v1.NodeList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "NodeList"}}
		for _, node := range nodes {
			if selector.Matches(labels.Set(node.Labels)) {
				list.Items = append(list.Items, node)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(list)
	}))
	t.Cleanup(server.Close)
	client, err := clientset.NewForConfig(&rest.Config{Host: server.URL})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	return client
}

// The node affinity of a PV holds the value of a node label, but the helper
// pod that deletes the volume needs the name of the node.
func TestGetPathAndNodeForPV(t *testing.T) {
	const path = "/opt/local-path-provisioner/pvc-1_default_data"
	node := func(name, hostname string) v1.Node {
		n := v1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
		if hostname != "" {
			n.Labels = map[string]string{DefaultNodeAffinityKey: hostname}
		}
		return n
	}
	tests := []struct {
		name         string
		nodes        []v1.Node
		hostname     string
		selectedNode string
		want         string
		wantErr      bool
	}{
		{
			name:         "hostname is the name of the node",
			nodes:        []v1.Node{node("node-1", "node-1"), node("node-2", "node-2")},
			hostname:     "node-1",
			selectedNode: "node-1",
			want:         "node-1",
		},
		{
			name:         "hostname is not the name of the node",
			nodes:        []v1.Node{node("node-1.example.com", "node-1"), node("node-2.example.com", "node-2")},
			hostname:     "node-1",
			selectedNode: "node-1.example.com",
			want:         "node-1.example.com",
		},
		{
			name:     "PV without the selected-node annotation",
			nodes:    []v1.Node{node("node-1.example.com", "node-1")},
			hostname: "node-1",
			want:     "node-1.example.com",
		},
		{
			name:         "hostname is the name of another node",
			nodes:        []v1.Node{node("node-1", "node-2"), node("node-2", "node-1")},
			hostname:     "node-1",
			selectedNode: "node-2",
			want:         "node-2",
		},
		{
			name:         "PV was changed to another node after it was created",
			nodes:        []v1.Node{node("node-1.example.com", "node-1"), node("node-2.example.com", "node-2")},
			hostname:     "node-2",
			selectedNode: "node-1.example.com",
			want:         "node-2.example.com",
		},
		{
			name:         "node without the label",
			nodes:        []v1.Node{node("node-1", "")},
			hostname:     "node-1",
			selectedNode: "node-1",
			want:         "node-1",
		},
		{
			name:     "node without the label, PV without the selected-node annotation",
			nodes:    []v1.Node{node("node-1", "")},
			hostname: "node-1",
			want:     "node-1",
		},
		{
			name:         "label was changed after the volume was created",
			nodes:        []v1.Node{node("node-1.example.com", "node-1-new")},
			hostname:     "node-1",
			selectedNode: "node-1.example.com",
			want:         "node-1.example.com",
		},
		{
			name:         "several nodes with the label",
			nodes:        []v1.Node{node("node-1.a.example.com", "node-1"), node("node-1.b.example.com", "node-1")},
			hostname:     "node-1",
			selectedNode: "node-1.b.example.com",
			want:         "node-1.b.example.com",
		},
		{
			name:         "several nodes with the label, none of them is the selected node",
			nodes:        []v1.Node{node("node-1.a.example.com", "node-1"), node("node-1.b.example.com", "node-1")},
			hostname:     "node-1",
			selectedNode: "node-1.c.example.com",
			wantErr:      true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &LocalPathProvisioner{
				kubeClient:  newNodeClient(t, tt.nodes),
				config:      &Config{},
				configMutex: &sync.RWMutex{},
			}
			cfg := &StorageClassConfig{NodePathMap: map[string]*NodePathMap{NodeDefaultNonListedNodes: {}}}
			pv := &v1.PersistentVolume{
				ObjectMeta: metav1.ObjectMeta{Name: "pvc-1", Annotations: map[string]string{}},
				Spec: v1.PersistentVolumeSpec{
					PersistentVolumeSource: v1.PersistentVolumeSource{HostPath: &v1.HostPathVolumeSource{Path: path}},
					NodeAffinity: &v1.VolumeNodeAffinity{Required: &v1.NodeSelector{NodeSelectorTerms: []v1.NodeSelectorTerm{{
						MatchExpressions: []v1.NodeSelectorRequirement{{
							Key:      DefaultNodeAffinityKey,
							Operator: v1.NodeSelectorOpIn,
							Values:   []string{tt.hostname},
						}},
					}}}},
				},
			}
			if tt.selectedNode != "" {
				pv.Annotations[nodeNameAnnotationKey] = tt.selectedNode
			}

			gotPath, gotNode, err := p.getPathAndNodeForPV(pv, cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("getPathAndNodeForPV() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if gotPath != path || gotNode != tt.want {
				t.Errorf("getPathAndNodeForPV() = %q, %q, want %q, %q", gotPath, gotNode, path, tt.want)
			}
		})
	}
}
