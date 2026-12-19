package held_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"runtime"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const proofControlSubject = "held.proof.control"

type proofCommand struct {
	Operation, Shape, Route string
	Count, Round, Index     int
	KeepFirst               bool
}

type proofAnswer struct {
	Count     int
	Bytes     uint64
	ServerPID int
	Record    []byte
	Error     string
}

type churnRead struct {
	Live, Written, Entries int
	Retained, Bound        int64
	Failed, Recovered      bool
	Wire                   refreshStageRead
}

type sizeClassDelta struct {
	Size        uint32
	LiveChange  int64
	BytesChange int64
}

type calibrationRead struct {
	Shape                                                              string
	Count, PID, ServerPID, Decodes, Processors                         int
	Baseline, Retained, Derived, UpperBound, Peak, RefreshBound        int64
	TransientBaseline, TransientBound, IndexPeak, IndexPeakBound       int64
	RefreshExcess, TransientExcess, IndexExcess                        int64
	MinimumInline, MinimumObject, MaximumPopulation, MaximumIndexBound uint64
	BaselineThreads, Threads                                           int
	OtherChange                                                        int64
	Classes                                                            []sizeClassDelta
	Terms, Reserves                                                    []held.MemoryTerm
	Rounds                                                             []churnRead
	Stages                                                             []refreshStageRead
}

type refreshStageRead struct {
	Stage                                                  string
	Peak                                                   [2]int64
	ExecutorGoroutines, RequestGoroutines, AddedGoroutines int
	Heap, Stack, PendingReplies                            uint64
	ExecutorsAfterJoin, RequestChildrenAfterDrain          int
	RequestChildrenAfterJoin                               requestChildren
}

// requestChildren counts the goroutines leader requests leave behind, each in the one bucket its
// entry closure names. A cancelled request can own both an unsubscribe and a connection watcher
// until each is scheduled to return, so each kind has a bound of its own.
type requestChildren struct {
	Unsubscribes, Watchers, Reads int
}

func (c requestChildren) total() int { return c.Unsubscribes + c.Watchers + c.Reads }

type heldServer struct {
	URL  string
	PID  int
	conn *nats.Conn
}

