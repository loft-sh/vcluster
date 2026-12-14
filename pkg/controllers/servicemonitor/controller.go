// Package servicemonitor publishes metrics credentials before exposing scrape targets.
package servicemonitor

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/loft-sh/vcluster/pkg/config"
	"github.com/loft-sh/vcluster/pkg/log"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	"github.com/loft-sh/vcluster/pkg/util/kubeconfig"
	"github.com/loft-sh/vcluster/pkg/util/serviceaccount"
	"github.com/loft-sh/vcluster/pkg/util/translate"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

const (
	metricsRole             = "vcluster:metrics-reader"
	metricsAccount          = "vcluster-metrics"
	metricsNamespace        = "kube-system"
	managedMetricsLabel     = "vcluster.loft.sh/metrics-reader"
	reconcileInterval       = 10 * time.Minute
	retryInterval           = 30 * time.Second
	metricsTokenLifetime    = time.Hour
	metricsTokenRenewBefore = 20 * time.Minute
)

var serviceMonitorGVK = schema.GroupVersionKind{Group: "monitoring.coreos.com", Version: "v1", Kind: "ServiceMonitor"}

// Reconciler manages the vCluster's control-plane ServiceMonitor and credentials.
type Reconciler struct {
	hostClient     client.Client
	virtualClient  client.Client
	config         *config.VirtualClusterConfig
	caData         func() ([]byte, error)
	ensureIdentity func(context.Context) error
	token          func(context.Context, string) (string, error)
}

// Register is called after acquiring leadership. Optional monitoring APIs never
// participate in the manager's cache startup barrier.
func Register(ctx *synccontext.ControllerContext) error {
	if ctx.Config.ControlPlane.Standalone.Enabled {
		return nil
	}
	hostClient, err := client.New(ctx.Config.HostConfig, client.Options{Scheme: ctx.HostManager.GetScheme()})
	if err != nil {
		return err
	}
	kube, err := kubernetes.NewForConfig(ctx.VirtualManager.GetConfig())
	if err != nil {
		return err
	}
	vClient := ctx.VirtualManager.GetClient()
	r := &Reconciler{hostClient: hostClient, virtualClient: vClient, config: ctx.Config, caData: func() ([]byte, error) { return os.ReadFile(ctx.Config.VirtualClusterKubeConfig().ServerCACert) }}
	r.ensureIdentity = func(c context.Context) error { return ensureIdentity(c, vClient) }
	r.token = func(c context.Context, existing string) (string, error) {
		return ensureToken(c, kube, existing, r.config.Networking.Advanced.ClusterDomain, time.Now())
	}
	// A direct watch can retry after CRD installation or RBAC changes without
	// registering an unavailable informer with the shared host cache.
	var monitors dynamic.Interface
	if ctx.Config.ControlPlane.ServiceMonitor.Enabled {
		if monitors, err = dynamic.NewForConfig(ctx.Config.HostConfig); err != nil {
			return err
		}
	}
	key := reconcile.Request{NamespacedName: types.NamespacedName{Name: r.secretName(), Namespace: r.config.HostNamespace}}
	return ctrl.NewControllerManagedBy(ctx.VirtualManager).
		Named("control-plane-service-monitor").
		WatchesRawSource(source.Func(func(c context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
			q.Add(key) // first reconcile: publish, or clean up when disabled
			if monitors != nil {
				go r.watchMonitor(c, monitors, func() { q.Add(key) })
			}
			return nil // Start must not block
		})).
		WatchesRawSource(source.Kind(ctx.HostManager.GetCache(), &corev1.Secret{}, handler.TypedEnqueueRequestsFromMapFunc(func(_ context.Context, s *corev1.Secret) []reconcile.Request {
			if s.Namespace != r.config.HostNamespace || s.Name != r.secretName() {
				return nil
			}
			return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: s.Name, Namespace: s.Namespace}}}
		}))).
		Complete(r)
}

// watchMonitor calls enqueue on every change to the cluster's ServiceMonitor,
// and after each (re)connect, retrying until ctx is done.
func (r *Reconciler) watchMonitor(ctx context.Context, monitors dynamic.Interface, enqueue func()) {
	wait.UntilWithContext(ctx, func(c context.Context) {
		enqueue()
		w, err := monitors.Resource(serviceMonitorGVK.GroupVersion().WithResource("servicemonitors")).Namespace(r.config.HostNamespace).Watch(c, metav1.ListOptions{FieldSelector: fields.OneTermEqualSelector("metadata.name", r.monitorName()).String()})
		if err != nil {
			klog.FromContext(c).Info("ServiceMonitor watch unavailable; retrying", "error", err)
			return
		}
		defer w.Stop()
		for {
			select {
			case <-c.Done():
				return
			case _, ok := <-w.ResultChan():
				if !ok {
					return
				}
				enqueue()
			}
		}
	}, retryInterval)
}

// Reconcile periodically revalidates the tenant identity as well as reacting to host changes.
func (r *Reconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	if err := r.reconcile(ctx); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: reconcileInterval}, nil
}

func (r *Reconciler) secretName() string { return r.monitorName() + "-metrics" }

