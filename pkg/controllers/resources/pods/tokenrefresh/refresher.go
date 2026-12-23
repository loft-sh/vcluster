// Package tokenrefresh replaces the service account tokens of synced pods
// before they expire.
package tokenrefresh

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"strings"
	"time"

	"github.com/loft-sh/vcluster/pkg/controllers/resources/pods/token"
	podtranslate "github.com/loft-sh/vcluster/pkg/controllers/resources/pods/translate"
	"github.com/loft-sh/vcluster/pkg/mappings"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	controllerName = "pod-token-refresher"

	// refreshFractionMin is the smallest fraction of the token lifetime that
	// must go before the refresher replaces a token.
	refreshFractionMin = 0.7

	// refreshFractionSpread spreads the refresh of different pods over this
	// fraction of the token lifetime. This prevents a burst of token requests
	// when many pods get their tokens at the same time.
	refreshFractionSpread = 0.1

	// legacySpread is the time after the start of the refresher in which it
	// replaces the long lived tokens of older versions. These tokens do not
	// expire soon, thus the refresher spreads their replacement.
	legacySpread = 30 * time.Minute

	// retryInterval is the time before the refresher tries a token again
	// after an error. It is shorter than the margin of a one hour token.
	retryInterval = 30 * time.Second

	// requestTimeout is the longest time that the refresher waits for one
	// API request. Thus a request that does not end cannot stop a worker.
	requestTimeout = 10 * time.Second

	// maxAttempts is the largest number of times that one reconcile reads
	// the objects of a pod. The refresher reads them again when a write
	// finds a changed or deleted object.
	maxAttempts = 3

	maxConcurrentReconciles = 4
)

var (
	// errStale tells that a write found a changed or deleted object.
	errStale = errors.New("object changed after the refresher read it")

	// errSecretNotOwned tells that a token secret does not belong to the
	// host pod.
	errSecretNotOwned = errors.New("token secret does not belong to the host pod")

	// errSecretHandoff tells that the pod syncer did not set the host pod as
	// the owner of a new token secret yet.
	errSecretHandoff = errors.New("host pod is not the owner of the token secret yet")
)

// Refresher replaces the service account tokens of synced pods before they
// expire. It writes the new token to the same pod annotation or secret key
// that the host pod mounts, thus the kubelet updates the token file in the
// running containers.
type Refresher struct {
	registerCtx   *synccontext.RegisterContext
	hostClient    client.Client
	virtualClient client.Client

	// hostReader and virtualReader read from the API servers, not from the
	// cache. The refresher uses them after a write finds a changed object.
	hostReader    client.Reader
	virtualReader client.Reader

	tokenClient   kubernetes.Interface
	clusterDomain string

	startedAt time.Time
	now       func() time.Time
}

// New returns a Refresher that uses the clients of ctx and tokenClient to
// request tokens.
func New(ctx *synccontext.RegisterContext, tokenClient kubernetes.Interface) *Refresher {
	return &Refresher{
		registerCtx:   ctx,
		hostClient:    ctx.HostManager.GetClient(),
		virtualClient: ctx.VirtualManager.GetClient(),
		hostReader:    ctx.HostManager.GetAPIReader(),
		virtualReader: ctx.VirtualManager.GetAPIReader(),
		tokenClient:   tokenClient,
		clusterDomain: ctx.Config.Networking.Advanced.ClusterDomain,
		startedAt:     time.Now(),
		now:           time.Now,
	}
}

// Register adds the refresher to the host manager of ctx.
func Register(ctx *synccontext.RegisterContext) error {
	tokenClient, err := kubernetes.NewForConfig(ctx.VirtualManager.GetConfig())
	if err != nil {
		return fmt.Errorf("create token client: %w", err)
	}

	r := New(ctx, tokenClient)
	syncCtx := ctx.ToSyncContext(controllerName)
	isCandidate := func(obj client.Object) bool { return IsCandidate(syncCtx, obj) }

	return ctrl.NewControllerManagedBy(ctx.HostManager).
		Named(controllerName).
		For(&corev1.Pod{}, builder.WithPredicates(eventFilter(isCandidate))).
		WithOptions(controller.Options{MaxConcurrentReconciles: maxConcurrentReconciles}).
		Complete(r)
}