func startHeldServer(t *testing.T) *heldServer {
	t.Helper()
	// This driver process owns the existing NATS fixture and generates data;
	// only the isolated measure/churn child contributes to measured heap.
	_, url := testnats.StartConfig(t, "max_payload: 2097152\n", []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	proxy := testnats.StartProxy(t, url)
	if err := serveHeldCalibration(t, conn, proxy); err != nil {
		t.Fatal(err)
	}
	return &heldServer{URL: proxy.URL(), PID: os.Getpid(), conn: conn}
}

func (s *heldServer) control(t *testing.T, command proofCommand) proofAnswer {
	t.Helper()
	answer, err := proofRequest(testwait.Context(t), s.conn, command)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func proofRequest(ctx context.Context, conn *nats.Conn, command proofCommand) (proofAnswer, error) {
	data, err := json.Marshal(command)
	if err != nil {
		return proofAnswer{}, err
	}
	msg, err := conn.RequestWithContext(ctx, proofControlSubject, data)
	if err != nil {
		return proofAnswer{}, err
	}
	var answer proofAnswer
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return answer, err
	}
	if answer.Error != "" {
		return answer, errors.New(answer.Error)
	}
	return answer, nil
}

func runHeldHelper(role string) error {
	switch role {
	case "probe":
		return errors.New("probe role, no tests run")
	case "measure", "churn":
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		read, err := measureHeldCalibration(ctx, role)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(read)
	case "ownership", "ownership-control":
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		return json.NewEncoder(os.Stdout).Encode(measureHeldAllocationOwnership(ctx, role == "ownership-control"))
	default:
		return fmt.Errorf("unknown role %q", role)
	}
}

// Only this process starts NATS or generates data. The component receives one
// record at a time; no corpus or payload collection lives beside its index.
func serveHeldCalibration(t *testing.T, conn *nats.Conn, proxy *testnats.Proxy) error {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		return err
	}
	kv := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.IntakeHeldBucket, Storage: nats.FileStorage, History: 1, MaxBytes: 2500 << 20})
	stateRaw := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.IntakeStateBucket, Storage: nats.FileStorage, History: 1})
	stateJS, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	stateWatch, err := stateJS.KeyValue(t.Context(), bus.IntakeStateBucket)
	if err != nil {
		return err
	}
	state := bus.NewKeyValue(stateRaw, stateWatch, stateJS)
	peer, err := lease.New(lease.Config{State: state, Name: held.LeaseName, Holder: "external-peer", Term: held.LeaseTerm})
	if err != nil {
		return err
	}
	objectsMade := false
	var heldReads [2]*testnats.Withheld
	_, err = conn.Subscribe(proofControlSubject, func(msg *nats.Msg) {
		var command proofCommand
		answer := proofAnswer{ServerPID: os.Getpid()}
		operation := func() error {
			if err := json.Unmarshal(msg.Data, &command); err != nil {
				return err
			}
			switch command.Operation {
			case "refresh-hold":
				for lane, route := range delivery.Routes() {
					if string(route) == command.Route {
						heldReads[lane] = proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.IntakeHeldBucket, "$KV."+bus.IntakeHeldBucket+"."+string(route)+".")
					}
				}
			case "refresh-held":
				for _, gate := range heldReads {
					if gate != nil {
						select {
						case <-gate.Held():
							answer.Count++
						default:
						}
					}
				}
			case "refresh-release":
				for i, gate := range heldReads {
					if gate != nil {
						gate.Release()
						heldReads[i] = nil
					}
				}
			case "fill":
				if err := js.PurgeStream("KV_" + bus.IntakeHeldBucket); err != nil {
					return err
				}
				if objectsMade {
					if err := js.DeleteObjectStore(bus.IntakeBodiesBucket); err != nil {
						return err
					}
					objectsMade = false
				}
				var objects nats.ObjectStore
				if command.Shape == "object" {
					var err error
					objects, err = js.CreateObjectStore(&nats.ObjectStoreConfig{Bucket: bus.IntakeBodiesBucket, Storage: nats.FileStorage})
					if err != nil {
						return err
					}
					objectsMade = true
				}
				for i := range command.Count {
					r := generatedHeldRecord(command.Shape, 0, i)
					if r.Delivery.Object != "" {
						if _, err := objects.PutBytes(r.Delivery.Object, generatedHeldBody(command.Shape)); err != nil {
							return err
						}
					}
					var data bytes.Buffer
					if err := gob.NewEncoder(&data).Encode(r); err != nil {
						return err
					}
					identity, err := delivery.NewIdentity(r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest)
					if err != nil {
						return err
					}
					if _, err := kv.Put(held.Key(identity), data.Bytes()); err != nil {
						return err
					}
				}
			case "generate":
				var data bytes.Buffer
				if err := gob.NewEncoder(&data).Encode(generatedHeldRecord(command.Shape, command.Round, command.Index)); err != nil {
					return err
				}
				answer.Record = data.Bytes()
			case "info":
				// No dataset payload crosses into the measured process.
			case "remove":
				leased, err := peer.Run(context.Background(), func(ctx context.Context) error {
					for i := range command.Count {
						if command.KeepFirst && i == 0 {
							continue
						}
						r := generatedHeldRecord(command.Shape, command.Round, i)
						identity, err := delivery.NewIdentity(r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest)
						if err != nil {
							return err
						}
						key := held.Key(identity)
						entry, err := kv.Get(key)
						if err != nil {
							return err
						}
						if err := kv.Delete(key, nats.LastRevision(entry.Revision())); err != nil {
							return err
						}
					}
					return nil
				})
				if err != nil {
					return err
				}
				if !leased {
					return errors.New("peer did not hold the removal lease")
				}
				if err := peer.Release(context.Background()); err != nil {
					return err
				}
				// Count real live values independently, not index entries,
				// marker messages, maximum population or lifetime writes.
				keys, err := kv.Keys()
				if err != nil && !errors.Is(err, nats.ErrNoKeysFound) {
					return err
				}
				for _, key := range keys {
					if key == bus.IntakeHeldFenceKey {
						continue
					}
					if _, err := kv.Get(key); err == nil {
						answer.Count++
					} else if !errors.Is(err, nats.ErrKeyNotFound) {
						return err
					}
				}
			default:
				return fmt.Errorf("unknown command %q", command.Operation)
			}
			info, err := js.StreamInfo("KV_" + bus.IntakeHeldBucket)
			if err != nil {
				return err
			}
			if command.Operation == "fill" {
				answer.Count = int(info.State.Msgs)
			}
			answer.Bytes = info.State.Bytes
			return nil
		}
		if err := operation(); err != nil {
			answer.Error = err.Error()
		}
		data, err := json.Marshal(answer)
		if err == nil {
			_ = msg.Respond(data)
		}
	})
	if err != nil {
		return err
	}
	return conn.Flush()
}

func generatedHeldRecord(shape string, round, i int) held.Record {
	route := delivery.GitHub
	if i%2 == 1 {
		route = delivery.Slack
	}
	id := fmt.Sprintf("%08d-%04d-4000-8000-%012d", round, i%10000, i)
	if shape == "long-sender" {
		id += strings.Repeat("i", 70<<10) + "\x00\xff"
	}
	body := generatedHeldBody(shape)
	sum := sha256.Sum256(body)
	d := delivery.Delivery{Route: route, SenderID: id, Attempt: "a", Event: "ping", Received: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Digest: hex.EncodeToString(sum[:]), Size: int64(len(body)), Body: body}
	if shape == "object" {
		// The external generator stores this complete matching object too.
		identity, err := delivery.NewIdentity(d.Route, d.SenderID, d.Digest)
		if err != nil {
			panic(err)
		}
		d.Object = delivery.ObjectName(identity, d.Attempt)
		d.Body = nil
	}
	return held.Record{Delivery: d, Reason: held.ReasonRefused, NextTry: time.Date(2500, 1, 1, 0, 0, 0, i, time.UTC)}
}

func generatedHeldBody(shape string) []byte {
	size := 0
	if shape == "inline" {
		size = delivery.InlineLimit
	}
	if shape == "object" {
		size = delivery.InlineLimit + 1
	}
	if size != 0 {
		return []byte(`{"unused":"` + strings.Repeat("x", size-len(`{"unused":""}`)) + `"}`)
	}
	return []byte(`{"type":"event_callback","event":{"type":"app_mention","text":"x"}}`)
}

