package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/rolelease"
)

const silenceKey = "lease.1.INFRA.reviewer"

type silenceRig struct {
	bucket  *Bucket
	mailbox *Mailbox
	js      jetstream.JetStream
}

func newSilenceRig(t *testing.T) silenceRig {
	t.Helper()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.PutOp(rolelease.StampKey, []byte("stamp")), rolelease.PutOp(silenceKey, []byte("value")))
	mailbox, js, _ := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "copy")
	return silenceRig{bucket: bucket, mailbox: mailbox, js: js}
}

func (r silenceRig) withhold(prefix string, silent func(call int32) bool) *atomic.Int32 {
	calls := new(atomic.Int32)
	for _, c := range []*connection{r.bucket.connection, r.mailbox.connection} {
		request := c.requests
		c.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
			answer, err := request(ctx, msg)
			if strings.HasPrefix(msg.Subject, prefix) && silent(calls.Add(1)) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return answer, err
		}
	}
	return calls
}

func (r silenceRig) withholdDirect(t *testing.T, silent func(call int32) bool) *atomic.Int32 {
	t.Helper()
	conn := r.bucket.connection.conn
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), r.bucket.stream)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	allow := func(direct bool) error {
		config.AllowDirect = direct
		_, err := js.UpdateStream(t.Context(), config)
		return err
	}
	if err := allow(false); err != nil {
		t.Fatal(err)
	}
	calls := new(atomic.Int32)
	sub, err := conn.Subscribe("$JS.API.DIRECT.GET."+r.bucket.stream, func(msg *nats.Msg) {
		if call := calls.Add(1); call == 1 && !silent(call+1) {
			if err := allow(true); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return calls
}

var silenceReads = []struct {
	name   string
	prefix string
	read   func(ctx context.Context, r silenceRig) (found bool, err error)
}{
	{"mailbox info", "$JS.API.STREAM.INFO.", func(ctx context.Context, r silenceRig) (bool, error) {
		info, err := r.mailbox.Info(ctx)
		return info.LastSequence == 1, err
	}},
	{"mailbox get", "$JS.API.STREAM.MSG.GET.", func(ctx context.Context, r silenceRig) (bool, error) {
		copy, err := r.mailbox.Get(ctx, 1)
		return copy.Sequence == 1, err
	}},
	{"mailbox last", "$JS.API.STREAM.MSG.GET.", func(ctx context.Context, r silenceRig) (bool, error) {
		copy, err := r.mailbox.Last(ctx, historySubject)
		return copy.Sequence == 1, err
	}},
	{"mailbox copies", "$JS.API.STREAM.MSG.GET.", func(ctx context.Context, r silenceRig) (bool, error) {
		copies, err := r.mailbox.Copies(ctx, historySubject, 0, 10)
		return len(copies) == 1, err
	}},
	{"mailbox history", "$JS.API.STREAM.INFO.", func(ctx context.Context, r silenceRig) (bool, error) {
		history, err := r.mailbox.History(ctx, historySubject)
		return len(history.Copies) == 1, err
	}},
	{"mailbox range", "$JS.API.STREAM.INFO.", func(ctx context.Context, r silenceRig) (bool, error) {
		read, err := r.mailbox.Range(ctx, 1)
		return len(read.Copies) == 1, err
	}},
	{"bucket leader get", "$JS.API.STREAM.MSG.GET.", func(ctx context.Context, r silenceRig) (bool, error) {
		entry, err := r.bucket.GetFromLeader(ctx, silenceKey)
		return string(entry.Value) == "value", err
	}},
	{"bucket absence", "$JS.API.STREAM.INFO.", func(ctx context.Context, r silenceRig) (bool, error) {
		return r.bucket.Absent(ctx, "lease.1.INFRA.nobody")
	}},
	{"bucket listing", "$JS.API.STREAM.INFO.", func(ctx context.Context, r silenceRig) (bool, error) {
		listing, err := r.bucket.List(ctx, "lease.1.>")
		return len(listing.Entries) == 1, err
	}},
	{"bucket get", "", func(ctx context.Context, r silenceRig) (bool, error) {
		entry, err := r.bucket.Get(ctx, silenceKey)
		return string(entry.Value) == "value", err
	}},
}

func TestReadsAskASilentServerAgain(t *testing.T) {
	first, every := func(call int32) bool { return call == 1 }, func(int32) bool { return true }
	for _, row := range silenceReads {
		for _, mode := range []struct {
			name   string
			bound  time.Duration
			silent func(int32) bool
			least  time.Duration
		}{
			{"one silent try", 10 * time.Second, first, rolelease.ReadTryLimit},
			{"one silent try within a second", time.Second, first, readTryFloor},
			{"silent for a second", time.Second, every, 0},
		} {
			t.Run(row.name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				r := newSilenceRig(t)
				var calls *atomic.Int32
				if row.prefix == "" {
					calls = r.withholdDirect(t, mode.silent)
				} else {
					calls = r.withhold(row.prefix, mode.silent)
				}
				ctx, cancel := context.WithTimeout(t.Context(), mode.bound)
				defer cancel()
				began := time.Now()
				found, err := row.read(ctx, r)
				took := time.Since(began)
				if mode.least > 0 {
					if err != nil || !found || took < mode.least || ctx.Err() != nil {
						t.Fatalf("a read with one silent try = found %t, %v after %s", found, err, took)
					}
					return
				}
				if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, rolelease.ErrNotFound) || found || calls.Load() != 2 {
					t.Fatalf("a read with no answer = found %t, %v after %d tries", found, err, calls.Load())
				}
			})
		}
	}
}

