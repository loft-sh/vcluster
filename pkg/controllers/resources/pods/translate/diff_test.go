package translate

import (
	"testing"

	satoken "github.com/loft-sh/vcluster/pkg/controllers/resources/pods/token"
	"github.com/loft-sh/vcluster/pkg/scheme"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	generictesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
	"github.com/loft-sh/vcluster/pkg/util/loghelper"
	testingutil "github.com/loft-sh/vcluster/pkg/util/testing"
	"gotest.tools/v3/assert"
	"gotest.tools/v3/assert/cmp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilversion "k8s.io/apimachinery/pkg/util/version"
)

// TestDiffTolerationSync verifies toleration reconciliation in calcSpecDiff, which runs
// unconditionally on every reconcile. The algorithm: (1) start with virtual pod's tolerations,
// (2) carry forward any host tolerations not already present (full-equality check), (3) append
// each enforced toleration if not already present — ensuring enforced tolerations are always
// in the final set without introducing duplicates.
func TestDiffTolerationSync(t *testing.T) {
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)

	imageTranslator, err := NewImageTranslator(map[string]string{})
	assert.NilError(t, err)

	enforcedToleration := corev1.Toleration{Key: "vcluster-enforced", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute}

	tr := &translator{
		vClient:             vClient,
		imageTranslator:     imageTranslator,
		log:                 loghelper.New("diff-test"),
		enforcedTolerations: []corev1.Toleration{enforcedToleration},
	}

	registerCtx := generictesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient)
	syncCtx := registerCtx.ToSyncContext("test")

	// Create the namespace in the virtual cluster (required by Diff's namespace label sync)
	vNamespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "testns"},
	}
	assert.NilError(t, vClient.Create(syncCtx.Context, vNamespace))

	initialToleration := corev1.Toleration{Key: "initial", Operator: corev1.TolerationOpEqual, Value: "v1", Effect: corev1.TaintEffectNoSchedule}
	newToleration := corev1.Toleration{Key: "new-key", Operator: corev1.TolerationOpExists}
	admissionToleration := corev1.Toleration{Key: "admission-injected", Operator: corev1.TolerationOpExists}
	lateToleration := corev1.Toleration{Key: "late-webhook", Operator: corev1.TolerationOpExists}

	tests := []struct {
		name                string
		virtualOldTols      []corev1.Toleration
		virtualNewTols      []corev1.Toleration
		hostTols            []corev1.Toleration // live host tolerations (event.Host); also seeds pOld
		hostLiveTols        []corev1.Toleration // overrides pNew only for race-condition scenarios
		expectedHostNewTols []corev1.Toleration
	}{
		{
			name:                "add toleration: new virtual toleration propagated and enforced toleration applied",
			virtualOldTols:      []corev1.Toleration{initialToleration},
			virtualNewTols:      []corev1.Toleration{initialToleration, newToleration},
			hostTols:            []corev1.Toleration{initialToleration, enforcedToleration},
			expectedHostNewTols: []corev1.Toleration{initialToleration, newToleration, enforcedToleration},
		},
		{
			name:           "remove toleration: virtual toleration removed but preserved on host (additive-only constraint)",
			virtualOldTols: []corev1.Toleration{initialToleration, newToleration},
			virtualNewTols: []corev1.Toleration{initialToleration},
			hostTols:       []corev1.Toleration{initialToleration, newToleration, enforcedToleration},
			// newToleration stays: Kubernetes additive-only constraint prevents removal from a scheduled pod
			expectedHostNewTols: []corev1.Toleration{initialToleration, newToleration, enforcedToleration},
		},
		{
			name:                "enforced toleration re-applied even if missing from physical pod",
			virtualOldTols:      []corev1.Toleration{initialToleration},
			virtualNewTols:      []corev1.Toleration{initialToleration, newToleration},
			hostTols:            []corev1.Toleration{initialToleration}, // enforced toleration somehow missing
			expectedHostNewTols: []corev1.Toleration{initialToleration, newToleration, enforcedToleration},
		},
		{
			name:           "admission webhook toleration preserved when virtual tolerations change",
			virtualOldTols: []corev1.Toleration{initialToleration},
			virtualNewTols: []corev1.Toleration{initialToleration, newToleration},
			hostTols:       []corev1.Toleration{initialToleration, enforcedToleration, admissionToleration},
			// admissionToleration must be kept: it was added by a host admission webhook, not by the
			// virtual pod or vcluster config; removing it would be rejected by the Kubernetes API server
			expectedHostNewTols: []corev1.Toleration{initialToleration, newToleration, enforcedToleration, admissionToleration},
		},
		{
			name:                "drift recovery: enforced toleration missing from host is re-added even when virtual tolerations unchanged",
			virtualOldTols:      []corev1.Toleration{initialToleration},
			virtualNewTols:      []corev1.Toleration{initialToleration}, // VirtualOld == Virtual (synthesized after restart)
			hostTols:            []corev1.Toleration{initialToleration}, // enforced toleration missing due to drift
			expectedHostNewTols: []corev1.Toleration{initialToleration, enforcedToleration},
		},
		{
			name:                "drift recovery: virtual toleration missing from host is re-added even when virtual tolerations unchanged",
			virtualOldTols:      []corev1.Toleration{initialToleration, newToleration},
			virtualNewTols:      []corev1.Toleration{initialToleration, newToleration},      // VirtualOld == Virtual (synthesized after restart)
			hostTols:            []corev1.Toleration{initialToleration, enforcedToleration}, // newToleration missing from host
			expectedHostNewTols: []corev1.Toleration{initialToleration, newToleration, enforcedToleration},
		},
		{
			name:           "race: toleration added to host after HostOld snapshot is preserved",
			virtualOldTols: []corev1.Toleration{initialToleration},
			virtualNewTols: []corev1.Toleration{initialToleration, newToleration},
			hostTols:       []corev1.Toleration{initialToleration, enforcedToleration},
			// lateToleration was added by a webhook after the HostOld snapshot was taken
			hostLiveTols: []corev1.Toleration{initialToleration, enforcedToleration, lateToleration},
			// lateToleration must survive: it's in event.Host but not event.HostOld
			expectedHostNewTols: []corev1.Toleration{initialToleration, newToleration, enforcedToleration, lateToleration},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vOld := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"},
				Spec:       corev1.PodSpec{Tolerations: tc.virtualOldTols},
			}
			vNew := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"},
				Spec:       corev1.PodSpec{Tolerations: tc.virtualNewTols},
			}
			liveTols := tc.hostLiveTols
			if liveTols == nil {
				liveTols = tc.hostTols
			}
			pOld := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test"},
				Spec:       corev1.PodSpec{Tolerations: tc.hostTols},
			}
			pNew := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test"},
				Spec:       corev1.PodSpec{Tolerations: liveTols},
			}

			event := synccontext.NewSyncEventWithOld(pOld, pNew, vOld, vNew)
			assert.NilError(t, tr.Diff(syncCtx, event))

			assert.Assert(t, cmp.DeepEqual(pNew.Spec.Tolerations, tc.expectedHostNewTols),
				"test case %q: unexpected host tolerations after Diff", tc.name)
		})
	}
}