// eventFilter returns the filter for the pod events of the refresher. A
// create event comes for each pod when the cache starts, and for each new
// pod. After that, RequeueAfter starts each refresh, thus most pod updates
// do not start reconciles that do nothing. An update starts a reconcile only
// when it gives a new candidate.
func eventFilter(isCandidate func(client.Object) bool) predicate.Funcs {
	return predicate.Funcs{
		CreateFunc:  func(e event.CreateEvent) bool { return isCandidate(e.Object) },
		UpdateFunc:  func(e event.UpdateEvent) bool { return isNewCandidate(e, isCandidate) },
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(e event.GenericEvent) bool { return isCandidate(e.Object) },
	}
}

// isNewCandidate tells if the update e gives a candidate that the refresher
// did not reconcile before. This is a different pod with the same name, or a
// pod that was not a candidate before. The informer can send a pod that was
// deleted and created again with the same name as one update event.
func isNewCandidate(e event.UpdateEvent, isCandidate func(client.Object) bool) bool {
	if !isCandidate(e.ObjectNew) {
		return false
	}
	return e.ObjectOld.GetUID() != e.ObjectNew.GetUID() || !isCandidate(e.ObjectOld)
}

// IsCandidate tells if the refresher reconciles obj. The refresher reconciles
// a host pod that the vCluster manages and that has a projected volume.
func IsCandidate(ctx *synccontext.SyncContext, obj client.Object) bool {
	pod, ok := obj.(*corev1.Pod)
	return ok && hasProjectedVolume(pod) && translate.Default.IsManaged(ctx, pod)
}

// readers are the clients that one pass of a reconcile reads objects with.
type readers struct {
	host    client.Reader
	virtual client.Reader
}

// Reconcile replaces the tokens of the host pod in req that are due. It
// requeues the pod for the time when the next token is due. When a write
// finds a changed or deleted object, Reconcile reads the objects again from
// the API servers. Then it does all checks again before it writes. After
// maxAttempts passes with stale writes, it tries the pod again after
// retryInterval.
func (r *Refresher) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	minted := mintedTokens{}
	read := readers{host: r.hostClient, virtual: r.virtualClient}
	var err error
	for range maxAttempts {
		var result ctrl.Result
		result, err = r.reconcilePod(ctx, req.NamespacedName, read, minted)
		if !errors.Is(err, errStale) {
			return result, err
		}

		// The first pass reads from the caches. A stale write tells that a
		// cache is behind its API server. The cache can give the same old
		// object again, thus the next passes read from the API servers.
		klog.FromContext(ctx).V(1).Info("object of pod changed after the refresher read it", "pod", req.NamespacedName.String(), "err", err.Error())
		read = readers{host: r.hostReader, virtual: r.virtualReader}
	}

	return r.retry(ctx, req.NamespacedName, err)
}

// reconcilePod does one pass of Reconcile with the objects that read gives.
// It returns errStale when a write finds a changed or deleted object.
func (r *Refresher) reconcilePod(ctx context.Context, name types.NamespacedName, read readers, minted mintedTokens) (ctrl.Result, error) {
	pPod := &corev1.Pod{}
	if err := get(ctx, read.host, name, pPod); kerrors.IsNotFound(err) {
		return ctrl.Result{}, nil
	} else if err != nil {
		return r.retry(ctx, name, fmt.Errorf("get host pod: %w", err))
	}
	if pPod.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}

	// A pod can change after the event that started the reconcile. Thus the
	// refresher does the checks again in each pass.
	syncCtx := r.registerCtx.ToSyncContext(controllerName)
	syncCtx.Context = ctx
	if !IsCandidate(syncCtx, pPod) {
		return ctrl.Result{}, nil
	}
	vName := mappings.HostToVirtual(syncCtx, pPod.Name, pPod.Namespace, pPod, mappings.Pods())
	if vName.Name == "" {
		return ctrl.Result{}, nil
	}

	// The pod syncer creates the host pod after the virtual pod. If the
	// virtual pod is not in the cache yet, try again later. When the pod
	// syncer deletes the host pod, the next reconcile stops.
	vPod := &corev1.Pod{}
	if err := get(ctx, read.virtual, vName, vPod); kerrors.IsNotFound(err) {
		return waitForVirtualPod(pPod), nil
	} else if err != nil {
		return r.retry(ctx, name, fmt.Errorf("get virtual pod: %w", err))
	}
	if vPod.DeletionTimestamp != nil || !belongsTo(pPod, vPod) {
		return waitForVirtualPod(pPod), nil
	}

	holders, unmatched := findHolders(pPod, vPod, token.SecretNameFromPodName(syncCtx, vPod.Name, vPod.Namespace).Name)
	if unmatched > 0 {
		klog.FromContext(ctx).Info("service account tokens of pod have no token projection in the virtual pod, the refresher does not replace them", "pod", name.String(), "tokens", unmatched)
	}
	if len(holders) == 0 {
		return ctrl.Result{}, nil
	}
	if isFinished(pPod) {
		return r.reconcileFinished(ctx, read, name, pPod, vPod, holders, minted)
	}
	return r.reconcileRunning(ctx, read, name, pPod, vPod, holders, minted)
}

