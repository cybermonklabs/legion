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
	"time"
)

// ObservationParts names event parts containing individual observations. Count includes null
// observations, not just the samples contributing to a latency summary.
type ObservationParts struct {
	Parts []string `json:"parts"`
	Count int      `json:"count"`
}

// workloadAnswer is the transport's observation, before any lock or upload can extend its time.
// Only selected non-secret identifiers are retained, never request bodies or authorization.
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

// writeAnswers drains a completed step's ledger, including failed and out-of-window answers.
// Raw records are decoded and uploaded in bounded batches. Only the numeric steady-window
// samples needed by the existing exact nearest-rank summaries grow with the step's traffic;
// they are discarded here, not retained for the end record.
func (w *loadWorkload) writeAnswers(ctx context.Context, window *answerWindow) (R3Answers, ObservationParts, error) {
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
	err = flush()
	return result, refs, errors.Join(priorErr, err)
}

// requestAnswerIdentity reads only target identifiers. It never stores the body or arbitrary
// headers; request_id identifies even a request with no target, such as a preparation probe.
func requestAnswerIdentity(req *http.Request, answer *workloadAnswer) {
	if scope, ok := req.Context().Value(answerScopeKey{}).(answerScope); ok {
		answer.Phase, answer.Step, answer.Window = new(scope.phase), new(scope.step), "preparation"
	} else {
		answer.Window = "outside_phase"
	}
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
