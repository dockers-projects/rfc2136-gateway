# Последовательности взаимодействий

## Выпуск и cleanup

```mermaid
sequenceDiagram
    participant CM as cert-manager
    participant PKI as ACME PKI
    participant GW as Gateway
    participant API as Kubernetes API
    participant ED as ExternalDNS
    participant DB as etcd
    participant DNS as CoreDNS / resolver
    CM->>PKI: Create Order
    PKI-->>CM: DNS-01 challenge
    CM->>GW: UPDATE ADD TXT + TSIG
    GW->>GW: Authenticate and validate
    GW->>API: GET / CREATE or UPDATE DNSEndpoint
    API-->>GW: Desired state committed
    GW-->>CM: NOERROR
    ED->>API: Reconcile desired state
    ED->>DB: Publish TXT
    loop Until TXT visible
        CM->>DNS: QUERY TXT
        DNS->>DB: Read TXT
        DNS-->>CM: DNS answer
    end
    CM->>PKI: Trigger validation
    PKI->>DNS: Verify TXT
    DNS-->>PKI: DNS answer
    PKI-->>CM: Authorization valid
    par Challenge cleanup
        CM->>GW: UPDATE DELETE specific TXT + TSIG
        GW->>API: Update set or delete empty CRD
        API-->>GW: Committed
        GW-->>CM: NOERROR
        ED->>API: Reconcile
        ED->>DB: Remove TXT
    and Order completion
        CM->>PKI: Finalize Order
        PKI-->>CM: Certificate
        CM->>API: Update TLS Secret
    end
```

Упрощённая модель контроллеров: ветви cleanup и finalization не задают гарантированный порядок. При повторном использовании действующей ACME authorization новый challenge не обязателен.

## Повтор, конфликт и ошибка API

```mermaid
sequenceDiagram
    participant CM as cert-manager
    participant GW as Gateway
    participant API as Kubernetes API
    CM->>GW: UPDATE ADD or DELETE
    GW->>API: GET DNSEndpoint
    API-->>GW: Object and resourceVersion
    alt Already in desired state
        GW-->>CM: NOERROR without extra write
    else Mutation needed
        GW->>API: UPDATE with resourceVersion
        alt Conflict
            API-->>GW: 409 Conflict
            loop Bounded retry, max 7 attempts total
                GW->>API: GET fresh object
                GW->>API: Recompute and mutate if needed
            end
        else Success
            API-->>GW: Committed
        end
        alt Success or no-op
            GW-->>CM: NOERROR
        else Timeout or terminal API error
            GW-->>CM: SERVFAIL
            Note over CM: Controller retry
        end
    end
```

## ExternalDNS недоступен и продление

```mermaid
sequenceDiagram
    participant CM as cert-manager
    participant GW as Gateway
    participant API as Kubernetes API
    participant ED as ExternalDNS
    participant DNS as Existing DNS
    participant PKI as ACME PKI
    Note over CM,API: Existing TLS Secret remains valid until expiry
    CM->>GW: Present new TXT for renewal
    GW->>API: Write desired TXT
    GW-->>CM: NOERROR
    Note over ED,DNS: ExternalDNS temporarily unavailable
    loop DNS self-check
        CM->>DNS: QUERY TXT
        DNS-->>CM: TXT not yet visible
    end
    ED->>API: Recovery and reconcile
    ED->>DNS: Publish via etcd
    CM->>DNS: Self-check
    DNS-->>CM: TXT visible
    CM->>PKI: Validation and issuance
    PKI-->>CM: New certificate
    CM->>API: Update TLS Secret
    CM->>GW: Cleanup TXT
    GW->>API: Remove specific value
    ED->>API: Reconcile cleanup
```
