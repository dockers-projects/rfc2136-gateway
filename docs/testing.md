# Tests and acceptance

Commands: `go mod tidy`, `make test race vet coverage`. Coverage target 90% is a goal, not a measured result. The gateway.Dockerfile build also runs unit tests. Tests cover validation positive/negative, authentication decisions, UDP/TCP signed update lifecycle, QUERY rejection, specific TXT deletion, multiple values, idempotent writes and mixed ADD/DELETE, parallel in-memory set updates, fake-client retries/conflict injection, cancellation, ownership checks, resourceVersion and UID preconditions, metrics endpoint and JSON log redaction. Fake client does not model actual API concurrency or external DNS. Live Kubernetes API and real TSIG failure-path testing are still needed.

## Integration gates

1. Preflight TXT create, multiple values, partial delete, final delete through actual ExternalDNS/CoreDNS; verify visibility from PKI network.
2. Run `scripts/smoke-crud.sh` in dedicated test owner, verify desired CRD via kubectl and actual DNS via dig.
3. Test real cert-manager initial issuance and renewal, cleanup on failure, restart during challenge, API outage, ExternalDNS outage. Existing TLS Secret must not be modified by Gateway.
4. Check deployment security, TSIG negative wire tests, CVE audit, admission policy, retry behavior with real API, and resource sizing. Do not treat fake tests as production readiness.

## Status at packaging

Go 1.23.2 is installed locally, project requires Go 1.27.1; automatic toolchain download fails due to unavailable proxy.golang.org DNS/network. go.sum is not generated. Compilation, test execution, race, vet and numeric coverage are not verified. See CHECKS.txt for local static checks. No cluster deployment performed.
