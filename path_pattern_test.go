package main

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"

	v1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pvController "sigs.k8s.io/sig-storage-lib-external-provisioner/v11/controller"
)

const (
	pathPatternTestBasePath = "/opt/local-path-provisioner"

	// A pattern that puts a value chosen by the PVC author into the path.
	pathPatternTestAnnotationPattern = `{{ .PVC.Namespace }}/{{ .PVC.Name }}/{{ index .PVC.Annotations "lp/sub" }}`

	errPathPatternPrefix = "pathPattern must start with"
	errPathPatternParent = "contains a parent directory reference"
	errPathPatternNUL    = "contains a NUL character"
)

func pathPatternTestOptions(namespace, name string, annotations map[string]string) pvController.ProvisionOptions {
	return pvController.ProvisionOptions{
		PVName: "pvc-00000000-0000-0000-0000-000000000000",
		PVC: &v1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:   namespace,
				Name:        name,
				Annotations: annotations,
			},
		},
	}
}

// A pathPattern can render values that the PVC author controls, such as
// annotations. Those values must not be able to move the volume out of the
// PVC's own <namespace>/<name> directory, even when the resulting path stays
// inside the storage base path.
func TestPathFromPatternRejectsUnsafePath(t *testing.T) {
	testCases := []struct {
		name          string
		pattern       string
		sub           string
		expectedError string
	}{
		{
			name:          "annotation resolves to the storage base path",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "../../",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation resolves to another namespace's volume",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "../../victim/vpvc/data",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation resolves to the PVC's namespace directory",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "..",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation resolves to a sibling PVC in the same namespace",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "../other",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation resolves to a sibling PVC sharing the name as prefix",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "../a2-other/data",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation hides the traversal behind redundant separators",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           ".//..//..//victim/vpvc",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation starts with a separator",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "/../../victim/vpvc",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation traverses after descending",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "data/../../../victim/vpvc",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation leaves the storage base path",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "../../../../../../etc",
			expectedError: errPathPatternParent,
		},
		{
			// Rejected although it resolves to att/a2/data: a parent directory
			// reference is never needed, and refusing all of them keeps the
			// rule simple.
			name:          "annotation traverses but comes back into the PVC directory",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "../a2/data",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation traverses but stays in the PVC directory",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "data/../db",
			expectedError: errPathPatternParent,
		},
		{
			name:          "traversal written in the pattern itself",
			pattern:       `{{ .PVC.Namespace }}/{{ .PVC.Name }}/../../victim/vpvc`,
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation with a NUL character",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "data\x00",
			expectedError: errPathPatternNUL,
		},
		{
			name:          "pattern without the PVC directory prefix",
			pattern:       `{{ .PVName }}`,
			expectedError: errPathPatternPrefix,
		},
		{
			name:          "pattern with namespace and name swapped",
			pattern:       `{{ .PVC.Name }}/{{ .PVC.Namespace }}/`,
			expectedError: errPathPatternPrefix,
		},
		{
			name:          "pattern without the separator after the PVC name",
			pattern:       `{{ .PVC.Namespace }}/{{ .PVC.Name }}-data/`,
			expectedError: errPathPatternPrefix,
		},
		{
			name:          "absolute pattern",
			pattern:       `/{{ .PVC.Namespace }}/{{ .PVC.Name }}/`,
			expectedError: errPathPatternPrefix,
		},
		{
			name:          "annotation used as the whole path",
			pattern:       `{{ index .PVC.Annotations "lp/sub" }}`,
			sub:           "victim/vpvc/data",
			expectedError: errPathPatternPrefix,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			opts := pathPatternTestOptions("att", "a2", map[string]string{"lp/sub": tc.sub})

			folderName, err := pathFromPattern(tc.pattern, opts, false)
			if err == nil {
				t.Fatalf("expected an error, got volume path %q", filepath.Join(pathPatternTestBasePath, folderName))
			}
			if !strings.Contains(err.Error(), tc.expectedError) {
				t.Fatalf("expected an error containing %q, got: %v", tc.expectedError, err)
			}
		})
	}
}