func TestWritesAreSentOnceWhenTheirAnswerIsHeldBack(t *testing.T) {
	for _, row := range []struct {
		name   string
		prefix string
		write  func(ctx context.Context, r silenceRig) error
		last   [2]uint64
	}{
		{"batch", "$KV." + rolelease.LeaseBucket + ".b", func(ctx context.Context, r silenceRig) error {
			_, err := r.bucket.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.PutOp("a", []byte("one")), rolelease.PutOp("b", []byte("two"))))
			return err
		}, [2]uint64{4, 1}},
		{"roles fence", "$KV." + rolelease.LeaseBucket + ".", func(ctx context.Context, r silenceRig) error {
			_, err := r.bucket.PutRolesFence(ctx)
			return err
		}, [2]uint64{3, 1}},
		{"publication", historySubject, func(ctx context.Context, r silenceRig) error {
			_, err := r.mailbox.Publish(ctx, rolelease.NewPublish(rolelease.WriteExpiryMarker, historySubject, "", nil, []byte("marker")))
			return err
		}, [2]uint64{2, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newSilenceRig(t)
			calls := r.withhold(row.prefix, func(int32) bool { return true })
			ctx, cancel := context.WithTimeout(t.Context(), 2*rolelease.ReadTryLimit+rolelease.ReadTryLimit/2)
			defer cancel()
			if err := row.write(ctx, r); !errors.Is(err, rolelease.ErrAnswerLost) {
				t.Fatalf("a write with no answer = %v", err)
			}
			bucket, err := r.bucket.Info(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			mailbox, err := r.mailbox.Info(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if last := [2]uint64{bucket.LastSequence, mailbox.LastSequence}; last != row.last || calls.Load() != 1 {
				t.Fatalf("the write was sent %d times, and the streams end at %v, want %v", calls.Load(), last, row.last)
			}
		})
	}
}

func TestCopiesRefuseAnEndBeforeAStoredCopy(t *testing.T) {
	t.Parallel()
	mailbox, js, _ := testHistoryMailbox(t)
	storeHistoryCopy(t, js, historySubject, "first")
	storeHistoryCopy(t, js, historySubject, "second")
	request := mailbox.connection.requests
	mailbox.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if strings.Contains(string(msg.Data), `"seq":2,"next_by_subj"`) {
			return &nats.Msg{Data: []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)}, nil
		}
		return request(ctx, msg)
	}
	if copies, err := mailbox.Copies(t.Context(), historySubject, 0, 10); copies != nil || !errors.Is(err, rolelease.ErrUnreadableSubject) {
		t.Fatalf("copies that end before a stored one = %d copies, %v", len(copies), err)
	}
}

type scanCreate struct {
	name  string
	start uint64
}