// postGCHeap is the smallest HeapAlloc read right after each of five forced collections. A
// client or timer goroutine that allocates between a collection's end and the read can add its
// garbage to that one sample; the smallest sample is the retained heap each comparison means.
func postGCHeap() int64 {
	low, _ := postGCHeapStats()
	return low
}

func postGCHeapStats() (int64, runtime.MemStats) {
	low := int64(-1)
	var best runtime.MemStats
	for range 5 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		if low < 0 || int64(m.HeapAlloc) < low {
			low = int64(m.HeapAlloc)
			best = m
		}
	}
	return low, best
}

func retainedSizeClassDeltas(before, after runtime.MemStats) ([]sizeClassDelta, int64) {
	var out []sizeClassDelta
	var byClass int64
	for i := range after.BySize {
		if after.BySize[i].Size == 0 {
			continue
		}
		beforeLive := int64(before.BySize[i].Mallocs) - int64(before.BySize[i].Frees)
		afterLive := int64(after.BySize[i].Mallocs) - int64(after.BySize[i].Frees)
		delta := afterLive - beforeLive
		if delta == 0 {
			continue
		}
		bytes := delta * int64(after.BySize[i].Size)
		byClass += bytes
		out = append(out, sizeClassDelta{Size: after.BySize[i].Size, LiveChange: delta, BytesChange: bytes})
	}
	return out, int64(after.HeapAlloc) - int64(before.HeapAlloc) - byClass
}

func measureHeldCalibration(ctx context.Context, role string) (calibrationRead, error) {
	return measureHeldCalibrationWithOwnership(ctx, role, nil)
}

func measureHeldCalibrationWithOwnership(ctx context.Context, role string, ownership *allocationOwnershipRead) (calibrationRead, error) {
	count, err := strconv.Atoi(os.Getenv("ENVOY_HELD_TEST_COUNT"))
	if err != nil {
		return calibrationRead{}, err
	}
	// Reporting buffers and driver join state are not retained index allocations.
	read := calibrationRead{
		Shape:      os.Getenv("ENVOY_HELD_TEST_SHAPE"),
		Count:      count,
		PID:        os.Getpid(),
		Processors: runtime.GOMAXPROCS(0),
		Stages:     make([]refreshStageRead, 0, 3),
	}
	stopped := make(chan struct{})
	var timerErr error
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	client, err := bus.Connect([]string{os.Getenv("ENVOY_HELD_TEST_URL")}, bus.WithName("held isolated "+role),
		bus.WithStreamMessageReads(), bus.WithLogger(logger), bus.WithEnvironment(func(string) (string, bool) { return "", false }))
	if err != nil {
		return read, err
	}
	defer client.Close()
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		return read, err
	}
	state, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.IntakeStateBucket)
	if err != nil {
		return read, err
	}
	clk := clocktest.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	l, err := lease.New(lease.Config{State: state, Name: held.LeaseName, Holder: "calibration", Term: held.LeaseTerm, Clock: clk})
	if err != nil {
		return read, err
	}
	registry := metrics.New()
	read.MinimumInline, read.MinimumObject = held.MinimumEncodedRecordBytes()
	read.MaximumPopulation = held.MaximumHeldPopulation(2500 << 20)
	read.MaximumIndexBound = held.IndexMemoryUpperBound(int(read.MaximumPopulation))
	if err := held.ProofWarmClient(ctx, kv); err != nil {
		return read, err
	}
	// Warm real leader/client/gob state, without constructing held components.
	for range 2 {
		if err := held.ProofWarm(ctx, kv); err != nil {
			return read, err
		}
	}
	answer, err := proofRequest(ctx, client.Connection(), proofCommand{Operation: "info"})
	if err != nil {
		return read, err
	}
	read.ServerPID = answer.ServerPID
	if err := client.Connection().Flush(); err != nil {
		return read, err
	}
	var transientPeak int64
	var transientErr error
	if role == "measure" {
		transientPeak, transientErr = measureNoHeldTransient(ctx, kv, &read)
		if transientErr != nil {
			return read, transientErr
		}
		if err := client.Connection().Flush(); err != nil {
			return read, err
		}
	}
	if tp := pprof.Lookup("threadcreate"); tp != nil {
		read.BaselineThreads = tp.Count()
	}
	var baselineStats runtime.MemStats
	if ownership == nil {
		read.Baseline, baselineStats = postGCHeapStats()
	} else {
		read.Baseline, baselineStats, err = captureAllocationOwnership(&ownership.Baseline)
		if err != nil {
			return read, fmt.Errorf("ownership baseline: %w", err)
		}
	}
	if role == "measure" {
		read.TransientBaseline = transientPeak - read.Baseline
		read.TransientExcess = max(int64(0), read.TransientBaseline-read.TransientBound)
	}
	var retainedControl []byte
	if ownership != nil && ownership.Control {
		retainedControl = allocationOwnershipRetainedControl()
	}
	store, err := held.Open(kv, clk, held.WithLogger(logger))
	if err != nil {
		return read, err
	}
	timer, err := held.NewTimer(held.TimerConfig{Store: store, Lease: l, Clock: clk, Logger: logger, Metrics: registry,
		Publish: func(context.Context, delivery.Delivery) error { return bus.ErrRefused }})
	if err != nil {
		return read, err
	}
	if role == "churn" {
		return measureFailedScanChurn(ctx, client, store, timer, read)
	}

	// Six simultaneously armed deadlines are the lease expiry/renewal and
	// BOTH routes' dispatcher/refresher, after their initial complete scans.
	// Real pools/queues exist, but the frozen clock makes no record due.
	running, stop := context.WithCancel(ctx)
	go func() { timerErr = timer.Run(running); close(stopped) }()
	defer func() { stop(); <-stopped }()
	for len(clk.Armed()) < 6 {
		select {
		case <-ctx.Done():
			return read, ctx.Err()
		case <-stopped:
			return read, fmt.Errorf("timer stopped before both route pools armed: %v", timerErr)
		default:
			runtime.Gosched()
		}
	}
	// Each stage holds BOTH real route pools full; only scalar sizes and
	// occupancy survive. The wire stage additionally gates the real requests
	// in the external proxy, so pending client replies are present in the peak.
	var decodeMu sync.Mutex
	var encoded, materialized uint64
	held.ProofAfterDecode(store, func(e, m uint64) {
		decodeMu.Lock()
		read.Decodes++
		encoded, materialized = max(encoded, e), max(materialized, m)
		decodeMu.Unlock()
	})
	for _, stage := range []string{"request", "response", "decoded"} {
		read.Decodes = 0
		row, err := measureRefreshStage(ctx, client, store, stage, false)
		if err != nil {
			return read, err
		}
		read.Stages = append(read.Stages, row)
		layout := held.ProofLayout(store, timer)
		live := int64(row.Heap) - read.Baseline
		bound := int64(layout.RefreshBound(encoded, materialized))
		read.Peak, read.RefreshBound = max(read.Peak, live), max(read.RefreshBound, bound)
		read.RefreshExcess = max(read.RefreshExcess, live-bound)
		if stage == "decoded" {
			// Compare like-for-like: two retained pages and 32 simultaneously
			// materialized replies, measured independently without any index.
			indexLive := live - read.TransientBaseline
			indexBound := int64(layout.UpperBound() + layout.Growth)
			read.IndexPeak, read.IndexPeakBound = indexLive, indexBound
			read.IndexExcess = max(int64(0), indexLive-indexBound)
		}
	}
	held.ProofAfterDecode(store, nil)
	if err := client.Connection().Flush(); err != nil {
		return read, err
	}
	var retainedHeap int64
	var retainedStats runtime.MemStats
	if ownership == nil {
		retainedHeap, retainedStats = postGCHeapStats()
	} else {
		retainedHeap, retainedStats, err = captureAllocationOwnership(&ownership.Retained)
		if err != nil {
			return read, fmt.Errorf("ownership retained: %w", err)
		}
	}
	read.Retained = retainedHeap - read.Baseline
	if tp := pprof.Lookup("threadcreate"); tp != nil {
		read.Threads = tp.Count()
	}
	read.Classes, read.OtherChange = retainedSizeClassDeltas(baselineStats, retainedStats)
	layout := held.ProofLayout(store, timer)
	read.Terms, read.Reserves = layout.Terms, layout.Reserves
	read.Derived, read.UpperBound = int64(layout.Retained()), int64(layout.UpperBound())
	runtime.KeepAlive(store)
	runtime.KeepAlive(timer)
	runtime.KeepAlive(registry)
	runtime.KeepAlive(retainedControl)
	runtime.KeepAlive(ownership)
	return read, nil
}

