package blockingcacheclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	admissionregistrationv1ac "k8s.io/client-go/applyconfigurations/admissionregistration/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	testPolicyName   = "vcluster-protected-apiservices"
	testPodNamespace = "default"
	testPodName      = "test-pod"
)

// applyServer stands in for the manager client underneath CacheClient. Apply
// answers with a fixed server response the way controller-runtime does, by
// decoding it into the ApplyConfiguration, and Get serves whatever the test
// says the informer cache currently holds.
type applyServer struct {
	client.Client

	mu       sync.Mutex
	cached   *unstructured.Unstructured
	response *unstructured.Unstructured
	// getErr, when set, is what every Get returns instead of consulting cached.
	getErr error
	// responseNotWrittenBack makes Apply leave the ApplyConfiguration untouched,
	// the way controller-runtime before v0.24 handled typed ApplyConfigurations.
	responseNotWrittenBack bool
}

func (s *applyServer) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.getErr != nil {
		return s.getErr
	}
	if s.cached == nil {
		return kerrors.NewNotFound(schema.GroupResource{Group: "admissionregistration.k8s.io", Resource: "validatingadmissionpolicies"}, key.Name)
	}
	obj.(*unstructured.Unstructured).Object = s.cached.DeepCopy().Object
	return nil
}

func (s *applyServer) Apply(_ context.Context, obj runtime.ApplyConfiguration, _ ...client.ApplyOption) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.responseNotWrittenBack {
		return nil
	}

	body, err := json.Marshal(s.response.Object)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, obj)
}

func (s *applyServer) Status() client.SubResourceWriter {
	return &applyStatusWriter{server: s}
}

func (s *applyServer) setCached(obj *unstructured.Unstructured) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.cached = obj
}

type applyStatusWriter struct {
	client.SubResourceWriter

	server *applyServer
}

func (w *applyStatusWriter) Apply(ctx context.Context, obj runtime.ApplyConfiguration, _ ...client.SubResourceApplyOption) error {
	return w.server.Apply(ctx, obj)
}

func policyObject(uid, resourceVersion string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "admissionregistration.k8s.io/v1",
		"kind":       "ValidatingAdmissionPolicy",
		"metadata": map[string]interface{}{
			"name":            testPolicyName,
			"uid":             uid,
			"resourceVersion": resourceVersion,
		},
	}}
}

func policyApplyConfiguration() *admissionregistrationv1ac.ValidatingAdmissionPolicyApplyConfiguration {
	return admissionregistrationv1ac.ValidatingAdmissionPolicy(testPolicyName).
		WithSpec(admissionregistrationv1ac.ValidatingAdmissionPolicySpec().
			WithFailurePolicy(admissionregistrationv1.Fail))
}

// catchUpAfter makes the fake cache serve obj once delay has passed, standing
// in for the informer receiving the watch event for the write.
func catchUpAfter(server *applyServer, delay time.Duration, obj *unstructured.Unstructured) {
	go func() {
		time.Sleep(delay)
		server.setCached(obj)
	}()
}

func TestApplyNoOpReturnsWithoutWaitingForACacheChange(t *testing.T) {
	// an apply that changes nothing is skipped by the apiserver, which answers
	// with the live object at its current resource version. The cache already
	// holds that version, so there is nothing to wait for.
	server := &applyServer{cached: policyObject("uid-1", "10"), response: policyObject("uid-1", "10")}
	c := &CacheClient{Client: server}

	start := time.Now()
	if err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("no-op apply returned %v, expected nil", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("no-op apply blocked for %s", elapsed)
	}
}

func TestStatusApplyNoOpReturnsWithoutWaitingForACacheChange(t *testing.T) {
	server := &applyServer{cached: policyObject("uid-1", "10"), response: policyObject("uid-1", "10")}
	c := &CacheClient{Client: server}

	start := time.Now()
	if err := c.Status().Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("no-op status apply returned %v, expected nil", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("no-op status apply blocked for %s", elapsed)
	}
}

