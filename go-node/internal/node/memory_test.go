package node

import (
	"fmt"
	"maps"
	"math"
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func TestProcessMemory(t *testing.T) {
	root := fstest.MapFS{
		"proc/self/status":       {Data: []byte("VmRSS:\t 4101 kB\nRssAnon: 4096 kB\nRssFile: 3 kB\nRssShmem: 2 kB\nVmSwap: 0 kB\n")},
		"proc/self/smaps_rollup": {Data: []byte("Pss: 100 kB\nAnonHugePages: 2048 kB\n")},
		"proc/42/status":         {Data: []byte(fmt.Sprintf("PPid:\t%d\nVmRSS: 512 kB\nRssAnon: -4 kB\nRssFile: 1 MB\nVmSwap: 18014398509481984 kB\n", os.Getpid()))},
		"proc/43/status":         {Data: []byte("PPid: 0\nVmRSS: 128 kB\n")},
	}
	w := &promWriter{}
	writeProcessMemory(w, processMemory(root, "self"), processMemory(root, "42"))
	got := checkExposition(t, w.Bytes())
	want := map[string]float64{
		"remnanode_process_memory_rss_bytes{process=\"node\"}":       4101 * 1024,
		"remnanode_process_memory_rss_anon_bytes{process=\"node\"}":  4096 * 1024,
		"remnanode_process_memory_rss_file_bytes{process=\"node\"}":  3 * 1024,
		"remnanode_process_memory_rss_shmem_bytes{process=\"node\"}": 2 * 1024,
		"remnanode_process_memory_swap_bytes{process=\"node\"}":      0,
		"remnanode_process_memory_anon_thp_bytes{process=\"node\"}":  2048 * 1024,
		"remnanode_process_memory_rss_bytes{process=\"xray\"}":       512 * 1024,
	}
	if !maps.Equal(got, want) {
		t.Errorf("process samples: %v, want %v", got, want)
	}
	for _, pid := range []string{"43", "44"} {
		if len(processMemory(root, pid)) != 0 {
			t.Errorf("reported unrelated or missing process %s", pid)
		}
	}
}

func TestCgroupMemoryDir(t *testing.T) {
	for _, tt := range []struct{ group, base, mount, want string }{
		{"/", "/", "/sys/fs/cgroup", "sys/fs/cgroup"},
		{"/init.scope", "/", "/sys/fs/cgroup", "sys/fs/cgroup/init.scope"},
		{"/pod/c", "/pod", "/sys/fs/cgroup", "sys/fs/cgroup/c"},
		{"/pod/c", "/pod/c", "/cg", "cg"},
		{"/my pod/c", "/my\\040pod", "/my\\040cg", "my cg/c"},
		{"/pod2/c", "/pod", "/cg", ""},
		{"/../other", "/", "/cg", ""},
		{"/pod/../../other", "/", "/cg", ""},
		{"relative", "/", "/cg", ""},
	} {
		root := fstest.MapFS{
			"proc/self/cgroup": {Data: []byte("1:memory:/v1\n0::" + tt.group + "\n")},
			"proc/self/mountinfo": {Data: []byte("150 1 0:23 / /old rw - cgroup cgroup rw\n" +
				"151 1 0:24 " + tt.base + " " + tt.mount + " rw,nosuid shared:23 - cgroup2 cgroup2 rw\n")},
		}
		if got := cgroupMemoryDir(root); got != tt.want {
			t.Errorf("group %q mount %q at %q: got %q want %q", tt.group, tt.base, tt.mount, got, tt.want)
		}
	}
}

func TestCgroupMemory(t *testing.T) {
	root := fstest.MapFS{
		"proc/self/cgroup":      {Data: []byte("0::/pod\n")},
		"proc/self/mountinfo":   {Data: []byte("120 111 0:23 / /cg rw - cgroup2 cgroup2 rw\n")},
		"cg/memory.current":     {Data: []byte("999999")},
		"cg/pod/memory.current": {Data: []byte("8192\n")},
		"cg/pod/memory.max":     {Data: []byte("16384\n")},
		"cg/pod/memory.stat":    {Data: []byte("anon 4096\nfile 2048\nkernel 2048\nsock 0\nanon_thp 0\nshmem 512\nactive_anon 3072\ninactive_anon 2048\ninactive_file 1024\n")},
		"cg/pod/memory.events":  {Data: []byte("high 123\nmax 44\noom 1\noom_kill 0\noom_group_kill 123\n")},
	}
	scrape := func() map[string]float64 {
		w := &promWriter{}
		writeCgroupMemory(w, root)
		if strings.Contains(string(w.Bytes()), "events_total{") && !strings.Contains(string(w.Bytes()), "# TYPE remnanode_cgroup_memory_events_total counter\n") {
			t.Error("memory events must be counters")
		}
		return checkExposition(t, w.Bytes())
	}
	want := map[string]float64{
		"remnanode_cgroup_memory_current_bytes":                    8192,
		"remnanode_cgroup_memory_max_bytes":                        16384,
		"remnanode_cgroup_memory_working_set_bytes":                7168,
		"remnanode_cgroup_memory_anon_bytes":                       4096,
		"remnanode_cgroup_memory_file_bytes":                       2048,
		"remnanode_cgroup_memory_kernel_bytes":                     2048,
		"remnanode_cgroup_memory_sock_bytes":                       0,
		"remnanode_cgroup_memory_anon_thp_bytes":                   0,
		"remnanode_cgroup_memory_shmem_bytes":                      512,
		"remnanode_cgroup_memory_active_anon_bytes":                3072,
		"remnanode_cgroup_memory_inactive_anon_bytes":              2048,
		"remnanode_cgroup_memory_inactive_file_bytes":              1024,
		"remnanode_cgroup_memory_anon_lru_gap_bytes":               1024,
		"remnanode_cgroup_memory_events_total{event=\"max\"}":      44,
		"remnanode_cgroup_memory_events_total{event=\"oom\"}":      1,
		"remnanode_cgroup_memory_events_total{event=\"oom_kill\"}": 0,
	}
	if got := scrape(); !maps.Equal(got, want) {
		t.Fatalf("cgroup samples: %v, want %v", got, want)
	}
	root["cg/pod/memory.max"].Data = []byte("max\n")
	root["cg/pod/memory.stat"].Data = []byte("anon 30\ninactive_file 9000\nactive_anon 5\ninactive_anon 10\n")
	delete(root, "cg/pod/memory.events")
	got := scrape()
	if !math.IsInf(got["remnanode_cgroup_memory_max_bytes"], 1) || got["remnanode_cgroup_memory_anon_lru_gap_bytes"] != -15 {
		t.Fatalf("unlimited or negative gap: %v", got)
	}
	if ws, ok := got["remnanode_cgroup_memory_working_set_bytes"]; !ok || ws != 0 {
		t.Fatalf("working set must be clamped: %v", got)
	}
	delete(root, "cg/pod/memory.current")
	root["cg/pod/memory.max"].Data = []byte("-1")
	root["cg/pod/memory.stat"].Data = []byte("anon 8\nactive_anon NaN\ninactive_anon -1\n")
	if got := scrape(); !maps.Equal(got, map[string]float64{"remnanode_cgroup_memory_anon_bytes": 8}) {
		t.Errorf("partial sample or ancestor fallback: %v", got)
	}
	delete(root, "proc/self/mountinfo")
	if got := scrape(); len(got) > 0 {
		t.Errorf("missing mountinfo: %v", got)
	}
}