const (
	allocationOwnershipCandidates = 5
	allocationOwnershipCapacity   = 8192
)

type allocationOwnershipSample struct {
	Memory, AfterProfile runtime.MemStats
	Profile              []runtime.MemProfileRecord
	RequiredRecords      int
	Captured, Complete   bool
	LiveBytes            int64
	LiveObjects          int64
	HeapMinusProfile     int64
}

type allocationOwnershipCheckpoint struct {
	Selected int
	Samples  [allocationOwnershipCandidates]allocationOwnershipSample
}

type allocationOwnershipFrame struct {
	PC             uintptr
	Function, File string
	Line           int
}

type allocationOwnershipSite struct {
	ObjectBytes                      int64
	PCs                              [32]uintptr
	Frames                           []allocationOwnershipFrame
	BaselineBytes, RetainedBytes     int64
	BaselineObjects, RetainedObjects int64
	DeltaBytes, DeltaObjects         int64
}

type allocationOwnershipRead struct {
	Calibration                           calibrationRead
	Control                               bool
	ProfileRate, ProfileCapacity          int
	Baseline, Retained                    allocationOwnershipCheckpoint
	Sites                                 []allocationOwnershipSite
	HeapDelta, ProfileDelta, Unattributed int64
	Error                                 string
}

func measureHeldAllocationOwnership(ctx context.Context, control bool) *allocationOwnershipRead {
	out := &allocationOwnershipRead{
		Control:         control,
		ProfileRate:     runtime.MemProfileRate,
		ProfileCapacity: allocationOwnershipCapacity,
	}
	out.Baseline.Selected, out.Retained.Selected = -1, -1
	if out.ProfileRate != 1 {
		out.Error = "ownership requires GODEBUG=memprofilerate=1 from helper startup"
		return out
	}
	for _, checkpoint := range []*allocationOwnershipCheckpoint{&out.Baseline, &out.Retained} {
		for i := range checkpoint.Samples {
			checkpoint.Samples[i].Profile = make([]runtime.MemProfileRecord, allocationOwnershipCapacity)
		}
	}
	var err error
	out.Calibration, err = measureHeldCalibrationWithOwnership(ctx, "measure", out)
	err = errors.Join(err, out.finish())
	if err != nil {
		out.Error = err.Error()
	}
	runtime.KeepAlive(out)
	return out
}

