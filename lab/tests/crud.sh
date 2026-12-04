#!/usr/bin/env bash
source "$(dirname "$0")/../scripts/common.sh"
load_state
[[ -f "$STATE_DIR/ready" ]] || die 'Lab is not ready'
need dig nsupdate openssl python3 kubectl
trap stop_forward EXIT
forward_gateway
# Reuse the production smoke script without modifying it. It expects DNS on port 53.
# The lab uses a dynamically published loopback UDP port; wrap dig only for this test.
wrapper=$(mktemp -d "$STATE_DIR/dig-wrapper.XXXXXX")
trap 'stop_forward; rm -rf "$wrapper"' EXIT
export LAB_REAL_DIG="$(command -v dig)" LAB_DNS_PORT="$(dns_port)"
cat > "$wrapper/dig" <<'EOF'
#!/usr/bin/env bash
exec "$LAB_REAL_DIG" -p "$LAB_DNS_PORT" "$@"
EOF
chmod +x "$wrapper/dig"
PATH="$wrapper:$PATH" GATEWAY=127.0.0.1 PORT="$GW_PORT" DNS_ZONE="$ZONE" \
  OWNER=_acme-challenge.smoke.lab.example.test. TSIG_KEYFILE="$STATE_DIR/tsig.key" \
  RESOLVER=127.0.0.1 NAMESPACE="$NS" TIMEOUT=60 CONFIRM_DEDICATED_TEST=yes \
  bash "$ROOT/scripts/smoke-crud.sh"
retry 60 clean_owner _acme-challenge.smoke.lab.example.test. || die 'TXT CRUD cleanup failed'
