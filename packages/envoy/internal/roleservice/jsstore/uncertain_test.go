package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/rolelease"
)

func TestCanceledStagedBatchCannotCommitAfterAttemptEnds(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	attempt, cancel := context.WithCancel(t.Context())
	defer cancel()
	captured, err := NewBucket(attempt, conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	request := captured.connection.requests
	captured.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err == nil && msg.Header.Get("Nats-Batch-Sequence") == "1" {
			cancel()
		}
		return answer, err
	}
	_, err = captured.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil,
		rolelease.PutOp("a", []byte("late")), rolelease.PutOp("b", []byte("late"))))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled staged batch = %v", err)
	}
	listing, err := bucket.List(t.Context())
	if err != nil || len(listing.Entries) != 0 {
		t.Fatalf("canceled staged batch committed: %+v, %v", listing, err)
	}
}

func TestLostAtomicCommitAnswerKeepsAllActualRevisions(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	request := bucket.connection.requests
	lost := errors.New("commit reply was lost")
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err == nil && msg.Header.Get("Nats-Batch-Commit") == "1" {
			return nil, lost
		}
		return answer, err
	}
	_, err := bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil,
		rolelease.PutOp("a", []byte("one")), rolelease.PutOp("b", []byte("two"))))
	if !errors.Is(err, rolelease.ErrAnswerLost) || !errors.Is(err, lost) {
		t.Fatalf("commit answer = %v", err)
	}
	listing, err := bucket.List(t.Context())
	if err != nil || len(listing.Entries) != 2 || listing.Entries[0].Revision != 1 || listing.Entries[1].Revision != 2 {
		t.Fatalf("actual batch = %+v, %v", listing, err)
	}
}

func TestStablePagesRestartAfterTheClosingReadChanges(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.PutOp("lease.1.INFRA.a", []byte("a")), rolelease.PutOp("lease.1.INFRA.b", []byte("b")))
	request := bucket.connection.requests
	var pages []int
	changed := false
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err != nil || !strings.Contains(msg.Subject, ".STREAM.INFO.") {
			return answer, err
		}
		var req struct {
			Offset int `json:"offset"`
		}
		if err := json.Unmarshal(msg.Data, &req); err != nil {
			return nil, err
		}
		pages = append(pages, req.Offset)
		var page streamPage
		if err := json.Unmarshal(answer.Data, &page); err != nil {
			return nil, err
		}
		if req.Offset == 0 {
			delete(page.State.Subjects, bucket.subject("lease.1.INFRA.b"))
			page.Limit = 1
		} else if req.Offset == 2 && !changed {
			apply(t, bucket, rolelease.PutOp(rolelease.ProbeKey, nil))
			changed = true
			page.State.LastSeq = 3
		}
		answer.Data, err = json.Marshal(page)
		return answer, err
	}
	listing, err := bucket.List(t.Context(), "lease.1.>")
	if err != nil || len(listing.Entries) != 2 || listing.LastSequence != 3 || !slices.Equal(pages, []int{0, 1, 2, 0, 1, 2}) {
		t.Fatalf("stable page restart = %+v, %v, offsets %v", listing, err, pages)
	}
}

func TestListingStartsAgainWhenAListedKeyChangesAfterItsSequence(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.PutOp("lease.1.INFRA.a", []byte("a")), rolelease.PutOp("lease.1.INFRA.b", []byte("b")))
	request := bucket.connection.requests
	changed := false
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err != nil || changed || !strings.Contains(msg.Subject, ".STREAM.INFO.") {
			return answer, err
		}
		var req struct {
			Offset int `json:"offset"`
		}
		if err := json.Unmarshal(msg.Data, &req); err != nil {
			return nil, err
		}
		if req.Offset == 2 {
			changed = true
			apply(t, bucket, rolelease.PutOp("lease.1.INFRA.a", []byte("later")))
		}
		return answer, nil
	}
	listing, err := bucket.List(t.Context(), "lease.1.>")
	if err != nil || !changed || len(listing.Entries) != 2 {
		t.Fatalf("listing = %+v, %v, changed after its closing read %t", listing, err, changed)
	}
	for _, entry := range listing.Entries {
		if entry.Revision > listing.LastSequence {
			t.Fatalf("the listing through %d holds %s at revision %d, a version stored after it", listing.LastSequence, entry.Key, entry.Revision)
		}
	}
}

