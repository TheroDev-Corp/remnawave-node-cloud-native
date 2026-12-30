# Local relay memory experiment

Use Linux with a systemd user manager, delegated cgroup v2 memory controller,
unprivileged user and network namespaces, procfs, Python 3.11+, iproute2 and
OpenSSL. The runner creates a transient unit with one leaf per relay
(`memory.max=805306368`) and a separate leaf for the driver, client and exit.
The network namespace contains only loopback. All keys and certificates are
generated locally and the temporary configs disappear at shutdown.

## Reproduce the builds and runs

Start from `go-node/` in a checkout with the baseline commit in its local
history. Preparation uses the public Xray sources and Go dependencies.
Use a new directory for the two pinned trees and the private results.
The [profile overlay](profile.md) applies only to the lab executables.

```bash
set -euo pipefail
root=$(mktemp -d "$HOME/relay.XXXXXXXX")
export GOTOOLCHAIN=go1.27.4 CGO_ENABLED=0
upstream=https://github.com/XTLS/Xray-core.git
git clone --depth 1 --branch v26.11.9 "$upstream" "$root/base/src"
git clone --depth 1 --branch v26.12.22 "$upstream" "$root/candidate/src"
test "$(git -C "$root/base/src" rev-parse HEAD)" = 676eaf66f8f05d4d558ee7a74b4736623d3feeb9
test "$(git -C "$root/candidate/src" rev-parse HEAD)" = cb0b20ee851d7fd68a903756b0c6ae3cd6486349
git show d21906b:go-node/patches/xray-ratelimit.patch |
  git -C "$root/base/src" apply --whitespace=error -
git -C "$root/candidate/src" apply --whitespace=error \
  "$PWD/patches/xray-ratelimit.patch" "$PWD/patches/xray-outbound-compat.patch"
for v in base candidate; do
  (cd "$root/$v/src" && go build -mod=readonly -trimpath -o ../xray ./main)
  bash scripts/relay-memory/profile-build.sh "$root/$v/src"
done
echo "Private results under $root/runs"
run() { bash scripts/relay-memory/lab.sh --root "$root" --name "$1" --variant "${@:2}"; }
run smoke base --streams 16 --rounds 1 --hold 1 --idle 2
run b1 base
run c1 candidate
run bn1 base --disable-thp
run cn1 candidate --disable-thp
run cn2 candidate --disable-thp
run bn2 base --disable-thp
run c2 candidate
run b2 base
for id in b3 c3 c4 b4; do
  case "$id" in b*) v=base ;; c*) v=candidate ;; esac
  run "$id" "$v" --hold 1 --idle 1
done
```

## What runs

The fixed client uses ten VLESS Reality XHTTP paths to each relay. Each
relay routes 16 destination ports to 16 Reality XHTTP outbounds, ten
`auto` without `downloadSettings` and six `stream-one` nested via
`dialerProxy` through the first six. The fixed exit restricts each echo
port to its matching inbound. The TLS 1.3 target and HTTP 204 health
responders for burstObservatory also run inside the namespace.
`--disable-thp` sets `GODEBUG=disablethp=1` on both relay processes alone.

1. Wait for 16 health requests per replica, collect a GC baseline and
   warm up 576 streams with 64 bytes each. Transfer eight 64 KiB payloads
   on each stream and verify every echo. No profile requests occur during
   the timed transfer.
2. Leave uploads waiting for 10 seconds, sample both relays, request GC,
   sample again and save heap, allocs, goroutine and stack profiles on
   relay 0.
3. Switch new connections to relay 1 and verify all 16 new and 576 old
   streams. This models connection draining. The two processes run
   standalone without Lease election or a panel.
4. Close the streams, wait 30 seconds, then sample before GC, after GC
   with profiles and after a second GC to observe pool retention.

`phases.jsonl` records hashes, flags and samples in chronological order.
Process memory comes from `smaps_rollup`, Go heap statistics from
`runtime.ReadMemStats`, and the working set from `memory.current` minus
`inactive_file`, floored at zero. All sizes are bytes. `vma_bytes` sums
virtual mapping sizes with VmFlags `nh` or `hg`. Actual mapped anonymous
THP coverage is in `AnonHugePages`. The signed LRU difference
`active_anon + inactive_anon - anon` can include shmem and counter lag.
The timing uses monotonic wall time and process user plus system CPU
seconds from `/proc/PID/stat`. Throughput counts verified bytes once
(288 MiB, plus an equally large echo). Background probes continue
throughout. `upload_stacks` counts goroutines with a `writeRequestBody`
frame, including nested transports. Profiling and GC also consume memory.

## Checking the profiles

