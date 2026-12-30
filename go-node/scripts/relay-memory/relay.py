#!/usr/bin/env python3
"""Loopback-only Linux XHTTP relay lab. Requires Python 3.11+, openssl and built Xrays."""

import argparse
import asyncio
import contextlib
import hashlib
import http.client
import json
import os
from pathlib import Path
import socket
import ssl
import subprocess
import tempfile
import time
import uuid


HOST = "127.0.0.1"
SNI = "relay.test"
ROUTES = range(16)
TICKS = os.sysconf("SC_CLK_TCK")


def rule(tag, **conditions):
    return {"type": "field", "outboundTag": tag, **conditions}


def topology(helper, target, probes, sinks):
    """Two relays, a fixed client and a fixed exit. Only the exit can use freedom."""
    used = set()

    def port():
        while True:
            with socket.socket() as sock:
                sock.bind((HOST, 0))
                n = sock.getsockname()[1]
                if n not in used:
                    used.add(n)
                    return n

    keys = subprocess.check_output([helper, "x25519"], text=True).splitlines()
    private, public = (line.split(": ")[1] for line in keys[:2])
    user = str(uuid.uuid4())

    def inbound(tag, listen):
        return dict(tag=tag, listen=HOST, port=listen, protocol="vless",
                    settings=dict(clients=[dict(id=user)], decryption="none"),
                    streamSettings=dict(network="xhttp", security="reality",
                                        xhttpSettings=dict(path="/lab", mode="auto"),
                                        realitySettings=dict(target=f"{HOST}:{target}", serverNames=[SNI],
                                                             privateKey=private, shortIds=["abcd"])))

    def outbound(tag, dest, proxy=None):
        stream = dict(network="xhttp", security="reality",
                      xhttpSettings=dict(path="/lab", mode="stream-one" if proxy else "auto"),
                      realitySettings=dict(serverName=SNI, password=public,
                                           shortId="abcd", fingerprint="chrome"))
        if proxy:
            stream["sockopt"] = dict(dialerProxy=proxy)
        return dict(tag=tag, protocol="vless", streamSettings=stream,
                    settings=dict(address=HOST, port=dest, id=user, encryption="none"))

    exits = [port() for _ in ROUTES]
    # A data flow can reach its echo port only via the corresponding exit tag.
    # The first six tags may additionally carry a nested REALITY connection.
    allowed = [rule("local", inboundTag=[f"exit{i}"], ip=[HOST], port=sinks[i]) for i in ROUTES]
    allowed += [rule("local", inboundTag=[f"exit{i}"], ip=[HOST], port=exits[10+i]) for i in range(6)]
    allowed += [rule("local", ip=[HOST], port=p) for p in probes]
    configs = {
        "exit": dict(inbounds=[inbound(f"exit{i}", exits[i]) for i in ROUTES],
                     outbounds=[dict(protocol="blackhole", tag="deny"), dict(
                         protocol="freedom", tag="local",
                         settings=dict(finalRules=[dict(action="allow", ip=[f"{HOST}/32"])]))],
                     routing=dict(rules=allowed)),
        "client": dict(inbounds=[], outbounds=[], routing=dict(rules=[])),
    }
    client = configs["client"]
    entries, debug = [], []
    for replica in range(2):
        debug.append(port())
        entries.append([port() for _ in ROUTES])
        listens = [port() for _ in range(10)]
        configs[f"relay{replica}"] = dict(
            inbounds=[inbound(f"in{i}", p) for i, p in enumerate(listens)],
            outbounds=[outbound(f"out{i}", exits[i], f"out{i-10}" if i >= 10 else None) for i in ROUTES],
            routing=dict(rules=[rule(f"out{i}", port=sinks[i]) for i in ROUTES]),
            burstObservatory=dict(subjectSelector=["out"], pingConfig=dict(
                destination=f"http://{HOST}:{probes[replica]}/health", interval="60s", sampling=1, timeout="5s")),
        )
        for i, p in enumerate(listens):
            client["outbounds"].append(outbound(f"via{replica}-{i}", p))
        for i in ROUTES:
            tag = f"entry{replica}-{i}"
            client["inbounds"].append(dict(tag=tag, listen=HOST, port=entries[replica][i],
                                           protocol="dokodemo-door",
                                           settings=dict(address=HOST, port=sinks[i], network="tcp")))
            client["routing"]["rules"].append(rule(f"via{replica}-{i%10}", inboundTag=[tag]))
    return configs, entries, debug


def start(stack, work, result, name, binary, config, debug=None, disable_thp=False, group=None):
    config["log"] = dict(loglevel="warning")
    path = work / f"{name}.json"
    path.write_text(json.dumps(config))
    env = {"PATH": os.defpath}
    if debug:
        env["RW_LAB_PPROF"] = f"{HOST}:{debug}"
        if disable_thp:
            env["GODEBUG"] = "disablethp=1"
    log = stack.enter_context((result / f"{name}.log").open("w"))
    command = [binary, "run", "-c", path]
    if group:
        command = ["sh", "-ec", 'echo 0 > "$1/cgroup.procs"; shift; exec "$@"', "child", group, *command]
    proc = subprocess.Popen(command, env=env, cwd=work, stdout=log, stderr=log)

    def stop():
        if proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=4)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()

    stack.callback(stop)
    return proc


