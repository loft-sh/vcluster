package handler

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
)

// TestConnectionLevelBalancing documents current behavior, not a fix. The TCP
// balancer models a Service choosing a ready endpoint once per connection.
// Each endpoint uses the real vCluster impersonating API handler and a local
// test server in place of its virtual apiserver.
func TestConnectionLevelBalancing(t *testing.T) {
	var writes [2]atomic.Int32
	nextEvent := make(chan struct{})
	var frontends [2]*httptest.Server
	for i := range frontends {
		i := i
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Impersonate-User") != "controller" {
				t.Errorf("replica %d: impersonated user = %q", i, r.Header.Get("Impersonate-User"))
			}
			if r.URL.Query().Get("watch") == "true" {
				w.Header().Set("X-Test-Replica", fmt.Sprint(i))
				w.WriteHeader(http.StatusOK)
				fmt.Fprintln(w, "first")
				w.(http.Flusher).Flush()
				select {
				case <-nextEvent:
					fmt.Fprintln(w, "second")
					w.(http.Flusher).Flush()
				case <-r.Context().Done():
				}
				return
			}
			writes[i].Add(1)
			w.Header().Set("X-Test-Replica", fmt.Sprint(i))
			w.WriteHeader(http.StatusCreated)
		}))
		t.Cleanup(backend.Close)
		h := ImpersonatingHandler("", &rest.Config{Host: backend.URL})
		frontends[i] = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r.WithContext(request.WithUser(r.Context(), &user.DefaultInfo{Name: "controller"})))
		}))
		frontends[i].EnableHTTP2 = true
		frontends[i].StartTLS()
		t.Cleanup(frontends[i].Close)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var next atomic.Uint32
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			downstream, err := listener.Accept()
			if err != nil {
				return
			}
			target := int((next.Add(1) - 1) % 2)
			upstream, err := net.Dial("tcp", frontends[target].Listener.Addr().String())
			if err != nil {
				downstream.Close()
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer downstream.Close()
				defer upstream.Close()
				done := make(chan struct{})
				go func() { _, _ = io.Copy(upstream, downstream); close(done) }()
				_, _ = io.Copy(downstream, upstream)
				upstream.Close()
				downstream.Close()
				<-done
			}()
		}
	}()
	t.Cleanup(func() { listener.Close(); wg.Wait() })
	client := frontends[0].Client()
	t.Cleanup(client.CloseIdleConnections)
	url := "https://" + listener.Addr().String() + "/api/v1/namespaces/default/configmaps"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	watchReq, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"?watch=true", nil)
	if err != nil {
		t.Fatal(err)
	}
	watch, err := client.Do(watchReq)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Body.Close()
	if watch.ProtoMajor != 2 || watch.Header.Get("X-Test-Replica") != "0" {
		t.Fatalf("watch: protocol=%s replica=%s", watch.Proto, watch.Header.Get("X-Test-Replica"))
	}
	reader := bufio.NewReader(watch.Body)
	if line, err := reader.ReadString('\n'); err != nil || line != "first\n" {
		t.Fatalf("first watch event: %q, %v", line, err)
	}
	for n := 0; n < 12; n++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusCreated || resp.Header.Get("X-Test-Replica") != "0" {
			t.Fatalf("request %d: protocol=%s status=%d replica=%s", n, resp.Proto, resp.StatusCode, resp.Header.Get("X-Test-Replica"))
		}
	}
	if got := writes[0].Load(); got != 12 {
		t.Fatalf("replica 0 writes = %d, want 12", got)
	}
	if got := writes[1].Load(); got != 0 {
		t.Fatalf("replica 1 writes = %d, want 0", got)
	}
	close(nextEvent)
	if line, err := reader.ReadString('\n'); err != nil || line != "second\n" {
		t.Fatalf("second watch event: %q, %v", line, err)
	}
	watch.Body.Close()
	client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.ProtoMajor != 2 || resp.StatusCode != http.StatusCreated || resp.Header.Get("X-Test-Replica") != "1" {
		t.Fatalf("new connection: protocol=%s replica=%s", resp.Proto, resp.Header.Get("X-Test-Replica"))
	}
}