// MemProfile may lag two GC cycles. Adjacent MemStats reads bracket its capture;
// neither the profile nor the selected heap reading is an atomic snapshot of the other.
func captureAllocationOwnership(checkpoint *allocationOwnershipCheckpoint) (int64, runtime.MemStats, error) {
	low := int64(-1)
	var best runtime.MemStats
	for i := range checkpoint.Samples {
		sample := &checkpoint.Samples[i]
		runtime.GC()
		runtime.ReadMemStats(&sample.Memory)
		n, ok := runtime.MemProfile(sample.Profile, false)
		runtime.ReadMemStats(&sample.AfterProfile)
		sample.RequiredRecords, sample.Captured, sample.Complete = n, true, ok
		if !ok {
			sample.Profile = sample.Profile[:0]
			return low, best, fmt.Errorf("candidate %d profile needs %d records, preallocated capacity %d", i, n, allocationOwnershipCapacity)
		}
		sample.Profile = sample.Profile[:n]
		if low < 0 || int64(sample.Memory.HeapAlloc) < low {
			low = int64(sample.Memory.HeapAlloc)
			best = sample.Memory
			checkpoint.Selected = i
		}
	}
	return low, best, nil
}

func (out *allocationOwnershipRead) finish() error {
	var err error
	type siteKey struct {
		bytes int64
		pcs   [32]uintptr
	}
	sites := make(map[siteKey]*allocationOwnershipSite)
	for boundary, checkpoint := range []*allocationOwnershipCheckpoint{&out.Baseline, &out.Retained} {
		for i := range checkpoint.Samples {
			sample := &checkpoint.Samples[i]
			if !sample.Captured {
				sample.Profile = sample.Profile[:0]
				continue
			}
			for _, record := range sample.Profile {
				sample.LiveBytes += record.InUseBytes()
				sample.LiveObjects += record.InUseObjects()
				if i != checkpoint.Selected {
					continue
				}
				if record.AllocObjects <= 0 || record.AllocBytes%record.AllocObjects != 0 {
					err = errors.Join(err, fmt.Errorf("boundary %d candidate %d has invalid profile object sizing", boundary, i))
					continue
				}
				key := siteKey{bytes: record.AllocBytes / record.AllocObjects, pcs: record.Stack0}
				site := sites[key]
				if site == nil {
					site = &allocationOwnershipSite{ObjectBytes: key.bytes, PCs: key.pcs}
					sites[key] = site
				}
				if boundary == 0 {
					site.BaselineBytes += record.InUseBytes()
					site.BaselineObjects += record.InUseObjects()
				} else {
					site.RetainedBytes += record.InUseBytes()
					site.RetainedObjects += record.InUseObjects()
				}
			}
			sample.HeapMinusProfile = int64(sample.Memory.HeapAlloc) - sample.LiveBytes
		}
	}
	for _, site := range sites {
		site.DeltaBytes = site.RetainedBytes - site.BaselineBytes
		site.DeltaObjects = site.RetainedObjects - site.BaselineObjects
		if site.DeltaBytes == 0 && site.DeltaObjects == 0 {
			continue
		}
		n := 0
		for n < len(site.PCs) && site.PCs[n] != 0 {
			n++
		}
		if n == len(site.PCs) {
			err = errors.Join(err, errors.New("differential allocation stack reaches MemProfileRecord's 32-PC limit"))
		}
		if n != 0 {
			frames := runtime.CallersFrames(site.PCs[:n])
			for {
				frame, more := frames.Next()
				site.Frames = append(site.Frames, allocationOwnershipFrame{
					PC: frame.PC, Function: frame.Function, File: frame.File, Line: frame.Line,
				})
				if !more {
					break
				}
			}
		}
		out.Sites = append(out.Sites, *site)
	}
	sort.Slice(out.Sites, func(i, j int) bool {
		a, b := out.Sites[i], out.Sites[j]
		if a.ObjectBytes != b.ObjectBytes {
			return a.ObjectBytes < b.ObjectBytes
		}
		for k, pc := range a.PCs {
			if pc != b.PCs[k] {
				return pc < b.PCs[k]
			}
		}
		return false
	})
	if out.Baseline.Selected >= 0 && out.Retained.Selected >= 0 {
		before := &out.Baseline.Samples[out.Baseline.Selected]
		after := &out.Retained.Samples[out.Retained.Selected]
		out.HeapDelta = int64(after.Memory.HeapAlloc) - int64(before.Memory.HeapAlloc)
		out.ProfileDelta = after.LiveBytes - before.LiveBytes
		out.Unattributed = out.HeapDelta - out.ProfileDelta
	}
	return err
}

//go:noinline
func allocationOwnershipRetainedControl() []byte {
	return make([]byte, 65536)
}

