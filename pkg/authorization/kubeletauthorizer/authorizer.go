package kubeletauthorizer

import (
	"context"
	"strings"

	"github.com/loft-sh/vcluster/pkg/authorization/delegatingauthorizer"
	"github.com/loft-sh/vcluster/pkg/server/filters"
	"github.com/loft-sh/vcluster/pkg/util/clienthelper"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type PathVerb struct {
	Path string
	Verb string
}

func New(uncachedVirtualClient client.Client) authorizer.Authorizer {
	return &kubeletAuthorizer{
		uncachedVirtualClient: uncachedVirtualClient,

		cache: delegatingauthorizer.NewCache(),
	}
}

type kubeletAuthorizer struct {
	uncachedVirtualClient client.Client

	cache *delegatingauthorizer.Cache
}

func (l *kubeletAuthorizer) Authorize(ctx context.Context, a authorizer.Attributes) (authorized authorizer.Decision, reason string, err error) { // get node name
	nodeName, ok := filters.NodeNameFrom(ctx)
	if !ok {
		return authorizer.DecisionNoOpinion, "", nil
	} else if a.IsResourceRequest() {
		return authorizer.DecisionDeny, "forbidden", nil
	}

	// check if in cache
	authorized, reason, exists := l.cache.Get(a)
	if exists {
		return authorized, reason, nil
	}

	// check if request is allowed in the target cluster
	accessReview := &authorizationv1.SubjectAccessReview{
		ObjectMeta: metav1.ObjectMeta{},
		Spec: authorizationv1.SubjectAccessReviewSpec{
			User:   a.GetUser().GetName(),
			UID:    a.GetUser().GetUID(),
			Groups: a.GetUser().GetGroups(),
			Extra:  clienthelper.ConvertExtra(a.GetUser().GetExtra()),
		},
	}

	// check what kind of request it is
	if filters.IsKubeletStats(a.GetPath()) {
		accessReview.Spec.ResourceAttributes = &authorizationv1.ResourceAttributes{
			Verb:        "get",
			Group:       corev1.SchemeGroupVersion.Group,
			Version:     corev1.SchemeGroupVersion.Version,
			Resource:    "nodes",
			Subresource: "stats",
			Name:        nodeName,
		}
	} else if filters.IsKubeletMetrics(a.GetPath()) {
		accessReview.Spec.ResourceAttributes = &authorizationv1.ResourceAttributes{
			Verb:        "get",
			Group:       corev1.SchemeGroupVersion.Group,
			Version:     corev1.SchemeGroupVersion.Version,
			Resource:    "nodes",
			Subresource: "metrics",
			Name:        nodeName,
		}
	} else if filters.IsKubeletPods(a.GetPath()) || strings.HasPrefix(a.GetPath(), "/containerLogs/") {
		// /pods and /containerLogs/... are accessed via the kubelet proxy; map to nodes/proxy
		// so the existing ClusterRole grant (nodes/proxy) covers them
		accessReview.Spec.ResourceAttributes = &authorizationv1.ResourceAttributes{
			Verb:        "get",
			Group:       corev1.SchemeGroupVersion.Group,
			Version:     corev1.SchemeGroupVersion.Version,
			Resource:    "nodes",
			Subresource: "proxy",
			Name:        nodeName,
		}
	} else {
		accessReview.Spec.NonResourceAttributes = &authorizationv1.NonResourceAttributes{
			Path: a.GetPath(),
			Verb: a.GetVerb(),
		}
	}

	err = l.uncachedVirtualClient.Create(ctx, accessReview)
	if err != nil {
		return authorizer.DecisionDeny, "", err
	} else if accessReview.Status.Allowed && !accessReview.Status.Denied {
		l.cache.Set(a, authorizer.DecisionAllow, "")
		return authorizer.DecisionAllow, "", nil
	}

	return authorizer.DecisionDeny, accessReview.Status.Reason, nil
}

// ConditionsAwareAuthorize implements authorizer.Authorizer for an authorizer that only makes unconditional decisions.
func (l *kubeletAuthorizer) ConditionsAwareAuthorize(ctx context.Context, a authorizer.Attributes) authorizer.ConditionsAwareDecision {
	return authorizer.ConditionsAwareDecisionFromParts(l.Authorize(ctx, a))
}

// EvaluateConditions implements authorizer.Authorizer. Conditions are not supported, so it fails closed.
func (l *kubeletAuthorizer) EvaluateConditions(context.Context, authorizer.ConditionsAwareDecision, authorizer.ConditionsData) (authorizer.Decision, string, error) {
	return authorizer.DecisionDeny, "", authorizer.ErrorConditionEvaluationNotSupported
}
