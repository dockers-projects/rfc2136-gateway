#!/usr/bin/env bash
set -euo pipefail
LAB=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
ROOT=$(cd "$LAB/.." && pwd)
STATE_DIR="$LAB/.state"
CACHE="$LAB/.cache"
NS=acme-dns-gateway
DOMAIN=issue.lab.example.test
owner="_acme-challenge.$DOMAIN."
ZONE=lab.example.test.
export STATE_DIR
set -a
source "$LAB/versions.env"
set +a
log(){ printf '[lab] %s\n' "$*" >&2; }
die(){ log "$*"; exit 1; }
need(){ for x in "$@"; do command -v "$x" >/dev/null || die "Missing prerequisite: $x"; done; }
load_state(){
  [[ -f "$STATE_DIR/runtime.env" ]] || die 'Lab not created; run make up'
  set -a
  source "$STATE_DIR/runtime.env"
  set +a
  [[ "$PROJECT" =~ ^rfc2136-lab-[0-9a-f]{8}$ && "$NETWORK" == "$PROJECT" ]] || die 'Invalid lab identity'
  [[ "$(docker context show)" == "$LAB_DOCKER_CONTEXT" ]] || die 'Docker context differs from lab creation'
  export KUBECONFIG="$STATE_DIR/kubeconfig"
}
dc(){ docker compose -p "$PROJECT" -f "$LAB/docker-compose.yaml" "$@"; }
k(){ kubectl --kubeconfig "$STATE_DIR/kubeconfig" --request-timeout=30s "$@"; }
h(){ helm --kubeconfig "$STATE_DIR/kubeconfig" "$@"; }
retry(){
  local limit=$1; shift
  local end=$((SECONDS+limit))
  until "$@"; do
    (( SECONDS < end )) || return 1
    sleep 2
  done
}
free_port(){ python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'; }
dns_port(){ dc port --protocol udp coredns 53 | awk -F: 'END{print $NF}'; }
read_txt(){
  local name=$1 output
  output=$(dig @127.0.0.1 -p "$(dns_port)" "$name" TXT +time=2 +tries=1 +noall +comments +answer) || return 1
  grep -Eq 'status: (NOERROR|NXDOMAIN),' <<<"$output" || return 1
  if awk '$1 !~ /^;/ && NF>=5 && $4!="TXT" {bad=1} END{exit !bad}' <<<"$output"; then return 1; fi
  awk '$1 !~ /^;/ && $4=="TXT" {print $5}' <<<"$output" | tr -d '"' | sort -u
}
object_name(){ python3 -c 'import hashlib,sys; print("acme-"+hashlib.sha256((sys.argv[1].lower().rstrip(".")+".").encode()).hexdigest()[:48])' "$1"; }
clean_owner(){
  local name=$1 obj dns
  obj=$(k -n "$NS" get dnsendpoints.externaldns.k8s.io "$(object_name "$name")" --ignore-not-found -o name) || return 1
  [[ -z "$obj" ]] || return 1
  dns=$(read_txt "$name") || return 1
  [[ -z "$dns" ]] || return 1
  local prefix
  prefix=$(python3 -c 'import sys; print("/rdnsv3/"+"/".join(reversed(sys.argv[1].rstrip(".").split("."))))' "$name")
  local keys
  keys=$(dc exec -T etcd etcdctl get "$prefix/" --prefix --keys-only) || return 1
  [[ -z "$keys" ]]
}
forward_gateway(){
  GW_PORT=$(free_port); METRICS_PORT=$(free_port)
  while [[ "$METRICS_PORT" == "$GW_PORT" ]]; do METRICS_PORT=$(free_port); done
  k -n "$NS" port-forward --address 127.0.0.1 svc/gateway "$GW_PORT:53" "$METRICS_PORT:8080" >"$STATE_DIR/port-forward.log" 2>&1 &
  FORWARD_PID=$!
  retry 30 curl --max-time 2 -fsS "http://127.0.0.1:$METRICS_PORT/healthz" >/dev/null || die 'Gateway port-forward failed'
  export GW_PORT METRICS_PORT
}
stop_forward(){
  if [[ -n "${FORWARD_PID:-}" ]]; then kill "$FORWARD_PID" 2>/dev/null || true; wait "$FORWARD_PID" 2>/dev/null || true; fi
}
metric(){
  local op=$1
  curl --max-time 3 -fsS "http://127.0.0.1:$METRICS_PORT/metrics" |
    awk -v op="$op" '$1=="gateway_dns_updates_total{operation=\""op"\",result=\"success\"}" {n+=$2} END{printf "%.0f\n",n+0}'
}