func watchScans(t *testing.T, bucket *Bucket, change func(call int, body map[string]any) map[string]any, answered func(ctx context.Context, call int) error) *[]scanCreate {
	t.Helper()
	var creates []scanCreate
	request := bucket.connection.requests
	bucket.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		if !strings.HasPrefix(msg.Subject, "$JS.API.CONSUMER.CREATE.") {
			return request(ctx, msg)
		}
		var body map[string]any
		if err := json.Unmarshal(msg.Data, &body); err != nil {
			return nil, err
		}
		config := body["config"].(map[string]any)
		creates = append(creates, scanCreate{name: config["name"].(string), start: uint64(config["opt_start_seq"].(float64))})
		data, err := json.Marshal(change(len(creates), body))
		if err != nil {
			return nil, err
		}
		answer, err := request(ctx, &nats.Msg{Subject: msg.Subject, Data: data})
		if err != nil {
			return nil, err
		}
		if err := answered(ctx, len(creates)); err != nil {
			return nil, err
		}
		return answer, nil
	}
	return &creates
}

func TestScanReplacesASilentConsumer(t *testing.T) {
	const keys = 300
	for _, row := range []struct {
		name      string
		withheld  bool
		goesQuiet int
		starts    []uint64
	}{
		{name: "create with no answer", withheld: true, starts: []uint64{1, 1}},
		{name: "consumer with no answer", goesQuiet: 256, starts: []uint64{1, 257}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			bucket, conn := testBucket(t)
			var ops []rolelease.KeyOp
			for i := range keys {
				ops = append(ops, rolelease.PutOp(fmt.Sprintf("lease.1.%04d", i), nil))
			}
			apply(t, bucket, ops...)
			request := bucket.connection.requests
			creates := watchScans(t, bucket, func(_ int, body map[string]any) map[string]any { return body }, func(ctx context.Context, call int) error {
				if row.withheld && call == 1 {
					<-ctx.Done()
					return ctx.Err()
				}
				return nil
			})
			var seen []uint64
			next, err := bucket.Scan(t.Context(), 1, keys+1, func(entry ScanEntry) error {
				seen = append(seen, entry.Sequence)
				if len(seen) != row.goesQuiet {
					return nil
				}
				name := (*creates)[0].name
				if _, err := request(t.Context(), &nats.Msg{Subject: "$JS.API.CONSUMER.DELETE." + bucket.stream + "." + name}); err != nil {
					return err
				}
				quiet, err := conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + bucket.stream + "." + name)
				if err != nil {
					return err
				}
				t.Cleanup(func() { _ = quiet.Unsubscribe() })
				return conn.FlushWithContext(testnats.Context(t))
			})
			if err != nil || next != keys+1 || len(seen) != keys {
				t.Fatalf("scan = next %d after %d entries, %v", next, len(seen), err)
			}
			for i, sequence := range seen {
				if sequence != uint64(i)+1 {
					t.Fatalf("entry %d of the scan is at %d", i, sequence)
				}
			}
			starts := make([]uint64, 0, len(*creates))
			for _, create := range *creates {
				starts = append(starts, create.start)
			}
			if !slices.Equal(starts, row.starts) || (*creates)[0].name == (*creates)[1].name {
				t.Fatalf("the scan created %+v, want new names from %v", *creates, row.starts)
			}
		})
	}
}

func TestScanRefusesAnEndBeforeAStoredMessage(t *testing.T) {
	t.Parallel()
	bucket, _ := testBucket(t)
	apply(t, bucket, rolelease.PutOp("lease.1.INFRA.a", nil), rolelease.PutOp("lease.1.INFRA.b", nil), rolelease.PutOp(rolelease.ProbeKey, nil))
	watchScans(t, bucket, func(_ int, body map[string]any) map[string]any {
		body["config"].(map[string]any)["filter_subject"] = bucket.subject("lease.1.INFRA.a")
		return body
	}, func(context.Context, int) error { return nil })
	next, err := bucket.Scan(t.Context(), 1, 3, func(ScanEntry) error { return nil })
	if err == nil || next != 2 {
		t.Fatalf("a scan whose consumer missed the message at 2 = next %d, %v", next, err)
	}
}
