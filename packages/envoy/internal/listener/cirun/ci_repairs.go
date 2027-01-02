package cirun

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

const (
	ciRepairsPull        = 100
	ciRepairsWait        = 5 * time.Second
	ciRepairsRetry       = 10 * time.Second
	ciRepairsDeniedRetry = time.Minute
)

type ciRepairsClient interface {
	CIConsumerInfo(ctx context.Context, durable string) (bus.CIConsumerState, error)
	CreateCIDurable(ctx context.Context, want nats.ConsumerConfig) error
	FetchCI(ctx context.Context, durable string, max int, wait time.Duration) ([]bus.CIMessage, error)
}

type ciRepairsStore interface {
	RecordHeld(context.Context, contracts.CIObservation) ([]cistore.HeldRecord, error)
	RecordListedSuiteHeld(context.Context, contracts.CIObservation) ([]cistore.HeldRecord, error)
	RecordStatusHeld(context.Context, contracts.StatusObservation) ([]cistore.HeldRecord, error)
	RecordSuiteEventHeld(context.Context, contracts.SuiteEventObservation) ([]cistore.HeldRecord, error)
	NoteDroppedRun(context.Context, contracts.CIObservation) (cistore.Decision, error)
	NoteJobAttempt(context.Context, contracts.JobAttempt) (cistore.Decision, error)
}

type ciRepairs struct {
	client       ciRepairsClient
	store        ciRepairsStore
	verdictAppID string
	logger       *slog.Logger
	retry        time.Duration
}

// StartRepairs folds Dispatch's answers onto the records that the store already holds, until ctx ends.
// The channel closes once the last answer in hand is settled.
func StartRepairs(ctx context.Context, client ciRepairsClient, store ciRepairsStore, verdictAppID string, logger *slog.Logger) <-chan struct{} {
	r := &ciRepairs{client: client, store: store, verdictAppID: verdictAppID, logger: logger, retry: ciRepairsRetry}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.run(ctx)
	}()
	return done
}