func TestDiffSchedulingGateSync(t *testing.T) {
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)

	imageTranslator, err := NewImageTranslator(map[string]string{})
	assert.NilError(t, err)

	tr := &translator{
		vClient:         vClient,
		imageTranslator: imageTranslator,
		log:             loghelper.New("diff-test"),
	}

	registerCtx := generictesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient)
	syncCtx := registerCtx.ToSyncContext("test")
	vNamespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "testns"}}
	assert.NilError(t, vClient.Create(syncCtx.Context, vNamespace))

	virtualGate := corev1.PodSchedulingGate{Name: "virtual.example.com/gate"}
	externalGate := corev1.PodSchedulingGate{Name: "kueue.x-k8s.io/admission"}

	tests := []struct {
		name                      string
		virtualOldGates           []corev1.PodSchedulingGate
		virtualNewGates           []corev1.PodSchedulingGate
		hostGates                 []corev1.PodSchedulingGate
		hostLiveGates             []corev1.PodSchedulingGate
		hostAnnotations           map[string]string
		expectedHostGates         []corev1.PodSchedulingGate
		expectedHostAnnotationVal string
	}{
		{
			name:                      "preserves an externally injected host gate",
			virtualOldGates:           nil,
			virtualNewGates:           nil,
			hostGates:                 []corev1.PodSchedulingGate{externalGate},
			expectedHostGates:         []corev1.PodSchedulingGate{externalGate},
			expectedHostAnnotationVal: "",
		},
		{
			name:                      "does not re-add a virtual gate missing from the host",
			virtualOldGates:           nil,
			virtualNewGates:           []corev1.PodSchedulingGate{virtualGate},
			hostGates:                 []corev1.PodSchedulingGate{externalGate},
			expectedHostGates:         []corev1.PodSchedulingGate{externalGate},
			expectedHostAnnotationVal: "",
		},
		{
			name:                      "removes a gate explicitly removed from the virtual pod",
			virtualOldGates:           []corev1.PodSchedulingGate{virtualGate},
			virtualNewGates:           nil,
			hostGates:                 []corev1.PodSchedulingGate{virtualGate, externalGate},
			expectedHostGates:         []corev1.PodSchedulingGate{externalGate},
			expectedHostAnnotationVal: "",
		},
		{
			name:            "does not restore an external gate removed since the old host snapshot",
			virtualOldGates: []corev1.PodSchedulingGate{virtualGate},
			virtualNewGates: []corev1.PodSchedulingGate{virtualGate},
			hostGates:       []corev1.PodSchedulingGate{virtualGate, externalGate},
			hostLiveGates:   []corev1.PodSchedulingGate{virtualGate},
			expectedHostGates: []corev1.PodSchedulingGate{
				virtualGate,
			},
			expectedHostAnnotationVal: `["virtual.example.com/gate"]`,
		},
		{
			name:                      "treats all host gates as external when VirtualOld gates are empty and no annotation",
			virtualOldGates:           nil,
			virtualNewGates:           nil,
			hostGates:                 []corev1.PodSchedulingGate{externalGate},
			expectedHostGates:         []corev1.PodSchedulingGate{externalGate},
			expectedHostAnnotationVal: "",
		},
		{
			name:                      "after restart annotation allows removal of a previously vCluster-managed gate",
			virtualOldGates:           nil,
			virtualNewGates:           nil,
			hostGates:                 []corev1.PodSchedulingGate{virtualGate, externalGate},
			hostAnnotations:           map[string]string{ManagedSchedulingGatesAnnotation: `["virtual.example.com/gate"]`},
			expectedHostGates:         []corev1.PodSchedulingGate{externalGate},
			expectedHostAnnotationVal: "",
		},
		{
			name:                      "after restart live virtual gates take priority over the annotation",
			virtualOldGates:           nil,
			virtualNewGates:           []corev1.PodSchedulingGate{virtualGate},
			hostGates:                 []corev1.PodSchedulingGate{virtualGate, externalGate},
			hostAnnotations:           map[string]string{ManagedSchedulingGatesAnnotation: `["virtual.example.com/gate"]`},
			expectedHostGates:         []corev1.PodSchedulingGate{virtualGate, externalGate},
			expectedHostAnnotationVal: `["virtual.example.com/gate"]`,
		},
		{
			name:                      "after restart an invalid annotation treats all host gates as external",
			virtualOldGates:           nil,
			virtualNewGates:           nil,
			hostGates:                 []corev1.PodSchedulingGate{virtualGate, externalGate},
			hostAnnotations:           map[string]string{ManagedSchedulingGatesAnnotation: "not-valid-json"},
			expectedHostGates:         []corev1.PodSchedulingGate{virtualGate, externalGate},
			expectedHostAnnotationVal: "",
		},
		{
			name:                      "after restart an annotation gate absent on the host is ignored",
			virtualOldGates:           nil,
			virtualNewGates:           nil,
			hostGates:                 []corev1.PodSchedulingGate{externalGate},
			hostAnnotations:           map[string]string{ManagedSchedulingGatesAnnotation: `["virtual.example.com/gate"]`},
			expectedHostGates:         []corev1.PodSchedulingGate{externalGate},
			expectedHostAnnotationVal: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vOld := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"},
				Spec:       corev1.PodSpec{SchedulingGates: tc.virtualOldGates},
			}
			vNew := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"},
				Spec:       corev1.PodSpec{SchedulingGates: tc.virtualNewGates},
			}
			liveGates := tc.hostLiveGates
			if liveGates == nil {
				liveGates = tc.hostGates
			}
			pOld := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test"},
				Spec:       corev1.PodSpec{SchedulingGates: tc.hostGates},
			}
			pNew := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:        "testpod-x-testns",
					Namespace:   "test",
					Annotations: tc.hostAnnotations,
				},
				Spec: corev1.PodSpec{SchedulingGates: liveGates},
			}

			event := synccontext.NewSyncEventWithOld(pOld, pNew, vOld, vNew)
			assert.NilError(t, tr.Diff(syncCtx, event))
			assert.Assert(t, cmp.DeepEqual(pNew.Spec.SchedulingGates, tc.expectedHostGates),
				"test case %q: unexpected host scheduling gates after Diff", tc.name)

			actualAnnVal := pNew.Annotations[ManagedSchedulingGatesAnnotation]
			assert.Equal(t, actualAnnVal, tc.expectedHostAnnotationVal,
				"test case %q: unexpected ManagedSchedulingGatesAnnotation value", tc.name)
		})
	}
}