// waitForVirtualPod returns the result for a host pod whose virtual pod is
// not in the cache, is in deletion, or is a different pod. The refresher
// tries such a host pod again after retryInterval. A finished host pod is
// the exception. Its tokens are bound to a virtual pod that does not exist
// or is in deletion. The API server refuses such tokens, for a pod in
// deletion from one minute after its deletion time. Thus the refresher has
// no token to replace and stops.
func waitForVirtualPod(pPod *corev1.Pod) ctrl.Result {
	if isFinished(pPod) {
		return ctrl.Result{}
	}
	return ctrl.Result{RequeueAfter: retryInterval}
}

// reconcileRunning replaces the due tokens of pPod, a pod whose containers
// can run. It requeues the pod for the time when the next token is due. If
// the refresher did not replace a due token, it requeues the pod after
// retryInterval or earlier.
func (r *Refresher) reconcileRunning(ctx context.Context, read readers, name types.NamespacedName, pPod, vPod *corev1.Pod, holders []holder, minted mintedTokens) (ctrl.Result, error) {
	out, err := r.refresh(ctx, read, r.now(), pPod, vPod, holders, minted)
	if err != nil {
		return ctrl.Result{}, err
	}

	// The requests of the refresh take time, and the requeue time starts
	// when the reconcile returns. Thus the result uses the time after the
	// refresh.
	now := r.now()
	next := out.next
	if len(out.failures) > 0 {
		logFailures(ctx, name, out.failures)
		next = earliest(next, now.Add(retryInterval))
	}
	return ctrl.Result{RequeueAfter: max(next.Sub(now), time.Second)}, nil
}

// reconcileFinished replaces the legacy tokens of pPod, a pod in a terminal
// phase. Nothing reads the tokens of such a pod, thus the refresher does not
// keep them current. A legacy token stays valid while the virtual pod exists,
// thus the refresher replaces it one time. It does not replace the new token
// again.
func (r *Refresher) reconcileFinished(ctx context.Context, read readers, name types.NamespacedName, pPod, vPod *corev1.Pod, holders []holder, minted mintedTokens) (ctrl.Result, error) {
	legacy, err := r.legacyHolders(ctx, read.host, pPod, holders)
	if err != nil {
		return r.retry(ctx, name, err)
	}
	if len(legacy) == 0 {
		return ctrl.Result{}, nil
	}

	now := r.now()
	if at := r.legacyTime(vPod.UID); now.Before(at) {
		return ctrl.Result{RequeueAfter: at.Sub(now)}, nil
	}

	out, err := r.refresh(ctx, read, now, pPod, vPod, legacy, minted)
	if err != nil {
		return ctrl.Result{}, err
	}
	for _, failure := range out.failures {
		if !endsFinishedRefresh(failure) {
			logFailures(ctx, name, out.failures)
			return ctrl.Result{RequeueAfter: retryInterval}, nil
		}
	}
	if len(out.failures) > 0 {
		klog.FromContext(ctx).Info("legacy service account tokens of finished pod not replaced, the refresher stops", "pod", name.String(), "err", errors.Join(out.failures...).Error())
	}

	return ctrl.Result{}, nil
}

