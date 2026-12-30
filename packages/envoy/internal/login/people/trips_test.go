package people_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type answersTo struct {
	io.Writer
	answered *atomic.Bool
}

func (a answersTo) Write(answer []byte) (int, error) {
	a.answered.Store(true)
	return a.Writer.Write(answer)
}

func countTrips(made *atomic.Int64) func(ctx context.Context, client, server net.Conn) {
	return func(_ context.Context, client, server net.Conn) {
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
				made.Add(1)
			}
			if _, err := server.Write(sent[:n]); err != nil {
				return
			}
		}
	}
}

func TestAListTakesTheSameTripsHoweverManyThingsItTakesAway(t *testing.T) {
	t.Parallel()
	const many = 20
	var made atomic.Int64
	address, _ := storetest.Relay(t, storetest.URL(t), "disable", countTrips(&made))
	a := applyFixtureAt(t, address+"&pool_max_conns=1", true)
	tripsOf := func(number int64, lost, wantCuts int) int64 {
		t.Helper()
		projects := make([]accesswire.Project, many)
		for i := range projects {
			projects[i] = accesswire.Project{Key: fmt.Sprintf("P%02d", i), State: accesswire.Private, Named: []string{"leaves@example.com", "stays@example.com"}}
			if i < lost {
				projects[i].Named = projects[i].Named[1:]
			}
		}
		body, err := accesswire.Encode(accesswire.List{Projects: projects})
		if err != nil {
			t.Fatal(err)
		}
		p := pending(t, a)
		answer, before := answerFor(t, a, p, number, body), made.Load()
		applied, err := a.store.Apply(testwait.Context(t), p, answer, a.keys)
		if err != nil || len(applied.Cuts) != wantCuts {
			t.Fatalf("list %d, which takes a person out of %d projects, = %+v, %v, want %d rows", number, lost, applied, err, wantCuts)
		}
		return made.Load() - before
	}
	tripsOf(10, 0, 1)
	one := tripsOf(11, 1, 1)
	tripsOf(12, 0, 0)
	if each := tripsOf(13, many, many); each > one+1 {
		t.Fatalf("a list with %d losses took %d trips to the database, and one with a single loss %d, want the same, or one more where the pool pings an idle connection", many, each, one)
	}
}
