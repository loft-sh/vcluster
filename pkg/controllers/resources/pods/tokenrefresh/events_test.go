package tokenrefresh

import (
	"testing"
	"time"

	"github.com/loft-sh/vcluster/pkg/scheme"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

// TestEventFilter makes sure that a pod update starts a reconcile only when
// it gives a new candidate. Other updates do not start reconciles, because
// RequeueAfter starts each refresh.
func TestEventFilter(t *testing.T) {
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)
	syncCtx := syncertesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient).ToSyncContext("token-refresher-test")
	filter := eventFilter(func(obj client.Object) bool { return IsCandidate(syncCtx, obj) })

	pod := hostPod(annotationSource(), map[string]string{tokenKey: testToken(t, now.Add(-time.Minute), podLifetime)})
	pod.ResourceVersion = "1"
	update := func(change func(*corev1.Pod)) *corev1.Pod {
		updated := pod.DeepCopy()
		updated.ResourceVersion = "2"
		change(updated)
		return updated
	}
	notManaged := update(func(p *corev1.Pod) { delete(p.Labels, translate.MarkerLabel) })

	updates := []struct {
		name     string
		old, new *corev1.Pod
		want     bool
	}{
		{name: "status update", old: pod, new: update(func(p *corev1.Pod) { p.Status.Phase = corev1.PodRunning })},
		{name: "token annotation update", old: pod, new: update(func(p *corev1.Pod) { p.Annotations[tokenKey] = testToken(t, now, podLifetime) })},
		{name: "label update", old: pod, new: update(func(p *corev1.Pod) { p.Labels["app"] = "web" })},
		{name: "pod in deletion", old: pod, new: update(func(p *corev1.Pod) { p.DeletionTimestamp = ptr.To(metav1.NewTime(now)) })},
		{name: "same name pod with a different UID", old: pod, new: update(func(p *corev1.Pod) { p.UID = "new-host-pod-uid" }), want: true},
		{name: "same name pod with a different UID that is not a candidate", old: pod, new: update(func(p *corev1.Pod) {
			p.UID = "new-host-pod-uid"
			delete(p.Labels, translate.MarkerLabel)
		})},
		{name: "pod becomes a candidate", old: notManaged, new: pod, want: true},
		{name: "pod stops to be a candidate", old: pod, new: notManaged},
		{name: "pod that is not a candidate", old: notManaged, new: update(func(p *corev1.Pod) {
			delete(p.Labels, translate.MarkerLabel)
			p.Status.Phase = corev1.PodRunning
		})},
	}
	for _, testCase := range updates {
		t.Run("update/"+testCase.name, func(t *testing.T) {
			assert.Equal(t, filter.Update(event.UpdateEvent{ObjectOld: testCase.old, ObjectNew: testCase.new}), testCase.want)
		})
	}

	t.Run("create of a candidate", func(t *testing.T) {
		assert.Assert(t, filter.Create(event.CreateEvent{Object: pod}))
	})
	t.Run("create of a pod that is not a candidate", func(t *testing.T) {
		assert.Assert(t, !filter.Create(event.CreateEvent{Object: notManaged}))
	})
	t.Run("delete", func(t *testing.T) {
		assert.Assert(t, !filter.Delete(event.DeleteEvent{Object: pod}))
	})
}
