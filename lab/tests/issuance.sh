#!/usr/bin/env bash
source "$(dirname "$0")/../scripts/common.sh"
load_state
[[ -f "$STATE_DIR/ready" ]] || die 'Lab is not ready'
mode=${1:-issue}
[[ "$mode" == issue || "$mode" == renew ]] || die 'Expected issue or renew'
owner="_acme-challenge.$DOMAIN."
trap stop_forward EXIT
forward_gateway
retry 60 clean_owner "$owner" || die 'Existing challenge records; refusing to overwrite'
revision(){ k -n "$NS" get certificate lab-certificate -o jsonpath='{.status.revision}'; }
serial(){
  k -n "$NS" get secret lab-certificate-tls -o jsonpath='{.data.tls\.crt}' |
    openssl base64 -d -A | openssl x509 -noout -serial
}
oldrev=0
oldserial=''
if [[ "$mode" == renew ]]; then
  oldrev=$(revision)
  [[ "$oldrev" =~ ^[1-9][0-9]*$ ]] || die 'Issue certificate first'
  oldserial=$(serial)
else
  existing=$(k -n "$NS" get certificate lab-certificate --ignore-not-found -o name)
  [[ -z "$existing" ]] || die 'Certificate already exists; run make renew or recreate lab'
fi
before_add=$(metric add); before_delete=$(metric delete)
if [[ "$mode" == issue ]]; then
  k apply -f "$LAB/manifests/certificate.yaml"
else
  cmctl --kubeconfig "$STATE_DIR/kubeconfig" -n "$NS" renew lab-certificate
fi
new_ready(){
  local rev ready
  rev=$(revision) || return 1
  ready=$(k -n "$NS" get certificate lab-certificate -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}') || return 1
  [[ "$rev" =~ ^[0-9]+$ && "$ready" == True ]] && (( rev > oldrev ))
}
retry 360 new_ready || die "$mode: certificate revision did not become Ready"
# Issuance alone is not proof of fresh DNS-01: require successful ADD and DELETE since test start.
fresh_updates(){
  local a d
  a=$(metric add) || return 1; d=$(metric delete) || return 1
  (( a > before_add && d > before_delete ))
}
retry 120 fresh_updates || die "$mode: no fresh successful RFC2136 ADD and DELETE"
retry 120 clean_owner "$owner" || die "$mode: DNS/CRD/etcd cleanup did not converge"
work=$(mktemp -d "$STATE_DIR/cert-check.XXXXXX")
trap 'stop_forward; rm -rf "$work"' EXIT
chmod 700 "$work"
k -n "$NS" get secret lab-certificate-tls -o json |
  python3 -c 'import json,base64,pathlib,sys; x=json.load(sys.stdin); assert x["type"]=="kubernetes.io/tls"; p=pathlib.Path(sys.argv[1]); [(p/k).write_bytes(base64.b64decode(x["data"][k],validate=True)) for k in ("tls.crt","tls.key")]' "$work"
openssl verify -CAfile "$STATE_DIR/issuance-root.pem" -untrusted "$work/tls.crt" -verify_hostname "$DOMAIN" "$work/tls.crt"
openssl x509 -in "$work/tls.crt" -noout -checkend 3600
certkey=$(openssl x509 -in "$work/tls.crt" -pubkey -noout | openssl pkey -pubin -outform DER | openssl dgst -sha256)
privkey=$(openssl pkey -in "$work/tls.key" -pubout -outform DER | openssl dgst -sha256)
[[ "$certkey" == "$privkey" ]] || die 'Certificate/key mismatch'
newserial=$(serial)
[[ "$mode" != renew || "$newserial" != "$oldserial" ]] || die 'Renewal retained old certificate serial'
log "PASS: $mode; revision $(revision); $newserial; trusted chain, hostname, key match, fresh RFC2136 and cleanup"
