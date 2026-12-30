package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientset "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	pvController "sigs.k8s.io/sig-storage-lib-external-provisioner/v11/controller"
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

// The PV handed to ShouldDelete comes from the informer cache and can still
// look deletable after the PV was deleted, recreated or changed. The API server
// has the final say, but it must only be asked about volumes that are due for
// deletion.
func TestShouldDeleteSkipsDeletedVolumes(t *testing.T) {
	now := metav1.NewTime(time.Now())
	newPV := func(phase v1.PersistentVolumePhase, policy v1.PersistentVolumeReclaimPolicy, deleted *metav1.Time) *v1.PersistentVolume {
		return &v1.PersistentVolume{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "PersistentVolume"},
			ObjectMeta: metav1.ObjectMeta{Name: "pvc-1", UID: "uid-1", DeletionTimestamp: deleted},
			Spec:       v1.PersistentVolumeSpec{PersistentVolumeReclaimPolicy: policy},
			Status:     v1.PersistentVolumeStatus{Phase: phase},
		}
	}
	released := newPV(v1.VolumeReleased, v1.PersistentVolumeReclaimDelete, nil)
	recreated := released.DeepCopy()
	recreated.UID = "uid-2"
	tests := []struct {
		name     string
		cached   *v1.PersistentVolume
		status   int
		current  *v1.PersistentVolume
		want     bool
		requests int
	}{
		{"released", released, http.StatusOK, released, true, 1},
		{"already deleted", released, http.StatusNotFound, nil, false, 1},
		{"already being deleted", released, http.StatusOK, newPV(v1.VolumeReleased, v1.PersistentVolumeReclaimDelete, &now), false, 1},
		{"recreated with the same name", released, http.StatusOK, recreated, false, 1},
		{"changed to Retain", released, http.StatusOK, newPV(v1.VolumeReleased, v1.PersistentVolumeReclaimRetain, nil), false, 1},
		{"no longer released", released, http.StatusOK, newPV(v1.VolumeAvailable, v1.PersistentVolumeReclaimDelete, nil), false, 1},
		{"API error", released, http.StatusForbidden, nil, true, 1},
		{"bound", newPV(v1.VolumeBound, v1.PersistentVolumeReclaimDelete, nil), http.StatusNotFound, nil, true, 0},
		{"retained", newPV(v1.VolumeReleased, v1.PersistentVolumeReclaimRetain, nil), http.StatusNotFound, nil, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requests := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/persistentvolumes/pvc-1" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				if tt.current != nil {
					if err := json.NewEncoder(w).Encode(tt.current); err != nil {
						t.Errorf("encode: %v", err)
					}
				}
			}))
			defer server.Close()
			kubeClient, err := clientset.NewForConfig(&rest.Config{Host: server.URL})
			if err != nil {
				t.Fatalf("NewForConfig: %v", err)
			}

			var guard pvController.DeletionGuard = &LocalPathProvisioner{kubeClient: kubeClient}
			if got := guard.ShouldDelete(context.Background(), tt.cached); got != tt.want {
				t.Errorf("ShouldDelete() = %v, want %v", got, tt.want)
			}
			if requests != tt.requests {
				t.Errorf("got %d API requests, want %d", requests, tt.requests)
			}
		})
	}
}
