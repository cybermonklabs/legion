package people_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type distant struct {
	by    time.Duration
	trips atomic.Int64
}

type answersTo struct {
	io.Writer
	answered *atomic.Bool
}

func (a answersTo) Write(answer []byte) (int, error) {
	a.answered.Store(true)
	return a.Writer.Write(answer)
}

func (d *distant) pass(_ context.Context, client, server net.Conn) {
	var answered atomic.Bool
	answered.Store(true)
	var answers sync.WaitGroup
	defer answers.Wait()
	answers.Go(func() {
		defer client.Close()
		_, _ = io.Copy(answersTo{client, &answered}, server)
	})
	defer server.Close()
	sent := make([]byte, 64<<10)
	for {
		n, err := client.Read(sent)
		if err != nil {
			return
		}
		if answered.Swap(false) {
			d.trips.Add(1)
			testwait.Pause(d.by)
		}
		if _, err := server.Write(sent[:n]); err != nil {
			return
		}
	}
}

func TestAListThatTakesAwayManyThingsIsStoredInADistantDatabase(t *testing.T) {
	t.Parallel()
	const many = 200
	way := &distant{by: 50 * time.Millisecond}
	address, _ := storetest.Relay(t, storetest.URL(t), "disable", way.pass)
	f := followBy(t, applyFixtureAt(t, address+"&pool_max_conns=1", true), clock.Real())
	applied := func(number, stored int64, lost int) (trips int64) {
		t.Helper()
		projects := make([]accesswire.Project, many)
		for i := range projects {
			projects[i] = accesswire.Project{Key: fmt.Sprintf("P%03d", i), State: accesswire.Private, Named: []string{"leaves@example.com", "stays@example.com"}}
			if i < lost {
				projects[i].Named = projects[i].Named[1:]
			}
		}
		body, err := accesswire.Encode(accesswire.List{Projects: projects})
		if err != nil {
			t.Fatal(err)
		}
		if question := f.question(t); question.Record.Number() != stored {
			t.Fatalf("stored-in-time: the question before list %d names list %d, want %d", number, question.Record.Number(), stored)
		}
		before := way.trips.Load()
		f.answers <- func(question accesswire.Question) (accesswire.Answer, error) {
			return f.signer.Answer(question, number, body, 20*time.Millisecond)
		}
		testwait.Until(t, fmt.Sprintf("the follower to be done with list %d", number), func() (int, bool) { return len(f.asked), len(f.asked) > 0 })
		return way.trips.Load() - before
	}
	applied(10, 0, 0)
	one := applied(11, 10, 1)
	applied(12, 11, 0)
	each := applied(13, 12, many)
	if question := f.question(t); question.Record.Number() != 13 {
		t.Fatalf("stored-in-time: after a list that takes a person out of %d projects the question names list %d, want 13", many, question.Record.Number())
	}
	if each != one {
		t.Fatalf("one-trip: a list with %d losses took %d trips to the database, and one with a single loss %d", many, each, one)
	}
}