// endsFinishedRefresh tells if err stops the refresh of a finished pod. A not
// found error tells that the service account, the virtual pod or the token
// secret does not exist now. The refresher does not write to a secret that
// is not the token secret of the pod. In each case the refresher cannot
// replace the legacy token, and it does not try again. A new token secret
// that waits for the pod syncer is different. The refresher tries such a
// pod again, because the pod syncer sets the pod as owner in a sync of the
// pod.
func endsFinishedRefresh(err error) bool {
	return kerrors.IsNotFound(err) || errors.Is(err, errSecretNotOwned)
}

// legacyHolders returns the holders that keep a legacy token.
func (r *Refresher) legacyHolders(ctx context.Context, read client.Reader, pPod *corev1.Pod, holders []holder) ([]holder, error) {
	secrets := map[string]*corev1.Secret{}
	var legacy []holder
	for _, h := range holders {
		current, _, err := r.currentToken(ctx, read, pPod, h, secrets)
		if kerrors.IsNotFound(err) || errors.Is(err, errSecretNotOwned) {
			continue
		} else if err != nil {
			return nil, err
		}
		// The fraction has no effect on the Legacy field.
		if token.ScheduleRefresh(current, token.Lifetime(h.source), refreshFractionMin).Legacy {
			legacy = append(legacy, h)
		}
	}

	return legacy, nil
}

// legacyTime returns the time when the refresher replaces the legacy tokens
// of the pod with uid.
func (r *Refresher) legacyTime(uid types.UID) time.Time {
	return r.startedAt.Add(time.Duration(float64(legacySpread) * uidShare(uid)))
}

// retry logs err and requeues the pod after retryInterval. A fixed interval
// prevents the exponential backoff of the work queue from going past the
// expiry of a token.
func (r *Refresher) retry(ctx context.Context, pod types.NamespacedName, err error) (ctrl.Result, error) {
	klog.FromContext(ctx).Error(err, "refresh service account tokens of pod", "pod", pod.String())
	return ctrl.Result{RequeueAfter: retryInterval}, nil
}

// logFailures logs the errors of the tokens that the refresher did not
// replace. A token secret in the handoff from the translator to the pod
// syncer is a usual state, thus its error has a lower log level.
func logFailures(ctx context.Context, pod types.NamespacedName, failures []error) {
	log := klog.FromContext(ctx)
	for _, err := range failures {
		if errors.Is(err, errSecretHandoff) {
			log.V(1).Info("service account token of pod not replaced, the refresher tries again", "pod", pod.String(), "err", err.Error())
			continue
		}
		log.Error(err, "refresh service account token of pod, the refresher tries again", "pod", pod.String())
	}
}

// holder is one place where a host pod keeps a service account token.
type holder struct {
	// source is the token projection of the virtual pod.
	source *corev1.ServiceAccountTokenProjection

	// annotation is the host pod annotation that holds the token.
	annotation string

	// secretName and secretKey give the secret key that holds the token.
	secretName string
	secretKey  string
}

// place returns a name for the place of h that is unique in a pod.
func (h holder) place() string {
	if h.annotation != "" {
		return "annotation " + h.annotation
	}
	return "secret " + h.secretName + " key " + h.secretKey
}

