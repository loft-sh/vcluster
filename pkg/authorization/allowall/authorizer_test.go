package allowall

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apiserver/pkg/authorization/authorizer"
)

func TestAuthorizerContract(t *testing.T) {
	a := New()
	attrs := authorizer.AttributesRecord{Verb: "get", Resource: "pods"}

	decision, _, err := a.Authorize(context.Background(), attrs)
	if err != nil || decision != authorizer.DecisionAllow {
		t.Fatalf("Authorize = %v, %v, want allow", decision, err)
	}

	// an authorizer that is not conditions aware has to return the same result as Authorize
	conditional := a.ConditionsAwareAuthorize(context.Background(), attrs)
	if !conditional.IsAllow() {
		t.Fatalf("ConditionsAwareAuthorize = %v, want allowed", conditional)
	}

	// and has to fail closed when asked to evaluate conditions
	decision, _, err = a.EvaluateConditions(context.Background(), conditional, nil)
	if decision != authorizer.DecisionDeny || !errors.Is(err, authorizer.ErrorConditionEvaluationNotSupported) {
		t.Fatalf("EvaluateConditions = %v, %v, want deny with ErrorConditionEvaluationNotSupported", decision, err)
	}
}
