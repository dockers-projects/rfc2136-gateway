# RFC2136 integration lab

One minimal, disposable lab. No production cluster, DNS or PKI access is required.

| Component | Fixed version |
|---|---|
| Kubernetes / K3s | 1.32.13 / v1.32.13+k3s1 |
| External CoreDNS | 1.9.2 |
| External etcd server | 3.4.9 |
| ExternalDNS | v0.21.0 |
| cert-manager | v1.20.5 |
| Pebble | v2.8.0 |
| k3d | v5.8.3 |
| Helm | v3.18.6 |
| cmctl | v2.6.2 |

All versions and image names live in versions.env. The etcdctl bundled with the etcd
3.4.9 image is used. K3s' internal cluster DNS is separate from the external CoreDNS.
Old versions are intentional compatibility fixtures, not a production recommendation.
The isolated etcd has no authentication; do not expose this lab to untrusted networks.

## Requirements

Docker Engine/CLI 28+ (API 1.48+; or corresponding Docker Desktop), Compose v2,
k3d, kubectl, Helm, cmctl, Bash,
Python 3, OpenSSL, curl, dig, nsupdate, make. CI installs pinned CLI tools.
Linux amd64 is the reference platform; ARM/macOS is not verified. The historical
etcd image runs as linux/amd64 by default. Allow several GB of RAM/disk.
The default private Docker subnet is 172.30.251.0/24. If it overlaps an existing
network, set LAB_SUBNET to another free private IPv4 /24 before up.

## Lifecycle

    make -C lab up
    make -C lab status
    make -C lab test
    make -C lab logs
    make -C lab down

The initial preparation downloads pinned image tags, a cert-manager Helm chart and
a SHA-256-verified K3s airgap image archive, and builds the Gateway from the
current source and committed go.sum. It does not publish an image or need a PAT.
The lab builds a single-platform Gateway image without OCI attestations (lab only).
Each workload image is exported for the node architecture, imported directly via
containerd and checked through CRI before installation. This avoids false-success
reports from k3d image import and partial multi-platform image archives.
Production image build and security workflows are unchanged.
The lab has a unique Docker project/network and kubeconfig under .state; the
default kubeconfig is never changed. Only loopback ports are published.
The generated TSIG key and test TLS keys are not committed or uploaded as artifacts.
The cache remains after down. Failed up retains state for diagnostics and cleanup.

For cached operation run make prepare while online, then LAB_OFFLINE=1 make up.
This skips explicit downloads/build and imports cached images; it has not been
verified with all network access disabled. Images and charts are pinned by tag
rather than digest, except the downloaded K3s archive checksum. A fresh setup
needs public registries and release downloads, not corporate services.

## End-to-end flow

    cert-manager (K3s)
       -> RFC2136 / TSIG -> Gateway -> Kubernetes DNSEndpoint
       -> ExternalDNS -> etcd /rdnsv3 (Compose)
       -> external CoreDNS 1.9.2 (Compose)
       -> Pebble ACME DNS-01 validation (Compose)
       -> cert-manager -> TLS Secret (K3s)

Pebble's HTTPS transport CA is generated per lab and supplied to ClusterIssuer
caBundle. Its independent certificate-signing root is retrieved over verified
HTTPS. No skipTLSVerify, fake DNS responder or external ACME service is used.
The Gateway chart is the existing chart, deployed with a locally built image.
Prometheus, Grafana, Kuberhealthy, AdmissionPolicy and NetworkPolicy are excluded.

## Tests

- Bootstrap probes actual etcd child keys with two TXT values to verify the
  CoreDNS 1.9.2 recursive lookup fix; the probe is removed before ExternalDNS starts.
- The lab allows only `_acme-challenge.issue.lab.example.test.`. Run `single`
  before issuance. It checks competing ADD, retries and stale DELETE through
  nsupdate, the Kubernetes API and DNS. Never run smoke tests during a Challenge.
- Issuance requires exactly one SAN (`*.issue.lab.example.test`), a trusted
  chain, a matching host and private key, a fresh ADD and DELETE, and complete
  cleanup in the API, DNS and etcd.
- **The lab renewal test interrupts services.** It stops ExternalDNS before
  `cmctl renew`, restarts Gateway after ADD and checks the pending endpoint
  version and previous certificate serial. Once ExternalDNS resumes, it requires
  a higher Ready revision, a new serial and the same checks as issuance.
  Pebble authorization reuse is disabled.
- The original multi-TXT diagnostic remains available via make smoke and is unchanged.
  It requires a verified multi-TXT backend and an explicitly raised limit (64).

ExternalDNS v0.21.0 uses the CoreDNS provider and the noop registry ONLY because
this is a dedicated, disposable TXT-only zone. Its implementation can lose
multiple targets (Targets[0]); this is the known incompatibility reproduced in run
47391886619. [ADR-0001](../docs/adr/0001-single-active-txt-per-owner.md) limits
one active TXT per owner in the runtime and lab; the required E2E checks rejection
rather than falsely claiming multi-TXT publication. No provider patch or fake
records are used. The direct two-child CoreDNS probe is unchanged.

The separate Integration E2E lab workflow builds this exact commit, runs all
tests, collects sanitized component diagnostics and destroys the lab on success
or failure. Existing publication and security workflows remain independent.
A successful single-name issuance does not certify multi-TXT support.
