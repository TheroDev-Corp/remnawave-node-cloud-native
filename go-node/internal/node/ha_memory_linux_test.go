package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/TheroDev-Corp/remnawave-node-cloud-native/go-node/internal/config"
	"github.com/TheroDev-Corp/remnawave-node-cloud-native/go-node/internal/ha"
	"github.com/TheroDev-Corp/remnawave-node-cloud-native/go-node/internal/secretkey"
	"github.com/TheroDev-Corp/remnawave-node-cloud-native/go-node/internal/testpki"
	"github.com/TheroDev-Corp/remnawave-node-cloud-native/go-node/internal/xray"
)

// XRAY_BINARY=/absolute/path RW_HA_MEMORY_DIR=/tmp/new-dir go test -count=1 -v -run '^TestHAMemory$' ./internal/node
// Repeat with another directory and RW_HA_PROFILES=1 for pprof. Writing
// profiles allocates memory and forces node GCs, so compare RSS on the first run only.
// All sizes in samples.jsonl are bytes. GC and TotalAlloc are cumulative.
// The driver owns the load generator, echo service, mock API and smaps reads.
// Each replica runs Node + Elector + PeerSync in its own Go test process.
func TestHAMemory(t *testing.T) {
	dir := os.Getenv("RW_HA_MEMORY_DIR")
	if dir == "" || os.Getenv("XRAY_BINARY") == "" {
		t.Skip("set RW_HA_MEMORY_DIR and XRAY_BINARY for the local HA experiment")
	}
	haCheck(t, os.Mkdir(dir, 0700))
	out, err := os.Create(filepath.Join(dir, "samples.jsonl"))
	haCheck(t, err)
	defer out.Close()

	lease := &haMemoryLease{roles: map[string]string{}}
	server := httptest.NewServer(lease)
	t.Cleanup(server.Close)
	echo, err := net.Listen("tcp4", "127.0.0.1:0")
	haCheck(t, err)
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()

	spec := haMemorySpec{LeaseURL: server.URL, Key: testpki.New().SecretKey(),
		Port: freePort(t), Target: echo.Addr().(*net.TCPAddr).Port, PeerPort: freePort(t)}
	for spec.PeerPort == spec.Port {
		spec.PeerPort = freePort(t)
	}
	old := startMemoryReplica(t, spec, "a")
	lease.wait(t, "a", "leader", "")
	sample := func(r *haMemoryReplica, phase string, streams int, leader, drain bool) {
		t.Helper()
		haCheck(t, r.in.Encode(phase))
		var s haMemorySample
		haCheck(t, r.out.Decode(&s))
		m := checkExposition(t, s.Scrape)
		if m["remnanode_xray_up"] != 1 || m["remnanode_xray_starts_total"] != 1 ||
			m["remnanode_ha_leader"] != b2f(leader) || m["remnanode_ha_draining"] != b2f(drain) {
			t.Fatalf("%s/%s unexpected role or Xray restart: %v", r.id, phase, m)
		}
		s.Scrape = nil
		s.ID, s.Phase, s.Streams, s.Leader, s.Draining = r.id, phase, streams, leader, drain
		s.NodePID = r.pid
		s.NodeRSS, s.NodeAnonTHP = haRSS(t, s.NodePID)
		s.XrayRSS, s.XrayAnonTHP = haRSS(t, s.XrayPID)
		s.XrayAlloc, s.XraySys = m["remnanode_xray_memory_alloc_bytes"], m["remnanode_xray_memory_sys_bytes"]
		s.XrayGC, s.XrayGoroutines = m["remnanode_xray_gc_total"], m["remnanode_xray_goroutines"]
		if s.XrayAlloc == 0 || s.XraySys == 0 || s.XrayGoroutines == 0 {
			t.Fatalf("%s/%s missing Xray runtime metrics", r.id, phase)
		}
		haCheck(t, json.NewEncoder(out).Encode(s))
		t.Logf("%s %-9s streams=%d node RSS/Alloc=%d/%d Xray RSS/Alloc=%d/%.0f goroutines=%d/%.0f",
			s.ID, phase, streams, s.NodeRSS, s.NodeAlloc, s.XrayRSS, s.XrayAlloc, s.NodeGoroutines, s.XrayGoroutines)
	}
	sample(old, "initial", 0, true, false)
	const streams = 600
	open := func(ip string) []net.Conn {
		var conns []net.Conn
		for range streams {
			c, err := net.DialTimeout("tcp4", net.JoinHostPort(ip, strconv.Itoa(spec.Port)), 3*time.Second)
			haCheck(t, err)
			t.Cleanup(func() { c.Close() })
			conns = append(conns, c)
		}
		return conns
	}
	verify := func(conns []net.Conn, round int) {
		t.Helper()
		for i, c := range conns {
			haCheck(t, c.SetDeadline(time.Now().Add(3*time.Second)))
			msg := fmt.Sprintf("echo %d/%d\n", round, i)
			_, err := io.WriteString(c, msg)
			haCheck(t, err)
			reply := make([]byte, len(msg))
			_, err = io.ReadFull(c, reply)
			haCheck(t, err)
			if string(reply) != msg {
				t.Fatalf("stream %d got %q, want %q", i, reply, msg)
			}
		}
	}
	first := open("127.0.0.2")
	verify(first, 1)
	sample(old, "load", streams, true, false)

	// B must bootstrap solely from A's signed snapshot. Hold its handoff
	// request just long enough to inspect B while it is a warm standby.
	next := startMemoryReplica(t, spec, "b")
	sample(next, "standby", 0, false, false)
	lease.wait(t, "a", "leader", "standby")
	haCheck(t, old.in.Encode("yield"))
	lease.wait(t, "b", "leader", "leader")
	sample(old, "overlap", streams, false, true)
	sample(next, "overlap", 0, true, false)
	lease.wait(t, "b", "standby", "leader")
	verify(first, 2)
	second := open("127.0.0.3")
	verify(second, 3)
	verify(first, 4)
	sample(old, "demoted", streams, false, false)
	sample(next, "load", streams, true, false)
	for _, c := range append(first, second...) {
		c.Close()
	}
	time.Sleep(5 * time.Second)
	for _, phase := range []string{"idle", "node-gc"} {
		sample(old, phase, 0, false, false)
		sample(next, phase, 0, true, false)
	}
}

func haCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func haRSS(t *testing.T, pid int) (rss, anonTHP int64) {
	t.Helper()
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
	haCheck(t, err)
	for line := range bytes.Lines(b) {
		fields := bytes.Fields(line)
		if len(fields) != 3 {
			continue
		}
		switch string(fields[0]) {
		case "Rss:":
			rss, err = strconv.ParseInt(string(fields[1]), 10, 64)
		case "AnonHugePages:":
			anonTHP, err = strconv.ParseInt(string(fields[1]), 10, 64)
		}
		haCheck(t, err)
	}
	if rss == 0 {
		t.Fatalf("missing Rss for PID %d", pid)
	}
	return rss * 1024, anonTHP * 1024
}

type haMemorySpec struct {
	ID, LeaseURL, Key      string
	Port, Target, PeerPort int
}

type haMemorySample struct {
	ID, Phase                                  string
	Streams, NodePID, XrayPID, NodeGoroutines  int
	Leader, Draining                           bool
	NodeRSS, XrayRSS                           int64
	NodeAnonTHP, XrayAnonTHP                   int64
	NodeAlloc, NodeSys, NodeTotalAlloc         uint64
	NodeGC                                     uint32
	XrayAlloc, XraySys, XrayGC, XrayGoroutines float64
	Scrape                                     []byte `json:",omitempty"`
}

type haMemoryReplica struct {
	id  string
	pid int
	in  *json.Encoder
	out *json.Decoder
}