func TestApplySkipsTheCacheWaitWhenTheResponseIsNotWrittenBack(t *testing.T) {
	// controller-runtime before v0.24 leaves a typed ApplyConfiguration
	// untouched, so the applied object has no resource version to wait for.
	// The cache is behind here, yet waiting could only run into the timeout.
	server := &applyServer{cached: policyObject("uid-1", "10"), responseNotWrittenBack: true}
	c := &CacheClient{Client: server}

	start := time.Now()
	if err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("apply returned %v, expected nil", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("apply blocked for %s although the response was not written back", elapsed)
	}
}

func TestStatusApplySkipsTheCacheWaitWhenTheResponseIsNotWrittenBack(t *testing.T) {
	server := &applyServer{cached: policyObject("uid-1", "10"), responseNotWrittenBack: true}
	c := &CacheClient{Client: server}

	start := time.Now()
	if err := c.Status().Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("status apply returned %v, expected nil", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("status apply blocked for %s although the response was not written back", elapsed)
	}
}

func TestApplyWaitsUntilCacheReachesReturnedResourceVersion(t *testing.T) {
	server := &applyServer{cached: policyObject("uid-1", "10"), response: policyObject("uid-1", "11")}
	c := &CacheClient{Client: server}
	catchUpAfter(server, 150*time.Millisecond, policyObject("uid-1", "11"))

	start := time.Now()
	if err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("apply returned %v, expected nil", err)
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("apply returned after %s without waiting for the cache to catch up", elapsed)
	}
}

func TestApplyComparesResourceVersionsNumerically(t *testing.T) {
	// "999" sorts after "1000" as a string, so a string comparison would let
	// the stale cache entry through
	server := &applyServer{cached: policyObject("uid-1", "999"), response: policyObject("uid-1", "1000")}
	c := &CacheClient{Client: server}
	catchUpAfter(server, 150*time.Millisecond, policyObject("uid-1", "1000"))

	start := time.Now()
	if err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("apply returned %v, expected nil", err)
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("apply returned after %s although the cache was still at an older resource version", elapsed)
	}
}

func TestApplyWaitsForCreatedObjectToAppearInCache(t *testing.T) {
	server := &applyServer{response: policyObject("uid-1", "1")}
	c := &CacheClient{Client: server}
	catchUpAfter(server, 150*time.Millisecond, policyObject("uid-1", "1"))

	start := time.Now()
	if err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("apply returned %v, expected nil", err)
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("apply returned after %s before the created object reached the cache", elapsed)
	}
}

func TestApplyTimesOutWhenCacheNeverCatchesUp(t *testing.T) {
	server := &applyServer{cached: policyObject("uid-1", "10"), response: policyObject("uid-1", "11")}
	c := &CacheClient{Client: server}

	err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("apply returned %v, expected context.DeadlineExceeded", err)
	}
}

func TestApplyReturnsWhenCacheHoldsANewerReplacement(t *testing.T) {
	// another actor deleted and recreated the object after the apply, so the
	// cache holds a different UID at a higher resource version. The cache has
	// moved past the write, so there is nothing left to wait for.
	server := &applyServer{cached: policyObject("uid-replacement", "13"), response: policyObject("uid-1", "11")}
	c := &CacheClient{Client: server}

	start := time.Now()
	if err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("apply returned %v, expected nil", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("apply blocked for %s although the cache already held a newer replacement", elapsed)
	}
}

func TestApplyTimesOutWhileCacheKeepsServingAnOlderIncarnation(t *testing.T) {
	// the apply recreated a deleted object, so the response carries a new UID
	// at a higher resource version while the cache still serves the old one
	server := &applyServer{cached: policyObject("uid-old", "10"), response: policyObject("uid-new", "11")}
	c := &CacheClient{Client: server}

	err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("apply returned %v, expected context.DeadlineExceeded", err)
	}
}

