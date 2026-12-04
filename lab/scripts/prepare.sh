#!/usr/bin/env bash
source "$(dirname "$0")/common.sh"
need docker helm curl openssl awk tar
docker info >/dev/null
# Platform-filtered save requires Docker API 1.48+ (Engine 28+).
if ! docker image save --help | grep -q -- "--platform"; then
  die "Docker Engine/CLI 28+ required for platform-specific image export"
fi
mkdir -p "$CACHE"
arch=$(docker info --format '{{.Architecture}}')
case "$arch" in x86_64|amd64) arch=amd64;; aarch64|arm64) arch=arm64;; *) die "Unsupported Docker architecture $arch";; esac
offline=${LAB_OFFLINE:-0}
chart="$CACHE/cert-manager-${CERT_MANAGER_VERSION#v}.tgz"
airgap="$CACHE/k3s-airgap-images-$arch.tar.zst"
checksum="$CACHE/sha256sum-$arch.txt"
base="https://github.com/k3s-io/k3s/releases/download/$K3S_VERSION"
download(){
  local url=$1 file=$2
  [[ -s "$file" ]] && return 0
  [[ "$offline" != 1 ]] || die "Offline cache missing: $file"
  curl -fL --retry 3 --connect-timeout 15 --max-time 600 "$url" -o "$file.tmp"
  mv "$file.tmp" "$file"
}
if [[ ! -s "$chart" ]]; then
  [[ "$offline" != 1 ]] || die 'Offline cert-manager chart missing'
  helm pull cert-manager --repo https://charts.jetstack.io --version "$CERT_MANAGER_VERSION" --destination "$CACHE"
  if [[ ! -s "$chart" && -s "$CACHE/cert-manager-$CERT_MANAGER_VERSION.tgz" ]]; then
    mv "$CACHE/cert-manager-$CERT_MANAGER_VERSION.tgz" "$chart"
  fi
fi
[[ -s "$chart" ]] || die "Expected chart not found: $chart"
download "$base/sha256sum-$arch.txt" "$checksum"
download "$base/$(basename "$airgap")" "$airgap"
expected=$(awk -v f="$(basename "$airgap")" '{n=$2; sub(/^\*/,"",n); if(n==f) print $1}' "$checksum")
actual=$(openssl dgst -sha256 "$airgap" | awk '{print $NF}')
[[ -n "$expected" && "$actual" == "$expected" ]] || die 'K3s airgap archive checksum mismatch'
# Resolve actual chart workload images instead of guessing registry names.
helm template cert-manager "$chart" -n cert-manager --set crds.enabled=true --set prometheus.enabled=false |
  awk '$1=="image:" {gsub(/"/,"",$2); print $2}' | sort -u > "$CACHE/cm-images.txt"
[[ -s "$CACHE/cm-images.txt" ]] || die 'No cert-manager images found in chart'
ensure_image(){
  local image=$1; shift
  if ! docker image inspect "$image" >/dev/null 2>&1; then
    [[ "$offline" != 1 ]] || die "Offline image missing: $image"
    docker pull "$@" "$image"
  fi
}
ensure_image "$ETCD_IMAGE" --platform "${ETCD_PLATFORM:-linux/amd64}"
for image in "$K3S_IMAGE" "$K3D_TOOLS_IMAGE" "$K3D_PROXY_IMAGE" "$COREDNS_IMAGE" "$PEBBLE_IMAGE" "$EXTERNAL_DNS_IMAGE"; do ensure_image "$image"; done
while IFS= read -r image; do ensure_image "$image"; done < "$CACHE/cm-images.txt"
if [[ "$offline" == 1 ]]; then
  docker image inspect "$GATEWAY_IMAGE" >/dev/null || die 'Offline Gateway image missing'
else
  # Only build inputs: never copy lab state, generated credentials, or cache into Docker context.
  tar -C "$ROOT" -cf - gateway.Dockerfile go.mod go.sum cmd pkg |
    docker build --platform "linux/$arch" --provenance=false --sbom=false \
      -f gateway.Dockerfile -t "$GATEWAY_IMAGE" -
fi
printf '%s\n' "$airgap" > "$CACHE/airgap-path"
log 'Preparation complete'
