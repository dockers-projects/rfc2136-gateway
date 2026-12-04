#!/usr/bin/env bash
source "$(dirname "$0")/common.sh"
need docker k3d kubectl helm cmctl curl openssl python3 dig nsupdate
[[ ! -e "$STATE_DIR" ]] || die 'Lab state already exists; use make down first'
bash "$LAB/scripts/prepare.sh"
umask 077
mkdir "$STATE_DIR"
PROJECT="rfc2136-lab-$(openssl rand -hex 4)"
NETWORK="$PROJECT"
LAB_DOCKER_CONTEXT=$(docker context show)
LAB_SUBNET=${LAB_SUBNET:-172.30.251.0/24}
read -r ETCD_IP DNS_IP PEBBLE_IP <<<"$(python3 - "$LAB_SUBNET" <<'PY'
import ipaddress,sys
n=ipaddress.ip_network(sys.argv[1])
assert n.version==4 and n.prefixlen<=27 and n.is_private, "Use a private IPv4 subnet /27 or larger"
print(n[10],n[11],n[12])
PY
)"
[[ -n "$PEBBLE_IP" ]] || die 'Invalid subnet'
cat > "$STATE_DIR/runtime.env" <<EOF
PROJECT=$PROJECT
NETWORK=$NETWORK
LAB_DOCKER_CONTEXT=$LAB_DOCKER_CONTEXT
ETCD_IP=$ETCD_IP
DNS_IP=$DNS_IP
PEBBLE_IP=$PEBBLE_IP
EOF
load_state
# Never attach to a network that belongs to another stack.
docker network create --label "org.rfc2136.lab=$PROJECT" --subnet "$LAB_SUBNET" "$NETWORK" >/dev/null
mkdir "$STATE_DIR/pki"
# Transport CA is separate from Pebble's dynamically generated certificate-signing CA.
openssl req -x509 -newkey rsa:2048 -nodes -days 7 -subj /CN=RFC2136-Lab-Transport-CA \
  -keyout "$STATE_DIR/pki/ca.key" -out "$STATE_DIR/pki/ca.crt" >/dev/null 2>&1
openssl req -new -newkey rsa:2048 -nodes -subj /CN=RFC2136-Lab-Pebble \
  -keyout "$STATE_DIR/pki/server.key" -out "$STATE_DIR/pki/server.csr" >/dev/null 2>&1
printf 'subjectAltName=IP:%s,IP:127.0.0.1\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' "$PEBBLE_IP" > "$STATE_DIR/pki/extensions.cnf"
openssl x509 -req -in "$STATE_DIR/pki/server.csr" -CA "$STATE_DIR/pki/ca.crt" -CAkey "$STATE_DIR/pki/ca.key" \
  -CAcreateserial -days 7 -extfile "$STATE_DIR/pki/extensions.cnf" -out "$STATE_DIR/pki/server.crt" >/dev/null 2>&1
rm -f "$STATE_DIR/pki/ca.key" "$STATE_DIR/pki/server.csr" "$STATE_DIR/pki/ca.srl"
# Pebble runs in the isolated container; only its own server key is mounted.
chmod 700 "$STATE_DIR/pki"; chmod 600 "$STATE_DIR/pki/server.key"
dc up -d --pull never
retry 90 dc exec -T etcd etcdctl endpoint health || die 'etcd not ready'
probe="_acme-challenge.probe.lab.example.test."
prefix="/rdnsv3/test/example/lab/probe/_acme-challenge"
dc exec -T etcd etcdctl put "$prefix/one" '{"text":"probe-one","ttl":60,"targetstrip":1}' >/dev/null
dc exec -T etcd etcdctl put "$prefix/two" '{"text":"probe-two","ttl":60,"targetstrip":1}' >/dev/null
probe_ok(){ [[ "$(read_txt "$probe")" == $'probe-one\nprobe-two' ]]; }
rc=0
retry 45 probe_ok || rc=1
dc exec -T etcd etcdctl del "$prefix/one" >/dev/null
dc exec -T etcd etcdctl del "$prefix/two" >/dev/null
(( rc == 0 )) || die 'CoreDNS TXT subpath regression: direct two-child lookup failed'
log 'PASS: CoreDNS reads both TXT values from etcd subpaths'
mgmt=$(dc port pebble 15000 | awk -F: 'END{print $NF}')
api=$(dc port pebble 14000 | awk -F: 'END{print $NF}')
retry 90 curl --max-time 3 -fsS --cacert "$STATE_DIR/pki/ca.crt" "https://127.0.0.1:$api/dir" >/dev/null || die 'Pebble ACME endpoint not ready'
retry 60 curl --max-time 3 -fsS --cacert "$STATE_DIR/pki/ca.crt" "https://127.0.0.1:$mgmt/roots/0" -o "$STATE_DIR/issuance-root.pem" || die 'Pebble signing root unavailable'
openssl x509 -in "$STATE_DIR/issuance-root.pem" -noout
airgap=$(cat "$CACHE/airgap-path")
k3d cluster create "$PROJECT" --image "$K3S_IMAGE" --servers 1 --agents 0 \
  --network "$NETWORK" --api-port "127.0.0.1:$(free_port)" \
  --k3s-arg '--disable=traefik,servicelb,metrics-server@server:*' \
  --volume "$airgap:/var/lib/rancher/k3s/agent/images/k3s-airgap-images.tar.zst@server:0" \
  --kubeconfig-update-default=false --kubeconfig-switch-context=false --wait --timeout 5m
