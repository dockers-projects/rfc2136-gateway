# Prometheus и JSON logging

Endpoint `:8080/metrics`, optional ServiceMonitor, стандартные Go/process collectors. Все labels ограничены небольшим набором значений; без FQDN, токенов, секретов, request ID, IP и текстов ошибок.

| Metric | Type | Labels |
|---|---|---|
| gateway_dns_requests_total | Counter | transport, rcode |
| gateway_dns_request_duration_seconds | Histogram | transport |
| gateway_dns_updates_total | Counter | operation, result |
| gateway_tsig_failures_total | Counter | reason |
| gateway_rejected_requests_total | Counter | reason |
| gateway_dns_header_rejections_total | Counter | reason |
| gateway_dns_invalid_packets_total | Counter | — |
| gateway_dns_response_errors_total | Counter | — |
| gateway_kubernetes_requests_total | Counter | verb, result |
| gateway_kubernetes_request_duration_seconds | Histogram | verb |
| gateway_kubernetes_conflicts_total | Counter | — |
| gateway_kubernetes_retries_total | Counter | — |
| gateway_inflight_requests | Gauge | — |
| gateway_build_info | Gauge | version |

DNS request metrics include handlers that ran, not all wire packets. Headers refused or ignored before handler and malformed packets have separate counters. `operation=add/delete/mixed`, `result=success/error` for validated updates; mixed need not be a replacement. Success means committed or already satisfied desired state, not published DNS; response write errors have separate metric. `get/not_found` is normal before create; `delete/not_found` is a successful idempotent cleanup. `gateway_inflight_requests` includes rejected handlers, not just active writes. Prometheus lazily exposes counter-vector series after use. Runtime/process metrics depend on platform. Old v0.2.0 metrics removed.

## PromQL examples

```promql
sum by (operation,result) (rate(gateway_dns_updates_total[5m]))
sum by (reason) (increase(gateway_tsig_failures_total[15m]))
sum by (cluster,namespace) (increase(gateway_rejected_requests_total{reason="owner_busy"}[15m]))
sum by (verb,result) (increase(gateway_kubernetes_requests_total[15m]))
histogram_quantile(0.95,sum by (le) (rate(gateway_dns_request_duration_seconds_bucket[5m])))
sum(increase(gateway_kubernetes_conflicts_total[15m]))
sum(increase(gateway_dns_response_errors_total[15m]))
```

Add cluster/job labels at scrape or remote-write layer; do not generate them from client input. Low-volume counters may be better viewed as `increase` than rates. Alert on scrape failure, recurring update failures and cert-manager certificate expiry/renewal, not every API 404. Gateway cannot measure actual DNS propagation; use external checks and cert-manager telemetry.

Серия `owner_busy` появляется с нулевым значением при старте. Рост означает превышение лимита TXT или ADD во время удаления объекта. Сопоставьте повторы с возрастом Challenge и сроком сертификата. См. [порядок восстановления](deployment.md#восстановление).

## Logging

JSON Lines to stdout via `log/slog`, `LOG_LEVEL=info` or `debug`. Example (illustrative, not captured from a running service):

```json
{"time":"2026-12-04T08:00:00Z","level":"INFO","msg":"dns_request","request_id":7,"transport":"tcp","rcode":"NOERROR","operation":"add","result":"success","reason":"none","adds":1,"deletes":0,"duration_ms":12.4}
{"time":"2026-12-04T08:01:00Z","level":"WARN","msg":"dns_request","request_id":8,"transport":"udp","rcode":"NOTAUTH","operation":"none","result":"rejected","reason":"tsig_invalid","adds":0,"deletes":0,"duration_ms":0.1}
```

Events: gateway_started/stopped, listener_stopped, configuration errors, dns_request, dns_response_failed, kubernetes_retry, and DEBUG kubernetes_request/dns_invalid_packet. Correlate by pod/container identity + request_id; counter resets at process restart. No raw packets or error messages, names, credentials or ACME TXT values. Raw application errors intentionally normalized to finite categories. Header rejections are counted, not individually logged. No rate limiting of handler log lines in this version; monitor log volume, and restrict ingress. Debug only for troubleshooting. Existing cluster logging pipeline can collect stdout; no added log agent.