// The transient comparison is independent of Store/Timer and retains no
// population snapshot. Sixteen real leader reads of each route's first record,
// the read a refresh scan's worker makes, overlap with their validated records,
// matching the measured refresh stage.
func measureNoHeldTransient(ctx context.Context, kv bus.KeyValue, read *calibrationRead) (int64, error) {
	type result struct {
		encoded, materialized uint64
		err                   error
	}
	ready := make(chan result, 2*held.RefreshReadsPerRoute)
	release := make(chan struct{})
	var workers sync.WaitGroup
	for _, route := range delivery.Routes() {
		for range held.RefreshReadsPerRoute {
			workers.Go(func() {
				err := held.ProofMaterialize(ctx, kv, route, func(encoded, materialized uint64) {
					ready <- result{encoded: encoded, materialized: materialized}
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
				if err != nil {
					ready <- result{err: err}
				}
			})
		}
	}
	var err error
	var encoded, materialized uint64
	for range 2 * held.RefreshReadsPerRoute {
		select {
		case r := <-ready:
			err = errors.Join(err, r.err)
			encoded, materialized = max(encoded, r.encoded), max(materialized, r.materialized)
		case <-ctx.Done():
			err = errors.Join(err, ctx.Err())
		}
	}
	empty := held.DeriveIndexMemory(nil, [2]int{}, false)
	transientPeak := postGCHeap()
	read.TransientBound = int64(empty.RefreshBound(encoded, materialized) - empty.UpperBound())
	close(release)
	workers.Wait()
	return transientPeak, err
}

// measureRefreshStage holds both routes' refresh pools full at stage. Each
// route's scan first reads its first message alone, before its workers start,
// so that read passes: its answer arms the route's wire hold in the wire stage,
// and it does not pause at "response" in that stage.
func measureRefreshStage(ctx context.Context, client *bus.Client, store *held.Store, stage string, abort bool) (refreshStageRead, error) {
	row := refreshStageRead{Stage: stage}
	var active, peak [2]atomic.Int64
	// A route's probe is 0 before its read, 1 while it is out and 2 once
	// answered.
	var probes [2]atomic.Int32
	var armMu sync.Mutex
	var armErr error
	release := make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	routeIndex := func(route delivery.Route) int {
		if route == delivery.Slack {
			return 1
		}
		return 0
	}
	restore := held.ProofReadHooks(store, func(ctx context.Context, route delivery.Route, point string, encoded uint64) {
		lane := routeIndex(route)
		answered := point == "response" || point == "done" && encoded == 0
		probe := point == "request" && probes[lane].CompareAndSwap(0, 1) || answered && probes[lane].CompareAndSwap(1, 2)
		if stage == "request" {
			switch {
			case point == "request":
				n := active[lane].Add(1)
				for previous := peak[lane].Load(); previous < n && !peak[lane].CompareAndSwap(previous, n); previous = peak[lane].Load() {
				}
			case answered:
				active[lane].Add(-1)
				if probe {
					_, err := proofRequest(ctx, client.Connection(), proofCommand{Operation: "refresh-hold", Route: string(route)})
					armMu.Lock()
					armErr = errors.Join(armErr, err)
					armMu.Unlock()
				}
			}
			return
		}
		if probe || point != stage {
			return
		}
		n := active[lane].Add(1)
		defer active[lane].Add(-1)
		for previous := peak[lane].Load(); previous < n && !peak[lane].CompareAndSwap(previous, n); previous = peak[lane].Load() {
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	defer restore()
	baseGoroutines := runtime.NumGoroutine()
	scanning := ctx
	var cancel context.CancelFunc
	if abort {
		scanning, cancel = context.WithCancel(ctx)
		defer cancel()
	}
	done := make(chan error, 1)
	go func() { done <- held.ProofRefresh(scanning, store) }()
	// A finite observation interval yields an explicit shortfall for a
	// serialized executor, not a timeout-only negative-control result.
	settle := time.NewTimer(2 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer settle.Stop()
	defer tick.Stop()
	var fullSince time.Time
observing:
	for {
		row.AddedGoroutines = max(row.AddedGoroutines, runtime.NumGoroutine()-baseGoroutines)
		a, b := peak[0].Load(), peak[1].Load()
		if a > 0 && b > 0 && (a > held.RefreshReadsPerRoute || b > held.RefreshReadsPerRoute || row.AddedGoroutines > 4*held.RefreshReadsPerRoute+16) {
			break
		}
		if a == held.RefreshReadsPerRoute && b == held.RefreshReadsPerRoute {
			if fullSince.IsZero() {
				fullSince = time.Now()
			} else if time.Since(fullSince) >= 50*time.Millisecond {
				break
			}
		}
		select {
		case <-settle.C:
			break observing
		case <-ctx.Done():
			break observing
		case <-tick.C:
		}
	}
	row.Heap = uint64(postGCHeap())
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	row.Stack = memory.StackInuse
	row.Peak = [2]int64{peak[0].Load(), peak[1].Load()}
	executors, children := refreshGoroutines()
	row.ExecutorGoroutines, row.RequestGoroutines = executors, children.total()
	var gateErr, scanErr error
	if stage == "request" {
		row.PendingReplies = uint64(active[0].Load() + active[1].Load())
		heldOnWire, err := proofRequest(ctx, client.Connection(), proofCommand{Operation: "refresh-held"})
		armMu.Lock()
		gateErr = errors.Join(err, armErr)
		armMu.Unlock()
		if heldOnWire.Count != 2 {
			gateErr = errors.Join(gateErr, fmt.Errorf("leader requests held on %d routes, want both", heldOnWire.Count))
		}
		if abort {
			cancel()
			scanErr = <-done
			row.ExecutorsAfterJoin, row.RequestChildrenAfterJoin = refreshGoroutines()
			if !errors.Is(scanErr, context.Canceled) {
				gateErr = errors.Join(gateErr, fmt.Errorf("wire-paused refresh did not cancel: %w", scanErr))
			}
			scanErr = nil
		}
		_, err = proofRequest(ctx, client.Connection(), proofCommand{Operation: "refresh-release"})
		gateErr = errors.Join(gateErr, err)
	}
	open()
	if !abort {
		scanErr = <-done
	} else {
		// The real connection's flush follows the released requests. Late
		// replies can outlive the refresh workers, so observe I/O children
		// separately before another failed scan can start.
		gateErr = errors.Join(gateErr, client.Connection().Flush())
		drain := time.NewTimer(2 * time.Second)
		defer drain.Stop()
	draining:
		for {
			_, children := refreshGoroutines()
			row.RequestChildrenAfterDrain = children.total()
			if row.RequestChildrenAfterDrain == 0 {
				break
			}
			select {
			case <-drain.C:
				gateErr = errors.Join(gateErr, fmt.Errorf("%d client request children remain after cancellation and late replies", row.RequestChildrenAfterDrain))
				break draining
			case <-tick.C:
			}
		}
	}
	return row, errors.Join(gateErr, scanErr)
}

// Runtime request children are not refresh executors: each outstanding leader request's
// connection watch (bus.connWatch.bound), the unsubscribe of an inbox no reply answered
// (bus.endReplies) and a bounded read of the connection's state (bus.readWithin) each run on a
// goroutine of the bus's own. A goroutine is counted under the closure it started in, its
// outermost frame outside the runtime, so a watcher's own bounded read and an executor waiting in
// a bounded read are no children. A scan's executors are its route goroutine and its pool's
// workers.
func refreshGoroutines() (executors int, children requestChildren) {
	stacks := make([]runtime.StackRecord, runtime.NumGoroutine()+16)
	n, ok := runtime.GoroutineProfile(stacks)
	for !ok {
		stacks = make([]runtime.StackRecord, n+16)
		n, ok = runtime.GoroutineProfile(stacks)
	}
	for _, stack := range stacks[:n] {
		frames := stack.Stack()
		executor := false
		entry := ""
		for i := len(frames) - 1; i >= 0; i-- {
			fn := runtime.FuncForPC(frames[i])
			if fn == nil {
				continue
			}
			name := fn.Name()
			executor = executor || strings.Contains(name, "held.(*Store).refreshRoute") || strings.Contains(name, "held.(*refreshScan)") || strings.Contains(name, "held.pool.")
			if entry == "" && !strings.HasPrefix(name, "runtime.") {
				entry = name
			}
		}
		if executor {
			executors++
		}
		switch {
		case strings.Contains(entry, "bus.endReplies."):
			children.Unsubscribes++
		case strings.Contains(entry, "bus.connWatch.bound."):
			children.Watchers++
		case strings.Contains(entry, "bus.readWithin["):
			children.Reads++
		}
	}
	return executors, children
}

func measureFailedScanChurn(ctx context.Context, client *bus.Client, store *held.Store, timer *held.Timer, read calibrationRead) (calibrationRead, error) {
	for round := 1; round <= 10; round++ {
		for i := range 1000 {
			answer, err := proofRequest(ctx, client.Connection(), proofCommand{Operation: "generate", Shape: "minimal", Round: round, Index: i})
			if err != nil {
				return read, err
			}
			r, err := decodeGeneratedHeldRecord(answer.Record)
			if err != nil {
				return read, err
			}
			written, err := store.Hold(ctx, r.Delivery, r.Reason)
			if err != nil || !written {
				return read, fmt.Errorf("round %d write %d: written=%t, %v", round, i, written, err)
			}
		}
		// First cancel both full pools with leader requests on the wire.
		// Joining refresh workers is not a join of bus.Bounded children;
		// measure their outstanding population and late-reply drain too.
		wire, err := measureRefreshStage(ctx, client, store, "request", true)
		if err != nil {
			return read, err
		}
		// The external lease holder removes 999 of THIS round's 1000 keys
		// while BOTH routes' workers have returned and decoded records,
		// then the real scan is cancelled. The remaining durable record proves
		// recovery after cache discard; it is removed too before the round's
		// zero-live measurement.
		scan, cancel := context.WithCancel(ctx)
		wantDecoded := 2 * min(held.RefreshReadsPerRoute, 500)
		var (
			inHook     atomic.Int64
			arrived    atomic.Int64
			allArrived = make(chan struct{})
			release    = make(chan struct{})
		)
		held.ProofAfterDecode(store, func(uint64, uint64) {
			inHook.Add(1)
			defer inHook.Add(-1)
			n := arrived.Add(1)
			if n == int64(wantDecoded) {
				close(allArrived)
			}
			if n <= int64(wantDecoded) {
				<-release
			}
		})
		refreshDone := make(chan error, 1)
		go func() { refreshDone <- held.ProofRefresh(scan, store) }()
		select {
		case <-allArrived:
		case err := <-refreshDone:
			close(release)
			cancel()
			held.ProofAfterDecode(store, nil)
			return read, fmt.Errorf("round %d: refresh ended before %d workers decoded (%d arrived): %w", round, wantDecoded, arrived.Load(), err)
		case <-ctx.Done():
			close(release)
			cancel()
			<-refreshDone
			held.ProofAfterDecode(store, nil)
			return read, ctx.Err()
		}
		answer, removalErr := proofRequest(ctx, client.Connection(), proofCommand{Operation: "remove", Shape: "minimal", Round: round, Count: 1000, KeepFirst: true})
		if removalErr == nil && answer.Count != 1 {
			removalErr = fmt.Errorf("partial removal found %d live records, want the one recovery record", answer.Count)
		}
		cancel()
		waitEarly := time.NewTimer(5 * time.Millisecond)
		select {
		case earlyErr := <-refreshDone:
			waitEarly.Stop()
			close(release)
			held.ProofAfterDecode(store, nil)
			return read, fmt.Errorf("round %d: failed refresh returned (%v) while %d decoded workers had not joined", round, earlyErr, inHook.Load())
		case <-waitEarly.C:
		}
		close(release)
		err = <-refreshDone
		cancel()
		held.ProofAfterDecode(store, nil)
		if remaining := inHook.Load(); remaining != 0 {
			return read, fmt.Errorf("round %d: %d workers remained active after failed refresh returned", round, remaining)
		}
		if removalErr != nil {
			return read, removalErr
		}
		if !errors.Is(err, context.Canceled) {
			return read, fmt.Errorf("round %d: scan did not abort after peer removal: %w", round, err)
		}
		if entries := held.ProofIndexEntries(store); entries != 0 {
			return read, fmt.Errorf("round %d: failed scan left %d entries after join and discard", round, entries)
		}
		if err := proveDurableRecovery(ctx, client, store, round); err != nil {
			return read, err
		}
		answer, err = proofRequest(ctx, client.Connection(), proofCommand{Operation: "remove", Shape: "minimal", Round: round, Count: 1})
		if err != nil {
			return read, err
		}
		live := answer.Count
		bound := held.IndexMemoryUpperBound(live + 1000)
		retained := postGCHeap() - read.Baseline
		read.Rounds = append(read.Rounds, churnRead{Live: live, Written: 1000, Entries: held.ProofIndexEntries(store), Failed: true, Recovered: true, Retained: retained, Bound: int64(bound), Wire: wire})
	}
	runtime.KeepAlive(store)
	runtime.KeepAlive(timer)
	return read, nil
}

func proveDurableRecovery(ctx context.Context, client *bus.Client, store *held.Store, round int) error {
	answer, err := proofRequest(ctx, client.Connection(), proofCommand{Operation: "generate", Shape: "minimal", Round: round, Index: 0})
	if err != nil {
		return err
	}
	r, err := decodeGeneratedHeldRecord(answer.Record)
	if err != nil {
		return err
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := held.ProofRefresh(cancelled, store); !errors.Is(err, context.Canceled) {
		return fmt.Errorf("pre-read cancellation: %v", err)
	}
	// No successful refresh is allowed to prune a stale-entry control between
	// rounds. These real leader-backed APIs recover the complete durable data.
	identity, err := delivery.NewIdentity(r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest)
	if err != nil {
		return err
	}
	if err := store.SetNextTry(ctx, identity, r.NextTry); err != nil {
		return err
	}
	records, err := store.List(ctx)
	if err != nil {
		return err
	}
	if len(records) != 1 || records[0].Reason != r.Reason || records[0].Tries != 0 || !reflect.DeepEqual(records[0].Delivery, r.Delivery) || !records[0].NextTry.Equal(r.NextTry) {
		return errors.New("discarding a failed scan lost durable retry fields")
	}
	return nil
}

func TestGeneratedHeldRecordsUseStructuralValidation(t *testing.T) {
	t.Parallel()
	for _, shape := range []string{"minimal", "inline", "object", "long-sender"} {
		r := generatedHeldRecord(shape, 0, 0)
		var data bytes.Buffer
		if err := gob.NewEncoder(&data).Encode(r); err != nil {
			t.Fatal(err)
		}
		got, err := decodeGeneratedHeldRecord(data.Bytes())
		if err != nil || !reflect.DeepEqual(got, r) {
			t.Fatalf("%s generated record refused or changed: %v", shape, err)
		}
	}
	r := generatedHeldRecord("minimal", 0, 1)
	r.Delivery.Attempt, r.Delivery.Received = "", time.Time{}
	var data bytes.Buffer
	if err := gob.NewEncoder(&data).Encode(r); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeGeneratedHeldRecord(data.Bytes()); err == nil {
		t.Fatal("generator reader accepted structurally incomplete held metadata")
	}
}

func decodeGeneratedHeldRecord(data []byte) (held.Record, error) {
	var r held.Record
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&r); err != nil {
		return r, err
	}
	identity, err := delivery.NewIdentity(r.Delivery.Route, r.Delivery.SenderID, r.Delivery.Digest)
	if err != nil {
		return r, err
	}
	return r, held.ProofCheckRecord(r, held.Key(identity))
}
