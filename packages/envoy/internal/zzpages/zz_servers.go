package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

var wantedLeaders = map[string]int{
	topology.RoleMailStream(0).Name(): 0,
	topology.RoleMailStream(1).Name(): 1,
	topology.RoleMailStream(2).Name(): 2,
	topology.RoleMailStream(3).Name(): 0,
	"KV_" + bus.RoleOutcomesBucket:    1,
	"KV_" + bus.RoleLeasesBucket:      2,
	"KV_" + native.PresenceBucket:     2,
	"KV_" + bus.RoleGroupsBucket:      2,
	"KV_" + bus.RoleGroupsCopyBucket:  2,
	"KV_" + bus.RoleSuccessionBucket:  2,
	"KV_" + bus.PrivateProjectsBucket: 2,
}

func leaderOf(stream string) int { return wantedLeaders[stream] }

func lead(o options) error {
	conn, err := connect(o.urls[0], "zz-lead")
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream(nats.MaxWait(10 * time.Second))
	if err != nil {
		return err
	}
	for stream, server := range wantedLeaders {
		want := fmt.Sprintf("n%d", server+1)
		if o.all != "" {
			want = o.all
		}
		end := time.Now().Add(2 * time.Minute)
		for {
			info, err := js.StreamInfo(stream)
			if err == nil && info.Cluster != nil && info.Cluster.Leader == want {
				break
			}
			if time.Now().After(end) {
				return fmt.Errorf("%s does not lead %s: %v", want, stream, err)
			}
			if err == nil && info.Cluster != nil && info.Cluster.Leader != "" {
				body := fmt.Sprintf(`{"placement":{"preferred":%q}}`, want)
				if reply, err := conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, []byte(body), 5*time.Second); err != nil {
					log.Printf("lead: %s: %v", stream, err)
				} else if bytes.Contains(reply.Data, []byte(`"error"`)) {
					log.Printf("lead: %s: %s", stream, reply.Data)
				}
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	log.Printf("lead: placed (all on %q where that is not empty)", o.all)
	return nil
}

func get(url string, into any) error {
	client := http.Client{Timeout: 30 * time.Second}
	reply, err := client.Get(url)
	if err != nil {
		return err
	}
	defer reply.Body.Close()
	raw, err := io.ReadAll(reply.Body)
	if err != nil {
		return err
	}
	if text, ok := into.(*[]byte); ok {
		*text = raw
		return nil
	}
	return json.Unmarshal(raw, into)
}

type usage struct {
	CPU      time.Duration
	Read     int64
	FromDisk int64
	RSS      int64
}

func (o options) pidOf(i int) int {
	raw, _ := os.ReadFile(filepath.Join(o.dir, fmt.Sprintf("n%d.pid", i+1)))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return pid
}

func (o options) usage() []usage {
	all := make([]usage, len(o.urls))
	for i := range all {
		all[i] = usageOf(o.pidOf(i))
	}
	return all
}

func usageOf(pid int) usage {
	var p usage
	at := fmt.Sprintf("/proc/%d/", pid)
	if raw, err := os.ReadFile(at + "stat"); err == nil {
		fields := strings.Fields(string(raw[bytes.LastIndexByte(raw, ')')+1:]))
		user, _ := strconv.ParseInt(fields[11], 10, 64)
		system, _ := strconv.ParseInt(fields[12], 10, 64)
		p.CPU = time.Duration(user+system) * 10 * time.Millisecond
	}
	number := func(file, name string) int64 {
		raw, _ := os.ReadFile(at + file)
		for line := range strings.Lines(string(raw)) {
			if value, ok := strings.CutPrefix(line, name+":"); ok {
				n, _ := strconv.ParseInt(strings.Fields(value)[0], 10, 64)
				return n
			}
		}
		return 0
	}
	p.Read, p.FromDisk, p.RSS = number("io", "rchar"), number("io", "read_bytes"), number("status", "VmRSS")<<10
	return p
}

func drop(o options) error {
	syscall.Sync()
	var files, size int64
	for _, store := range o.stores {
		err := filepath.WalkDir(store, func(path string, entry fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			file, err := os.Open(path)
			if err != nil {
				return nil
			}
			defer file.Close()
			if about, err := file.Stat(); err == nil {
				size += about.Size()
			}
			files++
			return unix.Fadvise(int(file.Fd()), 0, 0, unix.FADV_DONTNEED)
		})
		if err != nil {
			return err
		}
	}
	log.Printf("drop: %d files, %.1f GB, let go of the page cache", files, float64(size)/1e9)
	return nil
}

func (o options) warnings() (slow, dropped, other int) {
	for i := range o.urls {
		raw, _ := os.ReadFile(filepath.Join(o.dir, fmt.Sprintf("n%d.log", i+1)))
		for line := range strings.Lines(string(raw)) {
			switch {
			case strings.Contains(line, "took too long"):
				slow++
			case strings.Contains(line, "limit reached"):
				dropped++
			case strings.Contains(line, "[WRN]"), strings.Contains(line, "[ERR]"):
				other++
			}
		}
	}
	return slow, dropped, other
}

func (o options) inflight() int {
	most := 0
	for _, monitor := range o.monitors {
		var about struct {
			API struct {
				Inflight int `json:"inflight"`
			} `json:"api"`
		}
		if get(monitor+"/jsz", &about) == nil {
			most = max(most, about.API.Inflight)
		}
	}
	return most
}

var frames = []struct{ name, all string }{
	{"message gets", `jsMsgGetRequest`},
	{"gets that load a block", `loadMsgsWithLock[\s\S]*jsMsgGetRequest`},
	{"gets that wait for a block's lock", `sync\.\(\*Mutex\)\.Lock[\s\S]*(loadLast|lastSeqLocked)[\s\S]*jsMsgGetRequest`},
	{"gets that wait for the store's lock", `sync\.\(\*RWMutex\)\.RLock[\s\S]*(loadLast|LoadLastMsg|jsMsgGetRequest)[\s\S]*jsMsgGetRequest`},
	{"stream infos", `jsStreamInfoRequest`},
	{"writes that wait for a lock", `sync\.\(\*RWMutex\)\.Lock[\s\S]*(processJetStreamMsg|StoreMsg|StoreRawMsg)`},
}

func (o options) stacks() string {
	var out []string
	for i, monitor := range o.monitors {
		var raw []byte
		if err := get(monitor+"/stacksz", &raw); err != nil {
			continue
		}
		counts := make([]string, 0, len(frames))
		blocks := strings.Split(string(raw), "\n\n")
		for _, f := range frames {
			n, seen := 0, regexp.MustCompile(f.all)
			for _, block := range blocks {
				if seen.MatchString(block) {
					n++
				}
			}
			counts = append(counts, fmt.Sprintf("%s %d", f.name, n))
		}
		out = append(out, fmt.Sprintf("n%d: %s", i+1, strings.Join(counts, ", ")))
	}
	return strings.Join(out, " | ")
}
