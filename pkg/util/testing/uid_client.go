package testing

import (
	"context"
	"fmt"
	"sync/atomic"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// uidClient is a client that gives each object that it creates a UID.
type uidClient struct {
	client.Client
	created *atomic.Int64
}

// WithUIDs returns a client that gives each object that it creates a UID, as
// the API server does. The fake client does not set a UID.
func WithUIDs(c client.Client) client.Client {
	return uidClient{Client: c, created: &atomic.Int64{}}
}

func (c uidClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if obj.GetUID() == "" {
		obj.SetUID(types.UID(fmt.Sprintf("uid-%d", c.created.Add(1))))
	}
	return c.Client.Create(ctx, obj, opts...)
}
