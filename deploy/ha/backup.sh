#!/bin/sh
# Writes a dump of the database to /backups every BACKUP_EVERY_HOURS (24) and
# keeps the newest BACKUP_KEEP (14). Replication protects against a dead
# node, not against a mistaken delete or a corrupted table: only a backup does.
# BACKUP_ONCE=1 makes one dump and stops (used by the test).
set -eu

: "${POSTGRES_PASSWORD:?POSTGRES_PASSWORD must be set}"
DIR=/backups
KEEP=${BACKUP_KEEP:-14}
EVERY=${BACKUP_EVERY_HOURS:-24}
HOSTS=${BACKUP_DB_HOSTS:-pg1,pg2}
export PGPASSWORD="$POSTGRES_PASSWORD"

# dump_once writes one dump from whichever node is the primary.
dump_once() {
	f="$DIR/maildaemon-$(date -u +%Y%m%dT%H%M%SZ).dump"
	if pg_dump "host=$HOSTS port=5432 dbname=maildaemon user=postgres target_session_attrs=primary connect_timeout=5" \
		--format=custom --file="$f.tmp"; then
		mv "$f.tmp" "$f"
		echo "backup written: $f"
	else
		rm -f "$f.tmp"
		return 1
	fi
}

# prune keeps only the newest $KEEP dumps.
prune() {
	ls -1t "$DIR"/maildaemon-*.dump 2>/dev/null | tail -n +"$((KEEP + 1))" | while read -r old; do rm -f "$old"; done
}

while true; do
	if dump_once; then
		prune
		[ "${BACKUP_ONCE:-}" = 1 ] && exit 0
		sleep "$((EVERY * 3600))"
	else
		echo "backup failed; trying again in a minute" >&2
		[ "${BACKUP_ONCE:-}" = 1 ] && exit 1
		sleep 60
	fi
done