func startMemoryReplica(t *testing.T, spec haMemorySpec, id string) *haMemoryReplica {
	t.Helper()
	exe, err := os.Executable()
	haCheck(t, err)
	cmd := exec.Command(exe, "-test.run=^TestHAMemoryReplica$", "-test.timeout=90s")
	cmd.Env = append(os.Environ(), "RW_HA_REPLICA=1")
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	in, err := cmd.StdinPipe()
	haCheck(t, err)
	out, writer, err := os.Pipe()
	haCheck(t, err)
	defer writer.Close()
	cmd.ExtraFiles = []*os.File{writer}
	haCheck(t, cmd.Start())
	t.Cleanup(func() {
		in.Close()
		out.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("replica %s: %v", id, err)
		}
	})
	spec.ID = id
	e := json.NewEncoder(in)
	haCheck(t, e.Encode(spec))
	return &haMemoryReplica{id, cmd.Process.Pid, e, json.NewDecoder(out)}
}

// Linux loopback aliases take the place of separate pod network namespaces.
// Adapt only the listener IP on B, leaving all other snapshot data intact.
type haMemoryStandby struct{ *Node }

func (s haMemoryStandby) StartFrom(ctx context.Context, raw json.RawMessage) {
	s.Node.StartFrom(ctx, bytes.ReplaceAll(raw, []byte("127.0.0.2"), []byte("127.0.0.3")))
}

