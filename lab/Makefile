.PHONY: help prepare up down status logs test smoke issue renew
help:
	@printf '%s\n' 'prepare: cache images/chart/airgap archive and build Gateway' 'up: create isolated lab' 'down: delete only this lab' 'status / logs: inspect lab' 'test: issuance + renewal + TXT CRUD' 'issue / renew / smoke: individual tests'
prepare:
	@bash scripts/prepare.sh
up:
	@bash scripts/up.sh
down:
	@bash scripts/down.sh
status:
	@bash scripts/status.sh
logs:
	@bash scripts/logs.sh
test:
	@bash tests/test.sh
smoke:
	@bash tests/crud.sh
issue:
	@bash tests/issuance.sh issue
renew:
	@bash tests/issuance.sh renew
