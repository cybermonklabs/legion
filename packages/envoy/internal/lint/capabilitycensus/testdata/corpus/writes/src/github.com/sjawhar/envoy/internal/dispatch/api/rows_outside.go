package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// AgentPublisher queues a person's targeted message on its session's own subject.
type AgentPublisher interface {
	PublishReportingDuplicateWithin(ctx context.Context, subject string) (bool, error)
}

// Mailer sends a step's mail through the deployment's mail relay.
type Mailer interface {
	Send(ctx context.Context, to string) error
}

// Deps are what main wires into the server.
type Deps struct {
	AgentPublisher AgentPublisher
	Events         *events.Broker
	Files          files.Store
	Mail           Mailer
	Trees          *commentTrees
}

// serverDeps are the server's dependencies.
var serverDeps Deps

// documentService is the server's document service, and settlementLedger its settlement ledger.
var (
	documentService  = &docs.Service{}
	settlementLedger = &docs.Ledger{}
)

// outboundClient is the client the server calls the step hooks' hosts with.
var outboundClient = &http.Client{}

// A read of docs.Service that the census table names.
// corpus: writes/admitted-docs-read
func (s *server) readDocumentBody(ctx context.Context, step ruleStep) error {
	if _, err := documentService.ReadDocument(ctx, step.key); err != nil {
		return err
	}
	return nil
}

// A method of docs.Service that the census table does not name as a read.
// corpus: writes/docs-service
func (s *server) recordDocumentReview(ctx context.Context, step ruleStep) error {
	return documentService.RecordReview(ctx, step.key)
}

// A graphstore writer's call.
// corpus: writes/graphstore-writer
func (s *server) queueStepNodes(step ruleStep) {
	graphstore.QueueWrite(&graphstore.Batch{}, []string{step.key})
}

// A call of the ledger's Queue.
// corpus: writes/ledger-queue
func (s *server) queueSettlement(step ruleStep) error {
	return settlementLedger.Queue(docs.WriteStep{Key: step.key})
}

// An outbound call that the census table does not name as a read.
// corpus: writes/outbound-call
func (s *server) postStepHook() error {
	response, err := outboundClient.Post("https://hooks.example/steps", "text/plain", nil)
	if err != nil {
		return err
	}
	return response.Body.Close()
}

// An outbound call that the census table names as a read.
// corpus: writes/admitted-outbound-read
func (s *server) checkHookHealth() error {
	if _, err := outboundClient.Head("https://hooks.example/health"); err != nil {
		return err
	}
	return nil
}

// A call of a Deps field's method that the census table names as a read.
// corpus: writes/admitted-call-read
func (s *server) readStoredFile(ctx context.Context, step ruleStep) error {
	if _, err := serverDeps.Files.Get(ctx, step.key); err != nil {
		return err
	}
	return nil
}

// A Deps call the census table names followed, into an implementation outside api's closure.
// corpus: writes/followed-impl-outside-closure
func (s *server) sendStepMail(ctx context.Context, step ruleStep) error {
	return serverDeps.Mail.Send(ctx, step.key)
}

// A call of the AgentPublisher of Deps.
// corpus: writes/agent-publish
func (s *server) publishStepEnvelope(ctx context.Context, step ruleStep) error {
	if _, err := serverDeps.AgentPublisher.PublishReportingDuplicateWithin(ctx, step.key); err != nil {
		return err
	}
	return nil
}

// A call of the events broker's Publish.
// corpus: writes/events-publish
func (s *server) publishStepEvent(step ruleStep) error {
	return serverDeps.Events.Publish(events.Event{Kind: "step.judged", Key: step.key})
}

// hookStep adds a hook to the step's events, through events.Hooks.Then.
// corpus+: writes/admitted-builtin-handed-a-func
func (s *server) hookStep() events.Hooks {
	return events.Hooks{}.Then(func(events.Event) {})
}

// A call of the files store's Put.
// corpus: writes/files-put
func (s *server) putStepFile(ctx context.Context, step ruleStep) error {
	return serverDeps.Files.Put(ctx, step.key, "text/plain", []byte(step.key))
}

// stepStamp is a step's audit stamp, which json.Marshal encodes through its MarshalJSON.
type stepStamp struct{ key string }

