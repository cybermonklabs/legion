package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strconv"
	"strings"
	"time"
)

func init() {
	dir := os.Getenv("ROLE_PROOF_PPROF")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "profile:", err)
		return
	}
	go profileCPU(dir)
	go profileHeap(dir)
}

func profileCPU(dir string) {
	for n := 0; ; n++ {
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("cpu-%03d.pprof", n)))
		if err != nil {
			return
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			f.Close()
			return
		}
		time.Sleep(5 * time.Minute)
		pprof.StopCPUProfile()
		f.Close()
	}
}

func rssKB() int64 {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		if rest, ok := strings.CutPrefix(s.Text(), "VmRSS:"); ok {
			v, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			return v
		}
	}
	return 0
}

func profileHeap(dir string) {
	var written int64
	log, _ := os.Create(filepath.Join(dir, "rss.tsv"))
	for n := 0; ; {
		time.Sleep(10 * time.Second)
		rss := rssKB()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		if log != nil {
			fmt.Fprintf(log, "%s\t%d\t%d\t%d\t%d\n", time.Now().UTC().Format(time.RFC3339), rss, ms.HeapAlloc>>10, ms.HeapInuse>>10, ms.HeapIdle>>10)
		}
		if rss < written+2<<20 {
			continue
		}
		f, err := os.Create(filepath.Join(dir, fmt.Sprintf("heap-%03d-%dMiB.pprof", n, rss>>10)))
		if err != nil {
			continue
		}
		pprof.Lookup("heap").WriteTo(f, 0)
		f.Close()
		written = rss
		n++
	}
}
