package filters

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gotest.tools/v3/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	syncertesting "github.com/loft-sh/vcluster/pkg/syncer/testing"
)

// The request is authorized for the node named in the URL, so only that node may change on the host.
func TestWithNodeChangesUsesTheNodeNameFromTheURL(t *testing.T) {
	const urlNode, otherNode = "node-a", "node-b"
	const changedLabel = "changed"

	newNode := func(name string) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"kubernetes.io/hostname": name}},
			Status:     corev1.NodeStatus{Capacity: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")}},
		}
	}

	testCases := []struct {
		name        string
		patch       bool
		subresource string
		bodyNode    string
		bodyName    string
		wantStatus  int
		wantPassed  bool
		wantChanged string
	}{
		{
			name:       "update with another node in the body",
			bodyNode:   otherNode,
			bodyName:   otherNode,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:        "status update with another node in the body",
			subresource: "status",
			bodyNode:    otherNode,
			bodyName:    otherNode,
			wantStatus:  http.StatusBadRequest,
		},
		{
			name:       "update with no name in the body",
			bodyNode:   urlNode,
			bodyName:   "",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:        "proxy update is passed on",
			subresource: "proxy",
			bodyNode:    otherNode,
			bodyName:    otherNode,
			wantStatus:  http.StatusOK,
			wantPassed:  true,
		},
		{
			name:        "update with the node from the URL in the body",
			bodyNode:    urlNode,
			bodyName:    urlNode,
			wantStatus:  http.StatusOK,
			wantChanged: urlNode,
		},
		{
			// the dry run of the patch returns the body, as the virtual API server would
			name:        "patch of the node from the URL",
			patch:       true,
			bodyNode:    urlNode,
			bodyName:    urlNode,
			wantStatus:  http.StatusOK,
			wantChanged: urlNode,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			test := syncertesting.SyncTest{
				InitialVirtualState:  []runtime.Object{newNode(urlNode), newNode(otherNode)},
				InitialPhysicalState: []runtime.Object{newNode(urlNode), newNode(otherNode)},
			}
			pClient, vClient, _ := test.Setup()

			body := &corev1.Node{}
			assert.NilError(t, vClient.Get(t.Context(), client.ObjectKey{Name: tc.bodyNode}, body))
			body.Name = tc.bodyName
			body.Labels[changedLabel] = "true"
			body.Status.Capacity[corev1.ResourceCPU] = resource.MustParse("999")
			rawBody, err := json.Marshal(body)
			assert.NilError(t, err)

			path := "/api/v1/nodes/" + urlNode
			if tc.subresource != "" {
				path += "/" + tc.subresource
			}
			method, verb, contentType := http.MethodPut, "update", "application/json"
			if tc.patch {
				// a whole object is also a valid merge patch
				method, verb, contentType = http.MethodPatch, "patch", "application/merge-patch+json"
			}
			req := httptest.NewRequest(method, path, bytes.NewReader(rawBody))
			req.Header.Set("Content-Type", contentType)
			req = req.WithContext(request.WithRequestInfo(req.Context(), &request.RequestInfo{
				IsResourceRequest: true,
				Verb:              verb,
				APIVersion:        "v1",
				Resource:          "nodes",
				Subresource:       tc.subresource,
				Name:              urlNode,
			}))

			// stands in for the syncer, which copies the host change back to the virtual node
			if tc.wantChanged != "" {
				go syncLabelsBack(t.Context(), pClient, vClient, tc.wantChanged, changedLabel)
			}

			passed := false
			next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				passed = true
				w.WriteHeader(http.StatusOK)
			})
			// stands in for the virtual API server, which the filter asks for a dry run of a patch
			dryRunServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(rawBody)
			}))
			defer dryRunServer.Close()

			recorder := httptest.NewRecorder()
			WithNodeChanges(t.Context(), next, pClient, vClient, &rest.Config{Host: dryRunServer.URL}).ServeHTTP(recorder, req)

			assert.Equal(t, recorder.Code, tc.wantStatus, "response: %s", recorder.Body.String())
			assert.Equal(t, passed, tc.wantPassed)

			for _, name := range []string{urlNode, otherNode} {
				hostNode := &corev1.Node{}
				assert.NilError(t, pClient.Get(t.Context(), client.ObjectKey{Name: name}, hostNode))

				_, labeled := hostNode.Labels[changedLabel]
				assert.Equal(t, labeled, name == tc.wantChanged, "label on host node %s", name)
				assert.Equal(t, hostNode.Status.Capacity.Cpu().String(), "4", "capacity of host node %s", name)
			}
		})
	}
}

func syncLabelsBack(ctx context.Context, pClient, vClient client.Client, name, label string) {
	_ = wait.PollUntilContextTimeout(ctx, 50*time.Millisecond, 5*time.Second, true, func(ctx context.Context) (bool, error) {
		hostNode := &corev1.Node{}
		if err := pClient.Get(ctx, client.ObjectKey{Name: name}, hostNode); err != nil {
			return false, nil
		}
		if _, ok := hostNode.Labels[label]; !ok {
			return false, nil
		}

		virtualNode := &corev1.Node{}
		if err := vClient.Get(ctx, client.ObjectKey{Name: name}, virtualNode); err != nil {
			return false, nil
		}
		virtualNode.Labels = hostNode.Labels
		return true, vClient.Update(ctx, virtualNode)
	})
}
