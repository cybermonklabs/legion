package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsconn"
)

const backlogIDBase = 900_000_000

const backlogType = "loadtest.backlog"

type backlogSummary struct {
	NATS          string  `json:"nats"`
	Sessions      int     `json:"sessions"`
	Per           int     `json:"per"`
	OverS         float64 `json:"over_s"`
	IDBase        int64   `json:"id_base"`
	IDFrom        int64   `json:"id_from"`
	IDTo          int64   `json:"id_to"`
	Envelopes     int     `json:"envelopes"`
	StartedAt     string  `json:"started_at"`
	StartedNs     int64   `json:"started_ns"`
	EndedNs       int64   `json:"ended_ns"`
	Published     int     `json:"published"`
	Duplicates    int     `json:"publish_duplicates"`
	PublishErrors int     `json:"publish_errors"`
	Pending       int     `json:"publish_pending"`
	FirstError    string  `json:"first_error,omitempty"`
}

type backlogPlan struct {
	Session string
	ID      int64
	At      time.Duration
}

func planBacklog(sessions, per int, over time.Duration, idBase int64) []backlogPlan {
	total := sessions * per
	out := make([]backlogPlan, 0, total)
	for i := range total {
		at := time.Duration(0)
		if total > 1 {
			at = time.Duration(int64(over) * int64(i) / int64(total-1))
		}
		out = append(out, backlogPlan{Session: sessionID(i % sessions), ID: idBase + int64(i), At: at})
	}
	return out
}

func backlogEnvelope(p backlogPlan) contracts.Envelope {
	id := fmt.Sprintf("lgb-%d", p.ID)
	return contracts.Envelope{
		EventID:        id,
		Source:         "agent",
		SourceEventID:  id,
		SourceSession:  "loadgen-backlog",
		Topic:          contracts.LegacyAgentSubject(p.Session),
		DedupeKey:      "agent." + p.Session + "." + id,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: "loadtest backlog " + id,
		Payload:        fmt.Sprintf(`{"id":%d,"type":%q}`, p.ID, backlogType),
		TraceID:        id,
	}
}

func backlogMsgID(p backlogPlan) string {
	return "loadgen-backlog-" + p.Session + "-" + fmt.Sprint(p.ID)
}

