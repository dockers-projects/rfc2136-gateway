#!/usr/bin/env bash
source "$(dirname "$0")/../scripts/common.sh"
rc=0
# Keep issuance and CRUD independent: known multi-TXT provider defects must not hide issuance results.
if bash "$LAB/tests/issuance.sh" issue; then
  bash "$LAB/tests/issuance.sh" renew || rc=1
else
  log 'Renewal skipped: initial issuance failed'; rc=1
fi
bash "$LAB/tests/crud.sh" || rc=1
exit "$rc"
