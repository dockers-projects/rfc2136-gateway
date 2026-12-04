#!/usr/bin/env bash
# Only run against an approved, dedicated test owner, with no active ACME challenge.
set -euo pipefail
export LC_ALL=C
: "${GATEWAY:?gateway host or IP (TCP)}" "${DNS_ZONE:?SOA zone}" "${OWNER:?dedicated test ACME owner}" "${TSIG_KEYFILE:?path to BIND-format TSIG key file}" "${RESOLVER:?corporate resolver IP}"
PORT=${PORT:-53}; TIMEOUT=${TIMEOUT:-180}; NAMESPACE=${NAMESPACE:-acme-dns-gateway}
[[ ${CONFIRM_DEDICATED_TEST:-} == yes ]] || { echo 'Set CONFIRM_DEDICATED_TEST=yes only for an isolated test owner.' >&2; exit 2; }
[[ $DNS_ZONE =~ ^[a-zA-Z0-9.-]+$ && $OWNER =~ ^_acme-challenge\.[a-zA-Z0-9.-]+$ ]] || exit 2
[[ $GATEWAY =~ ^[a-zA-Z0-9.:-]+$ && $RESOLVER =~ ^[a-zA-Z0-9.:-]+$ && $PORT =~ ^[0-9]+$ && $TIMEOUT =~ ^[1-9][0-9]*$ ]] || exit 2
[[ -r $TSIG_KEYFILE ]] || exit 2
for x in nsupdate dig openssl awk sort grep kubectl python3; do command -v "$x" >/dev/null || { echo "Missing $x" >&2; exit 2; }; done
DNS_ZONE=${DNS_ZONE%.}.; OWNER=${OWNER%.}.
[[ ${OWNER,,} == *."${DNS_ZONE,,}" ]] || { echo 'Owner not in zone' >&2; exit 2; }
random_token(){ openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'; }
A=$(random_token); B=$(random_token); C=$(random_token)
update(){ { printf 'server %s %s\nzone %s\n' "$GATEWAY" "$PORT" "$DNS_ZONE"; printf '%s\n' "$@"; printf 'send\n'; } | nsupdate -v -t 10 -k "$TSIG_KEYFILE"; }
# Parse only successful DNS replies; empty answer is distinct from SERVFAIL or timeout.
read_txt(){
 local mode=$1 output
 if [[ $mode == desired ]]; then
  # Exact object name as used by Go (first 24 bytes of SHA-256).
  local name
  name=$(python3 -c 'import hashlib,sys; print("acme-"+hashlib.sha256(sys.argv[1].lower().encode()).hexdigest()[:48])' "$OWNER") || return 1
  output=$(kubectl -n "$NAMESPACE" get dnsendpoints.externaldns.k8s.io "$name" --ignore-not-found -o json) || return 1
  [[ -n $output ]] || return 0
  python3 -c 'import json,sys
obj=json.load(sys.stdin)
assert obj["metadata"]["labels"]["rfc2136-gateway.example.org/managed"]=="true"
eps=obj["spec"]["endpoints"]
assert len(eps)==1 and eps[0]["dnsName"].rstrip(".").lower()==sys.argv[1].rstrip(".").lower() and eps[0]["recordType"]=="TXT"
for value in sorted(set(eps[0]["targets"])): print(value)' "$OWNER" <<<"$output"
  return $?
 else
  output=$(dig @"$RESOLVER" "$OWNER" TXT +time=3 +tries=1 +noall +comments +answer 2>&1) || return 1
  grep -Eq 'status: (NOERROR|NXDOMAIN),' <<<"$output" || return 1
 fi
 # Reject CNAME or other unexpected answer types for this isolated direct-DNS test.
 if awk '$1 !~ /^;/ && NF>=5 && $4!="TXT" {found=1} END{exit !found}' <<<"$output"; then return 1; fi
 awk '$1 !~ /^;/ && $4=="TXT" {print $5}' <<<"$output" | tr -d '"' | sort -u
}
expected(){ if (($#)); then printf '%s\n' "$@" | sort -u; fi; }
check(){
 local label=$1 want got deadline; shift; want=$(expected "$@")
 got=$(read_txt desired) || { echo "FAIL $label: Kubernetes CRD read failed" >&2; return 1; }
 [[ $got == "$want" ]] || { echo "FAIL $label: desired TXT differs" >&2; return 1; }
 deadline=$((SECONDS+TIMEOUT)); printf '%s: CRD OK; waiting for published DNS\n' "$label"
 while ((SECONDS < deadline)); do
  if got=$(read_txt published) && [[ $got == "$want" ]]; then printf '%s: DNS OK\n' "$label"; return 0; fi
  sleep 2
 done
 echo "FAIL $label: DNS propagation did not converge" >&2; return 1
}
# Do not operate if the name already has records or either read fails.
initial=$(read_txt desired); [[ -z $initial ]] || { echo 'Existing CRD values; abort' >&2; exit 1; }
initial=$(read_txt published); [[ -z $initial ]] || { echo 'Existing published values; abort' >&2; exit 1; }
cleanup(){ local rc=$?; trap - EXIT; if ! update "update delete $OWNER TXT $A" "update delete $OWNER TXT $B" "update delete $OWNER TXT $C" >/dev/null; then echo 'Cleanup failed; inspect dedicated test owner manually' >&2; rc=1; fi; exit "$rc"; }
trap cleanup EXIT
update "update add $OWNER 60 TXT $A"; check 'CREATE A' "$A"
update "update add $OWNER 60 TXT $A"; check 'RETRY A' "$A"
update "update add $OWNER 60 TXT $B"; check 'ADD B' "$A" "$B"
update "update delete $OWNER TXT $A" "update add $OWNER 60 TXT $C"; check 'REPLACE A -> C' "$B" "$C"
update "update delete $OWNER TXT $B"; check 'DELETE B' "$C"
update "update delete $OWNER TXT $C"; check 'DELETE LAST' 
update "update delete $OWNER TXT $C"; check 'RETRY DELETE'
trap - EXIT
printf 'PASS: full TXT CRUD through gateway and corporate DNS\n'
