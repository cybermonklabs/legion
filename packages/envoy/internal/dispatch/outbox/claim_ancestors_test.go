package outbox

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// These are the payloads the claim writer and a close's release append. Drive the actual
// publisher so issue-topic and session copies use the shared eventmask parser and mask.
func TestClaimAndReleaseBusCopiesKeepOnlyTheVisibleAncestorChain(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			busIssueWorld(t, database, private)
			withholdExec(t, database,
				`update issues set parent_key = 'PUBA-1' where key = 'PUBA-2'`,
				`update issues set parent_key = 'PRIV-1' where key = 'PUBA-1'`,
				`update issues set parent_key = 'PUBB-1' where key = 'PRIV-1'`)
			const narrow, seeing = "ses_claim_narrow", "ses_claim_seeing"
			recordTokenList(t, database, narrow, "PUBA")
			recordTokenList(t, database, seeing, "PUBA", "PRIV", "PUBB")
			for _, reader := range []string{narrow, seeing} {
				withholdExec(t, database, `update issues set route = 'session:`+reader+`' where key = 'PUBA-2'`)
				for _, write := range []struct{ event, reason string }{
					{"issue.claimed", "claimed"}, {"issue.released", "released"}, {"issue.released", "closed"},
				} {
					status := "triage"
					if write.reason == "closed" {
						status = "done"
					}
					claim := &model.IssueClaim{Actor: withholdAlice, At: time.Unix(1, 0).UTC()}
					payload := model.IssueClaimEventPayload{Key: "PUBA-2", Status: status, Reason: write.reason,
						Claim: claim, Ancestors: []string{"PUBA-1", "PRIV-1", "PUBB-1"}}
					if write.event == "issue.released" {
						payload.Claim, payload.Previous = nil, claim
					}
					event := appendEvent(t, database, events.NewBroker(), model.Event{
						IssueKey: new("PUBA-2"), Type: write.event, Actor: withholdAlice,
						Payload: payload,
					})
					var stored []byte
					if err := database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, event.ID).Scan(&stored); err != nil {
						t.Fatal(err)
					}
					var value any
					if err := json.Unmarshal(stored, &value); err != nil {
						t.Fatal(err)
					}
					whole, err := json.Marshal(value)
					if err != nil {
						t.Fatal(err)
					}
					publisher := &recordingPublisher{}
					scanOnce(t, Deps{Store: database, Publisher: publisher})
					for _, destination := range []struct {
						name, subject string
					}{
						{"topic", "notifications.dispatch.issue.PUBA-2." + write.event},
						{"topic", "notifications.dispatch.issue.PUBA.PUBA-2." + write.event},
						{"session", contracts.LegacyAgentSubject(reader)},
					} {
						copies := carried(t, publisher, event, func(subject string) bool { return subject == destination.subject })
						if len(copies) != 1 {
							t.Fatalf("%s %s has %d copies on %s, want one", write.event, write.reason, len(copies), destination.subject)
						}
						copy := copies[0]
						if !private || (destination.name == "session" && reader == seeing) {
							if !bytes.Equal(copy, whole) {
								t.Errorf("%s %s %s changed a full reader's bytes:\ngot %s\nwant %s", write.event, write.reason, destination.subject, copy, whole)
							}
							continue
						}
						if bytes.Contains(copy, []byte("PRIV-1")) {
							t.Errorf("%s %s %s copy exposes hidden ancestor PRIV-1: %s", write.event, write.reason, destination.subject, copy)
						}
						var withheld []string
						if destination.name == "topic" {
							withheld = []string{"ancestors"}
						}
						fields := requireBusIssueMask(t, copy, "PRIV-", withheld)
						if string(fields["ancestors"]) != `["PUBA-1"]` || bytes.Contains(copy, []byte("PUBB-1")) {
							t.Errorf("%s %s %s copy kept more than the visible ancestor prefix: %s", write.event, write.reason, destination.subject, copy)
						}
					}
					var after []byte
					if err := database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, event.ID).Scan(&after); err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(after, stored) {
						t.Errorf("masking rewrote stored %s %s: %s / %s", write.event, write.reason, after, stored)
					}
				}
			}
		})
	}
}
