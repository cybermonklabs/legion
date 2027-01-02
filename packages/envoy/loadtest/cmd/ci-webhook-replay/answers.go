package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	answerHeadObjects = 250
	answerFirstID     = 1_000_000_000
	answerFirstHead   = 0xc1000000
	answerNeed        = "11"
)

type answerObject struct {
	kind       string
	id, parent int64
	attempt    int
	head       int
}

func (o answerObject) repo() (id int, name string) {
	if o.head%8 == 7 {
		return 2, "ci-events/other"
	}
	return 1, "ci-events/repo"
}

func (o answerObject) sha() string { return fmt.Sprintf("%040x", answerFirstHead+o.head) }

func answerObjectAt(i int) answerObject {
	head, slot := i/answerHeadObjects, i%answerHeadObjects
	first := int64(answerFirstID + head*answerHeadObjects)
	o := answerObject{id: first + int64(slot), parent: first + 1 + int64((slot-9)/2%8), head: head}
	switch {
	case slot == 0:
		o.kind, o.attempt, o.parent = contracts.GithubWorkflowRun, 1, first+1
	case slot < 9:
		o.kind = contracts.GithubCheckSuite
	case slot%2 == 1:
		o.kind = contracts.GithubCheckRun
	default:
		o.kind, o.id, o.parent = contracts.GithubWorkflowJob, o.id-1, first
	}
	return o
}

func (o answerObject) body(at time.Time) json.RawMessage {
	repoID, repo := o.repo()
	started, ended := at.Add(-time.Minute).UTC().Format(time.RFC3339), at.UTC().Format(time.RFC3339)
	switch o.kind {
	case contracts.GithubWorkflowRun:
		return fmt.Appendf(nil, `{"id":%d,"run_attempt":1,"check_suite_id":%d,"head_sha":%q,"head_branch":"feature","event":"pull_request",`+
			`"path":".github/workflows/ci.yaml","status":"completed","conclusion":"success","run_started_at":%q,"updated_at":%q,`+
			`"repository":{"id":%d,"full_name":%q,"default_branch":"main"}}`, o.id, o.parent, o.sha(), started, ended, repoID, repo)
	case contracts.GithubCheckSuite:
		return fmt.Appendf(nil, `{"id":%d,"head_sha":%q,"head_branch":"feature","status":"completed","conclusion":"success",`+
			`"latest_check_runs_count":15,"created_at":%q,"updated_at":%q,"app":{"id":15368,"slug":"github-actions"},`+
			`"repository":{"id":%d},"pull_requests":[{"number":1}]}`, o.id, o.sha(), started, ended, repoID)
	case contracts.GithubCheckRun:
		return fmt.Appendf(nil, `{"id":%d,"name":"job-%d","head_sha":%q,"status":"completed","conclusion":"success","started_at":%q,`+
			`"completed_at":%q,"html_url":"https://github.com/%s/actions/runs/%d/job/%d","app":{"id":15368,"slug":"github-actions"},`+
			`"check_suite":{"id":%d},"output":{"title":null,"summary":null}}`, o.id, o.id, o.sha(), started, ended, repo, o.parent, o.id, o.parent)
	}
	return fmt.Appendf(nil, `{"id":%d,"run_id":%d,"run_attempt":1,"head_sha":%q,"status":"completed","conclusion":"success",`+
		`"started_at":%q,"completed_at":%q}`, o.id, o.parent, o.sha(), started, ended)
}

func (o answerObject) envelope(boundary uint64, epoch int64, at time.Time) contracts.Envelope {
	_, repo := o.repo()
	return contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: o.kind, Repo: repo, ObjectID: o.id, Attempt: o.attempt, Need: answerNeed, HeadSHA: o.sha(), Reason: contracts.RepairOverdue,
		Boundary: boundary, BoundaryEpoch: epoch, ReadAt: at, Status: 200, Phase: contracts.RepairPhaseObject, Body: o.body(at),
	})
}

