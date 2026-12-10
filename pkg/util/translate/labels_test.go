package translate

import (
	"maps"
	"testing"

	"github.com/loft-sh/vcluster/pkg/constants"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	"gotest.tools/v3/assert"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestAnnotationsSync(t *testing.T) {
	// exclude the default class
	vAnnotations, pAnnotations := AnnotationsBidirectionalUpdate(synccontext.NewSyncEventWithOld(
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					"storageclass.kubernetes.io/is-default-class": "my-default",
				},
			},
		},
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					"storageclass.kubernetes.io/is-default-class": "my-other",
				},
			},
		},
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					"storageclass.kubernetes.io/is-default-class": "my-default",
				},
			},
		},
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					"storageclass.kubernetes.io/is-default-class": "my-default",
				},
			},
		},
	), "storageclass.kubernetes.io/is-default-class")
	assert.DeepEqual(t, vAnnotations, map[string]string{
		"storageclass.kubernetes.io/is-default-class": "my-default",
	})
	assert.DeepEqual(t, pAnnotations, map[string]string{
		"storageclass.kubernetes.io/is-default-class": "my-other",
		NameAnnotation:     "",
		UIDAnnotation:      "",
		KindAnnotation:     storagev1.SchemeGroupVersion.WithKind("StorageClass").String(),
		HostNameAnnotation: "",
	})

	// not exclude the default class
	vAnnotations, pAnnotations = AnnotationsBidirectionalUpdate(synccontext.NewSyncEventWithOld(
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					"storageclass.kubernetes.io/is-default-class": "my-default",
				},
			},
		},
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					"storageclass.kubernetes.io/is-default-class": "my-other",
				},
			},
		},
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					"storageclass.kubernetes.io/is-default-class": "my-default",
				},
			},
		},
		&storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{
				Annotations: map[string]string{
					"storageclass.kubernetes.io/is-default-class": "my-default",
				},
			},
		},
	))
	assert.DeepEqual(t, vAnnotations, map[string]string{
		"storageclass.kubernetes.io/is-default-class": "my-other",
	})
	assert.DeepEqual(t, pAnnotations, map[string]string{
		"storageclass.kubernetes.io/is-default-class": "my-other",
		NameAnnotation:     "",
		UIDAnnotation:      "",
		KindAnnotation:     storagev1.SchemeGroupVersion.WithKind("StorageClass").String(),
		HostNameAnnotation: "",
	})

	// check on creation with exclude host -> virtual
	pObj := &storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				"storageclass.kubernetes.io/is-default-class": "my-default",
				"not-excluded": "true",
			},
		},
	}
	vObj := CopyObjectWithName(pObj, types.NamespacedName{}, true, "storageclass.kubernetes.io/is-default-class")
	vAnnotations = VirtualAnnotations(pObj, vObj, "storageclass.kubernetes.io/is-default-class")
	assert.DeepEqual(t, vAnnotations, map[string]string{
		"not-excluded": "true",
	})

	// check on creation with exclude virtual -> host
	vObj = &storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{
				"storageclass.kubernetes.io/is-default-class": "my-default",
				"not-excluded": "true",
			},
		},
	}
	pObj = CopyObjectWithName(vObj, types.NamespacedName{}, true, "storageclass.kubernetes.io/is-default-class")
	pAnnotations = HostAnnotations(vObj, pObj, "storageclass.kubernetes.io/is-default-class")
	assert.DeepEqual(t, pAnnotations, map[string]string{
		"not-excluded":               "true",
		ManagedAnnotationsAnnotation: "not-excluded",
		NameAnnotation:               "",
		UIDAnnotation:                "",
		KindAnnotation:               storagev1.SchemeGroupVersion.WithKind("StorageClass").String(),
		HostNameAnnotation:           "",
	})
}

// TestHostOnlyLabelsStayOffHostObjects pins that a tenant can't put the labels that controllers in the
// control plane pod act on onto host objects, neither when the host copy is created nor on a later update.
func TestHostOnlyLabelsStayOffHostObjects(t *testing.T) {
	vLabels := map[string]string{
		constants.SnapshotRequestLabel: "",
		constants.RestoreRequestLabel:  "",
		"app":                          "test",
	}

	pLabels := HostLabelsMap(vLabels, nil, "default", true)
	assert.Equal(t, pLabels["app"], "test")
	for label := range hostOnlyLabels {
		_, ok := pLabels[label]
		assert.Assert(t, !ok, "label %s copied to the host object on create", label)
	}

	_, pLabels = LabelsBidirectionalUpdateMaps(
		map[string]string{"app": "old"},
		vLabels,
		map[string]string{"app": "old"},
		map[string]string{"app": "old"},
	)
	assert.Equal(t, pLabels["app"], "test")
	for label := range hostOnlyLabels {
		_, ok := pLabels[label]
		assert.Assert(t, !ok, "label %s copied to the host object on update", label)
	}
}

