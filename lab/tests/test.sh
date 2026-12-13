#!/usr/bin/env bash
source "$(dirname "$0")/../scripts/common.sh"
rc=0
# Finish the TXT checks before cert-manager can use the same owner.
bash "$LAB/tests/single-owner.sh" || rc=1
if bash "$LAB/tests/issuance.sh" issue; then
  bash "$LAB/tests/issuance.sh" renew || rc=1
else
  log 'Renewal skipped: initial issuance failed'; rc=1
fi
exit "$rc"
