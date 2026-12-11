//go:build intake_memory_proof && unix

package held

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/testnats"
)

func indexedEmptySlackDigest(dst *[64]byte, idx uint64) {
	const hexDigits = "0123456789abcdef"
	for j := range 64 {
		dst[j] = '0'
	}
	// Place idx inside the first 28 lowercase-hex characters (bytes 12..27) so
	// the empty-sender Slack token "body" + digest[:28] is distinct for every
	// uint64 idx.
	v := idx
	for pos := 27; pos >= 12 && v > 0; pos-- {
		dst[pos] = hexDigits[v&0xf]
		v >>= 4
	}
}

func emptySlackKeyFromDigest(digest []byte) string {
	var buf [len("slack.body") + 28]byte
	copy(buf[:], "slack.body")
	copy(buf[len("slack.body"):], digest[:28])
	return string(buf[:])
}

func isMaxBytesErr(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *nats.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == 10077 && strings.Contains(apiErr.Description, "maximum bytes exceeded") {
		return true
	}
	return strings.Contains(err.Error(), "maximum bytes exceeded")
}

// TestSmallestAcceptedRecordBucketFill fills a real 2,500 MiB FileStorage
// envoy_intake_held bucket with distinct 166-byte smallest accepted records
// until nats-server refuses further writes with ErrMaxBytes, confirming the
// exact stored population stays at or below MaximumHeldPopulation(2500<<20).
// Builds-Job only; do not run on small pods.
func TestSmallestAcceptedRecordBucketFill(t *testing.T) {
	const (
		bucketBytes      = stores.HeldBytes // 2500 << 20 = 2,621,440,000 B
		maxPubInFlight   = 4096
		pipelineWindow   = 2048
		maxFileStore     = 8 << 30
		maxMemoryStore   = 64 << 20
		heldStreamName   = "KV_" + bus.IntakeHeldBucket
		subjectPrefix    = "$KV." + bus.IntakeHeldBucket + "."
		maxBytesSafetyOp = 10_000
	)
	encInline, encObject := MinimumEncodedRecordBytes()
	storedInline, storedObject := MinimumStoredRecordBytes()
	maxPop := MaximumHeldPopulation(bucketBytes)

	cfg := fmt.Sprintf("jetstream {\n  max_file_store: %d\n  max_memory_store: %d\n}\n", maxFileStore, maxMemoryStore)
	_, uri := testnats.StartConfig(t, cfg, []string{"-js"}, true)

	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t), nats.PublishAsyncMaxPending(maxPubInFlight))
	if err != nil {
		t.Fatal(err)
	}

	// nats-server v2.15.1 enforces StreamConfig.MaxBytes and accounts
	// StreamState.Bytes per stream store identically regardless of Replicas
	// (server/filestore.go:fileStoreMsgSizeRaw and server/stream.go store
	// limits are per-replica logical stream state).
	kv := testnats.CreateKeyValueOn(t, conn, &nats.KeyValueConfig{
		Bucket:       bus.IntakeHeldBucket,
		History:      1,
		Storage:      nats.FileStorage,
		Replicas:     1,
		MaxBytes:     bucketBytes,
		MaxValueSize: stores.LargestMessage,
	})

	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	client, err := bus.Connect([]string{uri},
		bus.WithName("held-bucket-fill-proof"),
		bus.WithStreamMessageReads(),
		bus.WithBucketReadTimeout(2*time.Minute),
		bus.WithLogger(logger),
		bus.WithEnvironment(func(string) (string, bool) { return "", false }),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)

	ctx := testnats.Context(t)
	busKV, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.IntakeHeldBucket)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(busKV, nil, WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}

	// Build the 166-byte smallest accepted empty-sender Slack inline witness
	// template and verify it passes real held.Store.read (GetFromLeader +
	// decodeRecord) before starting the full bucket fill.
	var digest0 [64]byte
	indexedEmptySlackDigest(&digest0, 0)
	record0 := Record{
		Delivery: delivery.Delivery{
			Route:    delivery.Slack,
			Attempt:  "a",
			Received: time.Date(1, 1, 1, 0, 0, 0, 1, time.UTC),
			Digest:   string(digest0[:]),
		},
	}
	template := minimalHeldGobWitness(t, record0)
	if uint64(len(template)) != encInline || len(template) != 166 {
		t.Fatalf("witness template length = %d, want %d (166)", len(template), encInline)
	}
	digestOffset := len(template) - len(digest0)
	if !bytes.Equal(template[digestOffset:], digest0[:]) {
		t.Fatalf("expected 64-byte digest at final 64 bytes of template")
	}

	key0 := emptySlackKeyFromDigest(digest0[:])
	if len(subjectPrefix+key0) != 60 {
		t.Fatalf("subject %q length = %d, want 60", subjectPrefix+key0, len(subjectPrefix+key0))
	}
	if _, err := kv.Put(key0, template); err != nil {
		t.Fatalf("put initial witness %q: %v", key0, err)
	}
	stored0, err := store.read(ctx, key0)
	if err != nil {
		t.Fatalf("held.Store.read rejected initial 166-byte witness: %v", err)
	}
	if stored0.Delivery.Route != delivery.Slack || stored0.Delivery.SenderID != "" || stored0.Delivery.Digest != string(digest0[:]) {
		t.Fatalf("initial witness decoded unexpectedly: %+v", stored0.Delivery)
	}
	info0, err := js.StreamInfo(heldStreamName)
	if err != nil {
		t.Fatal(err)
	}
	if info0.State.Msgs != 1 || info0.State.Bytes != storedInline {
		t.Fatalf("after initial witness: msgs=%d bytes=%d, want msgs=1 bytes=%d", info0.State.Msgs, info0.State.Bytes, storedInline)
	}

	// Stream distinct 166-byte empty-sender Slack inline records with a fixed
	// pool of 2,048 buffers (bounded below MaxPubAcksInFlight=4096) and scalar
	// counters only.
	type pendingFill struct {
		paf nats.PubAckFuture
		buf []byte
	}
	freeBufs := make(chan []byte, pipelineWindow)
	for range pipelineWindow {
		buf := make([]byte, len(template))
		copy(buf, template)
		freeBufs <- buf
	}
	pending := make(chan pendingFill, pipelineWindow)

	var (
		acknowledgedMsgs  uint64 = 1
		acknowledgedBytes uint64 = storedInline
		maxBytesRefusals  uint64
		hitMaxBytes       atomic.Bool
		errMu             sync.Mutex
		unexpectedErr     error
		firstMaxBytesErr  string
	)
	recordUnexpected := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		if unexpectedErr == nil {
			unexpectedErr = err
		}
		errMu.Unlock()
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for item := range pending {
			select {
			case <-item.paf.Ok():
				acknowledgedMsgs++
				acknowledgedBytes += storedInline
			case err := <-item.paf.Err():
				if isMaxBytesErr(err) {
					if hitMaxBytes.CompareAndSwap(false, true) {
						errMu.Lock()
						firstMaxBytesErr = err.Error()
						errMu.Unlock()
					}
					maxBytesRefusals++
				} else {
					recordUnexpected(err)
				}
			}
			freeBufs <- item.buf
		}
	}()

	fillStart := time.Now()
	maxAttempts := maxPop + maxBytesSafetyOp
	var nextIdx uint64 = 1
	for nextIdx <= maxAttempts {
		if hitMaxBytes.Load() {
			break
		}
		errMu.Lock()
		failed := unexpectedErr != nil
		errMu.Unlock()
		if failed {
			break
		}
		buf := <-freeBufs
		var dig [64]byte
		indexedEmptySlackDigest(&dig, nextIdx)
		copy(buf[digestOffset:], dig[:])
		subj := subjectPrefix + emptySlackKeyFromDigest(dig[:])
		paf, pubErr := js.PublishAsync(subj, buf, nats.StallWait(30*time.Second))
		if pubErr != nil {
			freeBufs <- buf
			recordUnexpected(fmt.Errorf("PublishAsync idx=%d: %w", nextIdx, pubErr))
			break
		}
		pending <- pendingFill{paf: paf, buf: buf}
		nextIdx++
	}
	close(pending)
	wg.Wait()
	fillDuration := time.Since(fillStart)

	if unexpectedErr != nil {
		t.Fatalf("unexpected async publish failure during bucket fill: %v", unexpectedErr)
	}
	if !hitMaxBytes.Load() {
		t.Fatalf("fill did not hit ErrMaxBytes after %d published messages (maxPop=%d)", nextIdx-1, maxPop)
	}

	// Confirm one synchronous Put fails with ErrMaxBytes / maximum bytes exceeded.
	var extraDigest [64]byte
	indexedEmptySlackDigest(&extraDigest, nextIdx+1)
	extraPayload := make([]byte, len(template))
	copy(extraPayload, template)
	copy(extraPayload[digestOffset:], extraDigest[:])
	extraKey := emptySlackKeyFromDigest(extraDigest[:])
	_, syncErr := kv.Put(extraKey, extraPayload)
	if !isMaxBytesErr(syncErr) || !stores.Full(syncErr) {
		t.Fatalf("synchronous Put at full bucket returned %v, want ErrMaxBytes / stores.Full", syncErr)
	}

	info, err := js.StreamInfo(heldStreamName)
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.MaxBytes != bucketBytes {
		t.Fatalf("StreamInfo.Config.MaxBytes = %d, want %d", info.Config.MaxBytes, bucketBytes)
	}
	if info.State.Bytes != acknowledgedBytes {
		t.Fatalf("StreamInfo.State.Bytes = %d, want acknowledgedBytes = %d", info.State.Bytes, acknowledgedBytes)
	}
	if info.State.Msgs != acknowledgedMsgs {
		t.Fatalf("StreamInfo.State.Msgs = %d, want acknowledgedMsgs = %d", info.State.Msgs, acknowledgedMsgs)
	}
	if info.State.Bytes > uint64(info.Config.MaxBytes) || uint64(info.Config.MaxBytes) >= info.State.Bytes+storedInline {
		t.Fatalf("bucket saturation invariant violated: State.Bytes=%d MaxBytes=%d storedInline=%d (want State.Bytes <= MaxBytes < State.Bytes+%d)",
			info.State.Bytes, info.Config.MaxBytes, storedInline, storedInline)
	}
	if info.State.Msgs > maxPop {
		t.Fatalf("State.Msgs = %d exceeds derived MaximumHeldPopulation(%d) = %d", info.State.Msgs, bucketBytes, maxPop)
	}

	// Cross-check exact stored key count with VisitStoredKeys using a scalar counter.
	visitStart := time.Now()
	var visitedKeys uint64
	if err := busKV.VisitStoredKeys(ctx, "slack.>", info.State.LastSeq, func(string) error {
		visitedKeys++
		return nil
	}); err != nil {
		t.Fatalf("VisitStoredKeys: %v", err)
	}
	visitDuration := time.Since(visitStart)
	if visitedKeys != info.State.Msgs {
		t.Fatalf("VisitStoredKeys counted %d keys, want State.Msgs = %d", visitedKeys, info.State.Msgs)
	}

	// Spot-check last stored record through real held.Store.read.
	var lastDigest [64]byte
	indexedEmptySlackDigest(&lastDigest, info.State.Msgs-1)
	lastKey := emptySlackKeyFromDigest(lastDigest[:])
	if _, err := store.read(ctx, lastKey); err != nil {
		t.Fatalf("held.Store.read failed on last stored record %q: %v", lastKey, err)
	}

	report := struct {
		Bucket                   string  `json:"bucket"`
		ConfigMaxBytes           int64   `json:"config_max_bytes"`
		EncodedInlineFloorBytes  uint64  `json:"encoded_inline_floor_bytes"`
		EncodedObjectFloorBytes  uint64  `json:"encoded_object_floor_bytes"`
		StoredInlineFloorBytes   uint64  `json:"stored_inline_floor_bytes"`
		StoredObjectFloorBytes   uint64  `json:"stored_object_floor_bytes"`
		DerivedMaximumPopulation uint64  `json:"derived_maximum_population"`
		AcknowledgedMsgs         uint64  `json:"acknowledged_msgs"`
		AcknowledgedBytes        uint64  `json:"acknowledged_bytes"`
		StreamStateMsgs          uint64  `json:"stream_state_msgs"`
		StreamStateBytes         uint64  `json:"stream_state_bytes"`
		VisitedStoredKeys        uint64  `json:"visited_stored_keys"`
		RemainingBytes           int64   `json:"remaining_bytes"`
		AsyncMaxBytesRefusals    uint64  `json:"async_max_bytes_refusals"`
		FirstMaxBytesError       string  `json:"first_max_bytes_error"`
		SyncPutError             string  `json:"sync_put_error"`
		FillDurationSeconds      float64 `json:"fill_duration_seconds"`
		VisitDurationSeconds     float64 `json:"visit_duration_seconds"`
	}{
		Bucket:                   bus.IntakeHeldBucket,
		ConfigMaxBytes:           info.Config.MaxBytes,
		EncodedInlineFloorBytes:  encInline,
		EncodedObjectFloorBytes:  encObject,
		StoredInlineFloorBytes:   storedInline,
		StoredObjectFloorBytes:   storedObject,
		DerivedMaximumPopulation: maxPop,
		AcknowledgedMsgs:         acknowledgedMsgs,
		AcknowledgedBytes:        acknowledgedBytes,
		StreamStateMsgs:          info.State.Msgs,
		StreamStateBytes:         info.State.Bytes,
		VisitedStoredKeys:        visitedKeys,
		RemainingBytes:           info.Config.MaxBytes - int64(info.State.Bytes),
		AsyncMaxBytesRefusals:    maxBytesRefusals,
		FirstMaxBytesError:       firstMaxBytesErr,
		SyncPutError:             syncErr.Error(),
		FillDurationSeconds:      fillDuration.Seconds(),
		VisitDurationSeconds:     visitDuration.Seconds(),
	}
	encodedReport, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("bucket fill proof report: %s", encodedReport)
}
