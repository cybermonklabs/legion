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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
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
	Operation, Shape    string
	Count, Round, Index int
	KeepFirst           bool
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
}

type calibrationRead struct {
	Shape                                                              string
	Count, PID, ServerPID, Decodes                                     int
	Baseline, Retained, Derived, Peak, RefreshBound                    int64
	TransientBaseline, TransientBound, IndexPeak, IndexPeakBound       int64
	RefreshExcess, TransientExcess, IndexExcess                        int64
	MinimumInline, MinimumObject, MaximumPopulation, MaximumIndexBound uint64
	Terms                                                              []held.MemoryTerm
	Rounds                                                             []churnRead
}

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
	if err := serveHeldCalibration(t, conn); err != nil {
		t.Fatal(err)
	}
	return &heldServer{URL: url, PID: os.Getpid(), conn: conn}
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
	default:
		return fmt.Errorf("unknown role %q", role)
	}
}

// Only this process starts NATS or generates data. The component receives one
// record at a time; no corpus or payload collection lives beside its index.
func serveHeldCalibration(t *testing.T, conn *nats.Conn) error {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		return err
	}
	kv := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.IntakeHeldBucket, Storage: nats.FileStorage, History: 1, MaxBytes: 2500 << 20})
	state := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{Bucket: bus.IntakeStateBucket, Storage: nats.FileStorage, History: 1})
	peer, err := lease.New(lease.Config{State: state, Name: held.LeaseName, Holder: "external-peer", Term: held.LeaseTerm})
	if err != nil {
		return err
	}
	objectsMade := false
	_, err = conn.Subscribe(proofControlSubject, func(msg *nats.Msg) {
		var command proofCommand
		answer := proofAnswer{ServerPID: os.Getpid()}
		operation := func() error {
			if err := json.Unmarshal(msg.Data, &command); err != nil {
				return err
			}
			switch command.Operation {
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

func postGCHeap() int64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

func measureHeldCalibration(ctx context.Context, role string) (calibrationRead, error) {
	count, err := strconv.Atoi(os.Getenv("ENVOY_HELD_TEST_COUNT"))
	if err != nil {
		return calibrationRead{}, err
	}
	read := calibrationRead{Shape: os.Getenv("ENVOY_HELD_TEST_SHAPE"), Count: count, PID: os.Getpid()}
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
	l, err := lease.New(lease.Config{State: state.Legacy(), Name: held.LeaseName, Holder: "calibration", Term: held.LeaseTerm, Clock: clk})
	if err != nil {
		return read, err
	}
	registry := metrics.New()
	read.MinimumInline, read.MinimumObject = held.MinimumEncodedRecordBytes()
	read.MaximumPopulation = held.MaximumHeldPopulation(2500 << 20)
	read.MaximumIndexBound = held.IndexMemoryUpperBound(int(read.MaximumPopulation))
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
	read.Baseline = postGCHeap()
	if role == "measure" {
		// Only a scalar maximum survives. No record/key/index collection is
		// hidden outside the aggregate measurement.
		empty := held.DeriveIndexMemory(nil, [2]int{}, false)
		if err := held.ProofWarm(ctx, kv, func(encoded, materialized uint64) {
			live := postGCHeap() - read.Baseline
			bound := int64(empty.RefreshBound(count, encoded, materialized) - empty.Retained())
			read.TransientBaseline = max(read.TransientBaseline, live)
			read.TransientBound = max(read.TransientBound, bound)
			read.TransientExcess = max(read.TransientExcess, live-bound)
		}); err != nil {
			return read, err
		}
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
	stopped := make(chan struct{})
	var timerErr error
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
	// Every decode of the measured refresh overlaps the existing ONE index.
	var decodeMu sync.Mutex
	held.ProofAfterDecode(store, func(encoded, materialized uint64) {
		decodeMu.Lock()
		defer decodeMu.Unlock()
		layout := held.ProofLayout(store, timer)
		live := postGCHeap() - read.Baseline
		bound := int64(layout.RefreshBound(count, encoded, materialized))
		indexLive := live - read.TransientBaseline
		indexBound := int64(layout.Retained() + layout.Growth)
		read.Peak = max(read.Peak, live)
		read.RefreshBound = max(read.RefreshBound, bound)
		read.RefreshExcess = max(read.RefreshExcess, live-bound)
		read.IndexPeak = max(read.IndexPeak, indexLive)
		read.IndexPeakBound = max(read.IndexPeakBound, indexBound)
		read.IndexExcess = max(read.IndexExcess, indexLive-indexBound)
		read.Decodes++
	})
	if err := held.ProofRefresh(ctx, store); err != nil {
		return read, err
	}
	held.ProofAfterDecode(store, nil)
	layout := held.ProofLayout(store, timer)
	read.Terms = layout.Terms
	read.Derived = int64(layout.Retained())
	if err := client.Connection().Flush(); err != nil {
		return read, err
	}
	read.Retained = postGCHeap() - read.Baseline
	runtime.KeepAlive(store)
	runtime.KeepAlive(timer)
	runtime.KeepAlive(registry)
	return read, nil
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
		// The external lease holder removes 999 of THIS round's 1000 keys
		// while RefreshReadsPerRoute workers have returned and decoded records,
		// then the real scan is cancelled. The remaining durable record proves
		// recovery after cache discard; it is removed too before the round's
		// zero-live measurement.
		scan, cancel := context.WithCancel(ctx)
		wantDecoded := min(held.RefreshReadsPerRoute, 500)
		var (
			inHook     atomic.Int64
			arrived    atomic.Int64
			allArrived = make(chan struct{})
			release    = make(chan struct{})
			removeOnce sync.Once
			removalErr error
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
		removeOnce.Do(func() {
			answer, err := proofRequest(ctx, client.Connection(), proofCommand{Operation: "remove", Shape: "minimal", Round: round, Count: 1000, KeepFirst: true})
			removalErr = err
			if err == nil && answer.Count != 1 {
				removalErr = fmt.Errorf("partial removal found %d live records, want the one recovery record", answer.Count)
			}
			cancel()
		})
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
		err := <-refreshDone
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
		answer, err := proofRequest(ctx, client.Connection(), proofCommand{Operation: "remove", Shape: "minimal", Round: round, Count: 1})
		if err != nil {
			return read, err
		}
		live := answer.Count
		bound := held.IndexMemoryUpperBound(live + 1000)
		retained := postGCHeap() - read.Baseline
		read.Rounds = append(read.Rounds, churnRead{Live: live, Written: 1000, Entries: held.ProofIndexEntries(store), Failed: true, Recovered: true, Retained: retained, Bound: int64(bound)})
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
