package pods

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/loft-sh/vcluster/pkg/specialservices"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	syncertypes "github.com/loft-sh/vcluster/pkg/syncer/types"
	"github.com/loft-sh/vcluster/pkg/util/loghelper"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	"gotest.tools/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var tenantNodeSelector = map[string]string{"pool": "tenant"}

// recordingTranslator swaps in a recorder the test can read: the fake manager drains its own.
type recordingTranslator struct {
	syncertypes.GenericTranslator
	recorder events.EventRecorder
}

func (r recordingTranslator) EventRecorder() events.EventRecorder { return r.recorder }

// startNodeSelectorSyncer starts a pod syncer with sync.fromHost.nodes.selector.labels set to
// tenantNodeSelector. configure may change the register context before the syncer starts.
func startNodeSelectorSyncer(t *testing.T, configure func(*synccontext.RegisterContext), virtualState ...runtime.Object) (*synccontext.SyncContext, *podSyncer, *testingutil.FakeIndexClient) {
	t.Helper()

	previousTranslator, previousName, previousServices := translate.Default, translate.VClusterName, specialservices.Default
	t.Cleanup(func() {
		translate.Default, translate.VClusterName, specialservices.Default = previousTranslator, previousName, previousServices
	})
	translate.Default = translate.NewSingleNamespaceTranslator(testingutil.DefaultTestTargetNamespace)
	translate.VClusterName = testingutil.DefaultTestVClusterName
	specialservices.Default = specialservices.NewDefaultServiceSyncer()
	dnsService := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: translate.Default.HostName(nil, "kube-dns", "kube-system").Name, Namespace: testingutil.DefaultTestTargetNamespace},
		Spec:       corev1.ServiceSpec{ClusterIP: "2.2.2.2"},
	}

	test := syncertesting.SyncTest{
		InitialVirtualState:   append([]runtime.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "test"}}}, virtualState...),
		InitialPhysicalState:  []runtime.Object{pVclusterService.DeepCopy(), dnsService},
		ExpectedPhysicalState: map[schema.GroupVersionKind][]runtime.Object{},
	}
	pClient, vClient, vConfig := test.Setup()
	registerContext := syncertesting.NewFakeRegisterContext(vConfig, pClient, vClient)
	registerContext.Config.Networking.Advanced.ProxyKubelets.ByIP = false
	registerContext.Config.Sync.FromHost.Nodes.Enabled = true
	registerContext.Config.Sync.FromHost.Nodes.Selector.Labels = maps.Clone(tenantNodeSelector)
	if configure != nil {
		configure(registerContext)
	}

	syncCtx, syncer := syncertesting.FakeStartSyncer(t, registerContext, New)
	return syncCtx, syncer.(*podSyncer), pClient
}

func hostPodsByVirtualName(t *testing.T, pClient *testingutil.FakeIndexClient) map[string]corev1.Pod {
	t.Helper()

	hostPods := &corev1.PodList{}
	assert.NilError(t, pClient.List(context.Background(), hostPods, client.InNamespace(translate.Default.HostNamespace(nil, "test"))))
	byVirtualName := map[string]corev1.Pod{}
	for _, pPod := range hostPods.Items {
		byVirtualName[pPod.Annotations[translate.NameAnnotation]] = pPod
	}
	return byVirtualName
}

func testPod(name, nodeName string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "test"},
		Spec:       corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{Name: "c", Image: "busybox"}}},
	}
}

func TestSyncToHostNodeSelectorWithNodeName(t *testing.T) {
	vNode := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "infra-1", Labels: map[string]string{"pool": "infra"}}}
	pinned := testPod("pinned", "infra-1")
	unpinned := testPod("unpinned", "")

	syncCtx, syncer, pClient := startNodeSelectorSyncer(t, nil, vNode, pinned, unpinned)
	for _, vPod := range []*corev1.Pod{pinned, unpinned} {
		_, err := syncer.SyncToHost(syncCtx, synccontext.NewSyncToHostEvent(vPod.DeepCopy()))
		assert.NilError(t, err)
	}

	byVirtualName := hostPodsByVirtualName(t, pClient)
	assert.Equal(t, byVirtualName["unpinned"].Spec.NodeName, "")
	assert.Equal(t, byVirtualName["unpinned"].Spec.NodeSelector["pool"], "tenant")
	assert.Equal(t, byVirtualName["pinned"].Spec.NodeName, "infra-1")
	assert.Equal(t, byVirtualName["pinned"].Spec.NodeSelector["pool"], "tenant")
}

func TestSyncToHostNodeSelectorMissingVirtualNode(t *testing.T) {
	missing := testPod("missing-node", "does-not-exist")

	syncCtx, syncer, pClient := startNodeSelectorSyncer(t, nil, missing)
	recorder := events.NewFakeRecorder(10)
	syncer.GenericTranslator = recordingTranslator{GenericTranslator: syncer.GenericTranslator, recorder: recorder}

	result, err := syncer.SyncToHost(syncCtx, synccontext.NewSyncToHostEvent(missing.DeepCopy()))
	assert.NilError(t, err)
	assert.Equal(t, result.RequeueAfter, 15*time.Second)

	_, found := hostPodsByVirtualName(t, pClient)["missing-node"]
	assert.Assert(t, !found, "no host pod may be created for a pod pinned to a node missing from the virtual cluster")

	select {
	case event := <-recorder.Events:
		assert.Equal(t, event, "Warning SyncWarning Given nodeName does-not-exist does not exist in virtual cluster")
	default:
		t.Fatal("expected a SyncWarning event")
	}
}

