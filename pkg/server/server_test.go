package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/loft-sh/vcluster/pkg/authentication/delegatingauthenticator"
	"github.com/loft-sh/vcluster/pkg/config"
	"github.com/loft-sh/vcluster/pkg/constants"
	"github.com/loft-sh/vcluster/pkg/syncer/synccontext"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apiserver/pkg/authentication/authenticator"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/server/dynamiccertificates"
	certutil "k8s.io/client-go/util/cert"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

type staticCertSyncer struct {
	dynamiccertificates.CertKeyContentProvider
}

func (staticCertSyncer) AddListener(dynamiccertificates.Listener) {}

func (staticCertSyncer) RunOnce(context.Context) error { return nil }

func (staticCertSyncer) Run(ctx context.Context, _ int) { <-ctx.Done() }

func TestServeOnListenerTLSAuthorizesInterceptedRequests(t *testing.T) {
	// keep delegated authentication off any cluster the test happens to run in
	t.Setenv("KUBERNETES_SERVICE_HOST", "")

	certPEM, keyPEM, err := certutil.GenerateSelfSignedCertKey("127.0.0.1", nil, nil)
	if err != nil {
		t.Fatalf("generate serving cert: %v", err)
	}
	servingCert, err := dynamiccertificates.NewStaticCertKeyContent("test", certPEM, keyPEM)
	if err != nil {
		t.Fatalf("load serving cert: %v", err)
	}
	rootCAs := x509.NewCertPool()
	if !rootCAs.AppendCertsFromPEM(certPEM) {
		t.Fatal("add serving cert to the root pool")
	}

	var reviews atomic.Int32
	var lastReview atomic.Pointer[authorizationv1.ResourceAttributes]
	var lastUser atomic.Pointer[string]
	virtualClient := fake.NewClientBuilder().
		WithIndex(&corev1.Node{}, constants.IndexByHostName, func(client.Object) []string { return nil }).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				sar, ok := obj.(*authorizationv1.SubjectAccessReview)
				if !ok {
					return c.Create(ctx, obj, opts...)
				}
				reviews.Add(1)
				lastReview.Store(sar.Spec.ResourceAttributes.DeepCopy())
				reviewedUser := sar.Spec.User
				lastUser.Store(&reviewedUser)
				sar.Status.Allowed = false
				return nil
			},
		}).Build()

	// stands in for the filters NewServer installs, which handle these requests with privileged clients
	var mu sync.Mutex
	reached := map[string]int{}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reached[r.Method+" "+r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	})
	reachedCount := func(key string) int {
		mu.Lock()
		defer mu.Unlock()
		return reached[key]
	}

	s := &Server{
		uncachedVirtualClient: virtualClient,
		cachedVirtualClient:   virtualClient,
		certSyncer:            staticCertSyncer{CertKeyContentProvider: servingCert},
		handler:               mux,
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	vConfig := &config.VirtualClusterConfig{}
	vConfig.ControlPlane.Proxy.BindAddress = "127.0.0.1"
	vConfig.ControlPlane.Proxy.Port = port

	stop := make(chan struct{})
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- s.ServeOnListenerTLS(&synccontext.ControllerContext{
			Config:              vConfig,
			StopChan:            stop,
			HostNamespaceClient: virtualClient,
		})
	}()
	t.Cleanup(func() {
		close(stop)
		select {
		case <-serveErr:
		case <-time.After(10 * time.Second):
			t.Error("server did not stop")
		}
	})

	httpClient := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: rootCAs, MinVersion: tls.VersionTLS12}},
	}
	baseURL := fmt.Sprintf("https://127.0.0.1:%d", port)

	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := httpClient.Get(baseURL + "/version")
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		select {
		case err := <-serveErr:
			serveErr <- err
			t.Fatalf("server stopped before serving: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("server did not start serving: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		wantPassed bool
		wantReview authorizationv1.ResourceAttributes
	}{
		{
			name: "services create", method: http.MethodPost, path: "/api/v1/namespaces/default/services", wantStatus: http.StatusForbidden,
			wantReview: authorizationv1.ResourceAttributes{Namespace: "default", Verb: "create", Version: "v1", Resource: "services"},
		},
		{
			name: "services update", method: http.MethodPut, path: "/api/v1/namespaces/default/services/target", wantStatus: http.StatusForbidden,
			wantReview: authorizationv1.ResourceAttributes{Namespace: "default", Verb: "update", Version: "v1", Resource: "services", Name: "target"},
		},
		{
			name: "nodes update", method: http.MethodPut, path: "/api/v1/nodes/target", wantStatus: http.StatusForbidden,
			wantReview: authorizationv1.ResourceAttributes{Verb: "update", Version: "v1", Resource: "nodes", Name: "target"},
		},
		{
			name: "nodes patch", method: http.MethodPatch, path: "/api/v1/nodes/target", wantStatus: http.StatusForbidden,
			wantReview: authorizationv1.ResourceAttributes{Verb: "patch", Version: "v1", Resource: "nodes", Name: "target"},
		},
		{
			name: "nodes/status update", method: http.MethodPut, path: "/api/v1/nodes/target/status", wantStatus: http.StatusForbidden,
			wantReview: authorizationv1.ResourceAttributes{Verb: "update", Version: "v1", Resource: "nodes", Subresource: "status", Name: "target"},
		},
		{
			name: "nodes/status patch", method: http.MethodPatch, path: "/api/v1/nodes/target/status", wantStatus: http.StatusForbidden,
			wantReview: authorizationv1.ResourceAttributes{Verb: "patch", Version: "v1", Resource: "nodes", Subresource: "status", Name: "target"},
		},
		{
			name: "services patch is passed through", method: http.MethodPatch, path: "/api/v1/namespaces/default/services/target", wantStatus: http.StatusOK, wantPassed: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lastReview.Store(nil)
			lastUser.Store(nil)
			reviewsBefore := reviews.Load()
			reachedBefore := reachedCount(tt.method + " " + tt.path)

			req, err := http.NewRequest(tt.method, baseURL+tt.path, strings.NewReader("{}"))
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")
			if tt.method == http.MethodPatch {
				req.Header.Set("Content-Type", "application/merge-patch+json")
			}

			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatalf("send request: %v", err)
			}
			_ = resp.Body.Close()

			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("expected status %d, got %d", tt.wantStatus, resp.StatusCode)
			}

			wantReached, wantReviews := 0, int32(1)
			if tt.wantPassed {
				wantReached, wantReviews = 1, 0
			}
			if got := reachedCount(tt.method+" "+tt.path) - reachedBefore; got != wantReached {
				t.Fatalf("expected the handler to be reached %d times, got %d", wantReached, got)
			}
			if got := reviews.Load() - reviewsBefore; got != wantReviews {
				t.Fatalf("expected %d subject access reviews, got %d", wantReviews, got)
			}
			if tt.wantPassed {
				return
			}

			got := lastReview.Load()
			if got == nil {
				t.Fatal("expected the subject access review to ask about a resource")
			}
			if *got != tt.wantReview {
				t.Fatalf("expected the subject access review to ask about %+v, got %+v", tt.wantReview, *got)
			}

			// the requests carry no credentials, so the review must be about the anonymous user and nobody else
			gotUser := lastUser.Load()
			if gotUser == nil {
				t.Fatal("expected the subject access review to name a user")
			}
			if *gotUser != user.Anonymous {
				t.Fatalf("expected the subject access review to ask about user %q, got %q", user.Anonymous, *gotUser)
			}
		})
	}
}

