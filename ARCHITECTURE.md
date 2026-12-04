# RFC2136 Gateway architecture

# Граница ответственности Gateway

```mermaid
flowchart TD
  C[Certificate / ClusterIssuer] --> CM[cert-manager]
  CM -->|RFC2136 UPDATE + TSIG| GW[Gateway: ClusterIP]
  GW -->|Kubernetes API| CRD[DNSEndpoint]
  CRD --> ED[ExternalDNS]
  ED --> ET[etcd]
  ET --> DNS[CoreDNS]
  CM -->|DNS self-check through existing resolver| DNS
  PKI[ACME PKI] -->|DNS validation through existing resolver| DNS
  CM <-->|ACME HTTPS| PKI
  CM --> S[TLS Secret]
```

Gateway принимает только ADD/DELETE ACME TXT, один owner на UPDATE, заданная SOA-зона, HMAC-SHA256. Замена — один пакет ADD + DELETE, атомарность только на уровне одного CRD. QUERY не обслуживается; чтение происходит через Kubernetes API и существующий DNS. Успешный UPDATE означает commit желаемого состояния, не DNS propagation. Без BIND9, отдельного etcd, PVC, MetalLB, webhook или новой DNS-делегации. Условие — существующий ExternalDNS/CoreDNS поддерживает TXT CRUD.

Сохраняются точные allowlist, RBAC, NetworkPolicy, одна реплика и существующие ограничения. Изменения ролей, GC, HA, admission policy, egress и полное соответствие RFC2136 не входят в эту итерацию. Секреты и DNS-имена не попадают в логи или метки метрик.


## Repository layout

- `cmd/gateway`: executable entry point.
- `pkg/gateway`: DNS validation, process lifecycle, Kubernetes store, metrics and colocated tests.
- `chart/gateway`: optional Helm packaging; original `deploy/` remains supported.
- `docs/sequence.md`: lifecycle and failure sequences.