def get(port, endpoint):
    with contextlib.closing(http.client.HTTPConnection(HOST, port, timeout=20)) as httpc:
        httpc.request("GET", "/debug/" + endpoint)
        response = httpc.getresponse()
        if response.status != 200:
            raise RuntimeError(f"{endpoint}: {response.status}")
        return response.read()


def cpu(proc):
    stat = Path(f"/proc/{proc.pid}/stat").read_text().rsplit(")", 1)[1].split()
    return (int(stat[11]) + int(stat[12])) / TICKS


def cgroup(group):
    def fields(name):
        return {k: int(v) for k, v in (line.split() for line in (group / name).read_text().splitlines())}

    stat = fields("memory.stat")
    current = int((group / "memory.current").read_text())
    return dict(current=current, max=int((group / "memory.max").read_text()),
                working_set=max(0, current - stat["inactive_file"]), events=fields("memory.events"),
                lru_gap=stat["active_anon"] + stat["inactive_anon"] - stat["anon"],
                stat={k: stat[k] for k in ("active_anon", "inactive_anon", "anon", "anon_thp",
                                           "file", "inactive_file", "kernel", "sock", "shmem") if k in stat})


def snapshot(proc, port, group):
    data = json.loads(get(port, "vars"))
    fields = ("HeapAlloc", "HeapInuse", "HeapIdle", "HeapReleased", "TotalAlloc", "Sys", "NumGC")
    values = {k: data["memstats"][k] for k in fields}
    for line in Path(f"/proc/{proc.pid}/smaps_rollup").read_text().splitlines():
        key, val = line.split(":", 1)
        if key in ("Rss", "Anonymous", "AnonHugePages", "Swap"):
            values[key] = int(val.split()[0]) * 1024
    flags = {"nh": 0, "hg": 0}
    for line in Path(f"/proc/{proc.pid}/smaps").read_text().splitlines():
        if line.startswith("Size:"):
            size = int(line.split()[1]) * 1024
        if line.startswith("VmFlags:"):
            for flag in flags.keys() & set(line.split()):
                flags[flag] += size
    return dict(pid=proc.pid, cpu_s=cpu(proc), goroutines=data["goroutines"],
                vma_bytes=flags, cgroup=cgroup(group), **values)


def profiles(result, phase, port):
    for name in ("heap", "allocs", "goroutine", "goroutine?debug=2"):
        filename = "stacks.txt" if "?" in name else name + ".pprof"
        data = get(port, "pprof/" + name)
        (result / f"{phase}-{filename}").write_bytes(data)
        if "?" in name:
            return data.count(b"clientStream).writeRequestBody(")


async def echo(reader, writer):
    try:
        while data := await reader.read(65536):
            writer.write(data)
            await writer.drain()
    finally:
        writer.close()