func TestConditionsCopyBidirectionalObservedGeneration(t *testing.T) {
	v131 := utilversion.MustParseSemantic("1.31.0")
	v133 := utilversion.MustParseSemantic("1.33.0")
	v134 := utilversion.MustParseSemantic("1.34.0")

	ready := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue}
	readyGen1 := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue, ObservedGeneration: 1}
	notReady := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionFalse}

	tests := []struct {
		name           string
		version        *utilversion.Version
		virtualOld     []corev1.PodCondition
		virtual        []corev1.PodCondition
		hostOld        []corev1.PodCondition
		host           []corev1.PodCondition
		wantNewVirtual []corev1.PodCondition
		wantNewHost    []corev1.PodCondition
	}{
		{
			// Object cache stored {ObservedGeneration:1} (what was sent); informer returned
			// {ObservedGeneration:0} (what the v1.31 apiserver stored). The delta must not be
			// treated as a virtual change.
			name:           "v1.31: cache/informer divergence (only observedGeneration), no false trigger",
			version:        v131,
			virtualOld:     []corev1.PodCondition{readyGen1},
			virtual:        []corev1.PodCondition{ready},
			hostOld:        []corev1.PodCondition{readyGen1},
			host:           []corev1.PodCondition{readyGen1},
			wantNewVirtual: []corev1.PodCondition{ready},
			wantNewHost:    []corev1.PodCondition{readyGen1},
		},
		{
			// A real condition status change must still propagate to the host even on v1.31.
			name:           "v1.31: actual condition status change, propagated to host",
			version:        v131,
			virtualOld:     []corev1.PodCondition{ready},
			virtual:        []corev1.PodCondition{notReady},
			hostOld:        []corev1.PodCondition{ready},
			host:           []corev1.PodCondition{ready},
			wantNewVirtual: []corev1.PodCondition{notReady},
			wantNewHost:    []corev1.PodCondition{notReady},
		},
		{
			// Host kubelet sets ObservedGeneration=1 on the host condition. After stripping,
			// hostOld and host are identical, so propagation to virtual is skipped.
			name:           "v1.31: host gets observedGeneration from kubelet, not propagated to virtual",
			version:        v131,
			virtualOld:     []corev1.PodCondition{ready},
			virtual:        []corev1.PodCondition{ready},
			hostOld:        []corev1.PodCondition{ready},
			host:           []corev1.PodCondition{readyGen1},
			wantNewVirtual: []corev1.PodCondition{ready},
			wantNewHost:    []corev1.PodCondition{readyGen1},
		},
		{
			// v1.33 (one of the versions reported in issue 3578): the gate is alpha and off, so
			// the apiserver still strips the field. The divergence must not be treated as a change.
			name:           "v1.33: gate alpha/off, divergence still suppressed",
			version:        v133,
			virtualOld:     []corev1.PodCondition{readyGen1},
			virtual:        []corev1.PodCondition{ready},
			hostOld:        []corev1.PodCondition{readyGen1},
			host:           []corev1.PodCondition{readyGen1},
			wantNewVirtual: []corev1.PodCondition{ready},
			wantNewHost:    []corev1.PodCondition{readyGen1},
		},
		{
			// From v1.34 the gate is beta/on, so the apiserver preserves the field. A change to
			// ObservedGeneration is then a genuine mutation and must be treated as a real change.
			name:           "v1.34: gate beta/on, observedGeneration change treated as real change",
			version:        v134,
			virtualOld:     []corev1.PodCondition{readyGen1},
			virtual:        []corev1.PodCondition{ready},
			hostOld:        []corev1.PodCondition{readyGen1},
			host:           []corev1.PodCondition{readyGen1},
			wantNewVirtual: []corev1.PodCondition{ready},
			wantNewHost:    []corev1.PodCondition{ready},
		},
		{
			// Version not yet discovered (startup): the strip path is not taken, so with the same
			// inputs as the v1.33 case the observedGeneration delta is treated as a real change
			// (wantNewHost is ready, not readyGen1).
			name:           "nil version: defaults to preserve, not the strip path",
			version:        nil,
			virtualOld:     []corev1.PodCondition{readyGen1},
			virtual:        []corev1.PodCondition{ready},
			hostOld:        []corev1.PodCondition{readyGen1},
			host:           []corev1.PodCondition{readyGen1},
			wantNewVirtual: []corev1.PodCondition{ready},
			wantNewHost:    []corev1.PodCondition{ready},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := &translator{virtualClusterVersion: tc.version}
			newVirtual, newHost := tr.conditionsCopyBidirectional(tc.virtualOld, tc.virtual, tc.hostOld, tc.host)
			assert.Assert(t, cmp.DeepEqual(newVirtual, tc.wantNewVirtual), "virtual conditions mismatch")
			assert.Assert(t, cmp.DeepEqual(newHost, tc.wantNewHost), "host conditions mismatch")
		})
	}
}

