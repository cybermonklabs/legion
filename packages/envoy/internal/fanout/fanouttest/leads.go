package fanouttest

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var rigStreams = []string{bus.Stream, native.MailboxStream, "KV_" + native.FanoutBucket}

// Lead is the server that leads a stream, and since when.
type Lead struct {
	Leader string    `json:"leader"`
	Since  time.Time `json:"since"`
}

// LogReader is one consumer of the log, and the server that it is on.
type LogReader struct {
	Name    string    `json:"name"`
	Server  string    `json:"server"`
	Created time.Time `json:"created"`
}

// Leads is who led each of the rig's streams at one time, and which consumers read the log, in the order of
// their creation. On are the streams that stand on the rig's servers where those are not all three.
type Leads struct {
	At      time.Time       `json:"at"`
	On      []string        `json:"on,omitempty"`
	Streams map[string]Lead `json:"streams"`
	Readers []LogReader     `json:"readers,omitempty"`
}

func (l Leads) stand() []string {
	if len(l.On) == 0 {
		return rigStreams
	}
	return l.On
}

// Has is whether stream stands on the servers that were asked.
func (l Leads) Has(stream string) bool { return slices.Contains(l.stand(), stream) }

// NotLed says which of the rig's streams server does not lead, or nothing.
func (l Leads) NotLed(server string) string {
	var not []string
	for _, stream := range l.stand() {
		if leader := l.Streams[stream].Leader; leader != server {
			not = append(not, fmt.Sprintf("%s leads %s, not %s", cmp.Or(leader, "nobody"), stream, server))
		}
	}
	return strings.Join(not, "; ")
}

func (l Leads) withoutLeader() string {
	var not []string
	for _, stream := range l.stand() {
		if l.Streams[stream].Leader == "" {
			not = append(not, "nobody leads "+stream)
		}
	}
	return strings.Join(not, "; ")
}

// MovedSince says which leads are not those of before, also where the same server took a lead anew, or
// nothing.
func (l Leads) MovedSince(before Leads) string {
	var moved []string
	for _, stream := range l.stand() {
		from, to := before.Streams[stream], l.Streams[stream]
		switch {
		case from.Leader != to.Leader:
			moved = append(moved, fmt.Sprintf("the lead of %s moved from %s to %s", stream, cmp.Or(from.Leader, "nobody"), cmp.Or(to.Leader, "nobody")))
		case !from.Since.Equal(to.Since):
			moved = append(moved, fmt.Sprintf("the lead of %s left %s and came back", stream, from.Leader))
		}
	}
	return strings.Join(moved, "; ")
}

func (r *Rig) awaitMove(ctx context.Context, before Leads) {
	for {
		select {
		case <-time.After(movesEach):
		case <-ctx.Done():
			return
		}
		if leads, err := r.ReadLeads(ctx); err == nil && leads.MovedSince(before) != "" {
			return
		}
	}
}

// ReadersAtEnd is the server that each slice's reader of the log was on when run ended, from where it was
// at the start. The replica opens its readers one after the other, the first slice's first, and deletes
// them as it ends. A reader has one copy, in memory, so it moves only as a new one, which its slice notes.
// Empty is for a slice that noted one, for a server of restarted, and for a start with another number.
func ReadersAtEnd(start Leads, run ReplicaRun, restarted func(server string) bool) []string {
	at := make([]string, native.FanoutSlices)
	if len(start.Readers) != len(at) {
		return at
	}
	for _, s := range run.Slices {
		isNew := slices.ContainsFunc(s.Notes, func(n Note) bool { return n.Kind == unanswered.Restarted })
		if server := start.Readers[s.Slice].Server; !isNew && !restarted(server) {
			at[s.Slice] = server
		}
	}
	return at
}