async def servers(stack, work, probes):
    async def serve(handler, tls=None):
        srv = await asyncio.start_server(handler, HOST, 0, ssl=tls, backlog=512)
        await stack.enter_async_context(srv)
        return srv.sockets[0].getsockname()[1]

    async def probe(index, reader, writer):
        try:
            await reader.readuntil(b"\r\n\r\n")
            writer.write(b"HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
            await writer.drain()
            probes[index] += 1
        finally:
            writer.close()

    subprocess.run(["openssl", "req", "-new", "-x509", "-nodes", "-newkey", "ec",
                    "-pkeyopt", "ec_paramgen_curve:prime256v1", "-subj", f"/CN={SNI}",
                    "-keyout", "key", "-out", "cert", "-days", "1"], cwd=work,
                   check=True, stderr=subprocess.DEVNULL)
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.minimum_version = ssl.TLSVersion.TLSv1_3
    tls.set_alpn_protocols(["h2"])
    tls.load_cert_chain(work / "cert", work / "key")
    target = await serve(echo, tls)
    health = [await serve(lambda r, w, i=i: probe(i, r, w)) for i in range(2)]
    return target, health, [await serve(echo) for _ in ROUTES]


async def run(args, result, stack, work):
    if socket.if_nameindex() != [(1, "lo")]:
        raise RuntimeError("Run via lab.sh inside a private network namespace")
    groups = [Path(os.environ["LAB_CGROUP"]) / f"relay{i}" for i in range(2)]
    helper = args.root / "base/xray"
    binary = args.root / args.variant / "xray-prof"
    probes = [0, 0]
    configs, entries, ports = topology(helper, *await servers(stack, work, probes))
    procs = {}
    streams = [[], []]
    t0 = time.monotonic()
    output = stack.enter_context((result / "phases.jsonl").open("w"))

    def record(phase, **data):
        row = dict(phase=phase, elapsed_s=time.monotonic()-t0, probes=probes, **data)
        line = json.dumps(row)
        print(line, file=output, flush=True)
        print(line, flush=True)

    record("setup", args=vars(args) | {"root": str(args.root)}, kernel=os.uname().release,
           thp=Path("/sys/kernel/mm/transparent_hugepage/enabled").read_text().strip(),
           sha256={str(p): hashlib.sha256(p.read_bytes()).hexdigest() for p in (binary, helper)})

    def check():
        for name, proc in procs.items():
            if proc.poll() is not None:
                raise RuntimeError(f"{name} exited, see {result}/{name}.log")

    async def sample(phase, gc=False, profile=False):
        check()
        if gc:
            for port in ports:
                await asyncio.to_thread(get, port, "pprof/heap?gc=1")
        states = [await asyncio.to_thread(snapshot, procs[f"relay{i}"], ports[i], groups[i]) for i in range(2)]
        if profile:
            states[0]["upload_stacks"] = await asyncio.to_thread(profiles, result, phase, ports[0])
        record(phase, relays=states, open_streams=list(map(len, streams)))

    async def connect(replica, count):
        for i in range(count):
            reader, writer = await asyncio.open_connection(HOST, entries[replica][i % 16])
            stack.callback(writer.close)
            streams[replica].append((reader, writer))

    async def transfer(phase, replica, size, rounds=1):
        async def verify(i, reader, writer):
            prefix = f"{phase}:{i}:".encode()
            padding = bytes(size - len(prefix) - 4)
            async with asyncio.timeout(120):
                for n in range(rounds):
                    payload = prefix + n.to_bytes(4, "big") + padding
                    writer.write(payload)
                    await writer.drain()
                    if await reader.readexactly(size) != payload:
                        raise ValueError(f"mismatch on stream {i}")

        proc = procs[f"relay{replica}"]
        before = cpu(proc)
        start_time = time.monotonic()
        results = await asyncio.gather(*(verify(i, *pair) for i, pair in enumerate(streams[replica])),
                                       return_exceptions=True)
        elapsed = time.monotonic() - start_time
        cpu_s = cpu(proc) - before
        errors = [repr(r) for r in results if isinstance(r, BaseException)]
        total = (len(results)-len(errors)) * size * rounds
        record(phase, replica=replica, streams=len(results), errors=len(errors), first_error=errors[:1],
               verified_bytes=total, seconds=elapsed, cpu_s=cpu_s, mib_per_s=total/elapsed/2**20)
        if errors:
            raise RuntimeError(f"{phase}: {len(errors)} failed streams, see {result}")

    async def close(replica):
        for _, writer in streams[replica]:
            writer.close()
        await asyncio.gather(*(writer.wait_closed() for _, writer in streams[replica]))
        streams[replica].clear()

    async with asyncio.timeout(15):
        for name in ("exit", "relay0", "relay1", "client"):
            if name.startswith("relay"):
                i = int(name[-1])
                procs[name] = start(stack, work, result, name, binary, configs[name],
                                    ports[i], args.disable_thp, groups[i])
            else:
                procs[name] = start(stack, work, result, name, helper, configs[name])
            expected = {item["port"] for item in configs[name]["inbounds"]}
            while True:
                check()
                lines = Path("/proc/net/tcp").read_text().splitlines()[1:]
                listening = {int(row[1].split(":")[1], 16) for row in map(str.split, lines) if row[3] == "0A"}
                if expected <= listening:
                    break
                await asyncio.sleep(.05)
        while min(probes) < 16:
            check()
            await asyncio.sleep(.1)
    await sample("ready", gc=True)
    await connect(0, args.streams)
    await transfer("warmup", 0, 64)
    await transfer("bulk", 0, 65536, args.rounds)
    await asyncio.sleep(args.hold)
    await sample("loaded")
    await sample("loaded-gc", gc=True, profile=True)
    # Simulate changing the target for new connections without dropping old ones.
    await connect(1, 16)
    await transfer("new-leader", 1, 64)
    await transfer("old-leader", 0, 64)
    await sample("handoff")
    await close(0)
    await close(1)
    await asyncio.sleep(args.idle)
    await sample("idle")
    await sample("idle-gc", gc=True, profile=True)
    # A sync.Pool item can survive one collection in the victim cache.
    await sample("idle-gc2", gc=True)


async def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, required=True, help="directory with base/ and candidate/")
    parser.add_argument("--variant", choices=("base", "candidate"), required=True)
    parser.add_argument("--disable-thp", action="store_true")
    parser.add_argument("--name", required=True, help="new directory under ROOT/runs")
    parser.add_argument("--streams", type=int, default=576)
    parser.add_argument("--rounds", type=int, default=8)
    parser.add_argument("--hold", type=float, default=10)
    parser.add_argument("--idle", type=float, default=30)
    args = parser.parse_args()
    if args.streams < 16 or args.rounds < 1 or min(args.hold, args.idle) < 0:
        parser.error("need >=16 streams, positive rounds and nonnegative waits")
    if Path(args.name).name != args.name or args.name in ("", ".."):
        parser.error("name must be a single directory name")
    args.root = args.root.resolve()
    result = args.root / "runs" / args.name
    result.mkdir(mode=0o700, parents=True)
    with tempfile.TemporaryDirectory() as work:
        async with contextlib.AsyncExitStack() as stack:
            await run(args, result, stack, Path(work))


if __name__ == "__main__":
    asyncio.run(main())
