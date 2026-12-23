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

// workloadAnswer is one answer of the HTTP transport, or one native publish's outcome, before any
// lock or upload can extend its time. Only selected non-secret identifiers are retained, never
// request bodies, payloads, endpoints or authorization.
type workloadAnswer struct {
	RequestID  uint64    `json:"request_id"`
	StartedAt  time.Time `json:"started_at"`
	At         time.Time `json:"answered_at"`
	Kind       string    `json:"request_kind"`
	Status     string    `json:"status"`
	MS         float64   `json:"answer_ms"`
	Phase      *string   `json:"phase"`
	Step       *int      `json:"step"`
	Window     string    `json:"window"`
	SessionID  *string   `json:"session_id"`
	Topic      *string   `json:"topic"`
	Route      *string   `json:"route"`
	DeliveryID *string   `json:"delivery_id"`
	// Transport is answerHTTP, answerJetStream or answerCore. A captured row from before it was
	// written names none and is an HTTP answer. Subject, and StreamSeq of a PubAck, belong to a
	// native publish alone (answerOutcomeValid).
	Transport string  `json:"transport,omitempty"`
	Subject   *string `json:"subject,omitempty"`
	StreamSeq *uint64 `json:"stream_seq,omitempty"`
}

// The transports of a workloadAnswer: the listener's or Dispatch's HTTP API, a JetStream publish,
// and a core NATS publish with its connection's flush.
const (
	answerHTTP      = "http"
	answerJetStream = "nats_jetstream"
	answerCore      = "nats_core"
)

// The outcomes of a native publish, none of them an HTTP status. answerPubAck is JetStream's
// acknowledgement that a stream stored the message, at StreamSeq. answerFlushed is the server's
// answer to the flush the core publish's connection made after it: the server read the publish,
// and nothing acknowledged that a stream stored it. answerPublishError is an error of either.
const (
	answerPubAck       = "pub_ack"
	answerFlushed      = "flushed"
	answerPublishError = "publish_error"
)

// answerOutcomeValid is whether answer's outcome is one its own transport has. An HTTP answer,
// also a captured row that names no transport, has a three-digit HTTP status from 100 to 599 or
// transport_error, and no native identity. A native publish is request kind publish with its
// subject and no HTTP target; its outcome is its own transport's, and only a PubAck has a stream
// sequence.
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

// answered sets answer's times from the operation's start and end, captured before recording.
// Offered publishes include envelope encoding; other native publishes time the call alone. The
// duration is the monotonic one (end.Sub(start)), and the end time written is the start's wall
// time plus that duration, so answered_at less started_at is answer_ms exactly: a wall clock the
// host adjusts between the two readings moves neither the duration nor its agreement with the
// written times.
func (answer *workloadAnswer) answered(start, end time.Time) {
	took := end.Sub(start)
	answer.StartedAt = start.UTC()
	answer.At = answer.StartedAt.Add(took)
	answer.MS = float64(took) / float64(time.Millisecond)
}

// scopeAnswer gives answer the phase and step of ctx's scope, labelled preparation until its
// step's drain labels its window, or outside_phase where ctx has no scope.
func scopeAnswer(ctx context.Context, answer *workloadAnswer) {
	if scope, ok := ctx.Value(answerScopeKey{}).(answerScope); ok {
		answer.Phase, answer.Step, answer.Window = new(scope.phase), new(scope.step), "preparation"
	} else {
		answer.Window = "outside_phase"
	}
}

// nativeAnswer is a native publish's observation before its call: its transport, its subject and
// the step of ctx. It holds no payload.
func (w *loadWorkload) nativeAnswer(ctx context.Context, transport, subject string) workloadAnswer {
	answer := workloadAnswer{RequestID: w.answerID.Add(1), Kind: "publish", Transport: transport, Subject: new(subject)}
	scopeAnswer(ctx, &answer)
	return answer
}

// publishStored publishes data on subject through w.js and records the call as one native
// publish, from just before the call to its PubAck or its error. Retries the SDK makes within
// the call are part of that one publish.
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

