package fanouttest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// EntriesPerSecondWithWait is the most entries a second a stream's Raft log takes from a leader that
// waits 10 ms between two of them, with a tenth for the entries that do not wait: a full batch and a
// change of members.
const EntriesPerSecondWithWait = 110

// StreamEntries is what one stream and its Raft log took over a watch, and the most of each that one
// interval of it took a second.
type StreamEntries struct {
	Stream                string  `json:"stream"`
	Seconds               float64 `json:"seconds"`
	Messages              uint64  `json:"messages"`
	Entries               uint64  `json:"entries"`
	PeakMessagesPerSecond float64 `json:"peak_messages_per_second"`
	PeakEntriesPerSecond  float64 `json:"peak_entries_per_second"`
}

type raftMarks struct{ messages, entries uint64 }

type raftReading struct {
	at      time.Time
	streams map[string]raftMarks
}

func readJSON(ctx context.Context, client *http.Client, from string, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(into); err != nil {
		return fmt.Errorf("decode %s: %w", from, err)
	}
	return nil
}

// readRaft takes each figure from the member that is furthest, since a follower's lags its leader's. A
// member lists the Raft logs of one account at a time, and the system's alone where it is asked for none.
func (r *Rig) readRaft(ctx context.Context, client *http.Client) (raftReading, error) {
	reading := raftReading{streams: map[string]raftMarks{}}
	for _, monitor := range r.Monitors {
		var stored struct {
			Accounts []struct {
				Name    string `json:"name"`
				Streams []struct {
					Name  string `json:"name"`
					Group string `json:"stream_raft_group"`
					State struct {
						LastSeq uint64 `json:"last_seq"`
					} `json:"state"`
				} `json:"stream_detail"`
			} `json:"account_details"`
		}
		if err := readJSON(ctx, client, monitor+"/jsz?accounts=true&streams=true&raft=true", &stored); err != nil {
			return reading, fmt.Errorf("read the streams of the rig: %w", err)
		}
		for _, account := range stored.Accounts {
			var logs map[string]map[string]struct {
				Entry uint64 `json:"pindex"`
			}
			if err := readJSON(ctx, client, monitor+"/raftz?acc="+url.QueryEscape(account.Name), &logs); err != nil {
				return reading, fmt.Errorf("read the Raft logs of the rig: %w", err)
			}
			for _, stream := range account.Streams {
				marks := reading.streams[stream.Name]
				reading.streams[stream.Name] = raftMarks{messages: max(marks.messages, stream.State.LastSeq), entries: max(marks.entries, logs[account.Name][stream.Group].Entry)}
			}
		}
	}
	for stream, marks := range reading.streams {
		if marks.entries == 0 {
			return reading, fmt.Errorf("no member of the rig names an entry in the Raft log of %s", stream)
		}
	}
	reading.at = time.Now()
	return reading, nil
}

func entriesOver(readings []raftReading) []StreamEntries {
	first, last := readings[0], readings[len(readings)-1]
	var over []StreamEntries
	for _, stream := range slices.Sorted(maps.Keys(last.streams)) {
		rates := func(from, to raftReading) (messages, entries float64) {
			seconds := to.at.Sub(from.at).Seconds()
			a, b := from.streams[stream], to.streams[stream]
			return float64(b.messages-a.messages) / seconds, float64(b.entries-a.entries) / seconds
		}
		e := StreamEntries{
			Stream: stream, Seconds: last.at.Sub(first.at).Seconds(),
			Messages: last.streams[stream].messages - first.streams[stream].messages,
			Entries:  last.streams[stream].entries - first.streams[stream].entries,
		}
		e.PeakMessagesPerSecond, e.PeakEntriesPerSecond = rates(first, last)
		for i := 1; i < len(readings)-1; i++ {
			messages, entries := rates(readings[i-1], readings[i])
			e.PeakMessagesPerSecond, e.PeakEntriesPerSecond = max(e.PeakMessagesPerSecond, messages), max(e.PeakEntriesPerSecond, entries)
		}
		over = append(over, e)
	}
	return over
}

// WatchEntries reads each stream and its Raft log once a second until the stop that it returns, which
// gives what each took from the first reading to the last.
func (r *Rig) WatchEntries(ctx context.Context) (stop func() ([]StreamEntries, error), err error) {
	client := &http.Client{Timeout: 10 * time.Second}
	first, err := r.readRaft(ctx, client)
	if err != nil {
		return nil, err
	}
	readings := []raftReading{first}
	ended, done := make(chan struct{}), make(chan error, 1)
	go func() {
		defer client.CloseIdleConnections()
		for last := false; !last; {
			select {
			case <-time.After(time.Second):
			case <-ended:
				last = true
			case <-ctx.Done():
				done <- ctx.Err()
				return
			}
			reading, err := r.readRaft(ctx, client)
			if err != nil {
				done <- err
				return
			}
			readings = append(readings, reading)
		}
		done <- nil
	}()
	return func() ([]StreamEntries, error) {
		close(ended)
		if err := <-done; err != nil {
			return nil, err
		}
		return entriesOver(readings), nil
	}, nil
}

const waitProbe = "FANOUT_PACE_WAIT"

// RequireLeaderWait refuses servers whose leaders do not wait between two entries of a stream's Raft
// log, and gives what a second of single messages, written faster than a waiting leader makes entries,
// took.
func (r *Rig) RequireLeaderWait(ctx context.Context) (StreamEntries, error) {
	var none StreamEntries
	conn, err := nats.Connect(r.URL(), nats.Name("fanout-pace-rig wait"))
	if err != nil {
		return none, err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return none, err
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: waitProbe, Subjects: []string{"fanout-pace.wait"}, Replicas: 3}); err != nil {
		return none, fmt.Errorf("make the stream that shows the leader's wait: %w", err)
	}
	stop, err := r.WatchEntries(ctx)
	if err != nil {
		return none, err
	}
	every := time.NewTicker(2 * time.Millisecond)
	defer every.Stop()
	for began := time.Now(); time.Since(began) < time.Second; <-every.C {
		if _, err := js.PublishAsync("fanout-pace.wait", nil); err != nil {
			return none, fmt.Errorf("write the messages that show the leader's wait: %w", err)
		}
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-ctx.Done():
		return none, ctx.Err()
	}
	over, err := stop()
	if err != nil {
		return none, err
	}
	if err := js.DeleteStream(ctx, waitProbe); err != nil {
		return none, err
	}
	for _, e := range over {
		if e.Stream == waitProbe {
			return e, judgeWait(e)
		}
	}
	return none, fmt.Errorf("the rig's members name no stream %s", waitProbe)
}

func judgeWait(e StreamEntries) error {
	if rate := float64(e.Entries) / e.Seconds; rate > EntriesPerSecondWithWait || e.Messages < 2*e.Entries {
		return fmt.Errorf("the servers lack the leader's wait: %d single messages made %d entries in %s's Raft log in %.2f s, want at most %d entries a second and two messages in each", e.Messages, e.Entries, e.Stream, e.Seconds, EntriesPerSecondWithWait)
	}
	return nil
}
