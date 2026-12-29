# Remnanode memory during HA handoff

Run on Linux from `go-node/` with readable `/proc/PID/smaps_rollup` for
descendants and enough open files for 1,200 concurrent TCP streams (tested
with a limit of 10,240). Use the normal patched Xray binaries under
`$HOME/rw5c58/{base,candidate}/xray`. Each run needs a fresh output directory.

```bash
set -eo pipefail
root=$HOME/rw5c58
out=$(mktemp -d "$root/node.XXXXXXXX")
export GOTOOLCHAIN=go1.27.4
git -C .. archive d21906b go-node | tar -xf - -C "$out"
cp internal/node/ha_memory_linux_test.go "$out/go-node/internal/node/"
for mode in ab prof; do
  for build in base candidate; do
    src=$PWD
    if [[ $build == base ]]; then src=$out/go-node; fi
    (cd "$src"
     export XRAY_BINARY="$root/$build/xray" RW_HA_MEMORY_DIR="$out/$build-$mode"
     export RW_HA_PROFILES=0
     if [[ $mode == prof ]]; then export RW_HA_PROFILES=1; fi
     go test -p 1 -count=1 -v -run '^TestHAMemory$' ./internal/node)
  done
done
for build in base candidate; do
  cat "$out/$build-ab/samples.jsonl"
  for file in "$out/$build-prof"/a-{load,node-gc}-{heap,allocs,goroutine}.pb.gz; do
    go tool pprof -top -symbolize=none "$file"
  done
done
```

The test driver runs the echo service, traffic generator and a loopback
mock API for Lease versions and pod labels. Each replica is a separate Go
test process running the production Node, Elector and PeerSync code with
its own Xray child and abstract gRPC socket. B gets A's config through a
TLS and HMAC authenticated snapshot. The test substitutes a loopback address
for each pod IP and briefly holds the yield request to observe the warm
standby. After a two-second drain the driver selects B once its label is
the only leader label. All 600 connections on A must echo data both before
and after 600 new ones on B are verified. Each Xray must start exactly once.
There is no Kubernetes Service, panel or debug HTTP listener in this test.
The [XHTTP experiment](README.md) exercises the relay transport separately.

## Local sample

One unprofiled run per build on WSL Ubuntu with Go 1.27.4. Each pair is
baseline / candidate in MiB. Baseline uses `d21906b` and Xray 26.11.9
(`676eaf66`). Candidate uses the expanded metrics and Xray 26.12.22
(`cb0b20ee`) before the legacy outbound parser adjustment. Both include
the CPU throttling patch with throttling inactive. This simple TCP
`tunnel` to `freedom` uses neither legacy outbound fields nor HTTP/2.

| Replica and phase | Streams | Node RSS | Node Alloc | Xray RSS | Xray Alloc |
|---|---:|---:|---:|---:|---:|
| a initial | 0 | 34.15 / 34.67 | 2.32 / 2.33 | 29.84 / 30.95 | 1.84 / 1.86 |
| a load | 600 | 34.24 / 35.06 | 2.52 / 2.58 | 48.87 / 50.84 | 10.43 / 11.03 |
| b standby | 0 | 34.25 / 35.19 | 2.24 / 2.40 | 29.77 / 30.70 | 1.82 / 1.85 |
| a overlap | 600 | 34.80 / 35.70 | 2.76 / 2.85 | 48.89 / 50.91 | 10.55 / 11.17 |
| b overlap | 0 | 34.40 / 35.30 | 2.34 / 2.61 | 29.83 / 30.80 | 1.91 / 1.93 |
| a demoted | 600 | 34.86 / 35.75 | 2.80 / 2.98 | 49.02 / 51.10 | 10.66 / 11.26 |
| b load | 600 | 34.58 / 35.51 | 2.58 / 2.83 | 49.04 / 50.77 | 10.26 / 10.99 |
| a idle | 0 | 34.86 / 35.81 | 2.84 / 3.08 | 49.61 / 51.61 | 11.11 / 11.70 |
| b idle | 0 | 34.70 / 35.61 | 2.69 / 2.97 | 49.66 / 51.29 | 10.82 / 11.57 |
| a node-gc | 0 | 35.03 / 36.01 | 2.30 / 2.33 | 49.62 / 51.61 | 11.16 / 11.72 |
| b node-gc | 0 | 34.77 / 35.77 | 2.32 / 2.30 | 49.68 / 51.33 | 10.84 / 11.59 |

The driver reads RSS and AnonHugePages from smaps_rollup. Remnanode uses
runtime.ReadMemStats for itself and reads Xray SysStats through the real
metrics collector. Raw sizes in `samples.jsonl` are bytes. Profile files
cover the Go parent only. Each profiled sample forces a parent GC and writes
three profiles locally. Their cumulative allocation profiles include large
`compress/flate` allocations from writing previous profiles. Use unprofiled
runs for RSS and TotalAlloc. The parent test binary includes Go testing
code and omits the public panel server, so its absolute RSS differs from
the deployed executable.

In both builds A had 16 parent goroutines under load and 17 after handoff.
Profiles show HA, gRPC and process supervision tasks and a TLS read after
handoff. Sampled live heaps include protobuf registration, schema compilation
and runtime allocations. Xray went from 1,814 / 1,813 goroutines to 14 / 13
after five seconds idle. Its GC count stayed at eight from load through
`node-gc`, which forces GC only on the parent. Both processes showed zero
anonymous THP coverage. These short runs show residual RSS after closing
connections. They cannot establish a leak or predict post-GC Xray retention.
