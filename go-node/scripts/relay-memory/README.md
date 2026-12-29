# Local relay memory experiment

Use Linux with a systemd user manager, delegated cgroup v2 memory controller,
unprivileged user and network namespaces, procfs, Python 3.11+, iproute2 and
OpenSSL. The runner creates a transient unit with one leaf per relay
(`memory.max=805306368`) and a separate leaf for the driver, client and exit.
The network namespace contains only loopback. All keys and certificates are
generated locally and the temporary configs disappear at shutdown.

Start from `go-node/`. Follow [profile.md](profile.md) to prepare the two
patched `xray-prof` executables. Also put the normal patched baseline
binary at `$root/base/xray`. Run each experiment sequentially, with a new
name each time. The script keeps private profiles and logs in
`$root/runs/<name>`. Keep these local.

```bash
set -e
root=$HOME/rw5c58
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
