package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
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
		var buf bytes.Buffer
		if err := pprof.StartCPUProfile(&buf); err != nil {
			return
		}
		time.Sleep(5 * time.Minute)
		pprof.StopCPUProfile()
		emitProfile("cpu", n, buf.Bytes())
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
		if rss < written+4<<20 {
			continue
		}
		var buf bytes.Buffer
		pprof.Lookup("heap").WriteTo(&buf, 0)
		emitProfile(fmt.Sprintf("heap-%dMiB", rss>>10), n, buf.Bytes())
		written = rss
		n++
	}
}

func emitProfile(kind string, n int, data []byte) {
	fmt.Fprintf(os.Stderr, "PPROF %s %03d %s\n", kind, n, base64.StdEncoding.EncodeToString(data))
}