// TestDropHelmOwnerLabel makes sure the Helm owner label can be kept off host objects on create and on every update
func TestDropHelmOwnerLabel(t *testing.T) {
	// owner is not translated, so pod labels and the selectors that match them are unchanged in every mode
	assert.Equal(t, HostLabel(HelmOwnerLabel), HelmOwnerLabel)

	virtual := map[string]string{"owner": "helm", "name": "my-vc"}
	legacyHost := map[string]string{
		"owner":        "helm",
		"name":         "my-vc",
		MarkerLabel:    "suffix",
		NamespaceLabel: "default",
	}

	// create
	created := DropHelmOwnerLabel(HostLabelsMap(virtual, nil, "default", true))
	_, found := created[HelmOwnerLabel]
	assert.Assert(t, !found, "owner label copied to a new host object: %v", created)
	assert.Equal(t, created["name"], "my-vc")

	cleanedHost := maps.Clone(legacyHost)
	delete(cleanedHost, HelmOwnerLabel)

	tests := []struct {
		name       string
		virtualOld map[string]string
		hostOld    map[string]string
		host       map[string]string
	}{
		{
			// after a restart the syncer has no cached virtual object and treats every label as added
			name:       "first sync after upgrade",
			virtualOld: nil,
			hostOld:    legacyHost,
			host:       legacyHost,
		},
		{
			name:       "nothing changed",
			virtualOld: virtual,
			hostOld:    legacyHost,
			host:       legacyHost,
		},
		{
			// the previous sync removed the raw label from the host, which must not remove it from the virtual object
			name:       "label removed on the host",
			virtualOld: virtual,
			hostOld:    legacyHost,
			host:       cleanedHost,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			newVirtual, newHost := LabelsBidirectionalUpdateMaps(tt.virtualOld, virtual, tt.hostOld, maps.Clone(tt.host), HelmOwnerLabel)
			newHost = DropHelmOwnerLabelFromManagedHost(newHost)

			_, found := newHost[HelmOwnerLabel]
			assert.Assert(t, !found, "owner label must be dropped from the host: %v", newHost)
			assert.Equal(t, newHost["name"], "my-vc")
			assert.Equal(t, newHost[MarkerLabel], "suffix")
			assert.Equal(t, newHost[NamespaceLabel], "default")
			assert.Equal(t, newVirtual["owner"], "helm", "the tenant keeps its label in the virtual cluster")
		})
	}

	// the caller's map is not changed
	assert.Equal(t, legacyHost[HelmOwnerLabel], "helm")

	// a Helm release record created on the host and imported has no marker label and keeps its owner label
	importedHost := map[string]string{"owner": "helm", "name": "host-release", "status": "deployed"}
	importedVirtual := maps.Clone(importedHost)
	for _, virtualOld := range []map[string]string{nil, importedVirtual} {
		_, newHost := LabelsBidirectionalUpdateMaps(virtualOld, importedVirtual, importedHost, maps.Clone(importedHost), HelmOwnerLabel)
		newHost = DropHelmOwnerLabelFromManagedHost(newHost)
		assert.DeepEqual(t, newHost, importedHost)
	}
}

// TestDropHelmOwnerLabelFromSecretTemplateAnnotation makes sure the cert-manager secret template annotation can't put
// the Helm owner label on the TLS Secret that cert-manager on the host creates
func TestDropHelmOwnerLabelFromSecretTemplateAnnotation(t *testing.T) {
	testCases := []struct {
		name     string
		value    *string
		expected *string
		dropped  bool
	}{
		{
			name: "annotation is missing",
		},
		{
			name:     "owner label is removed from a JSON template",
			value:    ptr(`{"labels":{"owner":"helm","name":"vcluster","app":"web"},"annotations":{"a":"b"}}`),
			expected: ptr(`{"annotations":{"a":"b"},"labels":{"app":"web","name":"vcluster"}}`),
		},
		{
			name:     "owner label is removed from a YAML template",
			value:    ptr("labels:\n  owner: helm\n  app: web\n"),
			expected: ptr(`{"labels":{"app":"web"}}`),
		},
		{
			name:     "template without the owner label is kept",
			value:    ptr(`{"labels":{"app":"web"}}`),
			expected: ptr(`{"labels":{"app":"web"}}`),
		},
		{
			name:    "template that doesn't parse is removed",
			value:   ptr(`{"labels":`),
			dropped: true,
		},
		{
			name:    "template with an unknown field is removed",
			value:   ptr(`{"labels":{"app":"web"},"other":{"owner":"helm"}}`),
			dropped: true,
		},
		{
			name:    "template with a duplicate key is removed",
			value:   ptr(`{"labels":{"app":"web"},"labels":{"owner":"helm"}}`),
			dropped: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			hostAnnotations := map[string]string{"other": "kept"}
			if tc.value != nil {
				hostAnnotations[CertManagerSecretTemplateAnnotation] = *tc.value
			}
			original := maps.Clone(hostAnnotations)

			got, err := DropHelmOwnerLabelFromSecretTemplateAnnotation(hostAnnotations)
			assert.Equal(t, err != nil, tc.dropped, "error: %v", err)
			assert.DeepEqual(t, hostAnnotations, original)
			assert.Equal(t, got["other"], "kept")
			value, ok := got[CertManagerSecretTemplateAnnotation]
			if tc.expected == nil {
				assert.Assert(t, !ok, "annotation was kept: %s", value)
				return
			}
			assert.Equal(t, value, *tc.expected)

			// cleaning the result again changes nothing
			again, err := DropHelmOwnerLabelFromSecretTemplateAnnotation(got)
			assert.NilError(t, err)
			assert.DeepEqual(t, again, got)
		})
	}
}

func ptr(s string) *string {
	return &s
}
