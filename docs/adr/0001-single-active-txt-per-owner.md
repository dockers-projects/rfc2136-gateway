# ADR-0001: Single active TXT per DNS owner

Status: accepted, 2026-12-04.

## Context

The lab with Kubernetes 1.32.13, CoreDNS 1.9.2, etcd 3.4.9,
ExternalDNS 0.21.0 and cert-manager 1.20.5 passed real ACME issuance and renewal
(run 47391886619). Direct CoreDNS lookup of two etcd child keys also passed.
The same run failed ADD B: the Gateway persisted two targets in a DNSEndpoint,
but the ExternalDNS CoreDNS provider publishes ep.Targets[0] only.
Source inspection of 0.21.0 through 0.24.0 found the same limitation.

## Decision

One cluster owns one unique DNS base name; normally one wildcard certificate
with one wildcard SAN is issued per cluster. No shared owner across independent
clusters or external writers. Configure MAX_TXT_RECORDS_PER_OWNER=1 (runtime
and Helm default). It is a limit on the resulting distinct TXT targets per
owner, not on all owners. Existing full CRUD remains available with 64 only
for a DNS provider verified to support multiple targets.

Calculate the final target set before Create or Update, reject any set above
the configured limit, and return SERVFAIL with log reason owner_busy.
The previous object is untouched. ADD of the same value and DELETE of a
different value are idempotent. Exact DELETE of the active token releases the
owner. A mixed UPDATE with a final set of at most one value remains atomic
at the CRD level. API resourceVersion/UID and conflict retries are retained.
The zero-valued internal store preserves its existing maximum of 64; Run
always supplies a validated runtime limit (1..64). No test-only runtime bypass.

No internal queue, sleep, lease, automatic expiry or extra controller.
cert-manager can retry transient Present failures; retry timing, fairness
and success before ACME expiry are not guaranteed. NOERROR means desired
state committed, not DNS propagation. A stuck Challenge may require operator
cleanup; TTL is not a lock expiry. Drain old multi-target objects before
enabling the limit. Other writers or independent CRD stores can defeat it.
The restriction is a deliberately narrower RFC2136 subset for this backend.

## Verification

Existing Gateway Go tests and the original scripts/smoke-crud.sh remain
unchanged; the latter requires a verified multi-TXT backend and limit 64.
The lab has a separate required single-owner E2E scenario: ADD A, retry A,
reject B with SERVFAIL, preserve A in CRD and DNS, delete unrelated B, delete
A, wait for cleanup, then ADD/DELETE B. Issuance and renewal remain required.
The historical multi-TXT incompatibility is not considered fixed.