type answerPass struct {
	Pass             int       `json:"pass"`
	Answers          int       `json:"answers"`
	Began            time.Time `json:"began"`
	PublishSeconds   float64   `json:"publish_seconds"`
	DispatchSeconds  float64   `json:"dispatch_seconds"`
	ListenerSeconds  float64   `json:"listener_seconds"`
	DispatchWaiting  uint64    `json:"dispatch_waiting_at_next_pass"`
	ListenerWaiting  uint64    `json:"listener_waiting_at_next_pass"`
	last             uint64
	dispatch, listen time.Time
}

type answerSample struct {
	Time            time.Time `json:"time"`
	CopiesApplied   uint64    `json:"copies_applied"`
	AnswersApplied  uint64    `json:"answers_applied"`
	ListenerFloor   uint64    `json:"listener_floor"`
	DispatchPending uint64    `json:"dispatch_pending"`
	ListenerPending uint64    `json:"listener_pending"`
	StreamBytes     uint64    `json:"stream_bytes"`
}

const (
	notificationStream = "ENVOY_NOTIFICATIONS"
	answersDurable     = "dispatch-ci-notifications"
	listenerDurable    = "listener-ci-repairs"
	copiesPosition     = "dispatch-ci-copies"
)

func readAnswerSample(ctx context.Context, conn *pgx.Conn, js jetstream.JetStream) (answerSample, error) {
	var s answerSample
	var copies, answers int64
	if err := conn.QueryRow(ctx, `select coalesce(max(last_applied_seq) filter (where durable = $1), 0),
		coalesce(max(last_applied_seq) filter (where durable = $2), 0) from ci_event_positions where worker = 0`,
		copiesPosition, answersDurable).Scan(&copies, &answers); err != nil {
		return s, err
	}
	s.Time, s.CopiesApplied, s.AnswersApplied = time.Now().UTC(), uint64(copies), uint64(answers)
	dispatch, err := js.Consumer(ctx, notificationStream, answersDurable)
	if err != nil {
		return s, err
	}
	listener, err := js.Consumer(ctx, notificationStream, listenerDurable)
	if err != nil {
		return s, err
	}
	stream, err := js.Stream(ctx, notificationStream)
	if err != nil {
		return s, err
	}
	answering, repairing := dispatch.CachedInfo(), listener.CachedInfo()
	s.DispatchPending = answering.NumPending + uint64(answering.NumAckPending)
	s.ListenerPending, s.ListenerFloor = repairing.NumPending+uint64(repairing.NumAckPending), repairing.AckFloor.Stream
	s.StreamBytes = stream.CachedInfo().State.Bytes
	return s, nil
}

func publishAnswers(ctx context.Context, js jetstream.JetStream, from, to int, boundary uint64, epoch int64) (last uint64, err error) {
	for i := from; i < to; i++ {
		item := answerObjectAt(i).envelope(boundary, epoch, time.Now())
		data, err := json.Marshal(item)
		if err != nil {
			return last, err
		}
		ack, err := js.Publish(ctx, item.Topic, data, jetstream.WithMsgID(item.SourceEventID))
		if err != nil {
			return last, fmt.Errorf("publish answer %d: %w", i, err)
		}
		last = max(last, ack.Sequence)
	}
	return last, nil
}

