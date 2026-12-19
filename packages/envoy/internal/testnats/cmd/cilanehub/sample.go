package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/topology"
)

func procCPU(pid int) (float64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	s := string(raw)
	fields := strings.Fields(s[strings.LastIndexByte(s, ')')+2:])
	utime, _ := strconv.ParseFloat(fields[11], 64)
	stime, _ := strconv.ParseFloat(fields[12], 64)
	return (utime + stime) / 100, nil
}

func procMem(pid int) (rss, hwm int64) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return -1, -1
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(value), " kB"), 10, 64)
		switch name {
		case "VmRSS":
			rss = kb * 1024
		case "VmHWM":
			hwm = kb * 1024
		}
	}
	return rss, hwm
}

type streamState struct {
	Msgs     uint64 `json:"msgs"`
	Bytes    uint64 `json:"bytes"`
	FirstSeq uint64 `json:"first_seq"`
	LastSeq  uint64 `json:"last_seq"`
	MaxBytes int64  `json:"max_bytes"`
	Replicas int    `json:"replicas"`
	Err      string `json:"err,omitempty"`
}

func readStream(js natsgo.JetStreamContext, name string) streamState {
	info, err := js.StreamInfo(name, natsgo.MaxWait(5*time.Second))
	if err != nil {
		return streamState{Err: err.Error()}
	}
	return streamState{Msgs: info.State.Msgs, Bytes: info.State.Bytes, FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, MaxBytes: info.Config.MaxBytes, Replicas: info.Config.Replicas}
}

