# RFC2136 Gateway — PoC 0.3.0

Локальный прототип для **собственного разрешённого тестового Kubernetes-кластера**. Не полноценный DNS-сервер и не production-ready. Не меняет CoreDNS, Windows DNS, etcd или существующий ACME PKI.

```
cert-manager / ClusterIssuer
     | DNS UPDATE + TSIG (UDP/TCP)
     v
ClusterIP :53 -> gateway :1053 (Go)
     | Kubernetes API / namespaced RBAC
     v
DNSEndpoint (один объект на owner name, набор TXT)
     | асинхронно
ExternalDNS -> etcd -> CoreDNS
     ^                         |
     |                         v
cert-manager self-check   ACME PKI DNS validation
```

Gateway отвечает NOERROR после успешной записи желаемого состояния в API Kubernetes, НЕ после публикации в DNS. cert-manager проверяет распространение TXT через настоящий DNS. Диагностический DNS QUERY удалён: обычные запросы получают NOTIMP; желаемое состояние читается непосредственно из Kubernetes API. Это НЕ authoritative DNS; не указывать его в качестве recursive nameserver, NS зоны или ACME self-check resolver.

## 0. Обязательные предпосылки

- Существующая CRD `dnsendpoints.externaldns.k8s.io` (v1alpha1), источник `crd` у ExternalDNS, namespace `acme-dns-gateway` должен быть в области наблюдения.
- ExternalDNS должен обрабатывать TXT (сохранить существующие managed-record-types) и обеспечивать удаление. По умолчанию Gateway допускает один активный TXT на owner; multi-TXT нужен только для режима с увеличенным лимитом. `--policy=sync` — типичный вариант, но **не менять глобальную политику на действующем ExternalDNS без аудита**. Проверить domain/annotation/label filters, TXT ownership registry, доступ к backend и конфликт с другими DNS-объектами.
- Нужна отдельная разрешённая тестовая зона/имя, для которой работает SOA discovery и TXT доступен из DNS-контура cert-manager и ACME PKI. `DNS_ZONE` — именно SOA-зона, которую находит cert-manager, не произвольный суффикс.
- Один owner закреплён за одним кластером/писателем DNSEndpoint. Если несколько кластеров обновляют общий DNS owner, нужна глобальная координация; эта версия её не обеспечивает.
- Не использовать внешний PKI для PoC без разрешения; начинать с DNS-only тестов и ACME staging/test CA.

```bash
kubectl get crd dnsendpoints.externaldns.k8s.io
kubectl get deploy -A | grep external-dns
# Посмотреть args найденного Deployment и область наблюдения.
dig SOA test.example
```

### Тест TXT до gateway

Сначала вручную проверить единственное разрешённое тестовое имя с двумя отдельными значениями, затем удалить одно и наконец весь объект. Не выполнять одновременно с gateway для того же owner.

```bash
kubectl create namespace acme-dns-gateway --dry-run=client -o yaml | kubectl apply -f -
kubectl apply -f deploy/preflight-txt.yaml
dig TXT _acme-challenge.test.example
# Проверить оба значения также через корпоративный resolver.
# Изменить targets в preflight-txt.yaml: оставить одно значение, применить и проверить.
kubectl delete -f deploy/preflight-txt.yaml
# Дождаться исчезновения TXT из DNS с учётом TTL/negative caching.
```

Если backend публикует только первое значение, PoC не проходит. Gateway не исправляет это. Проверить точную версию ExternalDNS/CoreDNS и не менять общую инфраструктуру вслепую.

## 1. Сборка

Go 1.27.4, miekg/dns v1.1.72, client-go v0.34.1, prometheus/client_golang v1.23.2 — выбранные версии для PoC, не утверждение о последних или CVE-free версиях. Client-go использует стабильные API и dynamic client; проверить совместимость с установленным Kubernetes.

```bash
make tidy  # при изменении зависимостей: обновить go.mod, go.sum и vendor/
make test race vet coverage
make golangci-lint
make gateway-image RUNTIME=docker TAG=main
# После успешных проверок:
make push-images RUNTIME=docker TAG=main
```