func TestHAMemoryReplica(t *testing.T) {
	if os.Getenv("RW_HA_REPLICA") != "1" {
		t.Skip("child of TestHAMemory")
	}
	var spec haMemorySpec
	in := json.NewDecoder(os.Stdin)
	haCheck(t, in.Decode(&spec))
	ctx := t.Context()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	el := ha.NewElector(log, ha.NewK8sAt(spec.LeaseURL, "mock", &http.Client{Timeout: 3 * time.Second}), "test", spec.ID, "test")
	el.DrainDuration, el.ShutdownDrain = 2*time.Second, 0
	cfg := &config.Config{XrayBinary: os.Getenv("XRAY_BINARY"), MetricsPort: 1}
	listen := "@ha-memory-" + uuid()
	api, err := xray.Dial(listen)
	haCheck(t, err)
	defer api.Close()
	proc := xray.NewProcess(cfg.XrayBinary, "", log)
	n := New(cfg, log, el, proc, api, listen, nil)
	n.CoreLink = t.TempDir() + "/rw-core"
	defer n.StopXray(false, false)
	ip, peer := "127.0.0.2", "127.0.0.3"
	var local ha.Local = n
	if spec.ID == "b" {
		local, ip, peer = haMemoryStandby{n}, peer, ip
	}
	mat, _, err := secretkey.Load(spec.Key, time.Now())
	haCheck(t, err)
	tls := &ha.PeerTLS{Cert: mat.NodeCert, CA: mat.CAPool}
	ps := ha.NewPeerSync(log, local, el, "test", "test", spec.PeerPort, ha.NewPeerAuth(spec.Key), tls)
	ps.Resolve = func(context.Context, string) ([]string, error) { return []string{peer}, nil }
	ps.LocalIPs = func() map[string]bool { return map[string]bool{ip: true} }
	n.Repl = ps
	mux := http.NewServeMux()
	ps.Register(mux)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	ln, err := net.Listen("tcp4", net.JoinHostPort(ip, strconv.Itoa(spec.PeerPort)))
	haCheck(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/leader/yield" {
			<-gate
		}
		mux.ServeHTTP(w, r)
	})}
	go func() { _ = srv.Serve(tls.MuxListener(ln)) }()
	defer srv.Close()
	defer release()
	el.Start(ctx)
	defer el.Shutdown(ctx)
	ps.Start(ctx)
	defer ps.Shutdown()
	if spec.ID == "a" {
		raw := fmt.Sprintf(`{"xrayConfig":{"log":{"loglevel":"warning"},
			"inbounds":[{"listen":"127.0.0.2","port":%d,"tag":"echo","protocol":"tunnel",
				"settings":{"address":"127.0.0.1","port":%d,"network":"tcp"}}],
			"outbounds":[{"protocol":"freedom","tag":"direct","settings":{"finalRules":[{"action":"allow","ip":["127.0.0.1/32"]}]}}]}}`, spec.Port, spec.Target)
		n.StartFrom(ctx, json.RawMessage(raw))
	} else {
		for until := time.Now().Add(10 * time.Second); !n.IsXrayReady() && time.Now().Before(until); {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !n.IsXrayReady() {
		t.Fatalf("replica %s did not start: %v", spec.ID, proc.Tail(10))
	}
	pipe := os.NewFile(3, "samples")
	defer pipe.Close()
	out := json.NewEncoder(pipe)
	for {
		var phase string
		err := in.Decode(&phase)
		if err == io.EOF {
			return
		}
		haCheck(t, err)
		if phase == "yield" {
			release()
			continue
		}
		s := haMemorySample{XrayPID: proc.Status().PID, Scrape: n.CollectMetrics(ctx)}
		profile := os.Getenv("RW_HA_PROFILES") == "1"
		if phase == "node-gc" || profile {
			runtime.GC() // Only the parent. Xray's own GC is observed via SysStats.
		}
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		s.NodeAlloc, s.NodeSys, s.NodeTotalAlloc = m.Alloc, m.Sys, m.TotalAlloc
		s.NodeGC, s.NodeGoroutines = m.NumGC, runtime.NumGoroutine()
		if profile {
			for _, name := range []string{"heap", "allocs", "goroutine"} {
				f, err := os.Create(filepath.Join(os.Getenv("RW_HA_MEMORY_DIR"), spec.ID+"-"+phase+"-"+name+".pb.gz"))
				haCheck(t, err)
				haCheck(t, pprof.Lookup(name).WriteTo(f, 0))
				haCheck(t, f.Close())
			}
		}
		haCheck(t, out.Encode(s))
	}
}

// The only Kubernetes surface exercised here is a versioned Lease plus
// synthetic pod birth times and role labels, all on the driver's loopback.
type haMemoryLease struct {
	mu      sync.Mutex
	lease   ha.Lease
	version int
	roles   map[string]string
}

func (l *haMemoryLease) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if id := filepath.Base(r.URL.Path); id == "a" || id == "b" {
		if r.Method == "PATCH" {
			var p struct {
				Metadata struct{ Labels map[string]string }
			}
			if json.NewDecoder(r.Body).Decode(&p) != nil {
				w.WriteHeader(400)
				return
			}
			l.roles[id] = p.Metadata.Labels["role"]
		}
		fmt.Fprintf(w, `{"metadata":{"creationTimestamp":"2025-01-0%dT00:00:00Z"}}`, id[0]-'a'+1)
		return
	}
	switch r.Method {
	case "GET":
		if l.version == 0 {
			w.WriteHeader(404)
			return
		}
	case "PUT", "POST":
		var lease ha.Lease
		if json.NewDecoder(r.Body).Decode(&lease) != nil {
			w.WriteHeader(400)
			return
		}
		if lease.Metadata.ResourceVersion != l.lease.Metadata.ResourceVersion {
			w.WriteHeader(409)
			return
		}
		l.version++
		lease.Metadata.ResourceVersion = strconv.Itoa(l.version)
		l.lease = lease
		if r.Method == "POST" {
			w.WriteHeader(201)
		}
	default:
		w.WriteHeader(405)
		return
	}
	_ = json.NewEncoder(w).Encode(l.lease)
}

func (l *haMemoryLease) wait(t *testing.T, holder, a, b string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		l.mu.Lock()
		got, left, right := deref(l.lease.Spec.HolderIdentity), l.roles["a"], l.roles["b"]
		l.mu.Unlock()
		if got == holder && left == a && right == b {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("wanted holder=%q a=%q b=%q; got %q %q %q", holder, a, b, got, left, right)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