func TestApplyReturnsCacheReadErrorsOtherThanNotFound(t *testing.T) {
	// a read error other than NotFound means the cache cannot answer at all,
	// for example a namespace the manager does not watch, so the poll stops
	// and surfaces it instead of waiting out the timeout
	readErr := errors.New("unable to get: namespace is not watched by the cache")
	server := &applyServer{getErr: readErr, response: policyObject("uid-1", "11")}
	c := &CacheClient{Client: server}

	start := time.Now()
	err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test"))
	if !errors.Is(err, readErr) {
		t.Fatalf("apply returned %v, expected the cache read error", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("apply kept polling for %s after the cache read failed", elapsed)
	}
}

func TestApplyTreatsUnregisteredKindAsObserved(t *testing.T) {
	// the cache cannot track a kind the scheme does not know, so there is
	// nothing to wait for and the apply counts as observed right away
	gvk := schema.GroupVersionKind{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingAdmissionPolicy"}
	server := &applyServer{getErr: runtime.NewNotRegisteredErrForKind("test", gvk), response: policyObject("uid-1", "11")}
	c := &CacheClient{Client: server}

	start := time.Now()
	if err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("apply returned %v, expected nil for an unregistered kind", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("apply blocked for %s on an unregistered kind", elapsed)
	}
}

func TestApplyWaitsForTheExactOpaqueResourceVersion(t *testing.T) {
	// versions that are not decimal counters are opaque, so ordering them says
	// nothing: "z" sorts after "aa" yet may be older. Only the cache serving
	// exactly the returned version proves the write was observed.
	server := &applyServer{cached: policyObject("uid-1", "z"), response: policyObject("uid-1", "aa")}
	c := &CacheClient{Client: server}
	catchUpAfter(server, 150*time.Millisecond, policyObject("uid-1", "aa"))

	start := time.Now()
	if err := c.Apply(context.Background(), policyApplyConfiguration(), client.FieldOwner("test")); err != nil {
		t.Fatalf("apply returned %v, expected nil", err)
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("apply returned after %s by ordering opaque resource versions", elapsed)
	}
}

func TestResourceVersionReached(t *testing.T) {
	cases := []struct {
		cached, returned string
		want             bool
	}{
		// decimal counters compare numerically
		{cached: "10", returned: "10", want: true},
		{cached: "11", returned: "10", want: true},
		{cached: "9", returned: "10", want: false},
		{cached: "999", returned: "1000", want: false},
		{cached: "1000", returned: "999", want: true},
		// 64-bit counters beyond 32-bit range compare numerically
		{cached: "4294967295", returned: "4294967296", want: false},
		{cached: "4294967296", returned: "4294967295", want: true},
		{cached: "18446744073709551614", returned: "18446744073709551615", want: false},
		{cached: "18446744073709551615", returned: "18446744073709551614", want: true},
		// opaque and non-canonical versions only match exactly
		{cached: "abc", returned: "abc", want: true},
		{cached: "abd", returned: "abc", want: false},
		{cached: "abc", returned: "abd", want: false},
		{cached: "z", returned: "aa", want: false},
		{cached: "aa", returned: "z", want: false},
		{cached: "-1", returned: "1", want: false},
		{cached: "+10", returned: "9", want: false},
		{cached: " 10", returned: "9", want: false},
		// a server that sets no version leaves nothing to wait for
		{cached: "", returned: "", want: true},
		{cached: "10", returned: "", want: false},
	}
	for _, tc := range cases {
		if got := resourceVersionReached(tc.cached, tc.returned); got != tc.want {
			t.Errorf("resourceVersionReached(%q, %q) = %v, want %v", tc.cached, tc.returned, got, tc.want)
		}
	}
}

// updateServer stands in for the manager client underneath CacheClient for
// Update, Patch, Status().Update, and Status().Patch across both typed
// *corev1.Pod and *unstructured.Unstructured objects.
type updateServer struct {
	client.Client

	mu        sync.Mutex
	cached    client.Object
	response  client.Object
	getErr    error
	writeErr  error
	getCalls  int
	skipWrite bool
}

func (s *updateServer) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.getCalls++
	if s.getErr != nil {
		return s.getErr
	}
	if s.cached == nil || key.Namespace != s.cached.GetNamespace() || key.Name != s.cached.GetName() {
		return kerrors.NewNotFound(schema.GroupResource{Resource: "pods"}, key.Name)
	}
	return copyPodObject(s.cached, obj)
}

func (s *updateServer) writeResponse(obj client.Object) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.writeErr != nil {
		return s.writeErr
	}
	if s.skipWrite || s.response == nil {
		return nil
	}
	return copyPodObject(s.response, obj)
}