From a run directory use the flat column in bytes. Heap profiles use
`inuse_space` and allocation profiles use `alloc_space` by default.
They estimate sampled memory and can include buffers retained in pools.
For the stack check, group goroutines by blank lines, select the upload
function and read the slice length argument of `io.(*pipe).read`.

```bash
for p in {loaded,idle}-gc-{heap,allocs}.pprof; do
  echo "$p"
  go tool pprof -symbolize=none -top -nodefraction=0 -unit=bytes "$p" |
    grep 'clientStream).*writeRequestBody$'
done
python3 - <<'PY'
from collections import Counter
from pathlib import Path
import re
for file in sorted(Path(".").glob("*-stacks.txt")):
    uploads = [s for s in file.read_text().split("\n\n") if "clientStream).writeRequestBody(" in s]
    sizes = Counter()
    for stack in uploads:
        m = re.search(r"io\.\(\*pipe\)\.read\(.*?\{[^,]+, ([^,]+),", stack)
        sizes[m[1] if m else "unknown"] += 1
    print(file, len(uploads), sizes)
PY
```

Optimized Go stack arguments are diagnostic. Check them against the
[direct HTTP/2 probe](profile.md) and pprof before drawing conclusions.
The [separate Go node and HA test](node.md) exercises the real node
control path with a simulated Lease.

## Local results

Linux 6.6.87.2 WSL2, amd64, four CPUs, 8 GiB, THP `madvise`, Go 1.27.4.
Results are under `$HOME/rw5c58/runs/<id>` on this host. The runner was
frozen at `f2c14fc`. Each setup row records the executable hashes. SHA-256
for the profiled relays was
`fa881a7cf262a0ddac4d47e9c265d054c1758c70453fd10fa20b69e0c7032fde` for
26.11.9 (b) and
`7a0bd080f8e03415971a85a4eb697e61c262360130624aa6cc18250788351202` for
26.12.22 (c). The letter n marks runs with THP disabled for the two
relays. Rows follow execution order.

### Holding 576 streams

Memory in MiB on the initial leader after 10 s waiting and one forced GC.
CPU and elapsed seconds cover only the earlier 288 MiB upload with a
verified echo. MiB/s counts one direction.

| Run | Goroutines | HeapAlloc | RSS | Anonymous | Working set | CPU s | Elapsed s | MiB/s |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| b1 | 3091 | 280.9 | 158.7 | 131.5 | 132.9 | 18.48 | 13.20 | 21.81 |
| c1 | 3093 | 70.7 | 147.8 | 120.1 | 121.2 | 11.02 | 8.05 | 35.77 |
| bn1 | 3091 | 270.8 | 149.8 | 122.4 | 123.9 | 7.54 | 5.35 | 53.86 |
| cn1 | 3090 | 71.9 | 150.9 | 123.2 | 124.3 | 5.56 | 4.29 | 67.14 |
| cn2 | 3090 | 57.3 | 155.3 | 127.5 | 128.5 | 7.44 | 5.51 | 52.29 |
| bn2 | 3091 | 247.3 | 151.3 | 123.8 | 125.2 | 6.25 | 5.39 | 53.43 |
| c2 | 3090 | 75.4 | 152.9 | 125.3 | 126.4 | 3.20 | 2.37 | 121.56 |
| b2 | 3091 | 250.7 | 148.5 | 121.4 | 122.8 | 3.93 | 2.64 | 108.96 |

During this phase standby HeapAlloc was 5.3–6.4 MiB and RSS 39.8–40.8 MiB.
The smaller HTTP/2 buffers reduced Go heap use consistently. Allocated
buffers can include untouched pages. RSS and working set had overlapping
ranges, so the heap reduction cannot be used as an RSS savings estimate.

The virtual size of mappings marked `nh` on the loaded leader rose from
33 MiB to 337–357 MiB (b) or 161–165 MiB (c) with `disablethp=1`.
All samples on both replicas had zero `AnonHugePages` and `anon_thp`.
No THP-dependent savings were established here. The kernel policy differs
from the production `always` setting.

### Thirty seconds after closing the streams

MiB before GC, after one and after two explicit GC requests. Profiles
were captured after the first request. The final column is the working
set after the second request.