func TestDiffPodStatusObservedGeneration(t *testing.T) {
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)

	imageTranslator, err := NewImageTranslator(map[string]string{})
	assert.NilError(t, err)

	registerCtx := generictesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient)
	syncCtx := registerCtx.ToSyncContext("test")

	assert.NilError(t, vClient.Create(syncCtx.Context, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "testns"},
	}))

	tests := []struct {
		name                   string
		version                *utilversion.Version
		hostObservedGeneration int64
		wantVirtualObservedGen int64
	}{
		{
			name:                   "v1.33: host ObservedGeneration NOT copied to virtual (apiserver strips it, reported version)",
			version:                utilversion.MustParseSemantic("1.33.0"),
			hostObservedGeneration: 3,
			wantVirtualObservedGen: 0,
		},
		{
			name:                   "v1.34: host ObservedGeneration copied to virtual (apiserver preserves it)",
			version:                utilversion.MustParseSemantic("1.34.0"),
			hostObservedGeneration: 3,
			wantVirtualObservedGen: 3,
		},
		{
			// Version not yet discovered (startup): the guard returns false, so the host value
			// is copied (same as >= 1.34).
			name:                   "nil version: host ObservedGeneration copied (unknown version defaults to preserve)",
			version:                nil,
			hostObservedGeneration: 3,
			wantVirtualObservedGen: 3,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := &translator{
				vClient:               vClient,
				imageTranslator:       imageTranslator,
				log:                   loghelper.New("diff-test"),
				virtualClusterVersion: tc.version,
			}

			vOld := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"}}
			vNew := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"}}
			vNew.Status.ObservedGeneration = 0

			// The host kubelet sets ObservedGeneration on both the pod status and the condition.
			pOld := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test"}}
			pNew := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test"}}
			pNew.Status.ObservedGeneration = tc.hostObservedGeneration
			pNew.Status.Conditions = []corev1.PodCondition{{
				Type:               corev1.PodReady,
				Status:             corev1.ConditionTrue,
				ObservedGeneration: tc.hostObservedGeneration,
			}}

			event := synccontext.NewSyncEventWithOld(pOld, pNew, vOld, vNew)
			assert.NilError(t, tr.Diff(syncCtx, event))

			assert.Equal(t, tc.wantVirtualObservedGen, event.Virtual.Status.ObservedGeneration,
				"test case %q: unexpected virtual pod ObservedGeneration after Diff", tc.name)

			assert.Assert(t, len(event.Virtual.Status.Conditions) == 1,
				"test case %q: expected one virtual condition", tc.name)
			assert.Equal(t, tc.wantVirtualObservedGen, event.Virtual.Status.Conditions[0].ObservedGeneration,
				"test case %q: unexpected virtual condition ObservedGeneration after Diff", tc.name)
		})
	}
}

