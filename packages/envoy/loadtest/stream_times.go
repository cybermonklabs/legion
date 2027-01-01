package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	streamTimesFile = "stream-times.jsonl.gz"
	// streamTimesLead is how long before the window the read begins, so that no difference of the clocks hides its first message.
	streamTimesLead   = 10 * time.Second
	clockSamples      = 40
	streamTimesAnswer = 30 * time.Second
)

type streamMessage struct {
	Seq      uint64    `json:"seq"`
	StoredAt time.Time `json:"stored_at"`
	Subject  string    `json:"subject"`
	MsgID    string    `json:"msg_id,omitempty"`
	EventID  string    `json:"event_id,omitempty"`
}

type streamTimesEnd struct {
	Stream    string            `json:"stream"`
	Window    reportWindow      `json:"window"`
	From      time.Time         `json:"from"`
	Messages  int               `json:"messages"`
	FirstSeq  uint64            `json:"first_seq"`
	LastSeq   uint64            `json:"last_seq"`
	NoEventID int               `json:"no_event_id"`
	Clocks    []clockDifference `json:"clocks"`
	// Problems names each reason why the times do not show when every message of the window was stored, on the database's clock.
	Problems []string `json:"problems"`
}

type clockDifference struct {
	At                    time.Time `json:"at"`
	StreamMinusDatabaseMS float64   `json:"stream_minus_database_ms"`
	BoundMS               float64   `json:"bound_ms"`
}

type streamState struct {
	Error *struct {
		Description string `json:"description"`
	} `json:"error"`
	At    time.Time `json:"ts"`
	State struct {
		FirstSeq uint64    `json:"first_seq"`
		FirstAt  time.Time `json:"first_ts"`
		LastSeq  uint64    `json:"last_seq"`
	} `json:"state"`
	Cluster struct {
		Leader      string     `json:"leader"`
		LeaderSince *time.Time `json:"leader_since"`
	} `json:"cluster"`
}

// readStreamState asks the stream's leader, whose clock also stamps each message that the stream stores.
func readStreamState(ctx context.Context, nc *nats.Conn) (streamState, error) {
	var s streamState
	ctx, cancel := context.WithTimeout(ctx, streamTimesAnswer)
	defer cancel()
	answer, err := nc.RequestWithContext(ctx, "$JS.API.STREAM.INFO."+testnatsstream.NotificationsStream, nil)
	if err != nil {
		return s, fmt.Errorf("ask for stream %s: %w", testnatsstream.NotificationsStream, err)
	}
	if err := json.Unmarshal(answer.Data, &s); err != nil {
		return s, fmt.Errorf("stream %s's answer: %w", testnatsstream.NotificationsStream, err)
	}
	if s.Error != nil {
		return s, fmt.Errorf("stream %s: %s", testnatsstream.NotificationsStream, s.Error.Description)
	}
	if s.At.IsZero() {
		return s, fmt.Errorf("stream %s's answer does not say when it was made", testnatsstream.NotificationsStream)
	}
	return s, nil
}

// compareClocks asks each clock clockSamples times and keeps the quickest answer of each: a clock was read between the question and the
// answer, so it is known to within half of that time.
func compareClocks(ctx context.Context, database, stream func(context.Context) (time.Time, error)) (clockDifference, error) {
	began := time.Now()
	ahead := func(clock func(context.Context) (time.Time, error)) (ahead, bound time.Duration, err error) {
		for range clockSamples {
			asked := time.Since(began)
			at, err := clock(ctx)
			if err != nil {
				return 0, 0, err
			}
			if half := (time.Since(began) - asked) / 2; bound == 0 || half < bound {
				ahead, bound = at.Sub(began.Add(asked+half)), half
			}
		}
		return ahead, bound, nil
	}
	databaseAhead, databaseBound, err := ahead(database)
	if err != nil {
		return clockDifference{}, fmt.Errorf("read the database's clock: %w", err)
	}
	streamAhead, streamBound, err := ahead(stream)
	if err != nil {
		return clockDifference{}, fmt.Errorf("read the stream's clock: %w", err)
	}
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	return clockDifference{At: began.UTC(), StreamMinusDatabaseMS: ms(streamAhead - databaseAhead), BoundMS: ms(streamBound + databaseBound)}, nil
}

