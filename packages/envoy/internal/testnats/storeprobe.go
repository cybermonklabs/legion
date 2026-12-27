//go:build unix

package testnats

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	probePace = 100 * time.Millisecond
	probeLine = time.Second
	probePage = 4096
)

type storeSize struct {
	Pages     int64 `json:"pages"`
	Allocated int64 `json:"allocated"`
	Files     int   `json:"files"`
}

func (s storeSize) add(o storeSize) storeSize {
	return storeSize{s.Pages + o.Pages, s.Allocated + o.Allocated, s.Files + o.Files}
}

type probedCluster struct {
	id, members int
	test        string
	dirs        []string
	began       time.Time
	now, peak   storeSize
}

var storeProbe struct {
	mu      sync.Mutex
	started bool
	next    int
	live    []*probedCluster
}

func probeStores(t testing.TB, servers []*Server) {
	cluster := &probedCluster{test: t.Name(), members: len(servers), began: time.Now()}
	for _, server := range servers {
		cluster.dirs = append(cluster.dirs, filepath.Dir(server.store))
	}
	storeProbe.mu.Lock()
	storeProbe.next++
	cluster.id = storeProbe.next
	storeProbe.live = append(storeProbe.live, cluster)
	if !storeProbe.started {
		storeProbe.started = true
		go sampleStores()
	}
	storeProbe.mu.Unlock()
	t.Cleanup(func() {
		storeProbe.mu.Lock()
		defer storeProbe.mu.Unlock()
		cluster.sample()
		storeProbe.live = slices.DeleteFunc(storeProbe.live, func(c *probedCluster) bool { return c == cluster })
		printProbe(map[string]any{"end": cluster.id, "test": cluster.test, "members": cluster.members, "seconds": time.Since(cluster.began).Seconds(), "peak": cluster.peak, "last": cluster.now, "fs": fileSystem(cluster.dirs[0])})
	})
}

func (c *probedCluster) sample() {
	var size storeSize
	for _, dir := range c.dirs {
		_ = filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return nil
			}
			size.Files++
			size.Pages += (info.Size() + probePage - 1) / probePage * probePage
			if stat, ok := info.Sys().(*syscall.Stat_t); ok {
				size.Allocated += stat.Blocks * 512
			}
			return nil
		})
	}
	c.now = size
	c.peak = storeSize{max(c.peak.Pages, size.Pages), max(c.peak.Allocated, size.Allocated), max(c.peak.Files, size.Files)}
}

func sampleStores() {
	last := time.Time{}
	for ; ; time.Sleep(probePace) {
		storeProbe.mu.Lock()
		var sum storeSize
		each := map[string]storeSize{}
		for _, cluster := range storeProbe.live {
			cluster.sample()
			sum = sum.add(cluster.now)
			each[fmt.Sprintf("%d %s", cluster.id, cluster.test)] = cluster.now
		}
		if len(each) > 0 && time.Since(last) >= probeLine {
			last = time.Now()
			printProbe(map[string]any{"live": len(each), "sum": sum, "each": each})
		}
		storeProbe.mu.Unlock()
	}
}

func fileSystem(dir string) string {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return err.Error()
	}
	return fmt.Sprintf("%#x", stat.Type)
}

func printProbe(line map[string]any) {
	line["target"], line["pid"], line["ms"] = os.Getenv("TEST_TARGET"), os.Getpid(), time.Now().UnixMilli()
	encoded, err := json.Marshal(line)
	if err != nil {
		encoded = []byte(fmt.Sprintf("%q", err.Error()))
	}
	fmt.Fprintf(os.Stderr, "\nTESTNATS_STORES %s\n", encoded)
}