func TestPathFromPatternAcceptsPathInsidePVCDirectory(t *testing.T) {
	testCases := []struct {
		name         string
		pattern      string
		annotations  map[string]string
		expectedPath string
	}{
		{
			name:         "documented pattern",
			pattern:      `{{ .PVC.Namespace }}/{{ .PVC.Name }}/`,
			expectedPath: "/opt/local-path-provisioner/att/a2",
		},
		{
			name:         "pattern with the PV name",
			pattern:      `{{ .PVC.Namespace }}/{{ .PVC.Name }}/{{ .PVName }}`,
			expectedPath: "/opt/local-path-provisioner/att/a2/pvc-00000000-0000-0000-0000-000000000000",
		},
		{
			name:         "annotation with a sub directory",
			pattern:      pathPatternTestAnnotationPattern,
			annotations:  map[string]string{"lp/sub": "data/db"},
			expectedPath: "/opt/local-path-provisioner/att/a2/data/db",
		},
		{
			name:         "annotation not set",
			pattern:      pathPatternTestAnnotationPattern,
			expectedPath: "/opt/local-path-provisioner/att/a2",
		},
		{
			name:         "annotation is the current directory",
			pattern:      pathPatternTestAnnotationPattern,
			annotations:  map[string]string{"lp/sub": "."},
			expectedPath: "/opt/local-path-provisioner/att/a2",
		},
		{
			name:         "annotation with redundant separators and current directory",
			pattern:      pathPatternTestAnnotationPattern,
			annotations:  map[string]string{"lp/sub": ".//data/./db/"},
			expectedPath: "/opt/local-path-provisioner/att/a2/data/db",
		},
		{
			// The value is appended to the PVC directory, so it cannot make
			// the path absolute.
			name:         "annotation starts with a separator",
			pattern:      pathPatternTestAnnotationPattern,
			annotations:  map[string]string{"lp/sub": "/etc"},
			expectedPath: "/opt/local-path-provisioner/att/a2/etc",
		},
		{
			name:         "annotation with dots that are not a parent reference",
			pattern:      pathPatternTestAnnotationPattern,
			annotations:  map[string]string{"lp/sub": "..data/v1..2/..."},
			expectedPath: "/opt/local-path-provisioner/att/a2/..data/v1..2/...",
		},
		{
			// A backslash is not a separator on Linux: this is one directory
			// with an unusual name.
			name:         "annotation with a backslash",
			pattern:      pathPatternTestAnnotationPattern,
			annotations:  map[string]string{"lp/sub": `..\..`},
			expectedPath: `/opt/local-path-provisioner/att/a2/..\..`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			opts := pathPatternTestOptions("att", "a2", tc.annotations)

			folderName, err := pathFromPattern(tc.pattern, opts, false)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if path := filepath.Join(pathPatternTestBasePath, folderName); path != tc.expectedPath {
				t.Fatalf("expected volume path %q, got %q", tc.expectedPath, path)
			}
		})
	}
}

// A PVC name is a DNS subdomain and can contain dots, but never as a whole
// path element.
func TestPathFromPatternAcceptsPVCNameWithDots(t *testing.T) {
	opts := pathPatternTestOptions("att", "data.v1", map[string]string{"lp/sub": "db"})

	folderName, err := pathFromPattern(pathPatternTestAnnotationPattern, opts, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if expected := "att/data.v1/db"; folderName != expected {
		t.Fatalf("expected path %q, got %q", expected, folderName)
	}
}

// allowUnsafePathPattern is an opt out by the StorageClass author: the
// rendered path is returned as it is, including values from the PVC.
func TestPathFromPatternAllowUnsafePathSkipsValidation(t *testing.T) {
	testCases := []struct {
		name     string
		pattern  string
		sub      string
		expected string
	}{
		{
			name:     "pattern without the PVC directory prefix",
			pattern:  `/opt/../{{ .PVC.Namespace }}_{{ .PVC.Name }}/../etc/`,
			expected: "/opt/../att_a2/../etc/",
		},
		{
			name:     "annotation with a parent directory reference",
			pattern:  pathPatternTestAnnotationPattern,
			sub:      "../../victim/vpvc",
			expected: "att/a2/../../victim/vpvc",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			opts := pathPatternTestOptions("att", "a2", map[string]string{"lp/sub": tc.sub})

			folderName, err := pathFromPattern(tc.pattern, opts, true)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if folderName != tc.expected {
				t.Fatalf("expected path %q, got %q", tc.expected, folderName)
			}
		})
	}
}