| Run | HeapAlloc 0 / 1 / 2 | RSS 0 / 1 / 2 | Working set |
|---|---|---|---:|
| b1 | 304.4 / 238.8 / 17.4 | 171.6 / 169.0 / 151.9 | 126.1 |
| c1 | 92.5 / 35.8 / 12.5 | 150.5 / 140.8 / 117.8 | 91.2 |
| bn1 | 293.6 / 230.2 / 18.5 | 162.9 / 160.3 / 148.9 | 122.9 |
| cn1 | 93.7 / 35.6 / 12.4 | 163.8 / 161.0 / 152.3 | 125.7 |
| cn2 | 79.5 / 35.9 / 12.6 | 150.2 / 143.1 / 107.8 | 78.5 |
| bn2 | 270.3 / 208.9 / 16.2 | 163.8 / 159.9 / 141.0 | 115.1 |
| c2 | 97.2 / 35.6 / 12.4 | 165.1 / 162.2 / 150.1 | 123.7 |
| b2 | 274.2 / 211.2 / 16.0 | 160.7 / 158.9 / 147.8 | 122.1 |

The first GC left substantial heap attributed to upload buffers, even
with only 18–20 upload stacks remaining. The second GC brought HeapAlloc
down sharply. This is consistent with the HTTP/2 scratch buffer
`sync.Pool` retaining items for a GC cycle. A high RSS after collection
alone does not demonstrate a leak.

### Additional timing check

Same 576 streams and 288 MiB per run, default THP, one second each for
hold and idle. This series tests timing only. Closing all connections
can take longer than one second.

| Run | CPU s | Elapsed s | MiB/s |
|---|---:|---:|---:|
| b3 | 5.15 | 3.51 | 81.97 |
| c3 | 4.07 | 2.91 | 98.94 |
| c4 | 5.14 | 3.85 | 74.83 |
| b4 | 5.85 | 4.10 | 70.24 |

The additional timings overlap. Baseline throughput alone varied fivefold
in the main series. These short runs on a shared VM do not establish a
stable CPU or throughput change.

### HTTP/2 profiles

Stack counts use the loaded profiles. The flat columns show sampled
`writeRequestBody` heap / cumulative allocation in MiB, collected after
one explicit GC in each phase.

| Run | 524288 B | 16384 B | 16375 B | Loaded flat | Idle flat |
|---|---:|---:|---:|---|---|
| b1 | 418 | 177 | 0 | 214.5 / 214.5 | 213.7 / 214.5 |
| c1 | 0 | 0 | 595 | 10.2 / 10.2 | 10.2 / 10.2 |
| bn1 | 401 | 193 | 0 | 196.0 / 196.0 | 195.3 / 196.0 |
| cn1 | 0 | 0 | 594 | 11.2 / 11.2 | 11.2 / 11.2 |
| cn2 | 0 | 0 | 594 | 6.6 / 7.6 | 6.6 / 7.6 |
| bn2 | 357 | 237 | 0 | 175.0 / 175.0 | 174.2 / 175.0 |
| c2 | 0 | 0 | 594 | 9.1 / 9.1 | 9.1 / 9.1 |
| b2 | 362 | 233 | 0 | 186.5 / 186.5 | 185.7 / 186.5 |
| b3 | 396 | 198 | 0 | 202.5 / 202.5 | 201.8 / 202.5 |
| c3 | 0 | 0 | 594 | 5.6 / 5.6 | 4.6 / 5.6 |
| c4 | 0 | 0 | 594 | 11.7 / 11.7 | 11.7 / 11.7 |
| b4 | 353 | 241 | 0 | 188.6 / 188.6 | 189.4 / 189.4 |

### Errors and checks

All 12 runs verified every payload and all 576 old plus 16 new connections
at handoff. No sampled cgroup reported a memory limit event, OOM or OOM
kill. All 16 routes appeared on both relays in every run. Access logs
were incomplete in cn1, bn2, c3 and c4. Xray's nonblocking logger can
drop messages when its queue fills (`common/log/logger.go`). Transfer
counts come from the validated echoes. The b1 relay logged four burst
health timeouts. Candidate logs also included `http: Server closed` at
shutdown after measurements.

## Separate THP control

[thp.py](thp.py) allocates 256 MiB in an anonymous mapping in a private
768 MiB cgroup. It then leaves one live 4 KiB page per 2 MiB region
(0.5 MiB total). Both runs used Linux 6.6 in WSL with THP `madvise`.
The original records are in `$HOME/rw5c58/thp/*.jsonl` on the test host.

| MiB | MADV_HUGEPAGE | MADV_NOHUGEPAGE |
|---|---:|---:|
| AnonHugePages at full allocation | 256 | 0 |
| AnonHugePages after partial release | 0 | 0 |
| RSS after partial release | 12.652 | 12.609 |
| Working set after partial release | 264.129 | 8.484 |
| Anonymous LRU gap after partial release | 255.500 | -0.004 |
| Working set after unmap | 7.625 | 7.480 |

This demonstrates cgroup retention after partial release in a controlled
mapping, even when RSS and current AnonHugePages look similar. Its size
cannot be extrapolated to Xray or other kernels.