Go 1.27.1, unit-тесты и race detector проверены первым GitHub Actions запуском. `go.mod` и `go.sum` зафиксированы из этого запуска. Dockerfile только собирает бинарник; при локальной сборке сначала выполнить тесты. Перед production дополнительно проверить отчёты security workflow и digest образа.

## 2. Развёртывание

Для установки доступны YAML в `deploy/` и опциональный Helm chart `chart/gateway`. Не устанавливать поверх существующих ресурсов без миграции владения. Для новой сборки используйте отдельный image tag и замените image в манифесте или Helm values.

Заменить образ, `DNS_ZONE`, `ALLOWED_OWNERS` в `deploy/gateway.yaml`. Если нужно, поправить NetworkPolicy под фактические labels namespace/pod cert-manager и мониторинга, а также фильтры ExternalDNS. Проверить CNI, доступ ServiceAccount к API и действующие Pod Security Policies. Namespace `acme-dns-gateway` должен быть выделен только этому сервису. Не использовать для иных DNS-объектов. Секреты не коммитить.

```bash
kubectl create namespace acme-dns-gateway --dry-run=client -o yaml | kubectl apply -f -
# ClusterIssuer обычно читает Secret в namespace cert-manager, но проверьте --cluster-resource-namespace.
# Создание двух копий одного TSIG-ключа без вывода ключа в консоль.
set +x
umask 077
keyfile=$(mktemp)
trap 'rm -f "$keyfile"' EXIT
openssl rand -base64 32 | tr -d '\n' > "$keyfile"
for ns in acme-dns-gateway cert-manager; do
  kubectl -n "$ns" create secret generic gateway-tsig --from-file=secret="$keyfile"
done
rm -f "$keyfile"
kubectl apply -f deploy/gateway.yaml
kubectl -n acme-dns-gateway rollout status deploy/gateway
kubectl -n acme-dns-gateway logs deploy/gateway -f
```

Если Secret уже существует, не перезаписывать его автоматически. Для ротации нужна согласованная замена на обеих сторонах и перезапуск gateway. Не использовать одинаковый ключ во всех кластерах.

## 3. ACME end-to-end

Настроить реальный тестовый ACME directory URL, email, разрешённые dnsNames и issuer в `deploy/issuer.yaml`. Gateway ожидает точное имя `_acme-challenge.test.example.` и зону `test.example.`; заменить их согласованно. При необходимости подстроить ClusterIssuer solver selector. Не применять шаблон как есть к production.

```bash
kubectl apply -f deploy/issuer.yaml
kubectl -n acme-dns-gateway get certificate,order,challenge,dnsendpoint -w
kubectl -n acme-dns-gateway logs deploy/gateway -f
```

Проверить: выдача сертификата, cleanup, повторное продление, два одновременных challenge для одного owner, отказ невалидного ключа, перезапуск gateway во время challenge, отсутствие изменений в других DNS-записях. `NOERROR` означает сохранение CRD, а не публикацию TXT; смотреть фактический DNS и статус Challenge.

## Реализованный поднабор

