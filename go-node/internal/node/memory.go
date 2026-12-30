package node

import (
	"bufio"
	"io/fs"
	"math"
	"os"
	"path"
	"runtime"
	"strconv"
	"strings"
)

// Linux memory accounting is optional, independent of the child's gRPC API.
// Read fresh values on each serialized scrape. Never retain a PID or samples.
func (n *Node) writeMemoryMetrics(w *promWriter, pid int, starts uint64) {
	if runtime.GOOS != "linux" {
		return
	}
	root := os.DirFS("/")
	node := processMemory(root, "self")
	var child map[string]float64
	if pid > 0 {
		child = processMemory(root, strconv.Itoa(pid))
		// A restart during the scrape can invalidate both status and
		// smaps_rollup, even in the unlikely case that the PID was reused.
		if now, _ := n.Proc.Counts(); now != starts || n.Proc.Status().PID != pid {
			child = nil
		}
	}
	writeProcessMemory(w, node, child)
	writeCgroupMemory(w, root)
}

func readMemoryFile(root fs.FS, name string) string {
	data, err := fs.ReadFile(root, name)
	if err != nil {
		return ""
	}
	return string(data)
}

func processMemory(root fs.FS, pid string) map[string]float64 {
	dir := "proc/" + pid + "/"
	status := readMemoryFile(root, dir+"status")
	values := make(map[string]float64)
	parent := ""
	for line := range strings.SplitSeq(status, "\n") {
		key, value, _ := strings.Cut(line, ":")
		switch key {
		case "PPid":
			parent = strings.TrimSpace(value)
		case "VmRSS", "RssAnon", "RssFile", "RssShmem", "VmSwap":
			parseProcKB(values, key, value)
		}
	}
	if pid != "self" && parent != strconv.Itoa(os.Getpid()) {
		return nil
	}
	// smaps_rollup can be blocked even for a same-UID child. Keep status
	// samples in that case. Do not fall back to reading individual mappings.
	for line := range strings.SplitSeq(readMemoryFile(root, dir+"smaps_rollup"), "\n") {
		if value, ok := strings.CutPrefix(line, "AnonHugePages:"); ok {
			parseProcKB(values, "AnonHugePages", value)
			break
		}
	}
	return values
}

func parseProcKB(values map[string]float64, key, value string) {
	s, ok := strings.CutSuffix(value, " kB")
	if !ok {
		return
	}
	// Reserve ten bits for converting the kernel's KiB to bytes.
	if kb, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64-10); err == nil {
		values[key] = float64(kb * 1024)
	}
}

func writeProcessMemory(w *promWriter, node, child map[string]float64) {
	for _, field := range []struct{ key, name, help string }{
		{"VmRSS", "rss", "Resident set size"},
		{"RssAnon", "rss_anon", "Resident anonymous memory"},
		{"RssFile", "rss_file", "Resident file mappings"},
		{"RssShmem", "rss_shmem", "Resident shared memory"},
		{"VmSwap", "swap", "Swapped private anonymous memory"},
		{"AnonHugePages", "anon_thp", "Anonymous transparent huge pages"},
	} {
		a, haveNode := node[field.key]
		b, haveChild := child[field.key]
		if !haveNode && !haveChild {
			continue
		}
		name := "remnanode_process_memory_" + field.name + "_bytes"
		w.family(name, "gauge", field.help+" in bytes (procfs "+field.key+").")
		if haveNode {
			w.sample(name, a, "process", "node")
		}
		if haveChild {
			w.sample(name, b, "process", "xray")
		}
	}
}

// A private cgroup namespace commonly reports "/" for the process. A host
// mount can expose a whole tree or just a subtree. Match the mount's root
// on a path boundary and never substitute an ancestor for missing files.
func cgroupMemoryDir(root fs.FS) string {
	var group string
	for line := range strings.SplitSeq(readMemoryFile(root, "proc/self/cgroup"), "\n") {
		if name, ok := strings.CutPrefix(line, "0::/"); ok {
			if name != "" && (!fs.ValidPath(name) || name == ".") {
				return ""
			}
			group = "/" + name
			break
		}
	}
	if group == "" {
		return ""
	}
	f, err := root.Open("proc/self/mountinfo")
	if err != nil {
		return ""
	}
	defer f.Close()
	unescape := strings.NewReplacer("\\040", " ", "\\011", "\t", "\\012", "\n", "\\134", "\\")
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 1<<20) // long overlay mounts can precede cgroup2
	for sc.Scan() {
		line := sc.Text()
		if !strings.Contains(line, " - cgroup2 ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		base, mount := unescape.Replace(fields[3]), unescape.Replace(fields[4])
		rel, ok := strings.CutPrefix(group+"/", strings.TrimSuffix(base, "/")+"/")
		if ok && strings.HasPrefix(mount, "/") {
			return strings.TrimPrefix(path.Join(mount, rel), "/")
		}
	}
	return ""
}

func memoryFields(data string) map[string]float64 {
	values := make(map[string]float64)
	for line := range strings.SplitSeq(data, "\n") {
		key, s, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		if n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64); err == nil {
			values[key] = float64(n)
		}
	}
	return values
}

func writeCgroupMemory(w *promWriter, root fs.FS) {
	dir := cgroupMemoryDir(root)
	if dir == "" {
		return
	}
	read := func(file string) string {
		return strings.TrimSpace(readMemoryFile(root, dir+"/memory."+file))
	}
	const prefix = "remnanode_cgroup_memory_"
	gauge := func(key string, value float64, help string) {
		name := prefix + key + "_bytes"
		w.family(name, "gauge", help)
		w.sample(name, value)
	}
	stat := memoryFields(read("stat"))
	if n, err := strconv.ParseUint(read("current"), 10, 64); err == nil {
		gauge("current", float64(n), "Current cgroup v2 memory usage in bytes.")
		if inactive, ok := stat["inactive_file"]; ok {
			gauge("working_set", max(0, float64(n)-inactive), "Cgroup memory.current minus inactive_file in bytes, floored at zero.")
		}
	}
	const limitHelp = "Cgroup memory.max in bytes (+Inf for unlimited)."
	if s := read("max"); s == "max" {
		gauge("max", math.Inf(1), limitHelp)
	} else if n, err := strconv.ParseUint(s, 10, 64); err == nil {
		gauge("max", float64(n), limitHelp)
	}
	for _, key := range []string{"anon", "file", "kernel", "sock", "anon_thp", "shmem", "active_anon", "inactive_anon", "inactive_file"} {
		if n, ok := stat[key]; ok {
			gauge(key, n, "Cgroup v2 memory.stat "+key+" in bytes.")
		}
	}
	active, haveActive := stat["active_anon"]
	inactive, haveInactive := stat["inactive_anon"]
	anon, haveAnon := stat["anon"]
	if haveActive && haveInactive && haveAnon {
		gauge("anon_lru_gap", active+inactive-anon, "Signed active_anon + inactive_anon - anon in bytes. Diagnostic only, includes effects such as shmem.")
	}
	events := memoryFields(read("events"))
	const name = prefix + "events_total"
	header := false
	for _, event := range []string{"max", "oom", "oom_kill"} {
		if n, ok := events[event]; ok {
			if !header {
				w.family(name, "counter", "Cgroup v2 memory.events counts. A max event alone does not imply OOM.")
				header = true
			}
			w.sample(name, n, "event", event)
		}
	}
}