func TestNewAuthenticator(t *testing.T) {
	const reason = "[invalid bearer token, oidc: email not verified]"
	accept := authenticator.RequestFunc(func(*http.Request) (*authenticator.Response, bool, error) {
		return &authenticator.Response{User: &user.DefaultInfo{Name: "platform"}}, true, nil
	})
	reject := authenticator.RequestFunc(func(*http.Request) (*authenticator.Response, bool, error) {
		return nil, false, errors.New("invalid bearer token")
	})

	tests := []struct {
		name      string
		reason    string
		createErr error
		next      authenticator.Request
		wantOK    bool
		wantErr   string
	}{
		{name: "rejection reason is reported", reason: reason, next: reject, wantErr: "[" + reason + ", invalid bearer token]"},
		{name: "rejection without a reason", next: reject, wantErr: "invalid bearer token"},
		{name: "rejected token can be accepted later", reason: reason, next: accept, wantOK: true, wantErr: "<nil>"},
		{name: "failed review stops the chain", createErr: errors.New("unavailable"), next: accept, wantErr: "unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			virtualClient := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
				Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
					obj.(*authenticationv1.TokenReview).Status.Error = tt.reason
					return tt.createErr
				},
			}).Build()
			req := &http.Request{Header: http.Header{"Authorization": {"Bearer token"}}}

			_, ok, err := newAuthenticator(delegatingauthenticator.New(virtualClient), tt.next).AuthenticateRequest(req)
			if ok != tt.wantOK || fmt.Sprint(err) != tt.wantErr {
				t.Fatalf("expected ok=%t and error %q, got ok=%t and error %v", tt.wantOK, tt.wantErr, ok, err)
			}
		})
	}
}

func TestMetricsAuthNonResources(t *testing.T) {
	wantPaths := map[string]struct{}{
		"/controller-manager/metrics": {},
		"/scheduler/metrics":          {},
		"/metrics/controller-manager": {},
		"/metrics/scheduler":          {},
		"/metrics/etcd":               {},
		"/metrics/kine":               {},
		"/metrics/syncer":             {},
	}

	got := metricsAuthNonResources()
	if len(got) != len(wantPaths) {
		t.Fatalf("expected %d metrics auth paths, got %d", len(wantPaths), len(got))
	}

	for _, pathVerb := range got {
		if _, ok := wantPaths[pathVerb.Path]; !ok {
			t.Fatalf("unexpected metrics auth path %q", pathVerb.Path)
		}
		if pathVerb.Verb != "*" {
			t.Fatalf("expected path %q to delegate all verbs, got %q", pathVerb.Path, pathVerb.Verb)
		}
		delete(wantPaths, pathVerb.Path)
	}
	if len(wantPaths) > 0 {
		t.Fatalf("missing metrics auth paths: %v", wantPaths)
	}
}
