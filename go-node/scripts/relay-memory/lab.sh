#!/bin/bash
# Create an ephemeral delegated cgroup tree and a private loopback network.
set -eu
cd "$(dirname "$0")"
exec systemd-run --user --pipe --wait --collect --same-dir -p Delegate=yes -p LimitNOFILE=8192 bash -ec '
  export LAB_CGROUP="/sys/fs/cgroup$(cut -d: -f3 /proc/self/cgroup)"
  mkdir "$LAB_CGROUP"/{driver,relay0,relay1}
  echo 0 > "$LAB_CGROUP/driver/cgroup.procs"
  echo +memory > "$LAB_CGROUP/cgroup.subtree_control"
  for replica in relay0 relay1; do
    echo 805306368 > "$LAB_CGROUP/$replica/memory.max"
  done
  exec unshare -Urn sh -ec '\''ip link set lo up; exec python3 -B relay.py "$@"'\'' lab "$@"
' lab "$@"