k3d kubeconfig get "$PROJECT" > "$STATE_DIR/kubeconfig"
k wait --for=condition=Ready nodes --all --timeout=180s
# Actual server version must match the approved baseline.
server=$(k version -o json | python3 -c 'import json,sys; print(json.load(sys.stdin)["serverVersion"]["gitVersion"])')
[[ "$server" == "v$KUBERNETES_VERSION+k3s1" ]] || die "Unexpected Kubernetes version: $server"
images=("$GATEWAY_IMAGE" "$EXTERNAL_DNS_IMAGE")
while IFS= read -r image; do images+=("$image"); done < "$CACHE/cm-images.txt"
# k3d 5.8.3 can report success even when ctr import fails. Import one
# platform and one image at a time; require an actual CRI image record.
node="k3d-$PROJECT-server-0"
arch=$(k get node "$node" -o jsonpath='{.status.nodeInfo.architecture}')
case "$arch" in amd64|arm64) ;; *) die "Unsupported node architecture: $arch";; esac
platform="linux/$arch"
# The container image ships standalone CLI binaries; k3s is the server entrypoint.
docker exec "$node" ctr --address /run/k3s/containerd/containerd.sock --namespace k8s.io version
docker exec "$node" crictl --runtime-endpoint unix:///run/k3s/containerd/containerd.sock info >/dev/null
for image in "${images[@]}"; do
  log "Importing $image ($platform)"
  if ! docker image save --platform "$platform" "$image" |
    docker exec -i "$node" ctr --address /run/k3s/containerd/containerd.sock --namespace k8s.io images import --platform "$platform" -; then
    die "Containerd import failed: $image ($platform)"
  fi
  docker exec "$node" crictl --runtime-endpoint unix:///run/k3s/containerd/containerd.sock --image-endpoint unix:///run/k3s/containerd/containerd.sock inspecti "$image" >/dev/null ||
    die "Image not visible through CRI: $image"
  log "PASS: CRI image available: $image"
done
log 'PASS: all workload images imported and verified'
k create namespace "$NS"
k create namespace cert-manager
k apply -f "$LAB/manifests/external-dns/crd.yaml"
k wait --for=condition=Established crd/dnsendpoints.externaldns.k8s.io --timeout=90s
printf '%s' "$(openssl rand -base64 32)" > "$STATE_DIR/tsig.secret"
printf 'key "acme-gateway." { algorithm hmac-sha256; secret "%s"; };\n' "$(cat "$STATE_DIR/tsig.secret")" > "$STATE_DIR/tsig.key"
for ns in "$NS" cert-manager; do
  k -n "$ns" create secret generic gateway-tsig --from-file=secret="$STATE_DIR/tsig.secret" >/dev/null
done
h upgrade --install gateway "$ROOT/chart/gateway" -n "$NS" -f "$LAB/values/gateway.yaml" --wait --timeout 3m
sed -e "s|__EXTERNAL_DNS_IMAGE__|$EXTERNAL_DNS_IMAGE|g" -e "s|__ETCD_IP__|$ETCD_IP|g" \
  "$LAB/manifests/external-dns/controller.yaml" | k apply -f -
k -n "$NS" rollout status deployment/external-dns --timeout=180s
h upgrade --install cert-manager "$CACHE/cert-manager-${CERT_MANAGER_VERSION#v}.tgz" -n cert-manager \
  --set crds.enabled=true --set prometheus.enabled=false --set dns01RecursiveNameserversOnly=true \
  --set-string dns01RecursiveNameservers="$DNS_IP:53" --wait --timeout 5m
gateway_ip=$(k -n "$NS" get svc gateway -o jsonpath='{.spec.clusterIP}')
ca=$(openssl base64 -A -in "$STATE_DIR/pki/ca.crt")
cat <<EOF | k apply -f -
apiVersion: cert-manager.io/v1
kind: ClusterIssuer
metadata:
  name: lab-acme
spec:
  acme:
    server: https://$PEBBLE_IP:14000/dir
    caBundle: $ca
    email: lab@example.test
    privateKeySecretRef:
      name: lab-acme-account
    solvers:
      - selector:
          dnsNames: [issue.lab.example.test]
        dns01:
          rfc2136:
            nameserver: "$gateway_ip:53"
            tsigKeyName: acme-gateway.
            tsigAlgorithm: HMACSHA256
            tsigSecretSecretRef:
              name: gateway-tsig
              key: secret
EOF
k wait --for=condition=Ready clusterissuer/lab-acme --timeout=180s
touch "$STATE_DIR/ready"
log "Lab ready: $PROJECT (isolated kubeconfig: $STATE_DIR/kubeconfig)"