func runBacklog(args []string) error {
	fs := newCommandFlagSet("backlog", "-sessions <n> -per <n> [flags]", `Publishes envelopes to the sessions' NATS agent subjects.
Prints a JSON summary to stdout and also writes it to -out when set.

Summary fields:
  nats, sessions, per, over_s, id_base, id_from, id_to, envelopes, started_at,
  started_ns, ended_ns, published, publish_duplicates, publish_errors,
  publish_pending and first_error (when set).

Failed or unacknowledged publishes are counted and reported on stderr.
These counts do not make the command fail unless no envelopes were stored.
Exits 1 if published is 0 and envelopes is greater than 0.`)
	stack := fs.String("stack", "", "stack.json path (default $LOADTEST_ROOT/stack.json)")
	natsURL := fs.String("nats", "", "NATS URL (default: the stack's)")
	sessions := fs.Int("sessions", 0, "number of sessions to publish to (ses-lg-0000 ...)")
	per := fs.Int("per", 1, "envelopes per session")
	over := fs.Duration("over", 25*time.Second, "spread the publishes evenly over this time")
	idBase := fs.Int64("id-base", backlogIDBase, "event id of the first envelope")
	out := fs.String("out", "", "write the summary here as well as to stdout")
	wait := fs.Duration("ack-wait", 60*time.Second, "how long to wait for the acknowledgements once every envelope is sent")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *sessions <= 0 || *per <= 0 {
		return fmt.Errorf("-sessions and -per are required and must be above 0")
	}
	if *over < 0 {
		return fmt.Errorf("-over may not be negative")
	}
	if *idBase <= 0 {
		return fmt.Errorf("-id-base must be above 0")
	}
	url, monURL, name, err := backlogTarget(*stack, *natsURL)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if err := checkNATSServerName(ctx, &http.Client{Timeout: 10 * time.Second}, monURL, name); err != nil {
		return err
	}
	sum, err := publishBacklog(url, planBacklog(*sessions, *per, *over, *idBase), *wait)
	if err != nil {
		return err
	}
	sum.NATS, sum.Sessions, sum.Per, sum.OverS, sum.IDBase = redactEndpoint("-nats", url), *sessions, *per, over.Seconds(), *idBase
	b, err := json.MarshalIndent(sum, "", "  ")
	if err != nil {
		return err
	}
	if *out != "" {
		if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("%s\n", b)
	if sum.PublishErrors > 0 || sum.Pending > 0 {
		fmt.Fprintf(os.Stderr, "loadgen backlog: %d of %d publishes failed and %d were not acknowledged: %s\n",
			sum.PublishErrors, sum.Envelopes, sum.Pending, sum.FirstError)
	}
	if sum.Published == 0 && sum.Envelopes > 0 {
		return fmt.Errorf("none of the %d envelopes was stored: %s", sum.Envelopes, sum.FirstError)
	}
	return nil
}

func backlogTarget(stackPath, given string) (url, monURL, name string, err error) {
	if stackPath == "" {
		stackPath = filepath.Join(loadtestRoot(), "stack.json")
	}
	st, err := loadStack(stackPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", "", fmt.Errorf("read stack: %w (stack.sh setup writes it)", err)
		}
		return "", "", "", fmt.Errorf("read stack: %w", err)
	}
	url = fmt.Sprintf("nats://127.0.0.1:%d", st.Ports.NATS)
	if given != "" && given != url {
		return "", "", "", fmt.Errorf("-nats %s is not the NATS of the stack in %s (%s); a backlog run publishes to the sessions' own subjects, so it is refused",
			redactEndpoint("-nats", given), stackPath, url)
	}
	return url, fmt.Sprintf("http://127.0.0.1:%d", st.Ports.NATSMonitor), st.Name, nil
}

func publishBacklog(url string, plans []backlogPlan, wait time.Duration) (backlogSummary, error) {
	nc, err := nats.Connect(url, nats.Name("loadgen-backlog"), nats.MaxReconnects(-1))
	if err != nil {
		return backlogSummary{}, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	defer nc.Close()
	js, err := nc.JetStream(nats.PublishAsyncMaxPending(1024))
	if err != nil {
		return backlogSummary{}, fmt.Errorf("jetstream: %w", err)
	}
	sum := backlogSummary{Envelopes: len(plans)}
	if len(plans) > 0 {
		sum.IDFrom, sum.IDTo = plans[0].ID, plans[len(plans)-1].ID
	}
	start := time.Now()
	sum.StartedAt, sum.StartedNs = start.UTC().Format(time.RFC3339Nano), start.UnixNano()
	futures := make([]nats.PubAckFuture, 0, len(plans))
	for _, p := range plans {
		if d := time.Until(start.Add(p.At)); d > 0 {
			time.Sleep(d)
		}
		data, err := json.Marshal(backlogEnvelope(p))
		if err != nil {
			return sum, err
		}
		future, err := js.PublishMsgAsync(&nats.Msg{Subject: contracts.LegacyAgentSubject(p.Session), Data: data}, nats.MsgId(backlogMsgID(p)))
		if err != nil {
			sum.PublishErrors++
			if sum.FirstError == "" {
				sum.FirstError = err.Error()
			}
			continue
		}
		futures = append(futures, future)
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-time.After(wait):
	}
	for _, f := range futures {
		select {
		case ack := <-f.Ok():
			sum.Published++
			if ack.Duplicate {
				sum.Duplicates++
			}
		case err := <-f.Err():
			sum.PublishErrors++
			if sum.FirstError == "" {
				sum.FirstError = err.Error()
			}
		default:
			sum.Pending++
			if sum.FirstError == "" {
				sum.FirstError = "no acknowledgement within " + wait.String()
			}
		}
	}
	sum.EndedNs = time.Now().UnixNano()
	return sum, nil
}