func (r *Reconciler) monitorName() string { return kubeconfig.GetDefaultSecretName(r.config.Name) }

func (r *Reconciler) reconcile(ctx context.Context) error {
	if !r.config.ControlPlane.ServiceMonitor.Enabled {
		return r.cleanup(ctx)
	}
	if err := r.ensureIdentity(ctx); err != nil {
		return fmt.Errorf("ensure metrics identity: %w", err)
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: r.secretName(), Namespace: r.config.HostNamespace}}
	err := r.hostClient.Get(ctx, client.ObjectKeyFromObject(secret), secret)
	if err != nil && !kerrors.IsNotFound(err) {
		return err
	}
	token, err := r.token(ctx, string(secret.Data[kubeconfig.TokenSecretKey]))
	if err != nil {
		return err
	}
	ca, err := r.caData()
	if err != nil {
		return fmt.Errorf("read metrics CA: %w", err)
	}
	if len(ca) == 0 || token == "" {
		return fmt.Errorf("metrics credentials are empty")
	}
	// These are control-plane resources, rather than synced tenant objects.
	// Own them explicitly even when setOwner=false or namespace sync disables
	// the global translation owner, so uninstall can garbage-collect them.
	svc := &corev1.Service{}
	if err := r.hostClient.Get(ctx, types.NamespacedName{Name: r.config.Name, Namespace: r.config.HostNamespace}, svc); err != nil {
		return err
	}
	_, err = controllerutil.CreateOrPatch(ctx, r.hostClient, secret, func() error {
		metav1.SetMetaDataLabel(&secret.ObjectMeta, managedMetricsLabel, "true")
		secret.Type = corev1.SecretTypeOpaque
		secret.Data = map[string][]byte{kubeconfig.TokenSecretKey: []byte(token), kubeconfig.CADataSecretKey: ca}
		secret.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "Service", Name: svc.Name, UID: svc.UID}}
		return nil
	})
	if err != nil {
		return fmt.Errorf("write metrics secret: %w", err)
	}

	// Take metadata labels from the actual Service, including custom chart versions.
	desired := r.buildServiceMonitor(svc.Labels)
	desired.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "v1", Kind: "Secret", Name: secret.Name, UID: secret.UID}})
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(serviceMonitorGVK)
	_, err = controllerutil.CreateOrPatch(ctx, r.hostClient, currentWithKey(current, desired), func() error {
		current.Object["spec"] = desired.Object["spec"]
		current.SetLabels(desired.GetLabels())
		current.SetAnnotations(desired.GetAnnotations())
		current.SetOwnerReferences(desired.GetOwnerReferences())
		return nil
	})
	if meta.IsNoMatchError(err) {
		klog.FromContext(ctx).Info("ServiceMonitor API unavailable; retrying", "error", err)
		return nil
	}
	return err
}

// cleanup revokes issued tokens before removing credentials. Kubernetes garbage
// collection deletes the ServiceMonitor through its Secret owner, so cleanup
// needs no monitoring API permissions when the chart disables monitoring.
func (r *Reconciler) cleanup(ctx context.Context) error {
	objects := []client.Object{
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: metricsAccount, Namespace: metricsNamespace}},
		&rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: translate.SafeConcatName("vcluster", "sa", metricsAccount, metricsNamespace)}},
		&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: metricsRole}},
	}
	for _, obj := range objects {
		if err := deleteManagedMetricsObject(ctx, r.virtualClient, obj); err != nil {
			return fmt.Errorf("remove metrics identity: %w", err)
		}
	}
	return deleteManagedMetricsObject(ctx, r.hostClient, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: r.secretName(), Namespace: r.config.HostNamespace}})
}

func deleteManagedMetricsObject(ctx context.Context, c client.Client, obj client.Object) error {
	if err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if obj.GetLabels()[managedMetricsLabel] != "true" {
		return nil
	}
	uid := obj.GetUID()
	return client.IgnoreNotFound(c.Delete(ctx, obj, &client.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}}))
}

func currentWithKey(current, desired *unstructured.Unstructured) *unstructured.Unstructured {
	current.SetName(desired.GetName())
	current.SetNamespace(desired.GetNamespace())
	return current
}

func ensureIdentity(ctx context.Context, c client.Client) error {
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: metricsRole}}
	if _, err := controllerutil.CreateOrPatch(ctx, c, role, func() error {
		metav1.SetMetaDataLabel(&role.ObjectMeta, managedMetricsLabel, "true")
		role.Rules = []rbacv1.PolicyRule{{NonResourceURLs: []string{"/metrics", "/metrics/*"}, Verbs: []string{"get"}}}
		role.AggregationRule = nil
		return nil
	}); err != nil {
		return err
	}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: metricsAccount, Namespace: metricsNamespace}}
	if _, err := controllerutil.CreateOrPatch(ctx, c, sa, func() error { metav1.SetMetaDataLabel(&sa.ObjectMeta, managedMetricsLabel, "true"); return nil }); err != nil {
		return err
	}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: translate.SafeConcatName("vcluster", "sa", metricsAccount, metricsNamespace)}}
	if err := c.Get(ctx, client.ObjectKeyFromObject(binding), binding); err != nil && !kerrors.IsNotFound(err) {
		return err
	}
	roleRef := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: metricsRole}
	if binding.ResourceVersion != "" && !equality.Semantic.DeepEqual(binding.RoleRef, roleRef) {
		if err := c.Delete(ctx, binding); err != nil {
			return err
		}
		binding = &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: binding.Name}}
	}
	_, err := controllerutil.CreateOrPatch(ctx, c, binding, func() error {
		metav1.SetMetaDataLabel(&binding.ObjectMeta, managedMetricsLabel, "true")
		binding.RoleRef = roleRef
		binding.Subjects = []rbacv1.Subject{{Kind: "ServiceAccount", Name: metricsAccount, Namespace: metricsNamespace}}
		return nil
	})
	return err
}

