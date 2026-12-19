package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const floodPrefix = "flood."

func readStreamMsgs(ctx context.Context, js jetstream.JetStream, name string, fromSeq uint64, each func(jetstream.Msg, *jetstream.MsgMetadata)) (*jetstream.StreamInfo, uint64, error) {
	stream, err := js.Stream(ctx, name)
	if err != nil {
		return nil, 0, err
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return nil, 0, err
	}
	var read uint64
	if info.State.Msgs == 0 || info.State.LastSeq < fromSeq {
		return info, 0, nil
	}
	cons, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: max(fromSeq, info.State.FirstSeq)})
	if err != nil {
		return nil, 0, err
	}
	iter, err := cons.Messages()
	if err != nil {
		return nil, 0, err
	}
	defer iter.Stop()
	for {
		msg, err := iter.Next()
		if err != nil {
			return info, read, fmt.Errorf("read %s after %d messages: %w", name, read, err)
		}
		meta, _ := msg.Metadata()
		read++
		each(msg, meta)
		if meta == nil || meta.Sequence.Stream >= info.State.LastSeq {
			break
		}
	}
	return info, read, nil
}

// readTimeout bounds one whole read of a stream: a load phase's stream holds hundreds of thousands
// of messages.
const readTimeout = 60 * time.Minute

func adminJetStream(dir string) (*natsgo.Conn, jetstream.JetStream, error) {
	conn, err := adminConn(dir)
	if err != nil {
		return nil, nil, err
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	return conn, js, nil
}

// notif reads every message of the notification stream (bus.Stream) and writes, for each whose
// message id is github.<GUID>:<topic> of a delivery in -answers, one JSON line with its subject,
// message id and envelope without its volatile fields, sorted by message id, so two listeners'
// lines can be compared; it prints, for each delivery, how many messages it has against the
// envelopes contracts.GithubEnvelopes gives its body, and ends with "notif: TOTAL deliveries=<n>
// as_given=<n> problems=<n>". verify judges the GitHub lane of the deliveries answered 2xx; notif
// is the line dump two listeners' runs are compared by, and the count for a delivery answered 5xx.
func notif(args []string) error {
	fs := flag.NewFlagSet("notif", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	bodyDirs := fs.String("bodies", "", "the comma-separated directories of the bodies sent")
	answersFile := fs.String("answers", "", "the comma-separated answers files")
	out := fs.String("out", "", "one JSON line per message")
	_ = fs.Parse(args)
	// A read that fails leaves no file of an earlier read for a script to judge.
	if err := os.Remove(*out); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	bodies, err := bodiesIn(list(*bodyDirs))
	if err != nil {
		return err
	}
	answers, err := readAnswers(*answersFile)
	if err != nil {
		return err
	}
	byGUID := map[string]sentLine{}
	for _, a := range answers {
		byGUID[a.GUID] = a
	}
	conn, js, err := adminJetStream(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	type line struct {
		Subject  string         `json:"subject"`
		MsgID    string         `json:"msg_id"`
		Envelope map[string]any `json:"envelope"`
	}
	var lines []line
	count := map[string]int{}
	ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
	defer cancel()
	_, _, err = readStreamMsgs(ctx, js, bus.Stream, 1, func(msg jetstream.Msg, _ *jetstream.MsgMetadata) {
		id := msg.Headers().Get(natsgo.MsgIdHdr)
		key, _, _ := strings.Cut(id, ":")
		guid, ok := strings.CutPrefix(key, "github.")
		if !ok {
			return
		}
		if _, known := byGUID[guid]; !known {
			return
		}
		count[guid]++
		var env map[string]any
		_ = json.Unmarshal(msg.Data(), &env)
		for _, volatile := range []string{"event_id", "trace_id", "issued_at", "expires_at", "kept_at"} {
			delete(env, volatile)
		}
		lines = append(lines, line{Subject: msg.Subject(), MsgID: id, Envelope: env})
	})
	if err != nil {
		return err
	}
	slices.SortFunc(lines, func(a, b line) int { return strings.Compare(a.MsgID, b.MsgID) })
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, l := range lines {
		b, _ := json.Marshal(l)
		_, _ = f.Write(append(b, '\n'))
	}
	total, asGiven, bad := 0, 0, 0
	for _, a := range deliveries(answers) {
		total++
		want := githubLaneEnvelopes(a.Event, a.GUID, bodies[a.File])
		verdict := "ok"
		if bodies[a.File] == nil || count[a.GUID] != want {
			verdict = "PROBLEM"
			bad++
		} else {
			asGiven++
		}
		fmt.Printf("notif: %s %s %s: %d messages on %s, GithubEnvelopes gives %d: %s\n", a.Event, a.File, a.GUID, count[a.GUID], bus.Stream, want, verdict)
	}
	fmt.Printf("notif: TOTAL deliveries=%d as_given=%d problems=%d\n", total, asGiven, bad)
	return nil
}

func githubLaneEnvelopes(event, delivery string, body []byte) int {
	var input map[string]any
	_ = json.Unmarshal(body, &input)
	return len(contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: input, EventID: "e", TraceID: "t"}, "@legion"))
}

// githubLaneTopics is the sorted topics of the envelopes contracts.GithubEnvelopes gives body.
func githubLaneTopics(event string, body []byte) []string {
	var input map[string]any
	_ = json.Unmarshal(body, &input)
	var topics []string
	for _, env := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: "d", Body: input, EventID: "e", TraceID: "t"}, "@legion") {
		topics = append(topics, env.Topic)
	}
	slices.Sort(topics)
	return topics
}