func (r *ciRepairs) run(ctx context.Context) {
	for ctx.Err() == nil {
		pause := r.retry
		err := r.bind(ctx)
		switch {
		case errors.Is(err, bus.ErrPublishDenied):
			pause = ciRepairsDeniedRetry
			r.logger.Error("listener ci repairs: NATS denies the durable's calls to the listener's user; Dispatch's repair answers are not folded",
				"durable", bus.ListenerCIRepairsDurable, "retry_in", pause, "error", err)
		case err != nil:
			if ctx.Err() == nil {
				r.logger.Warn("listener ci repairs: the durable was not bound; it is tried again", "durable", bus.ListenerCIRepairsDurable, "retry_in", r.retry, "error", err)
			}
		default:
			r.pull(ctx)
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
	}
}

var errNoNotificationStream = errors.New("the hub holds no " + bus.Stream + " stream")

func (r *ciRepairs) bind(ctx context.Context) error {
	call, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	want := bus.ListenerCIRepairsDurableConfig()
	state, err := r.client.CIConsumerInfo(call, want.Durable)
	switch {
	case err != nil:
		return err
	case state.StreamAbsent:
		return errNoNotificationStream
	case !state.Exists:
		err := r.client.CreateCIDurable(call, want)
		if errors.Is(err, bus.ErrDurableExists) {
			r.logger.Warn("listener ci repairs: another replica created the durable first; it is bound as it stands", "durable", want.Durable)
			return nil
		}
		if err == nil {
			r.logger.Info("listener ci repairs: created the durable", "durable", want.Durable, "filter", want.FilterSubject)
		}
		return err
	}
	for _, setting := range bus.CIDurableDifferences(state.Config, want) {
		r.logger.Warn("listener ci repairs: the durable differs from this build's declaration; it is bound as it stands", "durable", want.Durable, "setting", setting)
	}
	return nil
}

func (r *ciRepairs) pull(ctx context.Context) {
	for ctx.Err() == nil {
		messages, err := r.client.FetchCI(ctx, bus.ListenerCIRepairsDurable, ciRepairsPull, ciRepairsWait)
		for _, together := range foldedTogether(messages) {
			var folding sync.WaitGroup
			for _, msg := range together {
				folding.Go(func() { r.take(ctx, msg) })
			}
			folding.Wait()
		}
		if err != nil {
			if ctx.Err() == nil {
				r.logger.Warn("listener ci repairs: a pull of the durable failed; it is bound again", "durable", bus.ListenerCIRepairsDurable, "retry_in", r.retry, "error", err)
			}
			return
		}
	}
}

type repairedObject struct {
	commit, kind, object string
}

func repairedObjectOf(msg bus.CIMessage) repairedObject {
	envelope, err := roleframe.DecodeEnvelope(msg.Data)
	if err != nil {
		return repairedObject{}
	}
	repair, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
	if err != nil {
		return repairedObject{}
	}
	object := repair.ObjectName
	if repair.ObjectID != 0 {
		object = strconv.FormatInt(repair.ObjectID, 10)
	}
	return repairedObject{commit: repair.Repo + "@" + repair.HeadSHA, kind: repair.Kind, object: object}
}

func foldedTogether(messages []bus.CIMessage) [][]bus.CIMessage {
	var commits []string
	groups, earlier := map[string][][]bus.CIMessage{}, map[repairedObject]int{}
	for _, msg := range messages {
		of := repairedObjectOf(msg)
		own, n := groups[of.commit], earlier[of]
		if own == nil {
			commits = append(commits, of.commit)
		}
		if n == len(own) {
			own = append(own, nil)
		}
		own[n] = append(own[n], msg)
		groups[of.commit], earlier[of] = own, n+1
	}
	var together [][]bus.CIMessage
	for _, commit := range commits {
		together = append(together, groups[commit]...)
	}
	return together
}

func (r *ciRepairs) take(ctx context.Context, msg bus.CIMessage) {
	outcome := r.fold(ctx, msg.Subject, msg.Data)
	if !r.settle(msg, outcome) {
		return
	}
	metadata := &nats.MsgMetadata{
		Sequence:     nats.SequencePair{Consumer: msg.ConsumerSeq, Stream: msg.StreamSeq},
		NumDelivered: msg.NumDelivered,
	}
	eventline.NewDurableAck(bus.ListenerCIRepairsDurable, msg.Subject, metadata, outcome).Write()
}

type ciRepairMessage interface {
	Ack() error
	NakWithDelay(time.Duration) error
}

func (r *ciRepairs) settle(msg ciRepairMessage, outcome eventline.AckOutcome) bool {
	var err error
	if outcome == eventline.AckNak {
		err = msg.NakWithDelay(r.retry)
	} else {
		err = msg.Ack()
	}
	if err != nil {
		r.logger.Warn("listener ci repairs: an answer was not settled; the durable delivers it again", "acknowledged", outcome != eventline.AckNak, "error", err)
	}
	return err == nil
}

type ciAnswer struct {
	topic, eventID string
	*contracts.CIRepair
}

func (r *ciRepairs) fold(ctx context.Context, subject string, data []byte) eventline.AckOutcome {
	envelope, err := roleframe.DecodeEnvelope(data)
	answer := ciAnswer{topic: subject, eventID: envelope.EventID}
	if err != nil {
		r.unread("the message is no envelope", answer, err)
		return eventline.AckGiveUp
	}
	if laneControl(subject, envelope) {
		return eventline.AckAck
	}
	repair, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
	if err != nil {
		r.unread("the envelope carries no repair message", answer, err)
		return eventline.AckGiveUp
	}
	answer.CIRepair = &repair
	switch {
	case !answer.IsRead():
		r.unread("a replay is no read", answer, nil)
		return eventline.AckAck
	case len(answer.Body) == 0:
		r.unread("the answer carries no body", answer, nil)
		return eventline.AckAck
	}
	owner, repo, _ := strings.Cut(answer.Repo, "/")
	switch answer.Kind {
	case contracts.GithubCheckRun, contracts.GithubCheckSuite:
		var object map[string]any
		if err := json.Unmarshal(answer.Body, &object); err != nil {
			r.unread("the body does not decode", answer, contracts.DecodeFault(err))
			return eventline.AckGiveUp
		}
		observation, ok := contracts.GithubCIObservation(answer.Kind, object, owner, repo, "")
		if !ok {
			r.unread("the body names nothing the record keeps", answer, nil)
			return eventline.AckAck
		}
		return r.foldCheck(ctx, answer, observation)
	case contracts.GithubStatusKind:
		list, err := contracts.DecodeStatusListAnswer(answer.Body)
		if err != nil {
			r.unread("the body does not decode", answer, err)
			return eventline.AckGiveUp
		}
		return r.foldStatuses(ctx, answer, owner, repo, list.Statuses)
	case contracts.GithubWorkflowRun:
		var run map[string]any
		if err := json.Unmarshal(answer.Body, &run); err != nil {
			r.unread("the body does not decode", answer, contracts.DecodeFault(err))
			return eventline.AckGiveUp
		}
		observation, ok := contracts.GithubWorkflowRunObservation(owner, repo, run)
		if !ok {
			r.unread("the body names nothing the record keeps", answer, nil)
			return eventline.AckAck
		}
		records, err := r.store.RecordSuiteEventHeld(ctx, observation)
		return r.written(answer, changedRecords(records), err)
	}
	r.unread("the listener folds no answer of this kind", answer, nil)
	return eventline.AckAck
}

func laneControl(subject string, envelope contracts.Envelope) bool {
	if subject != contracts.CILaneControlSubject() || envelope.Source != contracts.CILaneControlSource {
		return false
	}
	_, err := contracts.DecodeCILaneControl([]byte(envelope.Payload))
	return err == nil
}

func (r *ciRepairs) foldStatuses(ctx context.Context, answer ciAnswer, owner, repo string, statuses []contracts.StatusObservation) eventline.AckOutcome {
	if len(statuses) == 0 || !contracts.TerminalStatusState(statuses[0].State) {
		r.unread("the answer's newest status is in no state the record keeps", answer, nil)
		return eventline.AckAck
	}
	observation := statuses[0]
	observation.Owner, observation.Repo, observation.SHA = owner, repo, answer.HeadSHA
	observation, ok := contracts.NormalizeStatusObservation(observation)
	if !ok {
		r.unread("the answer names no commit", answer, nil)
		return eventline.AckAck
	}
	records, err := r.store.RecordStatusHeld(ctx, observation)
	return r.written(answer, changedRecords(records), err)
}

func (r *ciRepairs) foldCheck(ctx context.Context, answer ciAnswer, observation contracts.CIObservation) eventline.AckOutcome {
	if observation.CheckName == "" {
		if observation.Status != "completed" || !contracts.GithubSuiteCanHold(observation.AppID) || contracts.VerdictAppsOwnSuite(observation, r.verdictAppID) {
			r.unread("the record takes no such suite", answer, nil)
			return eventline.AckAck
		}
		record := r.store.RecordHeld
		if answer.Reason == contracts.RepairColdStart {
			record = r.store.RecordListedSuiteHeld
		}
		records, err := record(ctx, observation)
		return r.written(answer, changedRecords(records), err)
	}
	switch contracts.ReviewerVerdictDecision(observation.CheckName, observation.AppID, r.verdictAppID) {
	case contracts.VerdictNoVerdictApp, contracts.VerdictUntrusted, contracts.VerdictAppsOwnRun:
		_, err := r.store.NoteDroppedRun(ctx, observation)
		if (err == nil || errors.Is(err, contracts.ErrCIRecordBound) || errors.Is(err, bus.ErrUnreadableSubject)) && answer.Attempt > 0 {
			_, attemptErr := r.store.NoteJobAttempt(ctx, contracts.JobAttempt{
				Owner: observation.Owner, Repo: observation.Repo, SHA: observation.SHA,
				JobID: observation.CheckRunID, Attempt: answer.Attempt,
			})
			if attemptErr != nil && (err == nil || !errors.Is(attemptErr, contracts.ErrCIRecordBound)) {
				err = attemptErr
			}
		}
		return r.written(answer, 0, err)
	}
	observation.RunAttempt = answer.Attempt
	records, err := r.store.RecordHeld(ctx, observation)
	return r.written(answer, changedRecords(records), err)
}

func changedRecords(records []cistore.HeldRecord) int {
	changed := 0
	for _, record := range records {
		if record.Changed {
			changed++
		}
	}
	return changed
}

func (r *ciRepairs) written(answer ciAnswer, records int, err error) eventline.AckOutcome {
	attributes := append(answer.attributes(), "records", records)
	switch {
	case errors.Is(err, bus.ErrTooLarge):
		r.logger.Warn("listener ci repairs: a record's bounds refused the answer", append(attributes, "error", err.Error())...)
		return eventline.AckGiveUp
	case err != nil:
		r.logger.Warn("listener ci repairs: the answer was not written; it is folded again later", append(attributes, "retry_in", r.retry, "error", err.Error())...)
		return eventline.AckNak
	}
	r.logger.Info("listener ci repairs: folded an answer", attributes...)
	return eventline.AckAck
}

func (r *ciRepairs) unread(why string, answer ciAnswer, err error) {
	attributes := append([]any{"why", why}, answer.attributes()...)
	if err != nil {
		attributes = append(attributes, "error", err.Error())
	}
	r.logger.Info("listener ci repairs: acknowledged an answer unread", attributes...)
}

func (a ciAnswer) attributes() []any {
	attributes := []any{"topic", a.topic}
	if a.eventID != "" {
		attributes = append(attributes, "event_id", a.eventID)
	}
	if a.CIRepair == nil {
		return attributes
	}
	kind, named := a.Kind, a.Kind != contracts.GithubLaneStartCoverKind
	if !contracts.CILaneKind(kind) {
		kind, named = "unknown", false
	}
	attributes = append(attributes, "kind", kind, "repo", a.Repo, "object_id", a.ObjectID, "reason", a.Reason, "status", a.Status, "attempt", a.Attempt)
	if named {
		attributes = append(attributes, "object_name", a.ObjectName)
	}
	if contracts.ValidCommitID(a.HeadSHA) {
		attributes = append(attributes, "head_sha", a.HeadSHA)
	}
	return attributes
}