// A write on the pool in the MarshalJSON of a module type that a judge's json.Marshal runs.
// corpus: writes/json-marshal-module-writer
func (stamp stepStamp) MarshalJSON() ([]byte, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_stamps (key) values ($1)`, stamp.key); err != nil {
		return nil, err
	}
	return json.Marshal(stamp.key)
}

// encodeStepStamp hands json.Marshal a stepStamp, whose MarshalJSON json runs.
// corpus+: writes/json-marshal-module-writer
func (s *server) encodeStepStamp(step ruleStep) error {
	_, err := json.Marshal(stepStamp{key: step.key})
	return err
}

// stepLabel is a step's label, which fmt formats through its String.
type stepLabel struct{ key string }

// A write on the pool in the String of a module type that a judge's fmt.Sprint runs.
// corpus: writes/fmt-sprint-module-writer
func (label stepLabel) String() string {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_labels (key) values ($1)`, label.key)
	return label.key
}

// labelStep hands fmt.Sprint a stepLabel, whose String fmt runs.
// corpus+: writes/fmt-sprint-module-writer
func (s *server) labelStep(step ruleStep) string {
	return fmt.Sprint(stepLabel{key: step.key})
}

// errStepMissing is the error a step's read answers where no step is held.
var errStepMissing = errors.New("step missing")

// stepGone is a step's absence, which errors.Is matches through its Is.
type stepGone struct{ key string }

func (gone stepGone) Error() string { return "step " + gone.key + " is gone" }

// A write on the pool in the Is of a module error that a judge's errors.Is runs.
// corpus: writes/errors-is-module-writer
func (gone stepGone) Is(target error) bool {
	_, _ = sharedPool.Exec(context.Background(), `insert into step_gone_checks (key) values ($1)`, gone.key)
	return target == errStepMissing
}

// stepIsGone hands errors.Is a stepGone, whose Is errors runs.
// corpus+: writes/errors-is-module-writer
func (s *server) stepIsGone(step ruleStep) bool {
	return errors.Is(stepGone{key: step.key}, errStepMissing)
}

// stepNotes is a step's note log, which fmt.Fprintf writes through its Write.
type stepNotes struct{ key string }

// A write on the pool in the Write of a module writer that a judge's fmt.Fprintf runs.
// corpus: writes/fprintf-module-writer
func (notes *stepNotes) Write(note []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_notes (key, note) values ($1, $2)`, notes.key, string(note)); err != nil {
		return 0, err
	}
	return len(note), nil
}

// noteStepJudged hands fmt.Fprintf a stepNotes, whose Write fmt runs.
// corpus+: writes/fprintf-module-writer
func (s *server) noteStepJudged(step ruleStep) error {
	_, err := fmt.Fprintf(&stepNotes{key: step.key}, "step %s judged", step.key)
	return err
}

// stepRepair repairs a step's row.
type stepRepair struct{ key string }

// A write on the pool in a Write that is no writer's, which no judge and no call of the standard
// library runs.
// corpus: writes/admitted-write-of-a-repair
func (repair stepRepair) Write(ctx context.Context) error {
	_, err := sharedPool.Exec(ctx, `update steps set repaired = true where key = $1`, repair.key)
	return err
}

// stepDraftLog is a step's draft log, a writer no function converts to an interface.
type stepDraftLog struct{ key string }

// A write on the pool in the Write of a module writer no value of which reaches an interface, so
// no call of the standard library runs it.
// corpus: writes/admitted-writer-never-converted
func (log *stepDraftLog) Write(draft []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_drafts (key, draft) values ($1, $2)`, log.key, string(draft)); err != nil {
		return 0, err
	}
	return len(draft), nil
}

// stepLogHandler is the log handler a judge's logger hands each record.
type stepLogHandler struct{ key string }

func (handler *stepLogHandler) Enabled(context.Context, slog.Level) bool { return true }

// A write on the pool in the Handle of a module log handler that a judge's slog.Logger runs.
// corpus: writes/slog-handler-module-writer
func (handler *stepLogHandler) Handle(ctx context.Context, record slog.Record) error {
	_, err := sharedPool.Exec(ctx, `insert into step_logs (key, message) values ($1, $2)`, handler.key, record.Message)
	return err
}

func (handler *stepLogHandler) WithAttrs([]slog.Attr) slog.Handler { return handler }

func (handler *stepLogHandler) WithGroup(string) slog.Handler { return handler }

// logStepJudged logs through a logger over a stepLogHandler, whose Handle slog runs.
// corpus+: writes/slog-handler-module-writer
func (s *server) logStepJudged(step ruleStep) {
	slog.New(&stepLogHandler{key: step.key}).Info("step judged")
}