// provisionFor must refuse the volume before it creates the helper pod. The
// provisioner in this test has no kube client, so reaching the helper pod
// would panic instead of returning an error.
func TestProvisionForRejectsUnsafePathPattern(t *testing.T) {
	configs := map[string]string{
		"node path":         `{"nodePathMap":[{"node":"DEFAULT_PATH_FOR_NON_LISTED_NODES","paths":["/opt/local-path-provisioner"]}]}`,
		"shared filesystem": `{"nodePathMap":[],"sharedFileSystemPath":"/mnt/shared"}`,
	}

	testCases := []struct {
		name          string
		pattern       string
		sub           string
		expectedError string
	}{
		{
			name:          "annotation resolves to the storage base path",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "../../",
			expectedError: errPathPatternParent,
		},
		{
			name:          "annotation resolves to another namespace's volume",
			pattern:       pathPatternTestAnnotationPattern,
			sub:           "../../victim/vpvc/data",
			expectedError: errPathPatternParent,
		},
		{
			name:          "pattern without the PVC directory prefix",
			pattern:       `{{ .PVName }}`,
			expectedError: errPathPatternPrefix,
		},
	}

	for configName, configJSON := range configs {
		for _, tc := range testCases {
			t.Run(configName+"/"+tc.name, func(t *testing.T) {
				p := &LocalPathProvisioner{
					configFile:  configJSON,
					configMutex: &sync.RWMutex{},
				}
				if err := p.refreshConfig(); err != nil {
					t.Fatalf("refreshConfig: %v", err)
				}
				cfg, err := p.pickConfig("local-path")
				if err != nil {
					t.Fatalf("pickConfig: %v", err)
				}

				volumeMode := v1.PersistentVolumeFilesystem
				reclaimPolicy := v1.PersistentVolumeReclaimDelete
				opts := pathPatternTestOptions("att", "a2", map[string]string{"lp/sub": tc.sub})
				opts.PVC.Spec.VolumeMode = &volumeMode
				opts.PVC.Spec.AccessModes = []v1.PersistentVolumeAccessMode{v1.ReadWriteOnce}
				opts.SelectedNode = &v1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1"}}
				opts.StorageClass = &storagev1.StorageClass{
					ObjectMeta:    metav1.ObjectMeta{Name: "local-path"},
					ReclaimPolicy: &reclaimPolicy,
					Parameters:    map[string]string{"pathPattern": tc.pattern},
				}

				pv, _, err := p.provisionFor(opts, cfg)
				if err == nil {
					t.Fatalf("expected an error, got PV %+v", pv)
				}
				if !strings.Contains(err.Error(), tc.expectedError) {
					t.Fatalf("expected an error containing %q, got: %v", tc.expectedError, err)
				}
			})
		}
	}
}

func TestIsPathWithin(t *testing.T) {
	testCases := []struct {
		dir      string
		path     string
		expected bool
	}{
		{"/base/att/a2", "/base/att/a2", true},
		{"/base/att/a2", "/base/att/a2/", true},
		{"/base/att/a2", "/base/att/a2/data", true},
		{"/base/att/a2", "/base/att/a2/data/../db", true},
		{"/base/att/a2/", "/base/att/a2/data", true},
		{"/base/../base/att/a2", "/base/att/a2/data", true},
		{"/base/att/a2", "/base/att/a2/..", false},
		{"/base/att/a2", "/base/att/a2/../../victim/vpvc", false},
		{"/base/att/a2", "/base/att/a2-other", false},
		{"/base/att/a2", "/base/att", false},
		{"/base/att/a2", "/base", false},
		{"/base/att/a2", "/", false},
		{"/base/att/a2", "base/att/a2", false},
		{"/att/a2", "/att/a2/data", true},
		{"/att/a2", "/att/a3", false},
		{"att/a2", "att/a2/data", true},
		{"att/a2", "att/a2/../a3", false},
	}

	for _, tc := range testCases {
		t.Run(tc.dir+" contains "+tc.path, func(t *testing.T) {
			if got := isPathWithin(tc.dir, tc.path); got != tc.expected {
				t.Fatalf("isPathWithin(%q, %q) = %v, expected %v", tc.dir, tc.path, got, tc.expected)
			}
		})
	}
}