// publishOffered times a profile message from before envelope encoding to the publish's return.
// R4's publish_ack keeps only successes, at the same times as their native pub_ack rows.
func (w *loadWorkload) publishOffered(ctx context.Context, subject string, envelope any) error {
	_, err := w.publishOfferedSeq(ctx, subject, envelope)
	return err
}

// publishOfferedSeq is publishOffered, answering the sequence the stream stored the message at.
func (w *loadWorkload) publishOfferedSeq(ctx context.Context, subject string, envelope any) (uint64, error) {
	answer := w.nativeAnswer(ctx, answerJetStream, subject)
	start := time.Now()
	ack, err := w.js.Publish(ctx, subject, workloadRaw(envelope))
	end := time.Now()
	answer.Status = answerPublishError
	var seq uint64
	if err == nil {
		seq = ack.Sequence
		answer.Status, answer.StreamSeq = answerPubAck, new(seq)
		w.publishAcksMu.Lock()
		w.publishAcks = append(w.publishAcks, end.Sub(start))
		w.publishAcksMu.Unlock()
	}
	answer.answered(start, end)
	w.recordAnswer(answer)
	return seq, err
}

// corePublisher is the part of *nats.Conn a core publish uses.
type corePublisher interface {
	Publish(subject string, data []byte) error
	FlushTimeout(timeout time.Duration) error
}

// publishFlushed publishes data on subject through conn, flushes conn, and records the two as
// one native publish, from just before the publish to the flush's answer or the first error.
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

// replayAnswerTransport leaves corpus deliveries to recordReplay, which already retains their
// identity and complete HTTP answer time. They must not become a second transport observation.
type replayAnswerTransport struct{ base http.RoundTripper }

func (t replayAnswerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return t.base.RoundTrip(req.WithContext(context.WithValue(req.Context(), replayAnswerKey{}, true)))
}

// answerBatchSize bounds the raw ledger in memory. Full batches spill to one local file, not to
// object storage. Concurrent callers can each be spilling one batch; no spill holds w.mu.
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

// spillAnswers is called under answerFileMu, never mu. The file is removed after its rows have
// been streamed to event parts. It holds no secrets and belongs to this workload's directory.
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

// answerSpan is a part of a step's window, a margin rung's measured window, whose publish answers
// writeAnswers summarizes into publish as it summarizes the step's steady window.
type answerSpan struct {
	from, to time.Time
	publish  *AnswerSummary
}

// writeAnswers drains a completed step's ledger, including failed and out-of-window answers.
// Raw records are decoded and uploaded in bounded batches. Only the numeric steady-window
// samples needed by the existing exact nearest-rank summaries grow with the step's traffic;
// they are discarded here, not retained for the end record.
func (w *loadWorkload) writeAnswers(ctx context.Context, window *answerWindow, spans ...answerSpan) (R3Answers, ObservationParts, error) {
	w.answerSpills.Wait() // Callers have joined the schedule and replay before draining.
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
	samples := map[string][]float64{"webhook": w.replayAnswerSamples}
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
	spanSamples := make([][]float64, len(spans))
	flush := func() error {
		if len(lines) == 0 {
			return nil
		}
		w.partMu.Lock()
		ref, err := w.writePart(ctx, lines)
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
			if answer.Kind == "publish" {
				for i, span := range spans {
					if !answer.At.Before(span.from) && answer.At.Before(span.to) {
						span.publish.ByStatus[answer.Status]++
						spanSamples[i] = append(spanSamples[i], answer.MS)
					}
				}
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
	}
	for i, span := range spans {
		span.publish.LatencySummary = latencySummary(spanSamples[i])
	}
	err = flush()
	return result, refs, errors.Join(priorErr, err)
}

// requestAnswerIdentity reads only target identifiers. It never stores the body or arbitrary
// headers; request_id identifies even a request with no target, such as a preparation probe.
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

// writeEventRecord writes recovery observations once, separately from the aggregate event line
// and the end record. It also retains explicit null observations on a failed event.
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
