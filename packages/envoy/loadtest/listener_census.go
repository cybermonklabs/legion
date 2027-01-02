package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

type listenerCounts struct {
	LiveSessions, UnresponsiveSessions, Topics int
}

func listenerCensus(sessions []listenerwire.SessionInfo) (listenerCounts, error) {
	var counts listenerCounts
	for i := range sessions {
		row := &sessions[i]
		switch row.State {
		case listenerwire.SessionLive:
			counts.LiveSessions++
		case listenerwire.SessionUnresponsive:
			counts.UnresponsiveSessions++
		default:
			return listenerCounts{}, fmt.Errorf("unknown session state %q", row.State)
		}
		counts.Topics += len(row.Topics)
	}
	return counts, nil
}

func readListenerCensus(ctx context.Context, client *listenerclient.Client) (listenerCounts, error) {
	sessions, err := client.Sessions(ctx, listenerclient.SessionsQuery{Unresponsive: true})
	if err != nil {
		return listenerCounts{}, err
	}
	return listenerCensus(sessions)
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
	Topics               listenerCountRange `json:"topics"`
}

type listenerCensusReport struct {
	Date   string              `json:"date"`
	Reads  int                 `json:"reads"`
	Ranges listenerCountRanges `json:"ranges"`
}

func (r *listenerCensusReport) add(at time.Time, c listenerCounts) {
	first := r.Reads == 0
	if first {
		r.Date = at.UTC().Format(time.DateOnly)
	}
	r.Reads++
	r.Ranges.LiveSessions.include(c.LiveSessions, first)
	r.Ranges.UnresponsiveSessions.include(c.UnresponsiveSessions, first)
	r.Ranges.Topics.include(c.Topics, first)
}

const listenerCensusHelp = `Reads the sessions right away, and again -every after each read began. The JSON holds the first
read's UTC date (date), the number of reads (reads), and in ranges the minimum and maximum of each
count: the live and the unresponsive sessions, and the topics that they follow together. The JSON
holds no session id, machine id or topic name.`

func runListenerCensus(args []string) (err error) {
	fs := newCommandFlagSet("listener-census", flag.ExitOnError)
	listener := fs.String("listener", "", "listener base URL (required)")
	tokenFile := fs.String("token-file", "", "file holding the listener bearer (required)")
	reads := fs.Int("reads", 12, "number of times to read the sessions")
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
	defer func() { err = redactToken(err, token) }()
	sender := noRedirectClient(10 * time.Second)
	defer sender.CloseIdleConnections()
	client := newListenerClient(strings.TrimRight(*listener, "/"), token, sender)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var report listenerCensusReport
	var at time.Time
	for i := range *reads {
		if i > 0 && !sleepUntil(ctx, at.Add(*every)) {
			return ctx.Err()
		}
		at = time.Now()
		counts, err := readListenerCensus(ctx, client)
		var refusal *listenerclient.Refusal
		if errors.As(err, &refusal) {
			return fmt.Errorf("read %d: %s returned %d", i+1, refusal.Route, refusal.Status)
		}
		if err != nil {
			return fmt.Errorf("read %d: %w", i+1, err)
		}
		report.add(at, counts)
	}
	return writePGJSON(*out, report)
}
