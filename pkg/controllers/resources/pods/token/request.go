package token

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// DefaultExpirationSeconds is the token lifetime that the API server sets on a
// projection that does not set a lifetime.
const DefaultExpirationSeconds int64 = 3600

// InjectedExpirationSeconds is the token lifetime of the kube-api-access
// volume that the service account admission plugin adds to a pod.
const InjectedExpirationSeconds int64 = 3607

// InjectedTokenLifetime is the lifetime of the tokens that the syncer issues
// for a projection with InjectedExpirationSeconds. A leaked token expires
// after one day. If the syncer stops, its tokens stay valid for some hours.
const InjectedTokenLifetime = 24 * time.Hour

// ServiceAccountName returns the name of the service account of vPod.
func ServiceAccountName(vPod *corev1.Pod) string {
	if vPod.Spec.ServiceAccountName != "" {
		return vPod.Spec.ServiceAccountName
	}
	if vPod.Spec.DeprecatedServiceAccount != "" {
		return vPod.Spec.DeprecatedServiceAccount
	}
	return "default"
}

// Audiences returns the audiences of a token for source. The default audiences
// follow the cluster domain of the virtual API server.
func Audiences(source *corev1.ServiceAccountTokenProjection, clusterDomain string) []string {
	if source.Audience != "" {
		return []string{source.Audience}
	}
	if clusterDomain == "" {
		clusterDomain = "cluster.local"
	}
	return []string{"https://kubernetes.default.svc." + clusterDomain, "https://kubernetes.default.svc", "https://kubernetes.default"}
}

// Lifetime returns the token lifetime that the syncer requests for source.
// A projection with InjectedExpirationSeconds gets InjectedTokenLifetime.
// The syncer cannot tell the injected volume from a projection that sets
// the same value, thus both get InjectedTokenLifetime. Each other projection
// gets the lifetime that it requests.
func Lifetime(source *corev1.ServiceAccountTokenProjection) time.Duration {
	seconds := DefaultExpirationSeconds
	if source.ExpirationSeconds != nil && *source.ExpirationSeconds > 0 {
		seconds = *source.ExpirationSeconds
	}
	if seconds == InjectedExpirationSeconds {
		return InjectedTokenLifetime
	}
	return time.Duration(seconds) * time.Second
}

// RequestPodToken requests a token for the service account of vPod. The token
// is bound to vPod and has the audiences and the lifetime of source.
func RequestPodToken(ctx context.Context, vClient kubernetes.Interface, vPod *corev1.Pod, source *corev1.ServiceAccountTokenProjection, clusterDomain string) (string, error) {
	expirationSeconds := int64(Lifetime(source) / time.Second)
	token, err := vClient.CoreV1().ServiceAccounts(vPod.Namespace).CreateToken(ctx, ServiceAccountName(vPod), &authenticationv1.TokenRequest{
		Spec: authenticationv1.TokenRequestSpec{
			Audiences: Audiences(source, clusterDomain),
			BoundObjectRef: &authenticationv1.BoundObjectReference{
				APIVersion: corev1.SchemeGroupVersion.String(),
				Kind:       "Pod",
				Name:       vPod.Name,
				UID:        vPod.UID,
			},
			ExpirationSeconds: &expirationSeconds,
		},
	}, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("create token: %w", err)
	} else if token.Status.Token == "" {
		return "", errors.New("received empty token")
	}

	return token.Status.Token, nil
}

// Claims contains the times of a token that the refresh uses.
type Claims struct {
	// IssuedAt is the time of the iat claim.
	IssuedAt time.Time

	// Expiry is the time of the warnafter claim if the token has one, else the
	// time of the exp claim. The API server sets warnafter when it makes the
	// token live longer than the request.
	Expiry time.Time
}

// ParseClaims reads the claims of token. It does not verify the signature,
// because the syncer itself received the token from the API server.
func ParseClaims(token string) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, errors.New("token is not a JWT")
	}

	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return Claims{}, fmt.Errorf("decode token payload: %w", err)
	}

	raw := struct {
		IssuedAt   int64 `json:"iat"`
		Expiry     int64 `json:"exp"`
		Kubernetes struct {
			WarnAfter int64 `json:"warnafter"`
		} `json:"kubernetes.io"`
	}{}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return Claims{}, fmt.Errorf("parse token payload: %w", err)
	}

	expiry := raw.Expiry
	if raw.Kubernetes.WarnAfter > 0 {
		expiry = raw.Kubernetes.WarnAfter
	}
	if raw.IssuedAt <= 0 || expiry <= raw.IssuedAt {
		return Claims{}, errors.New("token has no valid iat and exp claims")
	}

	return Claims{IssuedAt: time.Unix(raw.IssuedAt, 0), Expiry: time.Unix(expiry, 0)}, nil
}

// Schedule tells when the syncer must replace a token.
type Schedule struct {
	// At is the time to replace the token. The zero time means now. For a
	// legacy token, At is the latest time from the claims of the token. The
	// syncer can replace a legacy token before At.
	At time.Time

	// Legacy is true when the token lives longer than the projection requests.
	// Versions before the refresh issued such tokens with a ten year lifetime.
	Legacy bool
}

// refreshMargin is the time that must stay before a token expires when the
// syncer replaces it. The kubelet can need two minutes to update a token file
// from a secret, and client-go reads the file again each minute.
const refreshMargin = 4 * time.Minute

// ScheduleRefresh returns when the syncer must replace token. The syncer
// replaces a token when the given fraction of its lifetime is gone, but not
// later than refreshMargin before it expires. The syncer replaces a token
// that it cannot read as soon as possible. A token that lives longer than
// lifetime is a legacy token. Its At comes from its claims as for each
// other token, thus a legacy token that expires soon is due soon.
func ScheduleRefresh(token string, lifetime time.Duration, fraction float64) Schedule {
	claims, err := ParseClaims(token)
	if err != nil {
		return Schedule{}
	}

	actual := claims.Expiry.Sub(claims.IssuedAt)
	legacy := actual > lifetime+legacyTolerance(lifetime)
	at := claims.IssuedAt.Add(time.Duration(float64(actual) * fraction))
	latest := claims.Expiry.Add(-refreshMargin)
	// Do not go before half of the lifetime. Thus a token that is shorter
	// than the margin does not cause a refresh on each reconcile.
	if half := claims.IssuedAt.Add(actual / 2); latest.Before(half) {
		latest = half
	}
	if at.After(latest) {
		at = latest
	}

	return Schedule{At: at, Legacy: legacy}
}

// legacyTolerance is the lifetime difference that ScheduleRefresh accepts
// before it tells that a token is a legacy token.
func legacyTolerance(lifetime time.Duration) time.Duration {
	return max(time.Minute, lifetime/10)
}
