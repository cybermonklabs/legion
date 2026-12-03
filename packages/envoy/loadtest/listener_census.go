package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	envoysession "github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type listenerCounts struct {
	LiveSessions, UnresponsiveSessions         int
	ListedRows, EndedRows, StoppedRows, Topics int
}

type listenerCensusSample struct {
	counts listenerCounts
	ended  map[string]struct{}
}

// listenerCensus counts one pair of lists. Topics are counted once per interest row, even on
// stopped rows; session rows repeat some of those topics and aren't another source of them.
func listenerCensus(sessions []listenerwire.SessionInfo, interests []listenerwire.InterestRow) (listenerCensusSample, error) {
	var sample listenerCensusSample
	listed := make(map[string]struct{}, len(sessions))
	for i := range sessions {
		row := &sessions[i]
		switch row.State {
		case envoysession.Live:
			sample.counts.LiveSessions++
		case envoysession.Unresponsive:
			sample.counts.UnresponsiveSessions++
		default:
			return listenerCensusSample{}, fmt.Errorf("unknown session state %q", row.State)
		}
		listed[row.SessionID] = struct{}{}
	}
	for i := range interests {
		row := &interests[i]
		sample.counts.Topics += len(row.Topics)
		if row.Stopped {
			sample.counts.StoppedRows++
		} else if _, ok := listed[row.SessionID]; ok {
			sample.counts.ListedRows++
		} else {
			sample.counts.EndedRows++
			if sample.ended == nil {
				sample.ended = make(map[string]struct{})
			}
			sample.ended[row.SessionID] = struct{}{}
		}
	}
	return sample, nil
}

type listenerCountRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

func (r *listenerCountRange) include(n int, first bool) {
	if first {
		*r = listenerCountRange{n, n}
	} else {
		r.Min = min(r.Min, n)
		r.Max = max(r.Max, n)
	}
}

type listenerCountRanges struct {
	LiveSessions         listenerCountRange `json:"live_sessions"`
	UnresponsiveSessions listenerCountRange `json:"unresponsive_sessions"`
	ListedRows           listenerCountRange `json:"listed_rows"`
	EndedRows            listenerCountRange `json:"ended_rows"`
	StoppedRows          listenerCountRange `json:"stopped_rows"`
	Topics               listenerCountRange `json:"topics"`
}

type listenerCensusReport struct {
	Date          string              `json:"date"`
	Reads         int                 `json:"reads"`
	Ranges        listenerCountRanges `json:"ranges"`
	EndsPerMinute float64             `json:"ends_per_minute"`
}

type listenerCensusSeries struct {
	first, last time.Time
	reads       int
	ranges      listenerCountRanges
	ended       map[string]struct{}
	newEnds     int
}

func (s *listenerCensusSeries) add(at time.Time, sample listenerCensusSample) {
	first := s.reads == 0
	if first {
		s.first = at
	} else {
		for id := range sample.ended {
			if _, known := s.ended[id]; !known {
				s.newEnds++
			}
		}
	}
	s.ended = sample.ended
	s.last = at
	s.reads++
	r, c := &s.ranges, sample.counts
	r.LiveSessions.include(c.LiveSessions, first)
	r.UnresponsiveSessions.include(c.UnresponsiveSessions, first)
	r.ListedRows.include(c.ListedRows, first)
	r.EndedRows.include(c.EndedRows, first)
	r.StoppedRows.include(c.StoppedRows, first)
	r.Topics.include(c.Topics, first)
}

func (s *listenerCensusSeries) report() listenerCensusReport {
	report := listenerCensusReport{
		Date: s.first.UTC().Format(time.DateOnly), Reads: s.reads, Ranges: s.ranges,
	}
	if minutes := s.last.Sub(s.first).Minutes(); minutes > 0 {
		report.EndsPerMinute = float64(s.newEnds) / minutes
	}
	return report
}

func runListenerCensus(args []string) (err error) {
	fs := flag.NewFlagSet("listener-census", flag.ExitOnError)
	listener := fs.String("listener", "", "listener base URL (required)")
	tokenFile := fs.String("token-file", "", "file holding the listener bearer (required)")
	reads := fs.Int("reads", 12, "number of times to read both lists")
	every := fs.Duration("every", 5*time.Minute, "interval between reads")
	out := fs.String("out", "", "where to write the counts as JSON (required)")
	var removed removedFlag
	removed.register(fs, "token", "-token-file")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("listener-census takes no positional arguments")
	}
	if *listener == "" || *tokenFile == "" || *out == "" {
		return fmt.Errorf("--listener, --token-file and --out are required")
	}
	if *reads < 1 || *every <= 0 {
		return fmt.Errorf("--reads and --every must be positive")
	}
	var token string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}); err != nil {
		return err
	}
	// A listener can put the bearer in a response, including a malformed state or redirect.
	// Never pass it through to main's error output.
	defer func() {
		if err != nil {
			if message := err.Error(); strings.Contains(message, token) {
				err = errors.New(strings.ReplaceAll(message, token, "[redacted]"))
			}
		}
	}()
	client := &listenerclient.Client{
		URL: strings.TrimRight(*listener, "/"), Token: token,
		HTTP: &http.Client{
			Timeout: 10 * time.Second,
			// Send the bearer only to the listener URL the caller named.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var series listenerCensusSeries
	for i := range *reads {
		if i > 0 && !sleepUntil(ctx, series.last.Add(*every)) {
			return ctx.Err()
		}
		at := time.Now()
		sessions, err := client.SessionList(ctx)
		if err != nil {
			return fmt.Errorf("read %d: %w", i+1, err)
		}
		interests, err := client.InterestList(ctx)
		if err != nil {
			return fmt.Errorf("read %d: %w", i+1, err)
		}
		sample, err := listenerCensus(sessions, interests)
		if err != nil {
			return fmt.Errorf("read %d: %w", i+1, err)
		}
		series.add(at, sample)
	}
	b, err := json.MarshalIndent(series.report(), "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(*out, append(b, '\n'), 0o644)
}