// sample writes one JSON line every -every: the listener's and each NATS server's CPU seconds and
// memory, each server's /varz memory, CPU, slow consumers and JetStream storage, both lanes'
// streams and ClickHouse's durable on the CI lane.
func sample(args []string) error {
	fs := flag.NewFlagSet("sample", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	out := fs.String("out", "", "the samples file")
	listenerPid := fs.Int("listener-pid", 0, "the listener's process id")
	natsPids := fs.String("nats-pids", "", "the NATS servers' process ids, comma-separated, in server order")
	every := fs.Duration("every", 5*time.Second, "the time between samples")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var pids []int
	for _, p := range list(*natsPids) {
		n, err := strconv.Atoi(p)
		if err != nil {
			return err
		}
		pids = append(pids, n)
	}
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	tick := time.NewTicker(*every)
	defer tick.Stop()
	for {
		row := map[string]any{"t": time.Now().UnixMilli()}
		cpu, err := procCPU(*listenerPid)
		rss, hwm := procMem(*listenerPid)
		row["listener"] = map[string]any{"cpu_s": cpu, "rss": rss, "hwm": hwm, "alive": err == nil}
		var servers []map[string]any
		for i, pid := range pids {
			cpu, _ := procCPU(pid)
			rss, hwm := procMem(pid)
			server := map[string]any{"cpu_s": cpu, "rss": rss, "hwm": hwm}
			if resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/varz", monitorPort+i)); err == nil {
				var varz struct {
					Mem           int64   `json:"mem"`
					CPU           float64 `json:"cpu"`
					SlowConsumers int64   `json:"slow_consumers"`
					JetStream     struct {
						Stats struct {
							Storage int64 `json:"storage"`
						} `json:"stats"`
					} `json:"jetstream"`
				}
				_ = json.NewDecoder(resp.Body).Decode(&varz)
				_ = resp.Body.Close()
				server["varz_mem"], server["varz_cpu"], server["slow"], server["js_storage"] = varz.Mem, varz.CPU, varz.SlowConsumers, varz.JetStream.Stats.Storage
			}
			servers = append(servers, server)
		}
		row["nats"] = servers
		row["ci_events"] = readStream(js, topology.CIEventsStream)
		row["notifications"] = readStream(js, bus.Stream)
		if ci, err := js.ConsumerInfo(topology.CIEventsStream, topology.ClickHouseCIDurable, natsgo.MaxWait(5*time.Second)); err == nil {
			row["clickhouse_ci"] = map[string]any{"num_pending": ci.NumPending, "ack_floor": ci.AckFloor.Stream, "delivered": ci.Delivered.Stream}
		} else {
			row["clickhouse_ci"] = map[string]any{"err": err.Error()}
		}
		line, _ := json.Marshal(row)
		_, _ = f.Write(append(line, '\n'))
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// limit prints, as one JSON object, the hub's own configuration of stream -stream as its stream
// info request answers it, raw, with its max_bytes and num_replicas beside it, so two readings can
// be compared key by key. With -set-max-bytes above 0 it first sets the stream's max_bytes to that
// value (lowering one deletes the stored messages past it), which a script uses to put a stream at
// another program's declared limit; the nats CLI's own flag refuses a value above 2^31-1.
func limit(args []string) error {
	fs := flag.NewFlagSet("limit", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	name := fs.String("stream", topology.CIEventsStream, "the stream")
	setMaxBytes := fs.Int64("set-max-bytes", 0, "set the stream's max_bytes to this value first; 0 leaves it")
	_ = fs.Parse(args)
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	if *setMaxBytes > 0 {
		js, err := conn.JetStream()
		if err != nil {
			return err
		}
		info, err := js.StreamInfo(*name, natsgo.MaxWait(10*time.Second))
		if err != nil {
			return err
		}
		config := info.Config
		config.MaxBytes = *setMaxBytes
		if _, err := js.UpdateStream(&config, natsgo.MaxWait(10*time.Second)); err != nil {
			return fmt.Errorf("set %s's max_bytes to %d: %w", *name, *setMaxBytes, err)
		}
	}
	msg, err := conn.Request("$JS.API.STREAM.INFO."+*name, nil, 10*time.Second)
	if err != nil {
		return err
	}
	var answer struct {
		Config json.RawMessage  `json:"config"`
		Error  *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return err
	}
	if answer.Error != nil {
		return fmt.Errorf("stream info %s: %d %d %s", *name, answer.Error.Code, answer.Error.ErrorCode, answer.Error.Description)
	}
	if len(answer.Config) == 0 {
		return errors.New("stream info " + *name + " answered no config")
	}
	var config struct {
		MaxBytes    int64 `json:"max_bytes"`
		NumReplicas int   `json:"num_replicas"`
	}
	if err := json.Unmarshal(answer.Config, &config); err != nil {
		return err
	}
	b, err := json.Marshal(map[string]any{"stream": *name, "max_bytes": config.MaxBytes, "num_replicas": config.NumReplicas, "config": answer.Config})
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

func lastseq(args []string) error {
	fs := flag.NewFlagSet("lastseq", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	name := fs.String("stream", "", "the stream")
	_ = fs.Parse(args)
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	info, err := js.StreamInfo(*name)
	if err != nil {
		return err
	}
	fmt.Println(info.State.LastSeq, info.State.Bytes)
	return nil
}

func streams(args []string) error {
	fs := flag.NewFlagSet("streams", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	_ = fs.Parse(args)
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	for info := range js.StreamsInfo() {
		fmt.Printf("stream %s subjects=%v replicas=%d max_bytes=%d max_age=%s discard=%s dupes=%s storage=%s retention=%s msgs=%d bytes=%d consumers=%d\n",
			info.Config.Name, info.Config.Subjects, info.Config.Replicas, info.Config.MaxBytes, info.Config.MaxAge, info.Config.Discard, info.Config.Duplicates, info.Config.Storage, info.Config.Retention, info.State.Msgs, info.State.Bytes, info.State.Consumers)
	}
	return nil
}

// stats prints the answer times of -sent's sends, over all, by class and by class, event and
// action, then the count of each class, event and status.
func stats(args []string) error {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	sentFiles := fs.String("sent", "", "the comma-separated -sent files")
	_ = fs.Parse(args)
	type key struct{ class, event, action string }
	took := map[key][]float64{}
	byClass := map[string][]float64{}
	statuses := map[string]int{}
	var all []float64
	if err := readSent(list(*sentFiles), func(l sentLine) {
		k := key{l.Class, l.Event, l.Action}
		took[k] = append(took[k], l.MS)
		s := strconv.Itoa(l.Status)
		if l.Err != "" {
			s = "error"
		}
		statuses[l.Class+" "+l.Event+" "+s]++
		all = append(all, l.MS)
		byClass[l.Class] = append(byClass[l.Class], l.MS)
	}); err != nil {
		return err
	}
	q := func(v []float64, p float64) float64 {
		slices.Sort(v)
		return nearestRank(v, p)
	}
	fmt.Printf("all answers: n=%d p50=%.1fms p99=%.1fms max=%.1fms\n", len(all), q(all, 0.5), q(all, 0.99), q(all, 1))
	for _, c := range slices.Sorted(maps.Keys(byClass)) {
		v := byClass[c]
		fmt.Printf("%s answers: n=%d p50=%.1fms p99=%.1fms max=%.1fms\n", c, len(v), q(v, 0.5), q(v, 0.99), q(v, 1))
	}
	keys := slices.SortedFunc(maps.Keys(took), func(a, b key) int {
		return strings.Compare(a.class+"\x00"+a.event+"\x00"+a.action, b.class+"\x00"+b.event+"\x00"+b.action)
	})
	for _, k := range keys {
		v := took[k]
		fmt.Printf("by kind: %s %s %s n=%d p50=%.1fms p99=%.1fms max=%.1fms\n", k.class, k.event, k.action, len(v), q(v, 0.5), q(v, 0.99), q(v, 1))
	}
	for _, k := range slices.Sorted(maps.Keys(statuses)) {
		fmt.Printf("status: %s %d\n", k, statuses[k])
	}
	return nil
}