func answers(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("answers", flag.ContinueOnError)
	url := fs.String("nats", "", "a NATS server URL")
	database := fs.String("database", "", "Dispatch's database")
	receipts := fs.Int("receipts", 0, "how many receipts fill.sql wrote")
	perPass := fs.Int("answers", 0, "answers in a pass")
	passes := fs.Int("passes", 1, "how many passes")
	every := fs.Duration("every", 4*time.Minute+30*time.Second, "time from one pass's start to the next")
	out := fs.String("out", "", "the passes' JSONL to write")
	samplesOut := fs.String("samples", "", "the samples' JSONL to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *url == "" || *database == "" || *out == "" || *samplesOut == "" || *perPass < 5 || *passes < 1 || *every <= 0 {
		return errors.New("answers needs -nats, -database, -receipts, -answers of at least 5, -out and -samples")
	}
	if *perPass**passes > *receipts {
		return fmt.Errorf("%d passes of %d answers need more than %d receipts", *passes, *perPass, *receipts)
	}
	nc, err := nats.Connect(*url)
	if err != nil {
		return err
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		return err
	}
	copies, err := js.Stream(ctx, copyStream)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, *database)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.Background()) }()
	passFile, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer passFile.Close()
	sampleFile, err := os.Create(*samplesOut)
	if err != nil {
		return err
	}
	defer sampleFile.Close()
	samples := json.NewEncoder(sampleFile)

	epoch, boundary := copies.CachedInfo().Created.UnixMicro(), uint64(*receipts)
	done := make([]*answerPass, *passes)
	var mu sync.Mutex
	failed := make(chan error, *passes)
	start := time.Now()
	for i := range *passes {
		go func() {
			if err := sleepUntil(ctx, start.Add(time.Duration(i)**every)); err != nil {
				return
			}
			pass := &answerPass{Pass: i + 1, Answers: *perPass, Began: time.Now().UTC()}
			first, last := i**perPass, (i+1)**perPass
			split := first + *perPass*4/5
			var seqs [2]uint64
			var errs [2]error
			var both sync.WaitGroup
			both.Go(func() { seqs[0], errs[0] = publishAnswers(ctx, js, first, split, boundary, epoch) })
			both.Go(func() { seqs[1], errs[1] = publishAnswers(ctx, js, split, last, boundary, epoch) })
			both.Wait()
			if err := errors.Join(errs[0], errs[1]); err != nil {
				failed <- err
				return
			}
			pass.PublishSeconds, pass.last = time.Since(pass.Began).Seconds(), max(seqs[0], seqs[1])
			mu.Lock()
			done[i] = pass
			mu.Unlock()
		}()
	}
	end := start.Add(time.Duration(*passes) * *every)
	for time.Now().Before(end) {
		select {
		case err := <-failed:
			return err
		default:
		}
		s, err := readAnswerSample(ctx, conn, js)
		if err != nil {
			return err
		}
		if err := samples.Encode(s); err != nil {
			return err
		}
		mu.Lock()
		takeSample(done, s, *every)
		mu.Unlock()
		if err := sleepUntil(ctx, time.Now().Add(250*time.Millisecond)); err != nil {
			return err
		}
	}
	mu.Lock()
	defer mu.Unlock()
	lines := json.NewEncoder(passFile)
	var late []string
	for i, pass := range done {
		if pass == nil {
			late = append(late, fmt.Sprintf("pass %d was not published in time", i+1))
			continue
		}
		if pass.dispatch.IsZero() || pass.DispatchSeconds > every.Seconds() {
			late = append(late, fmt.Sprintf("pass %d: Dispatch had not applied it after %v", pass.Pass, *every))
		}
		if pass.listen.IsZero() || pass.ListenerSeconds > every.Seconds() {
			late = append(late, fmt.Sprintf("pass %d: the listener had not taken it after %v", pass.Pass, *every))
		}
		if err := lines.Encode(pass); err != nil {
			return err
		}
	}
	var settled int
	if err := conn.QueryRow(ctx, `select count(*) from ci_receipt_debts where stream_epoch = $1 and answered_through > 0`, epoch).Scan(&settled); err != nil {
		return err
	}
	if want := *perPass * *passes; settled != want {
		late = append(late, fmt.Sprintf("%d receipts are answered, want %d", settled, want))
	}
	if len(late) > 0 {
		return errors.New(strings.Join(late, "\n"))
	}
	return nil
}

func takeSample(passes []*answerPass, s answerSample, every time.Duration) {
	for _, pass := range passes {
		if pass == nil {
			continue
		}
		if pass.dispatch.IsZero() && s.AnswersApplied >= pass.last {
			pass.dispatch, pass.DispatchSeconds = s.Time, s.Time.Sub(pass.Began).Seconds()
		}
		if pass.listen.IsZero() && s.ListenerFloor >= pass.last {
			pass.listen, pass.ListenerSeconds = s.Time, s.Time.Sub(pass.Began).Seconds()
		}
		if s.Time.Before(pass.Began.Add(every)) {
			pass.DispatchWaiting, pass.ListenerWaiting = s.DispatchPending, s.ListenerPending
		}
	}
}

func sleepUntil(ctx context.Context, at time.Time) error {
	timer := time.NewTimer(time.Until(at))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
