package api

import (
	"context"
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

// A call of the files store's Put.
// corpus: writes/files-put
func (s *server) putStepFile(ctx context.Context, step ruleStep) error {
	return serverDeps.Files.Put(ctx, step.key, "text/plain", []byte(step.key))
}
