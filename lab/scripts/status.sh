#!/usr/bin/env bash
source "$(dirname "$0")/common.sh"
load_state
dc ps
k3d cluster list "$PROJECT"
k get nodes -o wide
k get pods -A
k get clusterissuer
k -n "$NS" get certificates,certificaterequests,orders,challenges,dnsendpoints