// TestDiffConditionsCacheInformerDivergence covers issue 3578: the syncer wrote a condition
// with ObservedGeneration 1, but an older virtual apiserver dropped the field and stored 0.
// When Diff reads that back, it must see no change.
func TestDiffConditionsCacheInformerDivergence(t *testing.T) {
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)

	imageTranslator, err := NewImageTranslator(map[string]string{})
	assert.NilError(t, err)

	registerCtx := generictesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient)
	syncCtx := registerCtx.ToSyncContext("test")

	assert.NilError(t, vClient.Create(syncCtx.Context, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "testns"},
	}))

	ready := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue}
	readyGen1 := corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue, ObservedGeneration: 1}

	tests := []struct {
		name               string
		version            *utilversion.Version
		wantHostConditions []corev1.PodCondition
	}{
		{
			// The virtual apiserver strips ObservedGeneration, so the divergence is an echo of
			// our own write and must not overwrite the host condition's kubelet-set value.
			name:               "v1.33: stripped echo is no change, host condition keeps ObservedGeneration",
			version:            utilversion.MustParseSemantic("1.33.0"),
			wantHostConditions: []corev1.PodCondition{readyGen1},
		},
		{
			// The virtual apiserver preserves ObservedGeneration, so the same divergence is a
			// genuine virtual change and wins over the host condition.
			name:               "v1.34: divergence is a real change, virtual condition wins on host",
			version:            utilversion.MustParseSemantic("1.34.0"),
			wantHostConditions: []corev1.PodCondition{ready},
		},
		{
			// Version not yet discovered (startup): defaults to the preserve path, same as 1.34.
			name:               "nil version: divergence treated as a real change",
			version:            nil,
			wantHostConditions: []corev1.PodCondition{ready},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := &translator{
				vClient:               vClient,
				imageTranslator:       imageTranslator,
				log:                   loghelper.New("diff-test"),
				virtualClusterVersion: tc.version,
			}

			// cache: what the syncer sent; informer: what the virtual apiserver stored
			vOld := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"}}
			vOld.Status.Conditions = []corev1.PodCondition{readyGen1}
			vNew := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"}}
			vNew.Status.Conditions = []corev1.PodCondition{ready}

			// the host condition carries the kubelet-set ObservedGeneration and did not change
			pOld := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test"}}
			pOld.Status.Conditions = []corev1.PodCondition{readyGen1}
			pNew := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test"}}
			pNew.Status.Conditions = []corev1.PodCondition{readyGen1}

			event := synccontext.NewSyncEventWithOld(pOld, pNew, vOld, vNew)
			assert.NilError(t, tr.Diff(syncCtx, event))

			assert.Assert(t, cmp.DeepEqual(event.Host.Status.Conditions, tc.wantHostConditions),
				"test case %q: unexpected host conditions after Diff", tc.name)
		})
	}
}

