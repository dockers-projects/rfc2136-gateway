#!/usr/bin/env bash
source "$(dirname "$0")/../scripts/common.sh"
load_state
[[ -f "$STATE_DIR/ready" ]] || die 'Lab is not ready'
need dig nsupdate openssl python3 kubectl
owner=_acme-challenge.smoke.lab.example.test.
retry 60 clean_owner "$owner" || die 'Test owner not empty; refusing to overwrite'
trap stop_forward EXIT
forward_gateway
random_token(){ openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'; }
a=$(random_token); b=$(random_token)
[[ "$a" != "$b" ]] || die 'Duplicate generated tokens'
update(){
  { printf 'server 127.0.0.1 %s\nzone %s\n' "$GW_PORT" "$ZONE"; printf '%s\n' "$@"; printf 'send\n'; } |
    nsupdate -v -t 10 -k "$STATE_DIR/tsig.key"
}
desired(){
  local raw
  raw=$(k -n "$NS" get dnsendpoints.externaldns.k8s.io "$(object_name "$owner")" --ignore-not-found -o json) || return 1
  [[ -n "$raw" ]] || return 0
  python3 -c 'import json,sys
o=json.load(sys.stdin)
assert o["metadata"]["labels"]["rfc2136-gateway.example.org/managed"]=="true"
e=o["spec"]["endpoints"]
assert len(e)==1 and e[0]["dnsName"].rstrip(".")==sys.argv[1].rstrip(".") and e[0]["recordType"]=="TXT"
for v in sorted(e[0]["targets"]): print(v)' "$owner" <<<"$raw"
}
published_is(){ local got; got=$(read_txt "$owner") || return 1; [[ "$got" == "$1" ]]; }
check(){
  local label=$1 want=$2 got
  got=$(desired) || die "$label: CRD read failed"
  [[ "$got" == "$want" ]] || die "$label: unexpected desired values"
  retry 60 published_is "$want" || die "$label: DNS did not converge"
  log "PASS: $label (CRD and DNS)"
}
reject(){
  local output
  if output=$(update "$@" 2>&1); then die 'Unexpected successful competing UPDATE'; fi
  grep -Eq '(^|[^A-Z])SERVFAIL([^A-Z]|$)' <<<"$output" || die 'Expected SERVFAIL, not a transport/authentication error'
  log 'PASS: competing UPDATE rejected with SERVFAIL'
}
cleanup(){
  local rc=$?
  trap - EXIT
  if ! update "update delete $owner TXT $a" "update delete $owner TXT $b" >/dev/null 2>&1; then
    log 'Cleanup failed; inspect lab diagnostics'; rc=1
  fi
  stop_forward
  exit "$rc"
}
trap cleanup EXIT
# Reject a multi-value CREATE atomically before an owner exists.
reject "update add $owner 60 TXT $a" "update add $owner 60 TXT $b"
retry 60 clean_owner "$owner" || die 'Rejected CREATE left records'
update "update add $owner 60 TXT $a"; check 'CREATE A' "$a"
update "update add $owner 60 TXT $a"; check 'RETRY A' "$a"
reject "update add $owner 60 TXT $b"; check 'PRESERVE A' "$a"
update "update delete $owner TXT $b"; check 'DELETE UNRELATED B' "$a"
update "update delete $owner TXT $a"
retry 60 clean_owner "$owner" || die 'DELETE A cleanup failed'
log 'PASS: DELETE A and cleanup'
update "update add $owner 60 TXT $b"; check 'CREATE B after cleanup' "$b"
update "update delete $owner TXT $a"; check 'STALE DELETE A' "$b"
update "update delete $owner TXT $b"
retry 60 clean_owner "$owner" || die 'DELETE B cleanup failed'
update "update delete $owner TXT $b"
retry 60 clean_owner "$owner" || die 'RETRY DELETE cleanup failed'
trap stop_forward EXIT
log 'PASS: Single Active TXT per Owner'