func readStreamMessages(ctx context.Context, nc *nats.Conn, end *streamTimesEnd, lastSeq uint64, keep func(streamMessage) error) error {
	js, err := nc.JetStream()
	if err != nil {
		return fmt.Errorf("jetstream: %w", err)
	}
	sub, err := js.SubscribeSync("", nats.BindStream(end.Stream), nats.OrderedConsumer(), nats.StartTime(end.From))
	if err != nil {
		return fmt.Errorf("read stream %s from %s: %w", end.Stream, end.From.Format(time.RFC3339), err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := sub.SetPendingLimits(-1, -1); err != nil {
		return err
	}
	for end.LastSeq < lastSeq {
		next, cancel := context.WithTimeout(ctx, streamTimesAnswer)
		msg, err := sub.NextMsgWithContext(next)
		cancel()
		if err != nil {
			return fmt.Errorf("stream %s gave no message after %d, and its last is %d: %w", end.Stream, end.LastSeq, lastSeq, err)
		}
		about, err := msg.Metadata()
		if err != nil {
			return fmt.Errorf("a message of stream %s says nothing of itself: %w", end.Stream, err)
		}
		var envelope struct {
			EventID string `json:"event_id"`
		}
		if json.Unmarshal(msg.Data, &envelope) != nil || envelope.EventID == "" {
			end.NoEventID++
		}
		if end.Messages == 0 {
			end.FirstSeq = about.Sequence.Stream
		}
		end.Messages++
		end.LastSeq = about.Sequence.Stream
		if err := keep(streamMessage{Seq: about.Sequence.Stream, StoredAt: about.Timestamp.UTC(), Subject: msg.Subject,
			MsgID: msg.Header.Get(nats.MsgIdHdr), EventID: envelope.EventID}); err != nil {
			return err
		}
		if about.NumPending == 0 {
			break
		}
	}
	return nil
}

func streamTimesProblems(end streamTimesEnd, before, after streamState) []string {
	problems := []string{}
	if after.State.FirstSeq > 1 && !after.State.FirstAt.Before(end.From) {
		problems = append(problems, fmt.Sprintf("the stream begins at message %d, stored at %s, so what it stored before that in the window is gone",
			after.State.FirstSeq, after.State.FirstAt.UTC().Format(time.RFC3339Nano)))
	}
	if before.Cluster.Leader != after.Cluster.Leader {
		problems = append(problems, fmt.Sprintf("the stream's leader was %s before the read and %s after it, so two clocks stamped its messages", before.Cluster.Leader, after.Cluster.Leader))
	}
	if since := after.Cluster.LeaderSince; since != nil && since.After(end.Window.From) {
		problems = append(problems, fmt.Sprintf("%s leads the stream since %s, after the window began, so another clock stamped its earlier messages", after.Cluster.Leader, since.UTC().Format(time.RFC3339Nano)))
	}
	return problems
}

func recordStreamTimes(ctx context.Context, conn *pgx.Conn, nc *nats.Conn, window reportWindow, out *os.File) (streamTimesEnd, error) {
	end := streamTimesEnd{Stream: testnatsstream.NotificationsStream, Window: window, From: window.From.Add(-streamTimesLead)}
	database := func(ctx context.Context) (at time.Time, err error) {
		return at, conn.QueryRow(ctx, "select clock_timestamp()").Scan(&at)
	}
	stream := func(ctx context.Context) (time.Time, error) {
		s, err := readStreamState(ctx, nc)
		return s.At, err
	}
	compare := func() error {
		difference, err := compareClocks(ctx, database, stream)
		end.Clocks = append(end.Clocks, difference)
		return err
	}
	if err := compare(); err != nil {
		return end, err
	}
	before, err := readStreamState(ctx, nc)
	if err != nil {
		return end, err
	}
	z := gzip.NewWriter(out)
	lines := json.NewEncoder(z)
	if err := readStreamMessages(ctx, nc, &end, before.State.LastSeq, func(m streamMessage) error { return lines.Encode(m) }); err != nil {
		return end, err
	}
	after, err := readStreamState(ctx, nc)
	if err != nil {
		return end, err
	}
	if err := compare(); err != nil {
		return end, err
	}
	end.Problems = streamTimesProblems(end, before, after)
	if err := lines.Encode(map[string]streamTimesEnd{"end": end}); err != nil {
		return end, err
	}
	return end, z.Close()
}

func runStreamTimes(args []string) error {
	fs := newCommandFlagSet("stream-times", "-pg-file <path> -nats <url> -step <step dir>",
		"Writes "+streamTimesFile+" into the step: one line for each message that the stream stored from "+streamTimesLead.String()+" before the\n"+
			"step's window until now, with its sequence, the time at which the stream stored it, its subject, its message\n"+
			"id and the event_id of its envelope. The last line, \"end\", counts them, gives the difference of the stream's\n"+
			"clock and the database's before and after the read, each with its bound, and names what the record cannot show.")
	var pg, pgFile string
	fs.StringVar(&pgFile, "pg-file", "", "file holding the Postgres URL of the copy's dispatch database (required)")
	natsURL := fs.String("nats", "", "URL of the copy's NATS (required)")
	step := fs.String("step", "", "the step directory, whose meta.json names the window (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if pgFile == "" || *natsURL == "" || *step == "" {
		return errors.New("-pg-file, -nats and -step are required")
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	meta, err := readStepMeta(*step)
	if err != nil {
		return err
	}
	ws, we, err := stepWindow(meta)
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect to the copy's database: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	nc, err := nats.Connect(*natsURL, nats.Name("loadgen-stream-times"), nats.Timeout(5*time.Second))
	if err != nil {
		return fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	defer nc.Close()
	path := filepath.Join(*step, streamTimesFile)
	out, err := os.Create(path + ".tmp")
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	end, err := recordStreamTimes(ctx, conn, nc, reportWindow{From: ws, To: we}, out)
	if err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	lg := newLogger("stream-times")
	lg.Printf("wrote %s: %d messages, %d to %d; the stream's clock less the database's is %.3f ms within %.3f ms before the read, %.3f ms within %.3f ms after it", path,
		end.Messages, end.FirstSeq, end.LastSeq, end.Clocks[0].StreamMinusDatabaseMS, end.Clocks[0].BoundMS, end.Clocks[1].StreamMinusDatabaseMS, end.Clocks[1].BoundMS)
	for _, problem := range end.Problems {
		lg.Printf("PROBLEM: %s", problem)
	}
	return nil
}