// findHolders returns the places where pPod keeps the tokens of the token
// projections of vPod. It also returns the number of tokens in pPod that have
// no token projection in vPod.
//
// The translator keeps the volume name and the file path of each token. In
// secret mode, the secret key is the name of the virtual volume. Thus
// findHolders finds the projection of a token also when a patch adds,
// removes or moves projection sources.
//
// In secret mode, the translator writes the tokens of all token projections
// of a volume to one secret key. The key holds the token of the last
// projection. findHolders returns one holder for the key, with this
// projection as its source. Thus a refresh does not put the token of a
// different projection in the key.
func findHolders(pPod, vPod *corev1.Pod, secretName string) ([]holder, int) {
	type tokenFile struct{ volume, path string }
	projections := map[tokenFile]*corev1.ServiceAccountTokenProjection{}
	lastProjections := map[string]*corev1.ServiceAccountTokenProjection{}
	for _, volume := range vPod.Spec.Volumes {
		if volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			if source.ServiceAccountToken != nil {
				projections[tokenFile{volume: volume.Name, path: source.ServiceAccountToken.Path}] = source.ServiceAccountToken
				lastProjections[volume.Name] = source.ServiceAccountToken
			}
		}
	}

	var holders []holder
	unmatched := 0
	secretKeys := map[string]bool{}
	add := func(h holder, file tokenFile) {
		h.source = projections[file]
		switch {
		case h.source == nil:
			unmatched++
		case h.secretKey == "":
			holders = append(holders, h)
		case !secretKeys[h.secretKey]:
			secretKeys[h.secretKey] = true
			h.source = lastProjections[h.secretKey]
			holders = append(holders, h)
		}
	}
	for _, volume := range pPod.Spec.Volumes {
		if volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			switch {
			case source.DownwardAPI != nil:
				for _, item := range source.DownwardAPI.Items {
					if annotation := tokenAnnotation(item); annotation != "" {
						add(holder{annotation: annotation}, tokenFile{volume: volume.Name, path: item.Path})
					}
				}
			case source.Secret != nil && source.Secret.Name == secretName:
				for _, item := range source.Secret.Items {
					add(holder{secretName: secretName, secretKey: item.Key}, tokenFile{volume: item.Key, path: item.Path})
				}
			}
		}
	}

	return holders, unmatched
}

// tokenAnnotation returns the token annotation that item reads, or an empty
// string.
func tokenAnnotation(item corev1.DownwardAPIVolumeFile) string {
	if item.FieldRef == nil {
		return ""
	}
	match := podtranslate.FieldPathAnnotationRegEx.FindStringSubmatch(item.FieldRef.FieldPath)
	if len(match) == 2 && strings.HasPrefix(match[1], podtranslate.ServiceAccountTokenAnnotation) {
		return match[1]
	}
	return ""
}

// outcome is the result of a refresh.
type outcome struct {
	// next is the time when the next token is due. It is zero when no
	// token is due later.
	next time.Time

	// failures has an error for each token that the refresh did not
	// replace. A failure has no effect on the other tokens.
	failures []error
}

// changes are the new tokens that a refresh writes.
type changes struct {
	annotations map[string]string
	secretData  map[string]map[string]string
}

// add puts newToken in the place of h.
func (c *changes) add(h holder, newToken string) {
	if h.annotation != "" {
		if c.annotations == nil {
			c.annotations = map[string]string{}
		}
		c.annotations[h.annotation] = newToken
		return
	}

	if c.secretData == nil {
		c.secretData = map[string]map[string]string{}
	}
	if c.secretData[h.secretName] == nil {
		c.secretData[h.secretName] = map[string]string{}
	}
	c.secretData[h.secretName][h.secretKey] = newToken
}

// refresh replaces the tokens of holders that are due at now. It does not
// stop at a token that it cannot read, request or write. It gives an error
// in the outcome for each such token, and continues with the next token.
// It returns errStale when a write finds a changed or deleted object. It
// does the other writes before it returns this error.
func (r *Refresher) refresh(ctx context.Context, read readers, now time.Time, pPod, vPod *corev1.Pod, holders []holder, minted mintedTokens) (outcome, error) {
	secrets := map[string]*corev1.Secret{}
	var due changes
	var out outcome
	for _, h := range holders {
		current, writable, err := r.currentToken(ctx, read.host, pPod, h, secrets)
		if err != nil {
			out.failures = append(out.failures, err)
			continue
		}

		lifetime := token.Lifetime(h.source)
		if at := r.dueTime(current, lifetime, vPod.UID); now.Before(at) {
			out.next = earliest(out.next, at)
			continue
		}
		if !writable {
			out.failures = append(out.failures, fmt.Errorf("%w: secret %s", errSecretHandoff, h.secretName))
			continue
		}

		newToken, err := r.requestToken(ctx, vPod, h, minted)
		if err != nil {
			out.failures = append(out.failures, err)
			continue
		}
		due.add(h, newToken)
		out.next = earliest(out.next, nextDueTime(newToken, lifetime, vPod.UID, now))
	}

	return out, r.write(ctx, pPod, secrets, due, &out)
}

