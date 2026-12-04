# Развёртывание

## Предпосылки

- DNSEndpoint CRD externaldns.k8s.io/v1alpha1, ExternalDNS с источником CRD, наблюдающий выделенный namespace, TXT и удаление записей. Проверить domain/annotation/label filters, ownership registry и права на backend. Не менять глобальную политику ExternalDNS без аудита.
- Уникальный owner для кластера и фактическая SOA-зона, которую находит cert-manager. TXT должен быть видим из DNS-контура cert-manager и ACME PKI.
- Начинать с разрешённого тестового имени и тестового ACME PKI. Проверить публикацию и удаление одного TXT через CRD до подключения Gateway; не оставлять preflight CRD на том же owner.

## TSIG и Helm

Создайте согласованный ключ в namespace Gateway и namespace ресурсов ClusterIssuer (обычно cert-manager; проверьте --cluster-resource-namespace). Пример для новой установки; существующие секреты не перезаписывать.

```bash
kubectl create namespace acme-dns-gateway --dry-run=client -o yaml | kubectl apply -f -
set +x
umask 077
keyfile=$(mktemp)
trap 'rm -f "$keyfile"' EXIT
openssl rand -base64 32 | tr -d '\n' > "$keyfile"
for ns in acme-dns-gateway cert-manager; do
  kubectl -n "$ns" create secret generic gateway-tsig --from-file=secret="$keyfile"
done
rm -f "$keyfile"

helm upgrade --install gateway ./chart/gateway \
  --namespace acme-dns-gateway \
  --set-string image.tag=0.3.0 \
  --set-string config.dnsZone=test.example. \
  --set-string config.allowedOwners=_acme-challenge.test.example.
kubectl -n acme-dns-gateway rollout status deploy/gateway
```

Вместо Helm можно использовать deploy/gateway.yaml, предварительно адаптировав DNS_ZONE, ALLOWED_OWNERS, namespace и NetworkPolicy. Не устанавливать оба варианта одновременно. Использовать отдельный TSIG на кластер; для ротации согласованно обновить обе стороны и перезапустить Gateway.

Настроить server, email, solver selector и Secret в deploy/issuer.yaml. Для wildcard-only сценария оставить один SAN *.test.example, если это разрешённое базовое имя. Gateway service используется только как RFC2136 nameserver. DNS self-check и ACME validation должны обращаться к настоящему DNS. Не использовать Gateway как authoritative/recursive resolver.

## Конфигурация и эксплуатация

| Helm values | Назначение |
|---|---|
| config.dnsZone | Фактическая SOA-зона |
| config.allowedOwners | Точный allowlist, через запятую |
| config.tsigKeyName / tsigSecretName / tsigSecretKey | HMAC-SHA256, ключ и Secret |
| config.maxTxtRecordsPerOwner | По умолчанию 1; допустимо 1..64 |
| config.logLevel | info или debug |
| networkPolicy.enabled | По умолчанию false; проверить labels и CNI перед включением |
| metrics.serviceMonitor.enabled | По умолчанию false, требуется Prometheus Operator |

До снижения лимита очистить прежние multi-target CRD штатным Cleanup. Для backend с дефектом Targets[0] не увеличивать лимит. При owner_busy дождаться завершения первого Challenge; зависшие записи диагностировать, а не удалять автоматически по TTL.

```bash
kubectl -n acme-dns-gateway logs deploy/gateway
kubectl -n acme-dns-gateway get certificate,order,challenge,dnsendpoint
kubectl -n acme-dns-gateway port-forward svc/gateway 8080:8080
```

В другом терминале: curl -fsS http://127.0.0.1:8080/metrics.
Healthz проверяет HTTP-процесс, не публикацию DNS. См. [метрики](metrics.md) и [ADR](adr/0001-single-active-txt-per-owner.md).

Для production отдельно проверить реальные DNS/PKI, отказоустойчивость, admission-контроль DNSEndpoint, права RBAC, network policy и актуальные security reports. Security workflow проверяет отдельно собранный образ того же коммита, не сам опубликованный digest. Закрепляйте release tag или проверенный digest, не main.

## Полный multi-TXT smoke

Только для проверенного multi-TXT backend с лимитом 64 и выделенным пустым тестовым owner. Оригинальный скрипт сохранён. Не запускать одновременно с ACME Challenge на том же owner.

```bash
CONFIRM_DEDICATED_TEST=yes \
GATEWAY=127.0.0.1 PORT=1053 \
DNS_ZONE=test.example. OWNER=_acme-challenge.test.example. \
TSIG_KEYFILE=/path/to/private.key RESOLVER=10.0.0.53 \
TIMEOUT=180 ./scripts/smoke-crud.sh
```

Для локального TCP port-forward: kubectl -n acme-dns-gateway port-forward svc/gateway 1053:53.
Для обычного single-active режима используйте make -C lab single. При сбое проверить фактический DNS, CRD и логи ExternalDNS.
