r"""Linux THP control, independent of Xray. Run from go-node/ with a local image.

for mode in huge nohuge; do
  docker -H unix:///var/run/docker.sock run --rm -i --pull=never --network none \
    --read-only --cap-drop=ALL --user 65534:65534 --cgroupns=private -m 768m \
    python:3.13-alpine python - "$mode" < scripts/relay-memory/thp.py
done

Each run gets a fresh cgroup. Memory is in bytes. Check AnonHugePages at
full allocation before interpreting the comparison. Advice can be ignored.
The signed LRU gap is diagnostic, sensitive to shmem and counter lag.
"""

import ctypes
import json
import mmap
import os
from pathlib import Path
import sys
import time


CG = Path("/sys/fs/cgroup")
THP = Path("/sys/kernel/mm/transparent_hugepage")
PAGE = mmap.PAGESIZE
PMD = int((THP / "hpage_pmd_size").read_text())
SIZE = 256 << 20


def fields(name):
    pairs = (line.split() for line in (CG / name).read_text().splitlines())
    return {key: int(value) for key, value in pairs}


def sample(phase, live):
    time.sleep(3)  # Allow batched cgroup stats to catch up.
    smaps = {}
    for line in Path("/proc/self/smaps_rollup").read_text().splitlines():
        key, _, value = line.partition(":")
        if key in ("Rss", "Anonymous", "AnonHugePages", "Swap"):
            smaps[key] = int(value.split()[0]) * 1024
    stat = fields("memory.stat")
    current = int((CG / "memory.current").read_text())
    keys = ("anon", "file", "kernel", "sock", "anon_thp", "shmem",
            "active_anon", "inactive_anon", "inactive_file")
    print(json.dumps({
        "mode": mode, "phase": phase, "live": live, "smaps_rollup": smaps,
        "kernel": os.uname().release, "page_size": PAGE, "pmd_size": PMD,
        "thp": (THP / "enabled").read_text().strip(),
        "memory.current": current, "memory.max": limit,
        "memory.stat": {key: stat[key] for key in keys},
        "memory.events": fields("memory.events"),
        "working_set": max(0, current - stat["inactive_file"]),
        "anon_lru_gap": stat["active_anon"] + stat["inactive_anon"] - stat["anon"],
    }), flush=True)


if __name__ == "__main__":
    if len(sys.argv) != 2 or sys.argv[1] not in ("huge", "nohuge"):
        sys.exit("Specify huge or nohuge")
    mode = sys.argv[1]
    cgroup = Path("/proc/self/cgroup").read_text().strip()
    if os.getuid() == 0 or os.getpid() != 1 or cgroup != "0::/":
        sys.exit("Run as a non-root process in its own PID and cgroup namespaces")
    limit = (CG / "memory.max").read_text().strip()
    if limit != str(768 << 20) or SIZE % PMD or PMD <= PAGE:
        sys.exit("Expected a 768 MiB cgroup and PMD-sized blocks dividing 256 MiB")
    advice = mmap.MADV_HUGEPAGE if mode == "huge" else mmap.MADV_NOHUGEPAGE
    sample("baseline", 0)
    with mmap.mmap(-1, SIZE + PMD, flags=mmap.MAP_PRIVATE | mmap.MAP_ANONYMOUS) as buf:
        start = -ctypes.addressof(ctypes.c_char.from_buffer(buf)) % PMD
        buf.madvise(advice, start, SIZE)
        for offset in range(start, start + SIZE, PAGE):
            buf[offset] = 1
        sample("full", SIZE)
        # Leave one mapped base page in each PMD-sized region.
        for offset in range(start, start + SIZE, PMD):
            buf.madvise(mmap.MADV_DONTNEED, offset + PAGE, PMD - PAGE)
        sample("sparse", SIZE // PMD * PAGE)
    sample("unmapped", 0)
