# HA API write distribution: discussion

Related to #4329. This document and the accompanying handler experiment describe current behavior and open design questions; they do not implement write distribution.

## Problem and evidence

A client can multiplex ordinary API writes and watches over one HTTP/2 connection. A Kubernetes Service generally selects a backend per connection, so adding ready replicas does not ensure those writes reach them. `TestConnectionLevelBalancing` models two ready replicas behind a per-connection TCP balancer. Each uses vCluster's `handler.ImpersonatingHandler` and a local stand-in for its virtual API server. It keeps a watch open across twelve writes on one connection, verifies both watch events and all writes reach one replica, and checks that a new connection reaches the other. This isolates the connection-pinning mechanism, but does not exercise a Kubernetes Service, the full server chain, real authentication, or an HA backing store.

## Candidate direction

Make distribution opt-in and default off. For known ordinary mutating resource requests only, select a ready serving replica per request, including the local replica. Leave the public endpoint and client credentials unchanged. Keep watches, streaming and upgrade requests, and unknown or non-resource paths on their original path. Reuse bounded per-peer transports. Preserve cancellation and deadlines. Never retry a write after it might have been sent to another replica: a timeout or reset can follow a successful commit.

Replica discovery must use readiness-aware data, handle termination and stale membership, and fail safely when no peer is eligible. Do not use the headless Service DNS answers as a ready set: the chart sets `publishNotReadyAddresses: true`. The existing readiness gate intentionally limits non-shared backing stores to the leader; single-serving modes and a single replica must retain their behavior. EndpointSlice access is conditional in the chart, so any new permission must be scoped and documented.

## Decisions before implementation

* **Handler position and semantics:** `pkg/server/server.go` authenticates, handles impersonation, applies in-flight limiting and authorization before the API handler. Special filters, plugin hooks, audit and admission also affect behavior. Decide where forwarding occurs so the incoming replica is not the bottleneck and neither security checks nor side effects are skipped or duplicated.
* **Peer trust and identity:** Original client TLS certificate authentication cannot be reproduced by simply relaying HTTP headers. A peer protocol needs mutually authenticated, vCluster-scoped peers, verified server certificates, a single-hop limit, and protection against forged internal headers. Preserve effective user name, UID, groups and extras, as well as original identity where required for authorization and audit. Existing `ImpersonatingHandler` copies name, groups and extras, not explicitly UID. Decide whether and how the destination reauthorizes. The serving certificates do not generally guarantee every pod address as a SAN; do not disable TLS verification.
* **Storage and ordering:** Shared storage is necessary but must be tested for each supported mode. Establish behavior for concurrent updates, resource versions, admission, read-after-write and watches; do not promise more ordering than Kubernetes provides.
* **Rollout and health:** Define supported topologies, endpoint RBAC and cache freshness, peer certificate provisioning and rotation, mixed versions, shutdown, observability, limits and what to do when local or remote readiness changes during a request.

## Validation needed

Run an opt-in multi-replica vCluster with shared storage and send writes through its ordinary kubeconfig endpoint over one HTTP/2 connection. Observe distribution while a watch stays open. Compare disabled and single-replica behavior; verify identity and authorization for tokens, client certificates and impersonation, plus audit and admission. Test stream and upgrade exclusions, stale/unready/terminating endpoints, peer identity and forged headers, certificate rotation and mixed versions. Force a peer to commit and drop its response and verify that the request is not replayed. Exercise cancellation, concurrent writes and resource-version conflicts against supported stores. Run repository unit and e2e tests. None of these integration claims is established by the local handler experiment.