func TestDiffQOSClassPreservation(t *testing.T) {
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)

	imageTranslator, err := NewImageTranslator(map[string]string{})
	assert.NilError(t, err)

	tr := &translator{
		vClient:         vClient,
		imageTranslator: imageTranslator,
		log:             loghelper.New("diff-test"),
	}

	registerCtx := generictesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient)
	syncCtx := registerCtx.ToSyncContext("test")

	assert.NilError(t, vClient.Create(syncCtx.Context, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "testns"},
	}))

	vOld := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"}}
	vNew := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns"},
		Status:     corev1.PodStatus{QOSClass: corev1.PodQOSBestEffort},
	}
	pOld := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test"},
		Status:     corev1.PodStatus{QOSClass: corev1.PodQOSBurstable},
	}
	pNew := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test"},
		Status:     corev1.PodStatus{QOSClass: corev1.PodQOSBurstable},
	}

	event := synccontext.NewSyncEventWithOld(pOld, pNew, vOld, vNew)
	assert.NilError(t, tr.Diff(syncCtx, event))

	assert.Equal(t, corev1.PodQOSBestEffort, event.Virtual.Status.QOSClass,
		"virtual pod QOS class must be preserved after Diff (not overwritten from host)")
	assert.Equal(t, corev1.PodQOSBurstable, event.Host.Status.QOSClass,
		"host pod QOS class must not be overwritten by virtual QOS class")
}