// ReadLeads asks each server which streams it leads and which of the log's consumers it has.
func (r *Rig) ReadLeads(ctx context.Context) (Leads, error) {
	leads := Leads{At: time.Now(), On: r.streams, Streams: map[string]Lead{}}
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	query := url.Values{"acc": {"$G"}, "accounts": {"true"}, "streams": {"true"}, "consumers": {"true"}}.Encode()
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := make([]error, len(r.Monitors))
	for i, monitor := range r.Monitors {
		wg.Go(func() {
			var has struct {
				Accounts []struct {
					Streams []struct {
						Name    string `json:"name"`
						Cluster struct {
							Leader string    `json:"leader"`
							Since  time.Time `json:"leader_since"`
						} `json:"cluster"`
						Consumers []struct {
							Name    string    `json:"name"`
							Created time.Time `json:"created"`
						} `json:"consumer_detail"`
					} `json:"stream_detail"`
				} `json:"account_details"`
			}
			if errs[i] = readJSON(ctx, client, monitor+"/jsz?"+query, &has); errs[i] != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, account := range has.Accounts {
				for _, stream := range account.Streams {
					if stream.Cluster.Leader == r.member(i) {
						leads.Streams[stream.Name] = Lead{Leader: stream.Cluster.Leader, Since: stream.Cluster.Since}
					}
					for _, c := range stream.Consumers {
						if stream.Name == bus.Stream {
							leads.Readers = append(leads.Readers, LogReader{Name: c.Name, Server: r.member(i), Created: c.Created})
						}
					}
				}
			}
		})
	}
	wg.Wait()
	slices.SortFunc(leads.Readers, func(a, b LogReader) int { return a.Created.Compare(b.Created) })
	if err := errors.Join(errs...); err != nil {
		return leads, fmt.Errorf("read who leads the rig's streams: %w", err)
	}
	return leads, nil
}

// Restarted are the servers that now report another start than starts, and which. A server that restarted
// reads the old block of each subject once more.
func (r *Rig) Restarted(ctx context.Context, starts []time.Time) ([]string, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	var restarted []string
	for i, start := range starts {
		var about struct{ Start time.Time }
		if err := readJSON(ctx, client, r.Monitors[i]+"/varz", &about); err != nil {
			return nil, fmt.Errorf("read when %s started: %w", r.member(i), err)
		}
		if !about.Start.Equal(start) {
			restarted = append(restarted, fmt.Sprintf("%s at %s", r.member(i), about.Start.Format(time.RFC3339Nano)))
		}
	}
	return restarted, nil
}

// Ready reads who leads the rig's streams, and is an error where no play may start: where a server restarted
// since starts, where nobody leads one of the streams, and where a server is named that lacks one of the leads.
func (r *Rig) Ready(ctx context.Context, server string, starts []time.Time) (Leads, error) {
	leads, err := r.ReadLeads(ctx)
	if err != nil {
		return leads, err
	}
	restarted, err := r.Restarted(ctx, starts)
	if err != nil {
		return leads, err
	}
	if len(restarted) > 0 {
		return leads, fmt.Errorf("a server restarted since the run began: %s", strings.Join(restarted, ", "))
	}
	not := leads.withoutLeader()
	if server != "" {
		not = leads.NotLed(server)
	}
	if not != "" {
		return leads, errors.New(not)
	}
	return leads, nil
}

const (
	leadWithin = 2 * time.Second
	movesEach  = time.Second
)

func askLeader(ctx context.Context, ask func(context.Context) error) error {
	asking, stop := context.WithTimeout(ctx, leadWithin)
	defer stop()
	return ask(asking)
}

// MoveLeads gives server the lead of each of the rig's streams, and returns who leads them once it has all.
func (r *Rig) MoveLeads(ctx context.Context, server string) (Leads, error) {
	conn, err := nats.Connect(r.URL(), nats.Name("fanout-pace-rig leads"))
	if err != nil {
		return Leads{}, err
	}
	defer conn.Close()
	body, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": server}})
	if err != nil {
		return Leads{}, err
	}
	last := "no server answered"
	for {
		leads, err := r.ReadLeads(ctx)
		if err == nil && leads.NotLed(server) == "" {
			return leads, nil
		}
		if err != nil {
			last = err.Error()
		} else {
			last = leads.NotLed(server)
			for _, stream := range leads.stand() {
				if leads.Streams[stream].Leader != server {
					if err := askLeader(ctx, func(ctx context.Context) error {
						_, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.LEADER.STEPDOWN."+stream, body)
						return err
					}); err != nil {
						last = err.Error()
					}
				}
			}
			r.awaitLeads(ctx, server)
		}
		select {
		case <-ctx.Done():
			return leads, fmt.Errorf("%s did not get all the leads: %s: %w", server, last, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (r *Rig) awaitLeads(ctx context.Context, server string) {
	for until := time.Now().Add(leadWithin); time.Now().Before(until) && ctx.Err() == nil; time.Sleep(50 * time.Millisecond) {
		if leads, err := r.ReadLeads(ctx); err == nil && leads.NotLed(server) == "" {
			return
		}
	}
}
