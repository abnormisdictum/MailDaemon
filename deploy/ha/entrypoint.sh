#!/bin/sh
# Writes the Patroni configuration from the environment and starts Patroni.
# Everything that differs between nodes (name) or is secret (passwords) comes
# from environment variables; the rest is the same on every node.
set -eu

: "${NODE_NAME:?NODE_NAME must be set}"
: "${POSTGRES_PASSWORD:?POSTGRES_PASSWORD must be set}"
: "${REPLICATION_PASSWORD:?REPLICATION_PASSWORD must be set}"
: "${MAILDAEMON_DB_PASSWORD:?MAILDAEMON_DB_PASSWORD must be set}"
: "${ETCD_HOSTS:?ETCD_HOSTS must be set}"
SCOPE="${CLUSTER_NAME:-maildaemon}"

cat > /tmp/patroni.yml <<YAML
scope: ${SCOPE}
name: ${NODE_NAME}

restapi:
  listen: 0.0.0.0:8008
  connect_address: ${NODE_NAME}:8008
  # Reading is open (health checks); anything that changes the cluster (a
  # switchover, a restart, a reload) needs this login.
  authentication:
    username: patroni
    password: '${POSTGRES_PASSWORD}'

etcd3:
  hosts: ${ETCD_HOSTS}

# patronictl (used for planned switchovers) logs in with the same account.
ctl:
  authentication:
    username: patroni
    password: '${POSTGRES_PASSWORD}'

bootstrap:
  dcs:
    # A failed primary is replaced after at most ttl seconds.
    ttl: 30
    loop_wait: 10
    retry_timeout: 10
    # Never promote a standby that is further behind than this (bytes).
    maximum_lag_on_failover: 1048576
    # A commit is acknowledged only once the standby has it, so a failover
    # loses nothing. If the standby is down the primary carries on alone.
    synchronous_mode: true
    postgresql:
      use_pg_rewind: true
      parameters:
        max_wal_senders: 10
        max_replication_slots: 10
        wal_log_hints: "on"
  initdb:
    - encoding: UTF8
    - data-checksums
  pg_hba:
    - local all all trust
    - host replication replicator 0.0.0.0/0 scram-sha-256
    - host all all 0.0.0.0/0 scram-sha-256
  post_bootstrap: /post_bootstrap.sh

postgresql:
  listen: 0.0.0.0:5432
  connect_address: ${NODE_NAME}:5432
  data_dir: /var/lib/postgresql/patroni
  bin_dir: /usr/lib/postgresql/18/bin
  authentication:
    superuser:
      username: postgres
      password: '${POSTGRES_PASSWORD}'
    replication:
      username: replicator
      password: '${REPLICATION_PASSWORD}'

tags:
  nofailover: false
  noloadbalance: false
  clonefrom: false
  nosync: false
YAML

exec /opt/patroni/bin/patroni /tmp/patroni.yml