func ensureToken(ctx context.Context, kube kubernetes.Interface, existing, clusterDomain string, now time.Time) (string, error) {
	if existing != "" {
		review, err := kube.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{Spec: authenticationv1.TokenReviewSpec{Token: existing}}, metav1.CreateOptions{})
		if err != nil {
			return "", fmt.Errorf("review metrics token: %w", err)
		}
		if review.Status.Authenticated && review.Status.User.Username == "system:serviceaccount:"+metricsNamespace+":"+metricsAccount && !tokenNeedsRenewal(existing, now) {
			return existing, nil
		}
	}
	return serviceaccount.CreateServiceAccountTokenForClusterDomain(ctx, kube, metricsAccount, metricsNamespace, metricsRole, int64(metricsTokenLifetime/time.Second), clusterDomain, log.NewFromExisting(klog.FromContext(ctx), "metrics-token"))
}

func tokenNeedsRenewal(token string, now time.Time) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return true
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return true
	}
	var claims struct {
		ExpiresAt int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.ExpiresAt <= 0 {
		return true
	}
	return !time.Unix(claims.ExpiresAt, 0).After(now.Add(metricsTokenRenewBefore))
}

func (r *Reconciler) buildServiceMonitor(serviceLabels map[string]string) *unstructured.Unstructured {
	sm := &unstructured.Unstructured{}
	sm.SetGroupVersionKind(serviceMonitorGVK)
	sm.SetName(r.monitorName())
	sm.SetNamespace(r.config.HostNamespace)
	labels := map[string]string{}
	for _, key := range []string{"app", "chart", "release", "heritage"} {
		labels[key] = serviceLabels[key]
	}
	for k, v := range r.config.ControlPlane.ServiceMonitor.Labels {
		labels[k] = v
	}
	sm.SetLabels(labels)
	annotations := map[string]string{}
	for k, v := range r.config.ControlPlane.Advanced.GlobalMetadata.Annotations {
		annotations[k] = v
	}
	for k, v := range r.config.ControlPlane.ServiceMonitor.Annotations {
		annotations[k] = v
	}
	endpoints := []interface{}{}
	names := []string{"apiserver", "controller-manager", "syncer"}
	cp := r.config.ControlPlane
	if cp.Distro.K8S.Scheduler.Enabled || cp.Advanced.VirtualScheduler.Enabled { //nolint:staticcheck // SA1019: handle the deprecated scheduler config for older charts
		names = append(names, "scheduler")
	}
	if cp.BackingStore.Etcd.Embedded.Enabled {
		names = append(names, "etcd")
	}
	if !cp.BackingStore.Etcd.Embedded.Enabled && !cp.BackingStore.Etcd.Deploy.Enabled && !cp.BackingStore.Etcd.External.Enabled {
		names = append(names, "kine")
	}
	interval := cp.ServiceMonitor.Interval
	if interval == "" {
		interval = "30s"
	}
	for _, name := range names {
		path := "/metrics"
		if name != "apiserver" {
			path += "/" + name
		}
		endpoints = append(endpoints, map[string]interface{}{
			"interval": interval, "port": "https", "path": path, "scheme": "https",
			"relabelings":   []interface{}{map[string]interface{}{"action": "replace", "targetLabel": "endpoint", "replacement": name}},
			"authorization": map[string]interface{}{"type": "Bearer", "credentials": map[string]interface{}{"name": r.secretName(), "key": kubeconfig.TokenSecretKey}},
			"tlsConfig":     map[string]interface{}{"ca": map[string]interface{}{"secret": map[string]interface{}{"name": r.secretName(), "key": kubeconfig.CADataSecretKey}}},
		})
	}
	sm.Object["spec"] = map[string]interface{}{"selector": ServiceSelector(r.config.Name), "endpoints": endpoints}
	sm.SetAnnotations(annotations)
	return sm
}

// ServiceSelector selects the vCluster Service by its stable identity, so a
// chart upgrade cannot invalidate discovery before the next reconciliation.
// Every ServiceMonitor that scrapes the control plane uses it.
func ServiceSelector(release string) map[string]interface{} {
	return map[string]interface{}{"matchLabels": map[string]interface{}{
		"app":                      "vcluster",
		"release":                  release,
		"vcluster.loft.sh/service": "true",
	}}
}
