package main

import (
	"context"
	"sync"
	"testing"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