func (s *updateServer) Update(_ context.Context, obj client.Object, _ ...client.UpdateOption) error {
	return s.writeResponse(obj)
}

func (s *updateServer) Patch(_ context.Context, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
	return s.writeResponse(obj)
}

func (s *updateServer) Status() client.SubResourceWriter {
	return &updateStatusWriter{server: s}
}

func (s *updateServer) setCached(obj client.Object) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.cached = obj
}

func (s *updateServer) getCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.getCalls
}

type updateStatusWriter struct {
	client.SubResourceWriter

	server *updateServer
}

func (w *updateStatusWriter) Update(_ context.Context, obj client.Object, _ ...client.SubResourceUpdateOption) error {
	return w.server.writeResponse(obj)
}

func (w *updateStatusWriter) Patch(_ context.Context, obj client.Object, _ client.Patch, _ ...client.SubResourcePatchOption) error {
	return w.server.writeResponse(obj)
}

type objectKind struct {
	name string
	make func(uid, resourceVersion string) client.Object
}

type writeOp struct {
	name string
	call func(ctx context.Context, c *CacheClient, obj client.Object) error
}

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatalf("add corev1 to scheme: %v", err)
	}
	return scheme
}

func typedPod(uid, resourceVersion string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:       testPodNamespace,
			Name:            testPodName,
			UID:             types.UID(uid),
			ResourceVersion: resourceVersion,
		},
	}
}

func unstructuredPod(uid, resourceVersion string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Pod",
		"metadata": map[string]interface{}{
			"namespace":       testPodNamespace,
			"name":            testPodName,
			"uid":             uid,
			"resourceVersion": resourceVersion,
		},
	}}
}

func copyPodObject(src, dst client.Object) error {
	switch target := dst.(type) {
	case *corev1.Pod:
		pod, ok := src.(*corev1.Pod)
		if !ok {
			return fmt.Errorf("expected *corev1.Pod source, got %T", src)
		}
		pod.DeepCopyInto(target)
		return nil
	case *unstructured.Unstructured:
		u, ok := src.(*unstructured.Unstructured)
		if !ok {
			return fmt.Errorf("expected *unstructured.Unstructured source, got %T", src)
		}
		target.Object = u.DeepCopy().Object
		return nil
	default:
		return fmt.Errorf("unsupported object type %T", dst)
	}
}

func podObjectKinds() []objectKind {
	return []objectKind{
		{
			name: "typed",
			make: func(uid, rv string) client.Object { return typedPod(uid, rv) },
		},
		{
			name: "unstructured",
			make: func(uid, rv string) client.Object { return unstructuredPod(uid, rv) },
		},
	}
}

func updateWriteOps() []writeOp {
	return []writeOp{
		{
			name: "Update",
			call: func(ctx context.Context, c *CacheClient, obj client.Object) error {
				return c.Update(ctx, obj)
			},
		},
		{
			name: "Patch",
			call: func(ctx context.Context, c *CacheClient, obj client.Object) error {
				return c.Patch(ctx, obj, client.MergeFrom(obj.DeepCopyObject().(client.Object)))
			},
		},
		{
			name: "StatusUpdate",
			call: func(ctx context.Context, c *CacheClient, obj client.Object) error {
				return c.Status().Update(ctx, obj)
			},
		},
		{
			name: "StatusPatch",
			call: func(ctx context.Context, c *CacheClient, obj client.Object) error {
				return c.Status().Patch(ctx, obj, client.MergeFrom(obj.DeepCopyObject().(client.Object)))
			},
		},
	}
}

