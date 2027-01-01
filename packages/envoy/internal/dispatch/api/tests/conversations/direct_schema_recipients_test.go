//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestASchemaRetriedMessageKeepsItsRequestKeyAndRecipientAnswer(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	tour := testserver.NewRouteTour(t)
	api.ServerDepsForTest(tour.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: tour.Database}, ids)
	}
	issue := tour.Issue(t)
	var before int
	if err := tour.Database.Pool.QueryRow(context.Background(), `select count(*) from messages where issue_key = $1`, issue.Key).Scan(&before); err != nil {
		t.Fatal(err)
	}
	beforeSchema := pmdoc.ServedSchema()
	apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	route := tour.RequireMounted(t, http.MethodPost, "/issues/{key}/messages")
	key := uuid.NewString()
	request := testserver.TourRequest{
		Path:   map[string]string{"key": issue.Key},
		Body:   map[string]any{"body": "The message has one committed answer."},
		As:     testserver.TourPerson("alice"),
		Header: http.Header{"Prefer": {`return=representation; include="dispatch-recipients"`}},
	}
	first := tour.Send(t, route, request, key)
	if first.Code != http.StatusCreated {
		t.Fatalf("first request=%d %s", first.Code, first.Body.String())
	}
	if pmdoc.ServedSchema() == beforeSchema {
		t.Fatal("the message never reached its schema-dependent transaction commit")
	}
	firstAudience := apitest.DecodeBody[struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}](t, first).Recipients
	if firstAudience == nil || !firstAudience.Known || len(firstAudience.EventIDs) != 1 {
		t.Fatalf("first recipients=%+v, want the one committed event", firstAudience)
	}
	second := tour.Send(t, route, request, key)
	if second.Code != first.Code || second.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("replay=%d %s headers=%v", second.Code, second.Body.String(), second.Header())
	}
	secondAudience := apitest.DecodeBody[struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}](t, second).Recipients
	if secondAudience == nil || !secondAudience.Known || len(secondAudience.EventIDs) != 1 || secondAudience.EventIDs[0] != firstAudience.EventIDs[0] {
		t.Fatalf("replay recipients=%+v, want committed events %v", secondAudience, firstAudience.EventIDs)
	}
	var after int
	if err := tour.Database.Pool.QueryRow(context.Background(), `select count(*) from messages where issue_key = $1`, issue.Key).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before+1 {
		t.Fatalf("retry and keyed replay stored %d messages, want one", after-before)
	}
	var recorded int
	if err := tour.Database.Pool.QueryRow(context.Background(), `select count(*) from events
		where issue_key = $1 and type = 'message.created' and id = $2`, issue.Key, firstAudience.EventIDs[0]).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("the recipient answer names %d committed message events (%v), want one", recorded, err)
	}
}
