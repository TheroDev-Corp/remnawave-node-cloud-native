package node

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TheroDev-Corp/remnawave-node-cloud-native/go-node/internal/config"
	"github.com/TheroDev-Corp/remnawave-node-cloud-native/go-node/internal/ha"
	"github.com/TheroDev-Corp/remnawave-node-cloud-native/go-node/internal/xray"
)

// Exercise procfs through the real supervisor even without an Xray build.
// The dummy child deliberately has no gRPC listener.
func TestMemoryMetricsLinux(t *testing.T) {
	if _, err := os.ReadFile("/proc/self/status"); err != nil {
		t.Skipf("procfs unavailable: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bin := filepath.Join(t.TempDir(), "dummy-core")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	proc := xray.NewProcess(bin, "", log)
	t.Cleanup(func() { _ = proc.Stop() })
	api, err := xray.Dial(fmt.Sprintf("@unused-memory-test-%d", os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = api.Close() })
	n := New(&config.Config{}, log, ha.Standalone{}, proc, api, "", nil)
	if body := string(n.CollectMetrics(t.Context())); strings.Contains(body, "remnanode_process_memory_") || strings.Contains(body, "remnanode_cgroup_memory_") {
		t.Fatal("memory collection should be disabled without METRICS_PORT")
	}
	n = New(&config.Config{MetricsPort: 1}, log, ha.Standalone{}, proc, api, "", nil)
	handler := n.MetricsHandler()
	// Most Linux test runners expose cgroup2 at its standard mount point.
	// Check the actual scoped file if present, including private roots.
	var haveCurrent bool
	membership, _ := os.ReadFile("/proc/self/cgroup")
	for line := range strings.SplitSeq(string(membership), "\n") {
		if group, ok := strings.CutPrefix(line, "0::/"); ok && (group == "" || filepath.IsLocal(group)) {
			_, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", group, "memory.current"))
			haveCurrent = err == nil
		}
	}
	const nodeRSS = "remnanode_process_memory_rss_bytes{process=\"node\"}"
	const childRSS = "remnanode_process_memory_rss_bytes{process=\"xray\"}"
	parallel := func(up bool) {
		t.Helper()
		const clients = 6
		results := make(chan *httptest.ResponseRecorder, clients)
		for range clients {
			go func() {
				r := httptest.NewRecorder()
				handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				results <- r
			}()
		}
		for range clients {
			r := <-results
			m := checkExposition(t, r.Body.Bytes())
			if r.Code != http.StatusOK || m[nodeRSS] <= 0 || m["remnanode_xray_up"] != 0 {
				t.Fatalf("status %d, samples %v", r.Code, m)
			}
			if _, ok := m["remnanode_cgroup_memory_current_bytes"]; haveCurrent && !ok {
				t.Fatal("missing memory.current for the local cgroup")
			}
			if _, ok := m[childRSS]; ok != up {
				t.Fatalf("Xray RSS present=%v, expected %v: %v", ok, up, m)
			}
			if !up && strings.Contains(r.Body.String(), "process=\"xray\"") {
				t.Fatalf("stale Xray process metrics: %v", m)
			}
		}
	}
	parallel(false)
	for range 2 {
		previous, _ := proc.Counts()
		if err := proc.Start(nil); err != nil {
			t.Fatal(err)
		}
		parallel(true)
		// Model a restart with PID reuse between the start of the scrape
		// and the memory read. Only node and cgroup samples may survive.
		w := &promWriter{}
		n.writeMemoryMetrics(w, proc.Status().PID, previous)
		if strings.Contains(string(w.Bytes()), "process=\"xray\"") {
			t.Error("reported a new child in a scrape for an old launch")
		}
		if err := proc.Stop(); err != nil {
			t.Fatal(err)
		}
		parallel(false)
	}
}
