# Local Xray profiles and upload buffer probe

Use synthetic traffic in an isolated Linux environment. Start from `go-node/` with
the two pinned Xray trees under `$root/{base,candidate}/src`, each with the
matching CPU throttling patch already applied. Requires Bash, Python 3 and Go.

```bash
set -e
root="$HOME/rw5c58"
lab="$PWD/scripts/relay-memory"
export GOTOOLCHAIN=go1.27.4 CGO_ENABLED=0
for v in base candidate; do
  bash "$lab/profile-build.sh" "$root/$v/src"
  (cd "$root/$v/src" && go run -mod=readonly "$lab/profile-upload.go" "$lab/profile-$v.go")
done
```

The overlay adds a file only to the lab build, retaining symbols for pprof.
Never deploy `xray-prof`. Only `xray-prof run` with
`RW_LAB_PPROF=127.0.0.1:<port>` starts the lab listener. Use a unique port
per process and keep unrelated clients out of the network namespace. The
listener has no authentication. `/debug/vars` returns Go `memstats` and
`goroutines`. Fetch `/debug/pprof/heap?gc=1` for a forced GC snapshot, and
`/debug/pprof/allocs`, `/debug/pprof/goroutine` and
`/debug/pprof/goroutine?debug=2` for the other profiles. Keep files local.

## What the probe measures

The probe makes a GET to receive HTTP/2 SETTINGS, then posts a one-byte
body of unknown length over the same loopback TLS connection. It checks the
slice length passed to `Body.Read` in the actual client transport. It isolates
this allocation decision from Reality, traffic volume, and allocator behavior.

Both versions select HTTP/2 and `stream-one` for Reality with mode `auto`
and no download settings (see `transport/internet/splithttp/dialer.go`).

| Xray checkout | Transport for streaming uploads | 16 KiB peer max frame | 1 MiB peer max frame |
|---|---|---:|---:|
| 26.11.9, `676eaf66` | `x/net/http2` v0.62.0 delegates to Go 1.27.4 `net/http/internal/http2` | 16,384 B | 524,288 B |
| 26.12.22, `cb0b20ee` | Xray `common/http2`, Chromium settings | 16,375 B | 16,375 B |

See `clientStream.frameScratchBufferLen` and `writeRequestBody` in each
transport's `transport.go`. The old cap is 512 KiB. A stream opened before
SETTINGS may see the initial 16 KiB limit. The new streaming cap reserves
9 bytes for the DATA header in a 16 KiB TLS record. Known-length requests
have a separate rule.

Compare these checks to the full relay profiles, for example from its
results directory, setting `v` to the corresponding build.

```bash
go tool pprof -top -inuse_space -nodefraction=0 "$root/$v/xray-prof" loaded-gc-heap.pprof
go tool pprof -top -alloc_space "$root/$v/xray-prof" loaded-gc-allocs.pprof
grep -c 'clientStream).*writeRequestBody(' loaded-gc-stacks.txt
```

Look for the flat heap attribution to `writeRequestBody` together with
goroutines blocked in a body read. Profile sizes are sampled estimates,
and pooled buffers or allocator rounding can affect the totals. A read
slice length alone does not determine RSS. For the separate THP comparison,
Go 1.27.4 `runtime/mem_linux.go` requests `MADV_NOHUGEPAGE` for heap
mappings with `GODEBUG=disablethp=1`. GC metadata can override this.
Check `nh` in `/proc/$pid/smaps` VmFlags and `AnonHugePages`. In Linux
`madvise` mode the default Go heap may already have no THP coverage.