func setCachedAfter(t *testing.T, server *updateServer, delay time.Duration, obj client.Object) {
	t.Helper()

	timer := time.AfterFunc(delay, func() {
		server.setCached(obj)
	})
	t.Cleanup(func() {
		timer.Stop()
	})
}

func assertBlockUpdateWaits(t *testing.T, cachedUID, cachedRV, writtenUID, writtenRV string, ops []writeOp) {
	t.Helper()

	for _, kind := range podObjectKinds() {
		for _, op := range ops {
			t.Run(kind.name+"/"+op.name, func(t *testing.T) {
				t.Parallel()

				server := &updateServer{
					cached:   kind.make(cachedUID, cachedRV),
					response: kind.make(writtenUID, writtenRV),
				}
				c := &CacheClient{Client: server, scheme: newTestScheme(t)}
				start := time.Now()
				setCachedAfter(t, server, 120*time.Millisecond, kind.make(writtenUID, writtenRV))

				if err := op.call(context.Background(), c, kind.make(writtenUID, cachedRV)); err != nil {
					t.Fatalf("%s returned %v, expected nil", op.name, err)
				}
				if elapsed := time.Since(start); elapsed < 80*time.Millisecond {
					t.Fatalf("%s returned after %s without waiting for cache version %q", op.name, elapsed, writtenRV)
				}
				if got := server.getCount(); got < 2 {
					t.Fatalf("%s performed %d cache Get calls, expected at least 2", op.name, got)
				}
			})
		}
	}
}

func assertBlockUpdateReturnsImmediately(t *testing.T, makeCached func(objectKind) client.Object, writtenUID, writtenRV string, ops []writeOp) {
	t.Helper()

	for _, kind := range podObjectKinds() {
		for _, op := range ops {
			t.Run(kind.name+"/"+op.name, func(t *testing.T) {
				var cached client.Object
				if makeCached != nil {
					cached = makeCached(kind)
				}
				server := &updateServer{
					cached:   cached,
					response: kind.make(writtenUID, writtenRV),
				}
				c := &CacheClient{Client: server, scheme: newTestScheme(t)}

				start := time.Now()
				if err := op.call(context.Background(), c, kind.make(writtenUID, "1")); err != nil {
					t.Fatalf("%s returned %v, expected nil", op.name, err)
				}
				if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
					t.Fatalf("%s blocked for %s, expected immediate return", op.name, elapsed)
				}
				if got := server.getCount(); got != 1 {
					t.Fatalf("%s performed %d cache Get calls, expected 1", op.name, got)
				}
			})
		}
	}
}

func TestBlockUpdateWaitsAcrossPowerOfTenRollover(t *testing.T) {
	// "999" sorts after "1000" lexicographically, so blockUpdate must compare
	// decimal resource versions numerically and wait for "1000".
	assertBlockUpdateWaits(t, "uid-1", "999", "uid-1", "1000", updateWriteOps())
}

func TestBlockUpdateReturnsImmediatelyWhenCacheAheadAcrossPowerOfTen(t *testing.T) {
	// When the cache already holds "1000" while the write returned "999",
	// numeric comparison recognizes the cache is ahead instead of timing out.
	assertBlockUpdateReturnsImmediately(t, func(kind objectKind) client.Object {
		return kind.make("uid-1", "1000")
	}, "uid-1", "999", updateWriteOps())
}