- UDP/TCP, только Opcode UPDATE, TSIG HMAC-SHA256, точный TSIG key name, заданная зона и точный allowlist owner names.
- Только TXT (43 символа canonical base64url SHA256), добавление с TTL 60 и удаление конкретного значения (Class NONE, TTL 0). Другие TTL и произвольные TXT намеренно отклоняются.
- Один owner на пакет; не поддерживаются prerequisites, удаление RRset целиком, AXFR, рекурсия, обычные неподписанные запросы. Не претендует на полную совместимость RFC2136. Проверить фактическую версию solver.
- Идемпотентные set-операции, один объект на owner, optimistic concurrency через resourceVersion, delete preconditions UID+resourceVersion, bounded retry. Нет собственной БД, статусы/состояние читаются из API.
- Read-only root, non-root, drop ALL, seccomp RuntimeDefault, internal Service, ingress NetworkPolicy, Role на выделенный namespace. RBAC не ограничивает тип содержимого DNSEndpoint; для production добавить admission-политику, egress ограничения и проверить audit.
- `/healthz` проверяет HTTP-процесс, не готовность DNS/backend. `/metrics` предоставляет Prometheus counters, histograms, gauges и стандартные Go/process collectors; отдельные счётчики учитывают отказ по заголовку и ошибку парсинга. См. [метрики](docs/metrics.md).
- Пока одна реплика. До HA проверить concurrency на реальном API (fake client не моделирует гарантии resourceVersion), replay/out-of-order TSIG, ограничения нагрузки, все отрицательные тесты и поведение при отказах. Нет отдельного GC забытых challenge. Нет мониторинга реальной DNS propagation.
- Go tests: валидация, add/delete двух TXT, повторный add, удаление всего объекта после последнего значения, signed/unsigned DNS UPDATE и отказ на QUERY UDP/TCP, атомарная замена с сохранением соседнего значения, повторное удаление. Первый запуск GitHub Actions прошёл эти тесты.

Ссылки: https://github.com/cert-manager/cert-manager/blob/master/pkg/issuer/acme/dns/rfc2136/rfc2136.go ; https://github.com/miekg/dns ; https://kubernetes-sigs.github.io/external-dns/latest/docs/sources/crd/


## 4. CRUD v0.3.0 и ограничение Single Active TXT

[ADR-0001](docs/adr/0001-single-active-txt-per-owner.md): `MAX_TXT_RECORDS_PER_OWNER` (Helm `config.maxTxtRecordsPerOwner`) по умолчанию `1`, допустимо `1..64`. Если итоговый набор превышает лимит, UPDATE получает `SERVFAIL` (`owner_busy`), не меняя CRD. Для нескольких TXT требуется совместимый DNS provider и явно заданный лимит. ExternalDNS CoreDNS provider 0.21.0–0.24.0 не поддерживает публикацию нескольких targets одного endpoint. Перед снижением лимита очистить прежние multi-target объекты штатным Cleanup.


Один разрешённый owner = один DNSEndpoint с набором TXT. CREATE и UPDATE ADD добавляют уникальное значение; READ выполняется через Kubernetes API для желаемого состояния и через реальный DNS для опубликованного; замена A на C выполняется одним UPDATE с delete конкретного A и add C; DELETE удаляет конкретное значение и после последнего — объект CRD. Все операции одного запроса над одним owner применяются одной мутацией CRD. Нет compare-and-swap prerequisites RFC2136, поэтому это не условная транзакция между несколькими DNS-клиентами. Удаление целого RRset через Class ANY намеренно запрещено. TTL остаётся 60 секунд. Успешная запись CRD не гарантирует синхронное изменение DNS или кэшей.

### Автоматизированный smoke-тест

`scripts/smoke-crud.sh` — неизменённый тест полного multi-TXT CRUD для совместимого backend с лимитом 64. Для рабочего режима 1 используйте `make -C lab single`. Скрипт требует bash, kubectl, python3, openssl, dig, nsupdate (обычно пакет bind9-dnsutils или bind9-utils в Debian/Ubuntu). Укажите только изолированное разрешённое тестовое имя, исключите одновременные challenge, подготовьте BIND-format TSIG keyfile с правами 0600. Не передавайте ключ через аргумент `-y` и не сохраняйте его в Git. Запускать из разрешённого сетевого контура или через локальный TCP port-forward к Service (например, `kubectl -n acme-dns-gateway port-forward svc/gateway 1053:53`). Проверка требует доступного корпоративного resolver. Пример для локального port-forward:

```bash
CONFIRM_DEDICATED_TEST=yes \
GATEWAY=127.0.0.1 PORT=1053 \
DNS_ZONE=test.example. OWNER=_acme-challenge.test.example. \
TSIG_KEYFILE=/path/to/private.key RESOLVER=10.0.0.53 \
TIMEOUT=180 ./scripts/smoke-crud.sh
```