// dueTime returns the time when the refresher replaces current, a token of
// the pod with uid whose projection requests lifetime. The refresher
// replaces a legacy token at the legacy time of the pod, but not later than
// the time from the claims of the token. Thus a legacy token that expires
// soon does not wait for the legacy time.
func (r *Refresher) dueTime(current string, lifetime time.Duration, uid types.UID) time.Time {
	schedule := token.ScheduleRefresh(current, lifetime, refreshFraction(uid))
	if legacyAt := r.legacyTime(uid); schedule.Legacy && legacyAt.Before(schedule.At) {
		return legacyAt
	}
	return schedule.At
}

// nextDueTime returns the time when the refresher replaces newToken, a token
// that the pod with uid received at now.
func nextDueTime(newToken string, lifetime time.Duration, uid types.UID, now time.Time) time.Time {
	at := token.ScheduleRefresh(newToken, lifetime, refreshFraction(uid)).At
	if at.IsZero() {
		at = now.Add(time.Duration(float64(lifetime) * refreshFraction(uid)))
	}
	return at
}

// refreshFraction returns the fraction of the token lifetime that must go
// before the refresher replaces a token of the pod with uid.
func refreshFraction(uid types.UID) float64 {
	return refreshFractionMin + refreshFractionSpread*uidShare(uid)
}

// mintedTokens keeps the tokens that one reconcile received, by the UID of
// the virtual pod and the place of the token. When a write finds a changed
// object, the next pass writes the same token if it is still due. Thus the
// pass does not request a new token.
type mintedTokens map[mintedKey]string

type mintedKey struct {
	uid   types.UID
	place string
}