func TestBlockUpdateReturnsImmediatelyOnExactResourceVersionMatch(t *testing.T) {
	// A no-op write returns the live resource version already present in the
	// cache, so blockUpdate must complete immediately.
	assertBlockUpdateReturnsImmediately(t, func(kind objectKind) client.Object {
		return kind.make("uid-1", "1000")
	}, "uid-1", "1000", updateWriteOps())
}

func TestBlockUpdateWaitsForExactOpaqueResourceVersion(t *testing.T) {
	// Non-decimal resource versions are opaque, so "z" must not satisfy "aa".
	assertBlockUpdateWaits(t, "uid-1", "z", "uid-1", "aa", updateWriteOps())
}

func TestBlockUpdateDoesNotShortCircuitOnOlderIncarnationUID(t *testing.T) {
	t.Run("waits_until_newer_incarnation_arrives", func(t *testing.T) {
		assertBlockUpdateWaits(t, "uid-old", "10", "uid-new", "11", updateWriteOps()[:2])
	})

	t.Run("times_out_when_stuck_on_older_incarnation", func(t *testing.T) {
		for _, kind := range podObjectKinds() {
			for _, op := range updateWriteOps()[:2] {
				t.Run(kind.name+"/"+op.name, func(t *testing.T) {
					t.Parallel()

					server := &updateServer{
						cached:   kind.make("uid-old", "10"),
						response: kind.make("uid-new", "11"),
					}
					c := &CacheClient{Client: server, scheme: newTestScheme(t)}

					ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
					defer cancel()

					start := time.Now()
					err := op.call(ctx, c, kind.make("uid-new", "10"))
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("%s returned %v, expected context.DeadlineExceeded", op.name, err)
					}
					if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
						t.Fatalf("%s returned after %s instead of waiting out the context deadline", op.name, elapsed)
					}
					if got := server.getCount(); got < 2 {
						t.Fatalf("%s performed %d cache Get calls, expected at least 2", op.name, got)
					}
				})
			}
		}
	})
}

func TestBlockUpdateReturnsImmediatelyForNewerReplacementUID(t *testing.T) {
	// Another actor deleted and recreated the object at a higher resource
	// version, so the cache has moved past the write.
	assertBlockUpdateReturnsImmediately(t, func(kind objectKind) client.Object {
		return kind.make("uid-replacement", "13")
	}, "uid-1", "11", updateWriteOps())
}

func TestBlockUpdateReturnsImmediatelyWhenObjectDeleted(t *testing.T) {
	// Unlike blockApply, blockUpdate preserves immediate completion on NotFound
	// once the cache has observed deletion of the target object.
	assertBlockUpdateReturnsImmediately(t, nil, "uid-1", "11", updateWriteOps())
}

func TestBlockUpdateSkipsWaitWhenReturnedResourceVersionIsEmpty(t *testing.T) {
	for _, kind := range podObjectKinds() {
		for _, op := range updateWriteOps() {
			t.Run(kind.name+"/"+op.name, func(t *testing.T) {
				server := &updateServer{
					cached:    kind.make("uid-1", "10"),
					skipWrite: true,
				}
				c := &CacheClient{Client: server, scheme: newTestScheme(t)}

				start := time.Now()
				if err := op.call(context.Background(), c, kind.make("uid-1", "")); err != nil {
					t.Fatalf("%s returned %v, expected nil", op.name, err)
				}
				if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
					t.Fatalf("%s blocked for %s with empty resource version", op.name, elapsed)
				}
				if got := server.getCount(); got != 0 {
					t.Fatalf("%s performed %d cache Get calls, expected 0 when resource version is empty", op.name, got)
				}
			})
		}
	}
}

