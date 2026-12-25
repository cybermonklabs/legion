package envoyload

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"time"
)

// ObservationParts names event parts containing individual observations. Count includes null
// observations, not just the samples contributing to a latency summary.
type ObservationParts struct {
	Parts []string `json:"parts"`
	Count int      `json:"count"`
}

// ScheduledAt is when the step's schedule had the request's action due, nil for a request no
// schedule made. An action that makes several requests gives each the same time.
type workloadAnswer struct {
	RequestID   uint64     `json:"request_id"`
	ScheduledAt *time.Time `json:"scheduled_at,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	At          time.Time  `json:"answered_at"`
	Kind        string     `json:"request_kind"`
	Status      string     `json:"status"`
	MS          float64    `json:"answer_ms"`
	Phase       *string    `json:"phase"`
	Step        *int       `json:"step"`
	Window      string     `json:"window"`
	SessionID   *string    `json:"session_id"`
	Topic       *string    `json:"topic"`
	Route       *string    `json:"route"`
	DeliveryID  *string    `json:"delivery_id"`
	Transport   string     `json:"transport,omitempty"`
	Subject     *string    `json:"subject,omitempty"`
	StreamSeq   *uint64    `json:"stream_seq,omitempty"`
}

const (
	answerHTTP      = "http"
	answerJetStream = "nats_jetstream"
	answerCore      = "nats_core"
)

const (
	answerPubAck       = "pub_ack"
	answerFlushed      = "flushed"
	answerPublishError = "publish_error"
)

func answerOutcomeValid(answer workloadAnswer) bool {
	switch answer.Transport {
	case "", answerHTTP:
		status, err := strconv.Atoi(answer.Status)
		return answer.Subject == nil && answer.StreamSeq == nil &&
			(answer.Status == "transport_error" || len(answer.Status) == 3 && err == nil && status >= 100 && status <= 599)
	case answerJetStream, answerCore:
		if answer.Kind != "publish" || answer.Subject == nil || *answer.Subject == "" ||
			answer.SessionID != nil || answer.Topic != nil || answer.Route != nil || answer.DeliveryID != nil {
			return false
		}
		switch answer.Status {
		case answerPubAck:
			return answer.Transport == answerJetStream && answer.StreamSeq != nil && *answer.StreamSeq > 0
		case answerFlushed:
			return answer.Transport == answerCore && answer.StreamSeq == nil
		case answerPublishError:
			return answer.StreamSeq == nil
		}
	}
	return false
}

func (answer *workloadAnswer) answered(start, end time.Time) {
	took := end.Sub(start)
	answer.StartedAt = start.UTC()
	answer.At = answer.StartedAt.Add(took)
	answer.MS = float64(took) / float64(time.Millisecond)
}

func scopeAnswer(ctx context.Context, answer *workloadAnswer) {
	if scope, ok := ctx.Value(answerScopeKey{}).(answerScope); ok {
		answer.Phase, answer.Step, answer.Window = new(scope.phase), new(scope.step), "preparation"
	} else {
		answer.Window = "outside_phase"
	}
	if due, ok := ctx.Value(scheduledAtKey{}).(time.Time); ok {
		answer.ScheduledAt = new(due.UTC())
	}
}

func (w *loadWorkload) nativeAnswer(ctx context.Context, transport, subject string) workloadAnswer {
	answer := workloadAnswer{RequestID: w.answerID.Add(1), Kind: "publish", Transport: transport, Subject: new(subject)}
	scopeAnswer(ctx, &answer)
	return answer
}

func (w *loadWorkload) publishStored(ctx context.Context, subject string, data []byte) error {
	answer := w.nativeAnswer(ctx, answerJetStream, subject)
	start := time.Now()
	ack, err := w.js.Publish(ctx, subject, data)
	end := time.Now()
	answer.Status = answerPublishError
	if err == nil {
		answer.Status, answer.StreamSeq = answerPubAck, new(ack.Sequence)
	}
	answer.answered(start, end)
	w.recordAnswer(answer)
	return err
}

func (w *loadWorkload) publishOffered(ctx context.Context, subject string, envelope any) error {
	answer := w.nativeAnswer(ctx, answerJetStream, subject)
	start := time.Now()
	ack, err := w.js.Publish(ctx, subject, workloadRaw(envelope))
	end := time.Now()
	answer.Status = answerPublishError
	if err == nil {
		answer.Status, answer.StreamSeq = answerPubAck, new(ack.Sequence)
		w.mu.Lock()
		w.publishAcks = append(w.publishAcks, end.Sub(start))
		w.mu.Unlock()
	}
	answer.answered(start, end)
	w.recordAnswer(answer)
	return err
}

type corePublisher interface {
	Publish(subject string, data []byte) error
	FlushTimeout(timeout time.Duration) error
}

func (w *loadWorkload) publishFlushed(ctx context.Context, conn corePublisher, subject string, data []byte) error {
	answer := w.nativeAnswer(ctx, answerCore, subject)
	start := time.Now()
	err := conn.Publish(subject, data)
	if err == nil {
		err = conn.FlushTimeout(5 * time.Second)
	}
	end := time.Now()
	answer.Status = answerPublishError
	if err == nil {
		answer.Status = answerFlushed
	}
	answer.answered(start, end)
	w.recordAnswer(answer)
	return err
}

type answerScope struct {
	phase string
	step  int
}
type answerScopeKey struct{}
type replayAnswerKey struct{}

type replayAnswerTransport struct{ base http.RoundTripper }

func (t replayAnswerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req.WithContext(context.WithValue(req.Context(), replayAnswerKey{}, true)))
}

const answerBatchSize = 256

func (w *loadWorkload) recordAnswer(answer workloadAnswer) {
	w.mu.Lock()
	w.answers = append(w.answers, answer)
	var batch []workloadAnswer
	if len(w.answers) == answerBatchSize {
		batch, w.answers = w.answers, make([]workloadAnswer, 0, answerBatchSize)
		w.answerSpills.Add(1)
	}
	w.mu.Unlock()
	if batch == nil {
		return
	}
	defer w.answerSpills.Done()
	w.answerFileMu.Lock()
	err := w.spillAnswers(batch)
	w.answerFileMu.Unlock()
	if err != nil {
		w.mu.Lock()
		w.answerErr = errors.Join(w.answerErr, err)
		w.mu.Unlock()
	}
}

func (w *loadWorkload) spillAnswers(batch []workloadAnswer) error {
	if len(batch) == 0 {
		return nil
	}
	if w.answerFile == nil {
		file, err := os.CreateTemp(w.oc.WorkDir, "request-answers-*.jsonl")
		if err != nil {
			return err
		}
		w.answerFile = file
	}
	buffer := bufio.NewWriter(w.answerFile)
	encoder := json.NewEncoder(buffer)
	for _, answer := range batch {
		if err := encoder.Encode(answer); err != nil {
			return err
		}
	}
	return buffer.Flush()
}

type answerWindow struct {
	answerScope
	started time.Time
	rampEnd time.Time
	ended   time.Time
}

func (window *answerWindow) contains(answer workloadAnswer) bool {
	return window != nil && answer.Phase != nil && answer.Step != nil && *answer.Phase == window.phase && *answer.Step == window.step
}

// sinceScheduled is an answer's time from when its schedule had it due, for an action due in the
// steady window. It counts an answer that came after the window's end too: those of a stall at the
// end are the slowest the step saw.
func (window *answerWindow) sinceScheduled(answer workloadAnswer) (float64, bool) {
	due := answer.ScheduledAt
	if !window.contains(answer) || due == nil || due.Before(window.rampEnd) || !due.Before(window.ended) {
		return 0, false
	}
	return float64(answer.At.Sub(*due)) / float64(time.Millisecond), true
}

func (window *answerWindow) label(answer workloadAnswer) string {
	switch {
	case !window.contains(answer):
		return answer.Window
	case answer.At.Before(window.started):
		return "preparation"
	case answer.At.Before(window.rampEnd):
		return "ramp"
	case answer.At.Before(window.ended):
		return "steady"
	default:
		return "settle"
	}
}

// answerPartBound is how long one part of a step's answers may take to store. The parts have no
// bound together: their number grows with the load, and a cut would lose the answers of the
// largest steps alone.
const answerPartBound = 30 * time.Second

// writeAnswers stores the answers recorded since the last call, those of a step that was cut as
// well, and sums the ones of window.
func (w *loadWorkload) writeAnswers(ctx context.Context, window *answerWindow) (R3Answers, ObservationParts, error) {
	ctx = context.WithoutCancel(ctx)
	w.answerSpills.Wait()
	w.answerFileMu.Lock()
	defer w.answerFileMu.Unlock()
	w.mu.Lock()
	batch, priorErr := w.answers, w.answerErr
	w.answers, w.answerErr = make([]workloadAnswer, 0, answerBatchSize), nil
	w.mu.Unlock()
	err := w.spillAnswers(batch)
	file := w.answerFile
	w.answerFile = nil
	if file != nil {
		defer func() {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}()
	}
	result := R3Answers{}
	summaries := map[string]*AnswerSummary{"send_direct": &result.SendDirect, "send_role": &result.SendRole, "publish": &result.Publish, "webhook": &result.Webhook}
	samples, scheduled := map[string][]float64{"webhook": w.replayAnswerSamples}, map[string][]float64{}
	for _, summary := range summaries {
		summary.ByStatus = map[string]int{}
	}
	for status, count := range w.replayAnswerStatuses {
		result.Webhook.ByStatus[status] = count
	}
	refs := ObservationParts{Parts: append([]string{}, w.replayParts...), Count: w.replayAnswerCount}
	w.replayParts, w.replayAnswerSamples, w.replayAnswerStatuses, w.replayAnswerCount = nil, nil, nil, 0
	if err != nil || file == nil {
		for kind, summary := range summaries {
			summary.LatencySummary = latencySummary(samples[kind])
		}
		return result, refs, errors.Join(priorErr, err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return result, refs, errors.Join(priorErr, err)
	}
	decoder := json.NewDecoder(bufio.NewReader(file))
	lines := make([]json.RawMessage, 0, replayLinesPerPart)
	count := 0
	flush := func() error {
		if len(lines) == 0 {
			return nil
		}
		partCtx, cancel := context.WithTimeout(ctx, answerPartBound)
		defer cancel()
		w.partMu.Lock()
		ref, err := w.writePart(partCtx, lines)
		if err == nil {
			refs.Parts = append(refs.Parts, ref.Object)
			refs.Count += count
		}
		w.partMu.Unlock()
		lines, count = lines[:0], 0
		return err
	}
	for {
		var answer workloadAnswer
		err := decoder.Decode(&answer)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return result, refs, errors.Join(priorErr, err)
		}
		answer.Window = window.label(answer)
		if window.contains(answer) {
			count++
			if answer.Window == "steady" {
				summary := summaries[answer.Kind]
				summary.ByStatus[answer.Status]++
				samples[answer.Kind] = append(samples[answer.Kind], answer.MS)
			}
			if ms, ok := window.sinceScheduled(answer); ok {
				scheduled[answer.Kind] = append(scheduled[answer.Kind], ms)
			}
		}
		lines = append(lines, workloadRaw(workloadEventLine{answer.At, "request_answer", answer}))
		if len(lines) == replayLinesPerPart {
			if err := flush(); err != nil {
				return result, refs, errors.Join(priorErr, err)
			}
		}
	}
	for kind, summary := range summaries {
		summary.LatencySummary = latencySummary(samples[kind])
		if len(scheduled[kind]) > 0 {
			summary.FromSchedule = new(latencySummary(scheduled[kind]))
		}
	}
	err = flush()
	return result, refs, errors.Join(priorErr, err)
}

func requestAnswerIdentity(req *http.Request, answer *workloadAnswer) {
	scopeAnswer(req.Context(), answer)
	if answer.Kind == "webhook" {
		answer.Route = new(req.URL.Path)
		if id := req.Header.Get("X-GitHub-Delivery"); id != "" {
			answer.DeliveryID = new(id)
		}
		return
	}
	if req.GetBody == nil {
		return
	}
	body, err := req.GetBody()
	if err != nil {
		return
	}
	defer body.Close()
	var target struct {
		Session string `json:"target_session"`
		Topic   string `json:"topic"`
	}
	if json.NewDecoder(body).Decode(&target) != nil {
		return
	}
	if target.Session != "" {
		answer.SessionID = new(target.Session)
	}
	if target.Topic != "" {
		answer.Topic = new(target.Topic)
	}
}

func (w *loadWorkload) writeEventRecord(ctx context.Context, record *EventRecord, step int) error {
	if record.Name == "reconnect_all" || record.Name == "kill_delivering_replica" {
		record.Fields["step"] = step
		kind := "current_again"
		if record.Name == "kill_delivering_replica" {
			kind = "next_delivery"
		}
		refs := ObservationParts{Parts: []string{}}
		record.Fields["timing_observations"] = &refs
		for batch := range slices.Chunk(record.Observations, replayLinesPerPart) {
			lines := make([]json.RawMessage, 0, len(batch))
			for _, observation := range batch {
				observation.Step = new(step)
				lines = append(lines, workloadRaw(workloadEventLine{observation.ThroughAt, kind, observation}))
			}
			w.partMu.Lock()
			ref, err := w.writePart(ctx, lines)
			if err == nil {
				refs.Parts = append(refs.Parts, ref.Object)
				refs.Count += len(lines)
			}
			w.partMu.Unlock()
			if err != nil {
				return err
			}
		}
		record.Observations = nil
	}
	return w.emit(ctx, "event", record)
}