Сценарий проверяет пустое начальное состояние, создание A, повторный CREATE, добавление B, замену A на C, удаление B, удаление C и повторное удаление. На каждом этапе проверяется desired state и фактический DNS, с ожиданием сходимости. При ошибке предпринимается cleanup только трёх созданных тестовых значений. После ошибки отдельно проверьте фактический DNS. Тест не делает ACME-запросов и не меняет чужие записи. CNAME-сценарии не поддерживаются этим smoke-тестом. Для ACME отдельно проверить self-check и видимость из PKI.

Первый GitHub Actions запуск подтвердил компиляцию, unit-тесты и race tests с Go 1.27.1. Интеграция с реальным DNS не проверена. Полноценная безопасность, HA и совместимость версий остаются критериями PoC.

## 5. Изменения v0.3.0 и наблюдаемость

- UPDATE-only: диагностический QUERY и отдельный метод чтения store удалены. Имя объекта, labels, схема CRD и конфигурация TSIG совместимы с v0.2.0.
- Повторная операция, которая не меняет набор TXT, не вызывает UPDATE Kubernetes.
- Стандартный Prometheus registry, отдельный опциональный ServiceMonitor, структурированные JSON-логи в stdout через `log/slog`.
- `LOG_LEVEL=info` (по умолчанию) или `debug`. Не выводятся owner, TXT, TSIG, IP клиента, содержимое запросов и сырые ошибки. `request_id` локален для процесса и сбрасывается при рестарте. События раннего отказа по заголовку считаются метриками без отдельного INFO-лога; ошибки парсинга — DEBUG.
- Старые метрики `gateway_requests_total` и `gateway_failures_total` удалены; обновить запросы Grafana и правила алертов.

```bash
kubectl -n acme-dns-gateway logs deploy/gateway -f
kubectl -n acme-dns-gateway set env deployment/gateway LOG_LEVEL=debug
# После диагностики вернуть LOG_LEVEL=info; для GitOps внести в Git.
kubectl -n acme-dns-gateway port-forward svc/gateway 8080:8080
# В другом терминале:
curl -fsS http://127.0.0.1:8080/metrics
```

`deploy/servicemonitor.yaml` применять отдельно, только если установлен Prometheus Operator; проверить selectors и NetworkPolicy для реального мониторинга.

Обновление с 0.2.0: собрать и проверить образ, изменить только тег образа и конфигурацию мониторинга/логирования. Не удалять namespace, DNSEndpoint или TSIG Secret. Smoke-тест новой версии требует read-доступа к CRD.

Документация: [архитектура](docs/architecture.md), [Mermaid sequence](docs/sequence.md), [метрики и логи](docs/metrics.md), [тестирование](docs/testing.md).

## GitHub Actions / GitHub Container Registry

Two independent workflows:

- **Test and publish image** (`ci.yml`): locked dependencies, unit tests with
  coverage, race tests, then Docker build and GHCR publication on `main` or a
  `vX.Y.Z` tag. The publish job depends only on the test job. Pull requests
  run tests without publication. No security scan or lint dependency.
- **Security build** (`security.yml`): vet, lint, govulncheck (source and runtime
  binary), gosec, Trivy (repository, Kubernetes/Dockerfile configuration, image),
  CycloneDX SBOM. Runs independently on push, PR, dispatch and daily schedule.
  Findings fail the security workflow but do not prevent image publication.
  The security image is built separately from the same commit and dependency
  lock; it is not proof of scanning the exact published digest.

The published image is `ghcr.io/dockers-projects/rfc2136-gateway`. Tags:
`sha-<full commit SHA>`, `main`, and the numeric version for a `vX.Y.Z` tag.
No `latest` tag. Publication uses the built-in `GITHUB_TOKEN` with `packages: write` on the publish job only. No external registry credentials are required. The GHCR package must be linked to this repository and grant Actions write access; to pull anonymously, its visibility must be Public (package settings). Existing packages can require explicit access configuration. A separate runner with a clean Docker configuration verifies anonymous pull of the exact commit tag after publishing. For production,
review the security workflow and independently verify the deployed image digest.