func TestBlockUpdateReturnsCacheReadErrorsOtherThanNotFound(t *testing.T) {
	readErr := errors.New("unable to get: namespace is not watched by the cache")

	for _, kind := range podObjectKinds() {
		t.Run(kind.name, func(t *testing.T) {
			server := &updateServer{
				getErr:   readErr,
				response: kind.make("uid-1", "11"),
			}
			c := &CacheClient{Client: server, scheme: newTestScheme(t)}

			start := time.Now()
			err := c.Update(context.Background(), kind.make("uid-1", "10"))
			if !errors.Is(err, readErr) {
				t.Fatalf("Update returned %v, expected %v", err, readErr)
			}
			if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
				t.Fatalf("Update kept polling for %s after cache read error", elapsed)
			}
			if got := server.getCount(); got != 1 {
				t.Fatalf("Update performed %d cache Get calls, expected 1", got)
			}
		})
	}
}

func TestBlockUpdateTreatsUnregisteredKindAsObserved(t *testing.T) {
	gvk := schema.GroupVersionKind{Group: "", Version: "v1", Kind: "Pod"}

	for _, kind := range podObjectKinds() {
		t.Run(kind.name, func(t *testing.T) {
			server := &updateServer{
				getErr:   runtime.NewNotRegisteredErrForKind("test", gvk),
				response: kind.make("uid-1", "11"),
			}
			c := &CacheClient{Client: server, scheme: newTestScheme(t)}

			start := time.Now()
			if err := c.Update(context.Background(), kind.make("uid-1", "10")); err != nil {
				t.Fatalf("Update returned %v, expected nil for unregistered kind", err)
			}
			if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
				t.Fatalf("Update blocked for %s on unregistered kind", elapsed)
			}
			if got := server.getCount(); got != 1 {
				t.Fatalf("Update performed %d cache Get calls, expected 1", got)
			}
		})
	}
}

func TestBlockUpdatePropagatesWriteErrorsWithoutPolling(t *testing.T) {
	writeErr := kerrors.NewConflict(schema.GroupResource{Resource: "pods"}, testPodName, errors.New("optimistic lock failed"))

	for _, kind := range podObjectKinds() {
		for _, op := range updateWriteOps() {
			t.Run(kind.name+"/"+op.name, func(t *testing.T) {
				server := &updateServer{
					cached:   kind.make("uid-1", "10"),
					writeErr: writeErr,
				}
				c := &CacheClient{Client: server, scheme: newTestScheme(t)}

				err := op.call(context.Background(), c, kind.make("uid-1", "10"))
				if !errors.Is(err, writeErr) {
					t.Fatalf("%s returned %v, expected %v", op.name, err, writeErr)
				}
				if got := server.getCount(); got != 0 {
					t.Fatalf("%s performed %d cache Get calls after write error, expected 0", op.name, got)
				}
			})
		}
	}
}

func TestBlockUpdateConcurrentPowerOfTenRollover(t *testing.T) {
	const workers = 16
	ops := updateWriteOps()

	for _, kind := range podObjectKinds() {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()

			server := &updateServer{
				cached:   kind.make("uid-1", "999"),
				response: kind.make("uid-1", "1000"),
			}
			c := &CacheClient{Client: server, scheme: newTestScheme(t)}

			ready := make(chan struct{}, workers)
			start := make(chan struct{})
			errs := make([]error, workers)

			var wg sync.WaitGroup
			for i := range workers {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					ready <- struct{}{}
					<-start
					errs[idx] = ops[idx%len(ops)].call(context.Background(), c, kind.make("uid-1", "999"))
				}(i)
			}

			for range workers {
				<-ready
			}

			startedAt := time.Now()
			setCachedAfter(t, server, 120*time.Millisecond, kind.make("uid-1", "1000"))
			close(start)
			wg.Wait()

			for i, err := range errs {
				if err != nil {
					t.Fatalf("worker %d (%s) returned %v, expected nil", i, ops[i%len(ops)].name, err)
				}
			}
			if elapsed := time.Since(startedAt); elapsed < 80*time.Millisecond {
				t.Fatalf("concurrent writes returned after %s without waiting for cache version 1000", elapsed)
			}
			if got := server.getCount(); got < workers {
				t.Fatalf("concurrent writes performed %d cache Get calls, expected at least %d", got, workers)
			}
		})
	}
}
