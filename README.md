# RFC2136 Gateway

[![Tests and image](https://github.com/dockers-projects/rfc2136-gateway/actions/workflows/ci.yml/badge.svg)](https://github.com/dockers-projects/rfc2136-gateway/actions/workflows/ci.yml)
[![E2E](https://github.com/dockers-projects/rfc2136-gateway/actions/workflows/e2e.yml/badge.svg)](https://github.com/dockers-projects/rfc2136-gateway/actions/workflows/e2e.yml)
[![Security](https://github.com/dockers-projects/rfc2136-gateway/actions/workflows/security.yml/badge.svg)](https://github.com/dockers-projects/rfc2136-gateway/actions/workflows/security.yml)

RFC2136 Gateway — небольшой адаптер для cert-manager, который позволяет выпускать и продлевать ACME DNS-01 сертификаты через существующий ExternalDNS и DNSEndpoint, даже если корпоративный DNS не принимает RFC2136 UPDATE напрямую.

Gateway не заменяет DNS-сервер или PKI. Он принимает подписанный TSIG запрос, сохраняет TXT в Kubernetes, а существующая DNS-инфраструктура публикует запись.

```mermaid
flowchart LR
  CM[cert-manager] -->|RFC2136 + TSIG| GW[Gateway]
  GW --> CRD[DNSEndpoint]
  CRD --> ED[ExternalDNS]
  ED --> ET[etcd]
  ET --> DNS[CoreDNS]
  DNS -->|DNS-01| PKI[ACME PKI]
```

## Релиз 0.3.0

Первый релиз для контролируемой эксплуатации и проверки совместимости.

```bash
docker pull ghcr.io/dockers-projects/rfc2136-gateway:0.3.0
```

Образ 0.3.0 выпущен до исправлений Go 1.27.5 и x/net 0.64.0. Для проверки исправлений используйте [сборку конкретного коммита](docs/deployment.md) после прохождения CI. [Release notes](releases/v0.3.0.md) · [GitHub Releases](https://github.com/dockers-projects/rfc2136-gateway/releases).

## Что умеет

- DNS UPDATE по TCP/UDP с TSIG HMAC-SHA256 и точным списком разрешённых DNS-имён.
- Идемпотентное добавление и удаление ACME TXT через DNSEndpoint с защитой от конкурентных изменений.
- Один активный TXT на DNS-имя по умолчанию: второй отличный TXT получает SERVFAIL, не перезаписывая первый.
- Установка через Helm или Kubernetes YAML, Prometheus-метрики и структурированные логи.

## Установка

Нужны cert-manager, доступный ACME PKI и ExternalDNS с источником CRD, поддержкой TXT и их удаления. DNS-зона должна разрешаться и из cert-manager, и из PKI.

1. Подготовьте отдельный namespace, согласованный TSIG Secret для Gateway и cert-manager, разрешённый DNS owner и фактическую SOA-зону.
2. Установите Gateway из checkout тега v0.3.0:

```bash
helm upgrade --install gateway ./chart/gateway \
  --namespace acme-dns-gateway --create-namespace \
  --set-string image.tag=0.3.0 \
  --set-string config.dnsZone=test.example. \
  --set-string config.allowedOwners=_acme-challenge.test.example.
```

3. Настройте RFC2136 solver в ClusterIssuer и Certificate. См. [инструкцию установки](docs/deployment.md) и [пример](deploy/issuer.yaml). Не применяйте пример к рабочей зоне без адаптации.

## Проверенная совместимость

| Kubernetes | CoreDNS | etcd | ExternalDNS | cert-manager |
|---|---|---|---|---|
| 1.32.13 | 1.9.2 | 3.4.9 | 0.21.0 | 1.20.5 |

В релизе 0.3.0 стенд проверял обычный сертификат. Текущий [сценарий K3s/Pebble](lab/README.md) проверяет один wildcard SAN, продление при перезапуске Gateway и временной остановке ExternalDNS, а также очистку TXT. Результат для каждого коммита доступен в [Integration E2E lab](https://github.com/dockers-projects/rfc2136-gateway/actions/workflows/e2e.yml).

```bash
make test race
make -C lab up
make -C lab test
make -C lab down
```

## Ограничения

Gateway не является DNS resolver и не реализует весь RFC2136. NOERROR означает сохранение CRD, а не публикацию в DNS. Для каждого кластера предполагается собственный DNS owner и один wildcard-сертификат. CoreDNS provider ExternalDNS 0.21.0 теряет дополнительные targets; поэтому действует [ADR-0001](docs/adr/0001-single-active-txt-per-owner.md). Нет глобальной координации между кластерами, автоматического GC и проверенного HA. Перед production требуется проверка на фактической инфраструктуре.

## Документация

[Архитектура](docs/architecture.md) · [Развёртывание](docs/deployment.md) · [Метрики и логи](docs/metrics.md) · [Тестирование](docs/testing.md) · [Автономный стенд](lab/README.md)