func scriptedDirect(t *testing.T, bucket *Bucket, conn *nats.Conn, answer func(call int, requested []string) (omit bool, upTo, pending uint64, broken bool)) {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), bucket.stream)
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := stream.GetMsg(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	value, err := stream.GetMsg(t.Context(), 2)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	config.AllowDirect = false
	if _, err := js.UpdateStream(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	sub, err := conn.Subscribe("$JS.API.DIRECT.GET."+bucket.stream, func(msg *nats.Msg) {
		var req struct {
			Multi []string `json:"multi_last"`
		}
		if err := json.Unmarshal(msg.Data, &req); err != nil {
			t.Error(err)
			return
		}
		omit, upTo, pending, broken := answer(int(calls.Add(1)), req.Multi)
		var previous uint64
		for _, stored := range []*jetstream.RawStreamMsg{stamp, value} {
			if !slices.Contains(req.Multi, stored.Subject) || (omit && stored.Sequence == 2) {
				continue
			}
			headers := nats.Header{}
			headers.Set("Nats-Stream", bucket.stream)
			headers.Set("Nats-Subject", stored.Subject)
			headers.Set("Nats-Sequence", strconv.FormatUint(stored.Sequence, 10))
			headers.Set("Nats-Num-Pending", "0")
			headers.Set("Nats-Last-Sequence", strconv.FormatUint(previous, 10))
			if broken {
				headers.Set("Nats-Last-Sequence", "999")
			}
			if err := conn.PublishMsg(&nats.Msg{Subject: msg.Reply, Header: headers, Data: stored.Data}); err != nil {
				t.Error(err)
				return
			}
			previous = stored.Sequence
		}
		headers := nats.Header{"Status": {"204"}, "Description": {"EOB"}}
		headers.Set("Nats-Last-Sequence", strconv.FormatUint(previous, 10))
		headers.Set("Nats-Num-Pending", strconv.FormatUint(pending, 10))
		headers.Set("Nats-UpTo-Sequence", strconv.FormatUint(upTo, 10))
		if err := conn.PublishMsg(&nats.Msg{Subject: msg.Reply, Header: headers}); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func TestMissingListedKeyIsRetriedWithStampBeforeCopying(t *testing.T) {
	t.Parallel()
	bucket, conn := testBucket(t)
	apply(t, bucket, rolelease.PutOp(rolelease.StampKey, []byte("stamp")), rolelease.PutOp("lease.1.INFRA.a", []byte("value")), rolelease.PutOp(rolelease.ProbeKey, nil))
	scriptedDirect(t, bucket, conn, func(call int, requested []string) (bool, uint64, uint64, bool) {
		if len(requested) != 2 || !slices.Contains(requested, bucket.subject(rolelease.StampKey)) {
			t.Errorf("missing-key retry omitted stamp: %v", requested)
		}
		return call == 1, 3, 0, false
	})
	listing, err := bucket.List(t.Context(), "lease.1.>")
	if err != nil || len(listing.Entries) != 1 || listing.Entries[0].Revision != 2 || listing.Entries[0].UpTo != 3 {
		t.Fatalf("missing listed key = %+v, %v", listing, err)
	}
}

func TestListingRefusesBelowFencePendingAndBrokenChain(t *testing.T) {
	for _, row := range []struct {
		name          string
		upTo, pending uint64
		broken        bool
	}{
		{"below fence", 2, 0, false}, {"pending", 3, 1, false}, {"broken chain", 3, 0, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bucket, conn := testBucket(t)
			apply(t, bucket, rolelease.PutOp(rolelease.StampKey, []byte("stamp")), rolelease.PutOp("lease.1.INFRA.a", []byte("value")), rolelease.PutOp(rolelease.ProbeKey, nil))
			scriptedDirect(t, bucket, conn, func(int, []string) (bool, uint64, uint64, bool) { return false, row.upTo, row.pending, row.broken })
			listing, err := bucket.List(t.Context(), "lease.1.>")
			if err == nil || len(listing.Entries) != 0 {
				t.Fatalf("%s accepted partial/uncertain listing: %+v, %v", row.name, listing, err)
			}
		})
	}
}

func TestMalformedWriteDoesNotReachAStream(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	_, err := bucket.Apply(t.Context(), rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.PutOp("lease.*.a", nil)))
	if err == nil {
		t.Fatal("wildcard key was accepted")
	}
	listing, err := bucket.List(t.Context())
	if err != nil || len(listing.Entries) != 0 {
		t.Fatal(fmt.Sprintf("invalid write changed stream: %+v, %v", listing, err))
	}
}
