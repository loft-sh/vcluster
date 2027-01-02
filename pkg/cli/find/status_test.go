package find

import (
	"context"
	"errors"
	"testing"

	"github.com/loft-sh/vcluster/pkg/constants"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestParseSystemdActiveStatus(t *testing.T) {
	tests := []struct {
		name string
		out  []byte
		err  error
		want Status
	}{
		{
			name: "active",
			out:  []byte("active\n"),
			err:  nil,
			want: StatusRunning,
		},
		{
			name: "active without trailing newline",
			out:  []byte("active"),
			err:  nil,
			want: StatusRunning,
		},
		{
			name: "inactive",
			out:  []byte("inactive\n"),
			err:  nil,
			want: StatusUnknown,
		},
		{
			name: "command error",
			out:  []byte("inactive\n"),
			err:  errors.New("exit status 3"),
			want: StatusUnknown,
		},
		{
			name: "empty output",
			out:  nil,
			err:  nil,
			want: StatusUnknown,
		},
		{
			name: "command error with active output",
			out:  []byte("active\n"),
			err:  errors.New("exit status 1"),
			want: StatusUnknown,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseSystemdActiveStatus(tt.out, tt.err)
			if got != tt.want {
				t.Fatalf("parseSystemdActiveStatus(%q, %v) = %v, want %v", tt.out, tt.err, got, tt.want)
			}
		})
	}
}

func TestGetVClusterVersionFromSyncerImage(t *testing.T) {
	tests := []struct {
		image string
		want  string
	}{
		{image: "ghcr.io/loft-sh/vcluster-pro:0.30.0", want: "0.30.0"},
		{image: "registry.local:5000/loft-sh/vcluster-pro:0.30.0", want: "0.30.0"},
		{image: "ghcr.io/loft-sh/vcluster-pro:0.30.0@sha256:0123456789abcdef", want: "0.30.0"},
		{image: "registry.local:5000/loft-sh/vcluster-pro", want: ""},
		{image: "ghcr.io/loft-sh/vcluster-pro@sha256:0123456789abcdef", want: ""},
		{image: "vcluster-pro", want: ""},
		{image: "", want: ""},
	}

	// A paused virtual cluster needs no API calls to determine its status.
	meta := metav1.ObjectMeta{Annotations: map[string]string{constants.PausedAnnotation(false): "true"}}
	for _, tt := range tests {
		template := corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "syncer", Image: tt.image}}}}
		for _, object := range []client.Object{
			&appsv1.StatefulSet{ObjectMeta: meta, Spec: appsv1.StatefulSetSpec{Template: template}},
			&appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{Template: template}},
		} {
			got, err := getVCluster(context.Background(), object, "", "my-vcluster", nil, nil)
			if err != nil {
				t.Fatalf("getVCluster(%q): %v", tt.image, err)
			}
			if got.Version != tt.want {
				t.Errorf("%T with image %q: version = %q, want %q", object, tt.image, got.Version, tt.want)
			}
		}
	}
}
