package token

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"gotest.tools/assert"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

// testToken returns an unsigned JWT with claims as payload.
func testToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	assert.NilError(t, err)
	return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256"}`)) + "." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func TestParseClaims(t *testing.T) {
	testCases := []struct {
		name        string
		token       string
		wantIssued  int64
		wantExpiry  int64
		expectError bool
	}{
		{
			name:       "exp claim",
			token:      testToken(t, map[string]any{"iat": 1000, "exp": 4607}),
			wantIssued: 1000,
			wantExpiry: 4607,
		},
		{
			name:       "warnafter claim of an extended token",
			token:      testToken(t, map[string]any{"iat": 1000, "exp": 1000 + 365*24*3600, "kubernetes.io": map[string]any{"warnafter": 4607}}),
			wantIssued: 1000,
			wantExpiry: 4607,
		},
		{
			name:        "not a JWT",
			token:       "token",
			expectError: true,
		},
		{
			name:        "payload is not base64",
			token:       "a.!!!.c",
			expectError: true,
		},
		{
			name:        "no iat claim",
			token:       testToken(t, map[string]any{"exp": 4607}),
			expectError: true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			claims, err := ParseClaims(testCase.token)
			if testCase.expectError {
				assert.Assert(t, err != nil)
				return
			}
			assert.NilError(t, err)
			assert.Equal(t, claims.IssuedAt.Unix(), testCase.wantIssued)
			assert.Equal(t, claims.Expiry.Unix(), testCase.wantExpiry)
		})
	}
}

func TestScheduleRefresh(t *testing.T) {
	issued := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	hour := 3607 * time.Second
	at := func(lifetime time.Duration) time.Time {
		return issued.Add(time.Duration(float64(lifetime) * 0.8))
	}

	testCases := []struct {
		name     string
		token    string
		lifetime time.Duration
		want     Schedule
	}{
		{
			name:     "token with the requested lifetime",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(hour).Unix()}),
			lifetime: hour,
			want:     Schedule{At: at(hour)},
		},
		{
			name:     "ten year token of an older version",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(87600 * time.Hour).Unix()}),
			lifetime: hour,
			want:     Schedule{At: at(87600 * time.Hour), Legacy: true},
		},
		{
			// An API server with a maximum token lifetime gave the ten year
			// request of an older version a day.
			name:     "legacy token that the API server made shorter",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(24 * time.Hour).Unix()}),
			lifetime: hour,
			want:     Schedule{At: at(24 * time.Hour), Legacy: true},
		},
		{
			name:     "legacy token of one hour for a projection of ten minutes",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(time.Hour).Unix()}),
			lifetime: 10 * time.Minute,
			want:     Schedule{At: issued.Add(48 * time.Minute), Legacy: true},
		},
		{
			name:     "extended token uses warnafter",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(8760 * time.Hour).Unix(), "kubernetes.io": map[string]any{"warnafter": issued.Add(hour).Unix()}}),
			lifetime: hour,
			want:     Schedule{At: at(hour)},
		},
		{
			name:     "token that the API server made shorter keeps the margin",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(10 * time.Minute).Unix()}),
			lifetime: hour,
			want:     Schedule{At: issued.Add(6 * time.Minute)},
		},
		{
			name:     "shortest token keeps the margin",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(10 * time.Minute).Unix()}),
			lifetime: 10 * time.Minute,
			want:     Schedule{At: issued.Add(6 * time.Minute)},
		},
		{
			name:     "margin stops at half of the lifetime",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(6 * time.Minute).Unix()}),
			lifetime: 6 * time.Minute,
			want:     Schedule{At: issued.Add(3 * time.Minute)},
		},
		{
			name:     "token of twenty minutes is due at the fraction",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(20 * time.Minute).Unix()}),
			lifetime: 20 * time.Minute,
			want:     Schedule{At: at(20 * time.Minute)},
		},
		{
			name:     "small difference is not a legacy token",
			token:    testToken(t, map[string]any{"iat": issued.Unix(), "exp": issued.Add(hour).Unix()}),
			lifetime: time.Hour,
			want:     Schedule{At: at(hour)},
		},
		{
			name:     "token that cannot be read",
			token:    "garbage",
			lifetime: hour,
			want:     Schedule{},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			got := ScheduleRefresh(testCase.token, testCase.lifetime, 0.8)
			assert.Equal(t, got.Legacy, testCase.want.Legacy)
			assert.Assert(t, got.At.Equal(testCase.want.At), "got %s, want %s", got.At, testCase.want.At)
		})
	}
}