type watchLine struct {
	subject string
	msgID   string
}

func readWatch(path string) ([]watchLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []watchLine
	lines := bufio.NewScanner(f)
	lines.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for lines.Scan() {
		parts := strings.Split(lines.Text(), "\t")
		if len(parts) < 4 {
			continue
		}
		out = append(out, watchLine{subject: parts[1], msgID: parts[3]})
	}
	return out, lines.Err()
}

// order reads apiwatch's lines and, for each delivery of -answers, writes the order in which the
// admin's subscription saw its publishes on the wire: G for one on GitHub's lane
// (notifications.github., message id github.<GUID>:<topic>), C for one on the CI lane
// (notifications.ci., message id <GUID>). Each post of the delivery is one attempt, so a delivery
// sent twice whose GitHub lane goes first reads G…GC G…GC: every C closes an attempt whose own
// GitHub-lane publishes, as many as the delivery has distinct GitHub-lane topics, all came first,
// and no GitHub-lane publish follows the last C. It ends with "order: TOTAL both_lanes=<n>
// github_first=<n> problems=<n>", both_lanes counting the deliveries published on both lanes.
func order(args []string) error {
	fs := flag.NewFlagSet("order", flag.ExitOnError)
	watchFile := fs.String("watch", "", "apiwatch's -lanes output")
	answersFile := fs.String("answers", "", "the comma-separated answers files")
	_ = fs.Parse(args)
	watch, err := readWatch(*watchFile)
	if err != nil {
		return err
	}
	answers, err := readAnswers(*answersFile)
	if err != nil {
		return err
	}
	both, first, bad := 0, 0, 0
	for _, a := range deliveries(answers) {
		var sequence strings.Builder
		topics := map[string]bool{}
		for _, w := range watch {
			switch {
			case strings.HasPrefix(w.subject, contracts.GithubTopicPrefix) && strings.HasPrefix(w.msgID, "github."+a.GUID+":"):
				sequence.WriteByte('G')
				topics[w.subject] = true
			case strings.HasPrefix(w.subject, contracts.CITopicPrefix) && w.msgID == a.GUID:
				sequence.WriteByte('C')
			}
		}
		s := sequence.String()
		ciLane := strings.Contains(s, "C")
		verdict := "n/a"
		switch {
		case len(topics) == 0 && ciLane:
			verdict = "CI lane alone"
		case len(topics) > 0 && !ciLane:
			verdict = "GitHub lane alone"
		case len(topics) > 0:
			both++
			githubFirst := true
			attempts := strings.Split(s, "C")
			for i, attempt := range attempts {
				last := i == len(attempts)-1
				if (!last && len(attempt) != len(topics)) || (last && attempt != "") {
					githubFirst = false
				}
			}
			if githubFirst {
				verdict = "GitHub lane first in every attempt"
				first++
			} else {
				verdict = "PROBLEM: an attempt's CI-lane publish is not preceded by all of its GitHub-lane publishes"
				bad++
			}
		}
		fmt.Printf("order: %s %s %s: %s (GitHub-lane topics %d): %s\n", a.Event, a.File, a.GUID, s, len(topics), verdict)
	}
	fmt.Printf("order: TOTAL both_lanes=%d github_first=%d problems=%d\n", both, first, bad)
	return nil
}

// apiwatch writes one line per message the admin sees on the JetStream API, and with -lanes on
// both lanes too: the time it saw it in nanoseconds, its subject, its size and its message id,
// tab-separated.
func apiwatch(args []string) error {
	fs := flag.NewFlagSet("apiwatch", flag.ExitOnError)
	dir := fs.String("dir", "", "setup's directory")
	out := fs.String("out", "", "the watch file")
	lanes := fs.Bool("lanes", false, "also watch notifications.ci.> and notifications.github.>")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	lines := make(chan string, 65536)
	subjects := []string{"$JS.API.>"}
	if *lanes {
		subjects = append(subjects, contracts.CITopicPrefix+">", contracts.GithubTopicPrefix+">")
	}
	for _, subject := range subjects {
		if _, err := conn.Subscribe(subject, func(m *natsgo.Msg) {
			id := ""
			if m.Header != nil {
				id = m.Header.Get(natsgo.MsgIdHdr)
			}
			lines <- strconv.FormatInt(time.Now().UnixNano(), 10) + "\t" + m.Subject + "\t" + strconv.Itoa(len(m.Data)) + "\t" + id
		}); err != nil {
			return err
		}
	}
	if err := conn.Flush(); err != nil {
		return err
	}
	fmt.Println("apiwatch: ready")
	for {
		select {
		case <-ctx.Done():
			for {
				select {
				case line := <-lines:
					_, _ = f.WriteString(line + "\n")
				default:
					return nil
				}
			}
		case line := <-lines:
			_, _ = f.WriteString(line + "\n")
		}
	}
}
