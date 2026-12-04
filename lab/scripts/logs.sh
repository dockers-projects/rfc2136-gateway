#!/usr/bin/env bash
source "$(dirname "$0")/common.sh"
[[ -f "$STATE_DIR/runtime.env" ]] || { log 'No lab state'; exit 0; }
load_state
set +e
dc ps
dc logs --no-color --tail=500
if [[ -s "$STATE_DIR/kubeconfig" ]]; then
  docker exec "k3d-$PROJECT-server-0" k3s crictl images
  k get nodes -o wide
  k get pods -A -o wide
  k get events -A --sort-by=.lastTimestamp
  k get clusterissuer
  k -n "$NS" get certificates,certificaterequests,orders,challenges,dnsendpoints
  k -n "$NS" logs deploy/gateway --tail=500
  k -n "$NS" logs deploy/external-dns --tail=500
  for d in cert-manager cert-manager-webhook cert-manager-cainjector; do k -n cert-manager logs "deploy/$d" --tail=500; done
fi
exit 0
