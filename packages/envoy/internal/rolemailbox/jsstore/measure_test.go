package jsstore_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type countedReads struct {
	rolemailbox.Store
	reads atomic.Int64
}

func (c *countedReads) Read(ctx context.Context, subject string) (rolemailbox.Copy, error) {
	c.reads.Add(1)
	return c.Store.Read(ctx, subject)
}

type everything struct{}

func (everything) MayAct(context.Context, rolemailbox.Act) error { return nil }
func (everything) MaySee(context.Context, rolemailbox.Copy) rolemailbox.Answer {
	return rolemailbox.Yes
}

func TestMeasureOneMailboxAmongMany(t *testing.T) {
	t.Parallel()
	others, _ := strconv.Atoi(os.Getenv("MAILBOX_MEASURE"))
	if others == 0 {
		t.Skip("MAILBOX_MEASURE names no number of other copies to store")
	}
	const stream, prefix = "MAILBOXES", "notifications.envoy.mailbox.measured."
	cluster := testnats.StartCluster(t, 3)
	config := streamConfig(stream, prefix, 3)
	config.MaxBytes = -1
	cluster.CreateStream(t, config)
	body := make([]byte, 1024)
	js, err := connect(t, cluster.URL()).JetStream(nats.PublishAsyncMaxPending(2000), nats.MaxWait(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	for i := range others {
		subject := fmt.Sprintf("%sowner%d.box.%064d", prefix, i/100, i)
		if _, err := js.PublishAsync(subject, body); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Receive(t, "the other copies to be stored", js.PublishAsyncComplete())
	if last := streamState(t, js, stream).LastSeq; last != uint64(others) {
		t.Fatalf("the stream holds %d of %d other copies", last, others)
	}
	t.Logf("stored %d other copies in %s", others, time.Since(began))

	store := &countedReads{Store: jsstore.New(connect(t, cluster.URL()), stream)}
	box := &rolemailbox.Box{
		Store: store, Now: time.Now, MaxAge: 72 * time.Hour, PageBytes: 1 << 20,
		Fits: func(c rolemailbox.Copy) int { return len(c.Body) },
	}
	of := rolemailbox.Name(prefix + "ACME.legion-acme-acme-12-architect")
	record := map[string]string{"Envoy-Role-Copy": strings.Repeat("r", 500)}
	before := streamState(t, js, stream)
	for i := range 100 {
		if _, err := box.Put(t.Context(), of, rolemailbox.New{ID: rolemailbox.ID(fmt.Sprintf("%064d", i)), Meta: record, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	after := streamState(t, js, stream)
	t.Logf("a copy with a body of %d bytes and a record of 500 on a subject of %d takes %d bytes in the stream",
		len(body), len(of)+65, (after.Bytes-before.Bytes)/(after.Msgs-before.Msgs))

	writes := make(chan time.Duration, 1<<20)
	stop := make(chan struct{})
	written := make(chan error, 1)
	go func() {
		writer := jsstore.New(connect(t, cluster.URL()), stream)
		for i := 0; ; i++ {
			select {
			case <-stop:
				written <- nil
				return
			default:
			}
			began := time.Now()
			if _, err := writer.Put(t.Context(), fmt.Sprintf("%swriter.box.%064d", prefix, i), nil, body); err != nil {
				written <- err
				return
			}
			writes <- time.Since(began)
		}
	}()
	phase := func(name string, times int, run func()) {
		for len(writes) > 0 {
			<-writes
		}
		var took []time.Duration
		for range times {
			began := time.Now()
			run()
			took = append(took, time.Since(began))
		}
		var meanwhile []time.Duration
		for len(writes) > 0 {
			meanwhile = append(meanwhile, <-writes)
		}
		t.Logf("%-28s %s | %4d writes meanwhile: %s", name, spread(took), len(meanwhile), spread(meanwhile))
	}
	phase("nothing else", 1, func() {
		testwait.Until(t, "a thousand writes", func() (int, bool) { return len(writes), len(writes) >= 1000 })
	})
	var page rolemailbox.Page
	phase("a page of 100 copies", 50, func() {
		page, err = box.Page(t.Context(), of, everything{}, 0)
		if err != nil || len(page.Copies) != 100 {
			t.Fatalf("%d copies, %v", len(page.Copies), err)
		}
	})
	phase("a receipt", 100, func() {
		if got, err := box.Confirm(t.Context(), of, everything{}, page.Copies[0].Ref); got != rolemailbox.Ended || err != nil {
			t.Fatalf("%d, %v", got, err)
		}
		page.Copies = page.Copies[1:]
	})
	phase("a list of the whole stream", 5, func() {
		if subjects, err := store.Subjects(t.Context(), ""); err != nil || len(subjects) < others {
			t.Fatalf("%d subjects, %v", len(subjects), err)
		}
	})
	for _, pass := range []string{"the first Waiting", "the second Waiting", "the third Waiting"} {
		store.reads.Store(0)
		phase(pass, 1, func() {
			boxes, err := box.Waiting(t.Context())
			if err != nil || len(boxes) < others/100 {
				t.Fatalf("%d mailboxes, %v", len(boxes), err)
			}
		})
		t.Logf("%s read %d copies", pass, store.reads.Load())
		if pass == "the first Waiting" {
			close(stop)
			if err := testwait.Receive(t, "the writer to stop", written); err != nil {
				t.Fatal(err)
			}
			if _, err := box.Waiting(t.Context()); err != nil {
				t.Fatal(err)
			}
		} else if reads := store.reads.Load(); reads != 0 {
			t.Errorf("%s read %d copies again", pass, reads)
		}
	}
}

func spread(took []time.Duration) string {
	if len(took) == 0 {
		return "none"
	}
	slices.Sort(took)
	at := func(share float64) time.Duration {
		return took[int(share*float64(len(took)-1))].Round(10 * time.Microsecond)
	}
	return fmt.Sprintf("p50 %s, p99 %s, slowest %s", at(0.5), at(0.99), took[len(took)-1].Round(10*time.Microsecond))
}
