package server

import (
	"context"
	"testing"

	"k8s.io/client-go/rest"
)

// Kubernetes 1.37 reads feature gates unconditionally in the admission webhook plugins, so building the
// chain with a nil feature gate panics. This test builds the chain the way the server does.
func TestInitAdmissionBuildsChain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	chain, err := initAdmission(ctx, &rest.Config{Host: "https://127.0.0.1:1"})
	if err != nil {
		t.Fatalf("init admission: %v", err)
	}
	if chain == nil {
		t.Fatal("expected an admission chain")
	}
}
