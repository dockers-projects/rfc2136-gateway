# Tests and acceptance

Commands: `go mod tidy`, `make test race vet coverage`. Coverage target 90% is a goal, not a measured result. CI runs mandatory unit and race tests before building and publishing the image. Tests cover validation positive/negative, authentication decisions, UDP/TCP signed update lifecycle, QUERY rejection, specific TXT deletion, multiple values, idempotent writes and mixed ADD/DELETE, parallel in-memory set updates, fake-client retries/conflict injection, cancellation, ownership checks, resourceVersion and UID preconditions, metrics endpoint and JSON log redaction. Fake client does not model actual API concurrency or external DNS. Live Kubernetes API and real TSIG failure-path testing are still needed.

## Integration gates

1. Preflight single TXT create/delete through actual ExternalDNS/CoreDNS; verify visibility from PKI network.
2. For the default policy run `make -C lab single`; verify rejected competing ADD and preserved active TXT. The old multi-TXT smoke is a separate compatibility diagnostic.
3. Test real cert-manager initial issuance and renewal, cleanup on failure, restart during challenge, API outage, ExternalDNS outage. Existing TLS Secret must not be modified by Gateway.
4. Check deployment security, TSIG negative wire tests, CVE audit, admission policy, retry behavior with real API, and resource sizing. Do not treat fake tests as production readiness.

## Status at packaging

Commit cd2cc13 passed unit/race and anonymous GHCR pull (47405096919), security build (47405096892), and real issuance, renewal, cleanup and single-owner E2E on the disposable lab (47405097136). This does not establish wildcard E2E, target environment compatibility or HA.


The original multi-TXT smoke script remains unchanged and is only suitable for a compatible provider with limit 64. For the default single-active policy run `make -C lab single`; the independent E2E workflow requires this scenario and real issuance/renewal. See [ADR-0001](adr/0001-single-active-txt-per-owner.md).