func TestRequestPodToken(t *testing.T) {
	testCases := []struct {
		name           string
		pod            *corev1.Pod
		source         *corev1.ServiceAccountTokenProjection
		returnedToken  string
		wantAccount    string
		wantAudiences  []string
		wantExpiration int64
		expectError    bool
	}{
		{
			name: "default audiences and lifetime",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web-uid"},
				Spec:       corev1.PodSpec{ServiceAccountName: "builder"},
			},
			source:         &corev1.ServiceAccountTokenProjection{Path: "token"},
			returnedToken:  "new-token",
			wantAccount:    "builder",
			wantAudiences:  []string{"https://kubernetes.default.svc.cluster.local", "https://kubernetes.default.svc", "https://kubernetes.default"},
			wantExpiration: DefaultExpirationSeconds,
		},
		{
			name: "audience and lifetime of the projection",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web-uid"},
			},
			source:         &corev1.ServiceAccountTokenProjection{Path: "token", Audience: "vault", ExpirationSeconds: ptr.To[int64](7200)},
			returnedToken:  "new-token",
			wantAccount:    "default",
			wantAudiences:  []string{"vault"},
			wantExpiration: 7200,
		},
		{
			name: "lifetime of the injected kube-api-access volume",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web-uid"},
			},
			source:         &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: ptr.To(InjectedExpirationSeconds)},
			returnedToken:  "new-token",
			wantAccount:    "default",
			wantAudiences:  []string{"https://kubernetes.default.svc.cluster.local", "https://kubernetes.default.svc", "https://kubernetes.default"},
			wantExpiration: 24 * 60 * 60,
		},
		{
			name: "empty token",
			pod: &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "team", UID: "web-uid"},
			},
			source:      &corev1.ServiceAccountTokenProjection{Path: "token"},
			expectError: true,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			var request *authenticationv1.TokenRequest
			var account string
			clientset := fake.NewClientset()
			clientset.PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
				create := action.(k8stesting.CreateAction)
				account = create.(k8stesting.CreateActionImpl).Name
				request = create.GetObject().(*authenticationv1.TokenRequest).DeepCopy()
				response := request.DeepCopy()
				response.Status.Token = testCase.returnedToken
				return true, response, nil
			})

			token, err := RequestPodToken(context.Background(), clientset, testCase.pod, testCase.source, "cluster.local")
			if testCase.expectError {
				assert.Assert(t, err != nil)
				return
			}
			assert.NilError(t, err)
			assert.Equal(t, token, testCase.returnedToken)
			assert.Equal(t, account, testCase.wantAccount)
			assert.DeepEqual(t, request.Spec.Audiences, testCase.wantAudiences)
			assert.Equal(t, *request.Spec.ExpirationSeconds, testCase.wantExpiration)
			assert.DeepEqual(t, *request.Spec.BoundObjectRef, authenticationv1.BoundObjectReference{
				APIVersion: "v1",
				Kind:       "Pod",
				Name:       testCase.pod.Name,
				UID:        testCase.pod.UID,
			})
		})
	}
}

// TestLifetime makes sure that only the lifetime of the injected
// kube-api-access volume becomes one day. The syncer requests each other
// lifetime as the projection gives it.
func TestLifetime(t *testing.T) {
	testCases := []struct {
		name              string
		expirationSeconds *int64
		want              time.Duration
	}{
		{name: "no lifetime", want: time.Hour},
		{name: "API server default", expirationSeconds: ptr.To[int64](3600), want: time.Hour},
		{name: "injected kube-api-access volume", expirationSeconds: ptr.To[int64](3607), want: 24 * time.Hour},
		{name: "one second shorter than the injected volume", expirationSeconds: ptr.To[int64](3606), want: 3606 * time.Second},
		{name: "one second longer than the injected volume", expirationSeconds: ptr.To[int64](3608), want: 3608 * time.Second},
		{name: "minimum lifetime", expirationSeconds: ptr.To[int64](600), want: 10 * time.Minute},
		{name: "two days", expirationSeconds: ptr.To[int64](172800), want: 48 * time.Hour},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			source := &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: testCase.expirationSeconds}
			assert.Equal(t, Lifetime(source), testCase.want)
		})
	}
}
