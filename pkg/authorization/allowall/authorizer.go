package allowall

import (
	"context"

	"k8s.io/apiserver/pkg/authorization/authorizer"
)

func New() authorizer.Authorizer {
	return &allowAllAuthorizer{}
}

type allowAllAuthorizer struct{}

func (i *allowAllAuthorizer) Authorize(context.Context, authorizer.Attributes) (authorized authorizer.Decision, reason string, err error) {
	return authorizer.DecisionAllow, "", nil
}

// ConditionsAwareAuthorize implements authorizer.Authorizer for an authorizer that only makes unconditional decisions.
func (i *allowAllAuthorizer) ConditionsAwareAuthorize(ctx context.Context, a authorizer.Attributes) authorizer.ConditionsAwareDecision {
	return authorizer.ConditionsAwareDecisionFromParts(i.Authorize(ctx, a))
}

// EvaluateConditions implements authorizer.Authorizer. Conditions are not supported, so it fails closed.
func (i *allowAllAuthorizer) EvaluateConditions(context.Context, authorizer.ConditionsAwareDecision, authorizer.ConditionsData) (authorizer.Decision, string, error) {
	return authorizer.DecisionDeny, "", authorizer.ErrorConditionEvaluationNotSupported
}
