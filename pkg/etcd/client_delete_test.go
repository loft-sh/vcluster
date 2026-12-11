package etcd

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gotest.tools/v3/assert"
)

func TestDeleteKine(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		revision     int64
		afterRead    func(*kineDeleteServer)
		readErr      error
		txnErr       error
		wantRevision int64
		wantConflict bool
		wantCode     codes.Code
	}{
		{name: "existing key is removed", revision: 42},
		{name: "missing key is already deleted"},
		{
			name: "concurrent update returns conflict", revision: 42,
			afterRead:    func(s *kineDeleteServer) { s.revision = 43 },
			wantRevision: 43, wantConflict: true,
		},
		{
			name: "concurrent removal is already deleted", revision: 42,
			afterRead: func(s *kineDeleteServer) { s.revision = 0 },
		},
		{
			name: "read error is returned", revision: 42,
			readErr:      status.Error(codes.PermissionDenied, "read denied"),
			wantRevision: 42, wantCode: codes.PermissionDenied,
		},
		{
			name: "transaction error is returned", revision: 42,
			txnErr:       status.Error(codes.PermissionDenied, "delete denied"),
			wantRevision: 42, wantCode: codes.PermissionDenied,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := &kineDeleteServer{
				revision: tt.revision, afterRead: tt.afterRead,
				readErr: tt.readErr, txnErr: tt.txnErr,
			}
			c := newKineDeleteClient(t, server)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			err := c.Delete(ctx, "/registry/test")
			switch {
			case tt.wantConflict:
				assert.Assert(t, errors.Is(err, ErrConflict), "expected conflict, got %v", err)
			case tt.wantCode != codes.OK:
				assert.Equal(t, status.Code(err), tt.wantCode)
			default:
				assert.NilError(t, err)
			}
			assert.Equal(t, server.currentRevision(), tt.wantRevision, "delete must change the backing store, not merely return nil")

			if err == nil {
				assert.NilError(t, c.Delete(ctx, "/registry/test"), "deleting again must be idempotent")
				assert.Equal(t, server.currentRevision(), int64(0))
			}
		})
	}
}

func newKineDeleteClient(t *testing.T, server *kineDeleteServer) *client {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NilError(t, err)
	grpcServer := grpc.NewServer()
	etcdserverpb.RegisterKVServer(grpcServer, server)
	go func() { _ = grpcServer.Serve(listener) }()
	t.Cleanup(func() {
		grpcServer.Stop()
		_ = listener.Close()
	})

	etcdClient, err := clientv3.New(clientv3.Config{
		Endpoints:   []string{listener.Addr().String()},
		DialTimeout: 5 * time.Second,
	})
	assert.NilError(t, err)
	t.Cleanup(func() { _ = etcdClient.Close() })
	return &client{c: etcdClient}
}

// kineDeleteServer models the two transaction shapes Kine accepts. Since
// v0.17.6.vcluster.0, its SQL delete requires the current modification revision:
// an unconditional Get+Delete transaction supplies zero and returns
// Succeeded:false without an RPC error for a live key. Exercise the real client
// over gRPC so an injected delete callback cannot hide that response.
type kineDeleteServer struct {
	etcdserverpb.UnimplementedKVServer
	mu        sync.Mutex
	revision  int64
	afterRead func(*kineDeleteServer)
	readErr   error
	txnErr    error
}

func (s *kineDeleteServer) currentRevision() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revision
}

func (s *kineDeleteServer) rangeResponse(key []byte) *etcdserverpb.RangeResponse {
	response := &etcdserverpb.RangeResponse{Header: &etcdserverpb.ResponseHeader{Revision: 100}}
	if s.revision != 0 {
		response.Kvs = []*mvccpb.KeyValue{{Key: key, ModRevision: s.revision}}
		response.Count = 1
	}
	return response
}

func (s *kineDeleteServer) Range(_ context.Context, request *etcdserverpb.RangeRequest) (*etcdserverpb.RangeResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readErr != nil {
		return nil, s.readErr
	}
	response := s.rangeResponse(request.Key)
	if s.afterRead != nil {
		s.afterRead(s)
		s.afterRead = nil
	}
	return response, nil
}

func (s *kineDeleteServer) Txn(_ context.Context, request *etcdserverpb.TxnRequest) (*etcdserverpb.TxnResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.txnErr != nil {
		return nil, s.txnErr
	}

	var key []byte
	var revision int64
	switch {
	case len(request.Compare) == 0 && len(request.Failure) == 0 &&
		len(request.Success) == 2 && request.Success[0].GetRequestRange() != nil &&
		request.Success[1].GetRequestDeleteRange() != nil:
		key = request.Success[1].GetRequestDeleteRange().Key
	case len(request.Compare) == 1 &&
		request.Compare[0].Target == etcdserverpb.Compare_MOD &&
		request.Compare[0].Result == etcdserverpb.Compare_EQUAL &&
		len(request.Success) == 1 && request.Success[0].GetRequestDeleteRange() != nil &&
		len(request.Failure) == 1 && request.Failure[0].GetRequestRange() != nil:
		key = request.Success[0].GetRequestDeleteRange().Key
		revision = request.Compare[0].GetModRevision()
	default:
		return nil, status.Error(codes.Unimplemented, "unsupported Kine transaction")
	}

	response := &etcdserverpb.TxnResponse{Header: &etcdserverpb.ResponseHeader{Revision: 100}}
	if s.revision != 0 && s.revision != revision {
		response.Responses = []*etcdserverpb.ResponseOp{{
			Response: &etcdserverpb.ResponseOp_ResponseRange{ResponseRange: s.rangeResponse(key)},
		}}
		return response, nil
	}
	if s.revision == 0 && revision != 0 {
		response.Responses = []*etcdserverpb.ResponseOp{{
			Response: &etcdserverpb.ResponseOp_ResponseRange{ResponseRange: s.rangeResponse(key)},
		}}
		return response, nil
	}
	s.revision = 0
	response.Succeeded = true
	response.Responses = []*etcdserverpb.ResponseOp{{
		Response: &etcdserverpb.ResponseOp_ResponseDeleteRange{
			ResponseDeleteRange: &etcdserverpb.DeleteRangeResponse{Deleted: 1},
		},
	}}
	return response, nil
}
