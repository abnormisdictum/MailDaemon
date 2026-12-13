#!/usr/bin/env bash
# Proves the failover works: starts the cluster and the app, signs in, kills
# the primary database, and checks that the app recovers by itself with the
# data intact, then that the killed node rejoins as a standby.
#
#   ./test-failover.sh            (needs docker compose, curl and jq)
set -euo pipefail
cd "$(dirname "$0")"

BASE=${BASE:-http://localhost:5141}
JAR=$(mktemp)
EMAIL=admin@example.org
PASSWORD=$(openssl rand -hex 16)

log() { printf '\n== %s (%ss)\n' "$*" "$SECONDS"; }
die() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

# members NODE prints the cluster as seen from NODE, as JSON.
members() { docker compose exec -T "$1" /opt/patroni/bin/patronictl -c /tmp/patroni.yml list --format json 2>/dev/null; }

# leader prints the name of the primary, or nothing.
leader() {
	local n out
	for n in pg1 pg2; do
		out=$(members "$n" | jq -r '.[] | select(.Role=="Leader" and .State=="running") | .Member' 2>/dev/null || true)
		if [ -n "$out" ]; then printf '%s' "$out"; return 0; fi
	done
}

# wait_until SECONDS DESCRIPTION COMMAND... runs COMMAND until it succeeds.
wait_until() {
	local limit=$1 what=$2; shift 2
	local end=$((SECONDS + limit))
	until "$@" >/dev/null 2>&1; do
		[ "$SECONDS" -lt "$end" ] || die "timed out waiting for: $what"
		sleep 2
	done
}

api() { # METHOD PATH [JSON]
	local method=$1 path=$2 body=${3:-}
	if [ -n "$body" ]; then
		curl -sS --max-time 10 -X "$method" -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' -d "$body" -w '\n%{http_code}' "$BASE$path"
	else
		curl -sS --max-time 10 -X "$method" -b "$JAR" -c "$JAR" -w '\n%{http_code}' "$BASE$path"
	fi
}

# new_primary succeeds once the surviving node reports a leader other than $OLD
# (until the old leader's key expires, it still names the dead node).
new_primary() {
	local other l
	other=$([ "$OLD" = pg1 ] && echo pg2 || echo pg1)
	l=$(members "$other" | jq -r '.[] | select(.Role=="Leader" and .State=="running") | .Member' 2>/dev/null || true)
	[ -n "$l" ] && [ "$l" != "$OLD" ]
}

ready() { [ "$(curl -s --max-time 5 -o /dev/null -w '%{http_code}' "$BASE/readyz")" = 200 ]; }
has_leader() { [ -n "$(leader)" ]; }
signed_in_as_admin() { api GET /api/v1/me | head -n1 | jq -e --arg e "$EMAIL" '.user.email == $e'; }

log "start the cluster"
if [ ! -f .env ]; then
	{ echo "POSTGRES_PASSWORD=$(openssl rand -hex 16)"; echo "REPLICATION_PASSWORD=$(openssl rand -hex 16)"; echo "MAILDAEMON_DB_PASSWORD=$(openssl rand -hex 16)"; } > .env
fi
docker compose up -d --build
wait_until 240 "a primary" has_leader
log "primary is $(leader)"
wait_until 240 "the app to be ready" ready

log "first sign-up"
TOKEN=$(docker compose logs --no-log-prefix app 2>/dev/null | jq -R -r 'fromjson? | select(.setup_token) | .setup_token' | tail -n1)
[ -n "$TOKEN" ] || die "no setup token in the app log"
out=$(api POST /api/v1/setup "$(jq -n --arg t "$TOKEN" --arg e "$EMAIL" --arg p "$PASSWORD" '{token:$t,instance_name:"HA test",name:"Admin",email:$e,password:$p}')")
[ "$(tail -n1 <<<"$out")" = 201 ] || die "setup failed: $out"
signed_in_as_admin || die "not signed in after setup"

OLD=$(leader)
log "wait for the standby to catch up"
wait_until 120 "a synchronous standby" bash -c "docker compose exec -T $OLD /opt/patroni/bin/patronictl -c /tmp/patroni.yml list --format json | jq -e 'map(select(.Role==\"Sync Standby\" and .State==\"streaming\")) | length == 1'"

log "kill the primary $OLD"
docker compose kill "$OLD"
KILLED=$SECONDS

log "the app must recover by itself"
wait_until 120 "a new primary" new_primary
NEW=$(leader)
[ -n "$NEW" ] && [ "$NEW" != "$OLD" ] || die "no new primary (old $OLD, new '$NEW')"
log "new primary is $NEW, $((SECONDS - KILLED))s after the kill"
wait_until 120 "the app to answer with the old session" signed_in_as_admin
log "the session survived: the data was replicated before the failure ($((SECONDS - KILLED))s after the kill)"

log "writes work on the new primary"
out=$(api PATCH /api/v1/me '{"name":"Renamed after failover"}')
[ "$(tail -n1 <<<"$out")" = 200 ] || [ "$(tail -n1 <<<"$out")" = 204 ] || die "write after failover failed: $out"
api GET /api/v1/me | head -n1 | jq -e '.user.name == "Renamed after failover"' >/dev/null || die "the write did not stick"

log "the killed node $OLD rejoins as a standby"
docker compose start "$OLD"
wait_until 240 "$OLD to follow $NEW" bash -c "docker compose exec -T $NEW /opt/patroni/bin/patronictl -c /tmp/patroni.yml list --format json | jq -e --arg m $OLD 'map(select(.Member==\$m and (.State==\"streaming\" or .State==\"running\") and .Role!=\"Leader\")) | length == 1'"

log "planned switchover back to $OLD, with no data loss"
docker compose exec -T "$NEW" /opt/patroni/bin/patronictl -c /tmp/patroni.yml switchover --leader "$NEW" --candidate "$OLD" --force || die "the switchover was refused"
wait_until 120 "$OLD to be primary" bash -c "[ \"\$(docker compose exec -T $NEW /opt/patroni/bin/patronictl -c /tmp/patroni.yml list --format json | jq -r '.[] | select(.Role==\"Leader\" and .State==\"running\") | .Member')\" = $OLD ]"
wait_until 120 "the app after the switchover" signed_in_as_admin
api GET /api/v1/me | head -n1 | jq -e '.user.name == "Renamed after failover"' >/dev/null || die "data lost in the switchover"

log "a backup can be taken and read back"
docker compose run --rm --no-deps -e BACKUP_ONCE=1 backup
docker compose run --rm --no-deps --entrypoint sh backup -c 'pg_restore --list "$(ls -1t /backups/maildaemon-*.dump | head -n1)" | grep -q "TABLE DATA"' || die "the backup cannot be read back"

log "PASS"