func TestDesiredVirtualStatus(t *testing.T) {
	hostStatus := corev1.PodStatus{
		Phase:              corev1.PodRunning,
		QOSClass:           corev1.PodQOSBurstable,
		ObservedGeneration: 5,
		Conditions: []corev1.PodCondition{{
			Type:               corev1.PodReady,
			Status:             corev1.ConditionTrue,
			ObservedGeneration: 5,
		}},
	}
	virtualStatus := corev1.PodStatus{
		Phase:              corev1.PodPending,
		QOSClass:           corev1.PodQOSGuaranteed,
		ObservedGeneration: 2,
	}

	tests := []struct {
		name                     string
		version                  *utilversion.Version
		wantObservedGeneration   int64
		wantConditionObservedGen int64
	}{
		{
			name:                     "v1.33: virtual apiserver strips ObservedGeneration, keep the virtual values",
			version:                  utilversion.MustParseSemantic("1.33.0"),
			wantObservedGeneration:   2,
			wantConditionObservedGen: 0,
		},
		{
			name:                     "v1.34: virtual apiserver persists ObservedGeneration, take the host values",
			version:                  utilversion.MustParseSemantic("1.34.0"),
			wantObservedGeneration:   5,
			wantConditionObservedGen: 5,
		},
		{
			name:                     "nil version: unknown version defaults to taking the host values",
			version:                  nil,
			wantObservedGeneration:   5,
			wantConditionObservedGen: 5,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tr := &translator{virtualClusterVersion: tc.version}

			desired := tr.DesiredVirtualStatus(*hostStatus.DeepCopy(), *virtualStatus.DeepCopy())

			// host status is adopted
			assert.Equal(t, corev1.PodRunning, desired.Phase)
			assert.Assert(t, len(desired.Conditions) == 1)
			assert.Equal(t, corev1.PodReady, desired.Conditions[0].Type)

			// the virtual QOS class is always kept, it is immutable on the virtual pod
			assert.Equal(t, corev1.PodQOSGuaranteed, desired.QOSClass)

			assert.Equal(t, tc.wantObservedGeneration, desired.ObservedGeneration)
			assert.Equal(t, tc.wantConditionObservedGen, desired.Conditions[0].ObservedGeneration)
		})
	}
}

func TestDesiredVirtualStatusDoesNotMutateInputs(t *testing.T) {
	tr := &translator{virtualClusterVersion: utilversion.MustParseSemantic("1.33.0")}

	hostStatus := corev1.PodStatus{
		QOSClass:           corev1.PodQOSBurstable,
		ObservedGeneration: 5,
		Conditions: []corev1.PodCondition{{
			Type:               corev1.PodReady,
			ObservedGeneration: 5,
		}},
	}
	virtualStatus := corev1.PodStatus{QOSClass: corev1.PodQOSGuaranteed, ObservedGeneration: 2}

	desired := tr.DesiredVirtualStatus(hostStatus, virtualStatus)
	desired.Conditions[0].Status = corev1.ConditionFalse

	assert.Equal(t, corev1.PodQOSBurstable, hostStatus.QOSClass)
	assert.Equal(t, int64(5), hostStatus.ObservedGeneration)
	assert.Equal(t, int64(5), hostStatus.Conditions[0].ObservedGeneration)
	assert.Equal(t, corev1.ConditionStatus(""), hostStatus.Conditions[0].Status)
	assert.Equal(t, int64(2), virtualStatus.ObservedGeneration)
}

// TestDiffKeepsRefreshedTokenAnnotation makes sure that a token annotation that
// the token refresher changed on the host pod stays on the host pod and does
// not go to the virtual pod.
func TestDiffKeepsRefreshedTokenAnnotation(t *testing.T) {
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)

	imageTranslator, err := NewImageTranslator(map[string]string{})
	assert.NilError(t, err)

	tr := &translator{
		vClient:         vClient,
		imageTranslator: imageTranslator,
		log:             loghelper.New("diff-test"),
	}

	registerCtx := generictesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient)
	syncCtx := registerCtx.ToSyncContext("test")
	assert.NilError(t, vClient.Create(syncCtx.Context, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "testns"}}))

	tokenAnnotation := ServiceAccountTokenAnnotation + "abcdefgh"
	hostPod := func(token string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "testpod-x-testns",
				Namespace:   "test",
				Annotations: map[string]string{tokenAnnotation: token, "team": "a"},
			},
			Spec: corev1.PodSpec{
				Volumes: []corev1.Volume{{
					Name: "kube-api-access-abcde",
					VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
						Sources: []corev1.VolumeProjection{{DownwardAPI: &corev1.DownwardAPIProjection{
							Items: []corev1.DownwardAPIVolumeFile{{
								Path:     "token",
								FieldRef: &corev1.ObjectFieldSelector{APIVersion: "v1", FieldPath: "metadata.annotations['" + tokenAnnotation + "']"},
							}},
						}}},
					}},
				}},
			},
		}
	}
	virtualPod := func() *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns", Annotations: map[string]string{"team": "a"}},
		}
	}

	pNew := hostPod("new-token")
	vNew := virtualPod()
	event := synccontext.NewSyncEventWithOld(hostPod("old-token"), pNew, virtualPod(), vNew)
	assert.NilError(t, tr.Diff(syncCtx, event))

	assert.Equal(t, pNew.Annotations[tokenAnnotation], "new-token")
	_, found := vNew.Annotations[tokenAnnotation]
	assert.Assert(t, !found, "the token annotation must not go to the virtual pod")
	assert.Equal(t, vNew.Annotations["team"], "a")
}