func TestSyncToHostNodeSelectorWithVirtualScheduler(t *testing.T) {
	vNode := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "tenant-1", Labels: maps.Clone(tenantNodeSelector)}}
	scheduled := testPod("scheduled", "tenant-1")

	syncCtx, syncer, pClient := startNodeSelectorSyncer(t, func(ctx *synccontext.RegisterContext) {
		ctx.Config.ControlPlane.Distro.K8S.Scheduler.Enabled = true
	}, vNode, scheduled)

	_, err := syncer.SyncToHost(syncCtx, synccontext.NewSyncToHostEvent(scheduled.DeepCopy()))
	assert.NilError(t, err)

	hostPod, found := hostPodsByVirtualName(t, pClient)["scheduled"]
	assert.Assert(t, found, "the pod bound by the virtual scheduler must be synced to the host")
	assert.Equal(t, hostPod.Spec.NodeName, "tenant-1")
	assert.DeepEqual(t, hostPod.Spec.NodeSelector, tenantNodeSelector)
}

func TestEnsureNodeWarnsAboutHostPodOutsideNodeSelector(t *testing.T) {
	const outsideSelectorEvent = "Warning SyncWarning Host pod runs on node node-1, which does not match sync.fromHost.nodes.selector.labels; delete the pod to reschedule it"

	for _, tc := range []struct {
		name            string
		nodeLabels      map[string]string
		podNodeSelector map[string]string
		// inVirtualCluster syncs node-1 into the virtual cluster with selector.all, and the virtual
		// pod is already bound to it
		inVirtualCluster bool
		wantRequeue      bool
		wantEvent        string
	}{
		{
			name:        "host node outside the selector, missing from the virtual cluster",
			nodeLabels:  map[string]string{"pool": "infra"},
			wantRequeue: true,
			wantEvent:   outsideSelectorEvent,
		},
		{
			name:             "host node outside the selector, synced with selector.all",
			nodeLabels:       map[string]string{"pool": "infra"},
			inVirtualCluster: true,
			wantEvent:        outsideSelectorEvent,
		},
		{
			// the node matches but is not synced yet: the node syncer will add it, nothing to report
			name:        "host node inside the selector",
			nodeLabels:  maps.Clone(tenantNodeSelector),
			wantRequeue: true,
		},
		{
			// created after the fix: the kubelet already enforces the selector, nothing to report
			name:             "host pod already carries the selector",
			nodeLabels:       map[string]string{"pool": "infra"},
			podNodeSelector:  maps.Clone(tenantNodeSelector),
			inVirtualCluster: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vPod := testPod("legacy", "")
			virtualState := []runtime.Object{vPod}
			if tc.inVirtualCluster {
				vPod.Spec.NodeName = "node-1"
				virtualState = append(virtualState, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1", Labels: tc.nodeLabels}})
			}

			syncCtx, syncer, pClient := startNodeSelectorSyncer(t, func(ctx *synccontext.RegisterContext) {
				ctx.Config.Sync.FromHost.Nodes.Selector.All = tc.inVirtualCluster
			}, virtualState...)
			recorder := events.NewFakeRecorder(10)
			syncer.GenericTranslator = recordingTranslator{GenericTranslator: syncer.GenericTranslator, recorder: recorder}
			assert.NilError(t, pClient.Create(context.Background(), &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1", Labels: tc.nodeLabels}}))

			var logLines []string
			syncCtx.Log = loghelper.NewFromExisting(funcr.New(func(_, args string) {
				logLines = append(logLines, args)
			}, funcr.Options{}), "test")

			pPod := testPod("legacy-host", "node-1")
			// a host namespace distinct from the virtual one, so the log must name each pod's own namespace
			pPod.Namespace = "vcluster-host"
			pPod.Spec.NodeSelector = tc.podNodeSelector

			requeue, err := syncer.ensureNode(syncCtx, pPod, vPod.DeepCopy())
			assert.NilError(t, err)
			assert.Equal(t, requeue, tc.wantRequeue)

			wantLog := fmt.Sprintf("Warning: host pod %s/%s (virtual pod %s/%s) runs on node node-1, which does not match sync.fromHost.nodes.selector.labels", pPod.Namespace, pPod.Name, vPod.Namespace, vPod.Name)
			loggedWarning := slices.ContainsFunc(logLines, func(line string) bool { return strings.Contains(line, wantLog) })
			assert.Equal(t, loggedWarning, tc.wantEvent != "", "syncer log lines: %v", logLines)

			select {
			case event := <-recorder.Events:
				assert.Equal(t, event, tc.wantEvent)
			default:
				assert.Equal(t, "", tc.wantEvent, "expected a SyncWarning event")
			}
		})
	}
}