// requestToken returns a new token for h, which is bound to vPod.
func (r *Refresher) requestToken(ctx context.Context, vPod *corev1.Pod, h holder, minted mintedTokens) (string, error) {
	key := mintedKey{uid: vPod.UID, place: h.place()}
	if newToken, ok := minted[key]; ok {
		return newToken, nil
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	newToken, err := token.RequestPodToken(ctx, r.tokenClient, vPod, h.source, r.clusterDomain)
	if err != nil {
		return "", fmt.Errorf("request token for %s: %w", h.place(), err)
	}
	minted[key] = newToken
	return newToken, nil
}

// currentToken returns the token that h holds. It also tells if the
// refresher can write a new token to h. It returns an error if the token
// secret of h does not exist, does not belong to pPod, or cannot be read.
// It keeps the secrets that it reads in secrets.
func (r *Refresher) currentToken(ctx context.Context, read client.Reader, pPod *corev1.Pod, h holder, secrets map[string]*corev1.Secret) (string, bool, error) {
	if h.annotation != "" {
		return pPod.Annotations[h.annotation], true, nil
	}

	secret, ok := secrets[h.secretName]
	if !ok {
		secret = &corev1.Secret{}
		if err := get(ctx, read, types.NamespacedName{Namespace: pPod.Namespace, Name: h.secretName}, secret); err != nil {
			return "", false, fmt.Errorf("get service account token secret %s: %w", h.secretName, err)
		}
		secrets[h.secretName] = secret
	}

	writable, err := secretAccess(secret, pPod)
	if err != nil {
		return "", false, err
	}
	return string(secret.Data[h.secretKey]), writable, nil
}

// secretAccess tells if the refresher can write a token to secret, the token
// secret of pPod. The refresher writes only to a secret that has pPod as its
// only owner. It can read a new secret of the translator. The pod syncer
// sets pPod as the owner of such a secret in a sync of pPod. secretAccess
// returns an error for each other secret.
func secretAccess(secret *corev1.Secret, pPod *corev1.Pod) (bool, error) {
	switch token.CheckSecret(secret, pPod) {
	case token.SecretOwned:
		return true, nil
	case token.SecretNew:
		return false, nil
	default:
		return false, fmt.Errorf("%w: secret %s", errSecretNotOwned, secret.Name)
	}
}

// write writes the new tokens in due with one patch for the annotations of
// pPod and one patch for each secret. It adds the error of a failed write to
// out. It returns errStale when a write finds a changed or deleted object.
func (r *Refresher) write(ctx context.Context, pPod *corev1.Pod, secrets map[string]*corev1.Secret, due changes, out *outcome) error {
	var stale error
	record := func(err error) {
		if errors.Is(err, errStale) {
			stale = err
		} else if err != nil {
			out.failures = append(out.failures, err)
		}
	}

	record(r.writeAnnotations(ctx, pPod, due.annotations))
	for name, data := range due.secretData {
		record(r.writeSecret(ctx, secrets[name], data))
	}

	return stale
}

// writeAnnotations sets annotations on pPod with a merge patch. The patch
// changes only these annotations. It has the resource version of pPod, thus
// it fails if the pod changed after the refresher read it.
func (r *Refresher) writeAnnotations(ctx context.Context, pPod *corev1.Pod, annotations map[string]string) error {
	if len(annotations) == 0 {
		return nil
	}

	patch := client.MergeFromWithOptions(pPod.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if pPod.Annotations == nil {
		pPod.Annotations = map[string]string{}
	}
	maps.Copy(pPod.Annotations, annotations)
	if err := r.patch(ctx, pPod, patch); err != nil {
		return markStale(fmt.Errorf("patch token annotations: %w", err))
	}

	klog.FromContext(ctx).V(1).Info("refreshed service account tokens", "pod", client.ObjectKeyFromObject(pPod).String(), "annotations", len(annotations))
	return nil
}

// writeSecret sets data on secret with a merge patch. The patch keeps the
// other keys and the owner references of the secret. It has the resource
// version of the secret, thus it fails if the secret changed after the
// refresher read it.
func (r *Refresher) writeSecret(ctx context.Context, secret *corev1.Secret, data map[string]string) error {
	patch := client.MergeFromWithOptions(secret.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if secret.Data == nil {
		secret.Data = map[string][]byte{}
	}
	for key, value := range data {
		secret.Data[key] = []byte(value)
	}
	if err := r.patch(ctx, secret, patch); err != nil {
		return markStale(fmt.Errorf("patch service account token secret %s: %w", secret.Name, err))
	}

	klog.FromContext(ctx).V(1).Info("refreshed service account tokens", "secret", client.ObjectKeyFromObject(secret).String(), "keys", len(data))
	return nil
}

// patch applies patch to obj in the host cluster. It stops the request
// after requestTimeout.
func (r *Refresher) patch(ctx context.Context, obj client.Object, patch client.Patch) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	return r.hostClient.Patch(ctx, obj, patch)
}

// get reads the object with key into obj. It stops the request after
// requestTimeout.
func get(ctx context.Context, read client.Reader, key types.NamespacedName, obj client.Object) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	return read.Get(ctx, key, obj)
}

// markStale wraps err in errStale if err tells that the object changed or
// does not exist.
func markStale(err error) error {
	if kerrors.IsConflict(err) || kerrors.IsNotFound(err) {
		return fmt.Errorf("%w: %w", errStale, err)
	}
	return err
}

// belongsTo tells if pPod is the host pod of vPod. It uses the object UID
// annotation that the generic syncer uses to match a host object to its
// virtual object. A host pod of an earlier version can have only the pod UID
// annotation of the translator. belongsTo compares that value with the UID
// of vPod. It does not use the same annotation of vPod, because a different
// virtual pod can have a copy of it.
func belongsTo(pPod, vPod *corev1.Pod) bool {
	if uid := pPod.Annotations[translate.UIDAnnotation]; uid != "" {
		return uid == string(vPod.UID)
	}
	return pPod.Annotations[podtranslate.UIDAnnotation] == string(vPod.UID)
}

// isFinished tells if pod is in a terminal phase. The containers of such a
// pod do not start again, and the pod stays in this phase.
func isFinished(pod *corev1.Pod) bool {
	return pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

// hasProjectedVolume tells if pod has a projected volume. Only a projected
// volume can hold a service account token.
func hasProjectedVolume(pod *corev1.Pod) bool {
	for i := range pod.Spec.Volumes {
		if pod.Spec.Volumes[i].Projected != nil {
			return true
		}
	}
	return false
}

// uidShare returns a stable value in [0, 1) for uid. The refresher uses it to
// spread the refresh of different pods.
func uidShare(uid types.UID) float64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(uid))
	return float64(h.Sum32()) / (1 << 32)
}

// earliest returns the earlier of a and b. It ignores a zero a.
func earliest(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}