// TestDiffKeepsTokenSecretUIDAnnotation makes sure that the secret UID that a
// host pod keeps is not synced. A tenant must not set it through the virtual
// pod, and it must not go to the virtual pod.
func TestDiffKeepsTokenSecretUIDAnnotation(t *testing.T) {
	pClient := testingutil.NewFakeClient(scheme.Scheme)
	vClient := testingutil.NewFakeClient(scheme.Scheme)

	imageTranslator, err := NewImageTranslator(map[string]string{})
	assert.NilError(t, err)

	tr := &translator{
		vClient:         vClient,
		imageTranslator: imageTranslator,
		log:             loghelper.New("diff-test"),
	}

	registerCtx := generictesting.NewFakeRegisterContext(testingutil.NewFakeConfig(), pClient, vClient)
	syncCtx := registerCtx.ToSyncContext("test")
	assert.NilError(t, vClient.Create(syncCtx.Context, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "testns"}}))

	hostPod := func(annotations map[string]string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod-x-testns", Namespace: "test", Annotations: annotations}}
	}
	virtualPod := func(annotations map[string]string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "testpod", Namespace: "testns", Annotations: annotations}}
	}

	t.Run("change on the virtual pod", func(t *testing.T) {
		pNew := hostPod(map[string]string{satoken.SecretUIDAnnotation: "secret-uid", "team": "a"})
		vNew := virtualPod(map[string]string{satoken.SecretUIDAnnotation: "uid-from-the-tenant", "team": "b"})
		event := synccontext.NewSyncEventWithOld(hostPod(map[string]string{satoken.SecretUIDAnnotation: "secret-uid", "team": "a"}), pNew, virtualPod(map[string]string{"team": "a"}), vNew)
		assert.NilError(t, tr.Diff(syncCtx, event))

		assert.Equal(t, pNew.Annotations[satoken.SecretUIDAnnotation], "secret-uid")
		assert.Equal(t, pNew.Annotations["team"], "b")
	})

	t.Run("removal from the virtual pod", func(t *testing.T) {
		pNew := hostPod(map[string]string{satoken.SecretUIDAnnotation: "secret-uid", "team": "a"})
		vNew := virtualPod(map[string]string{"team": "b"})
		event := synccontext.NewSyncEventWithOld(hostPod(map[string]string{satoken.SecretUIDAnnotation: "secret-uid", "team": "a"}), pNew, virtualPod(map[string]string{satoken.SecretUIDAnnotation: "uid-from-the-tenant", "team": "a"}), vNew)
		assert.NilError(t, tr.Diff(syncCtx, event))

		assert.Equal(t, pNew.Annotations[satoken.SecretUIDAnnotation], "secret-uid")
		assert.Equal(t, pNew.Annotations["team"], "b")
	})

	t.Run("change on the host pod", func(t *testing.T) {
		pNew := hostPod(map[string]string{satoken.SecretUIDAnnotation: "secret-uid", "team": "b"})
		vNew := virtualPod(map[string]string{"team": "a"})
		event := synccontext.NewSyncEventWithOld(hostPod(map[string]string{"team": "a"}), pNew, virtualPod(map[string]string{"team": "a"}), vNew)
		assert.NilError(t, tr.Diff(syncCtx, event))

		assert.Equal(t, pNew.Annotations[satoken.SecretUIDAnnotation], "secret-uid")
		_, found := vNew.Annotations[satoken.SecretUIDAnnotation]
		assert.Assert(t, !found, "the secret UID must not go to the virtual pod")
		assert.Equal(t, vNew.Annotations["team"], "b")
	})
}
