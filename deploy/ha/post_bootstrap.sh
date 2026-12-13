#!/bin/sh
# Runs once, on the first node, after Patroni has created the cluster. It
# creates the restricted role and the database the app uses, so the app never
# holds superuser credentials. The standbys receive them by replication.
# $1 is a connection string for the new primary.
set -eu
psql -v ON_ERROR_STOP=1 -v pw="$MAILDAEMON_DB_PASSWORD" "$1" <<'SQL'
CREATE ROLE maildaemon LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD :'pw';
CREATE DATABASE maildaemon OWNER maildaemon;
REVOKE ALL ON DATABASE maildaemon FROM PUBLIC;
\connect maildaemon
CREATE EXTENSION IF NOT EXISTS vector;
SQL
