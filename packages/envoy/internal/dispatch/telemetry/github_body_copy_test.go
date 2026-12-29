package telemetry_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

// events.github_deliveries holds a delivery once, from its own envelope. The listener's body copy
// of the delivery (contracts.GithubBodyKind, on notifications.github.<owner>.<repo>.body) is the
// same envelope under another subject, so it has the delivery's key: a typed row of it would be
// read beside the delivery's own row, through events.github_deliveries_public, which reads the
// table without FINAL, and counted twice in events.bus_freshness until ClickHouse merged the two.
// The raw table events.bus keeps the copy. The deliveries go in as the reader inserts them, one
// message at a time, with the table's merges stopped, so no merge hides a second row. The control
// is a push to a tag named body: its own subject ends in ".body" too, and the typed table keeps it.
//
//nolint:paralleltest // migratedStore leases one shared event store and refuses concurrent tests.
func TestTheTypedDeliveriesLeaveOutTheBodyCopy(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/widgets"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PB: %v", err)
	}
	if err := store.Client(telemetrytest.Admin).Exec(ctx, "SYSTEM STOP MERGES events.github_deliveries"); err != nil {
		t.Fatalf("stop events.github_deliveries' merges: %v", err)
	}
	repository := githubRepository{owner: "acme", name: "widgets", id: 1296269, node: "MDEwOlJlcG9zaXRvcnkxMjk2MjY5"}
	opened := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: "body-copy-opened", EventID: "body-copy-opened",
		BodyProjection: `{"action":"opened","number":7}`,
		Body: map[string]any{"action": "opened", "number": float64(7), "repository": repository.body(), "sender": map[string]any{"login": "octocat"},
			"pull_request": map[string]any{
				"number": float64(7), "title": "Add the widget", "state": "open", "html_url": "https://github.com/acme/widgets/pull/7",
				"user": map[string]any{"login": "octocat"},
				"head": map[string]any{"sha": "1111111111111111111111111111111111111111", "ref": "widget", "repo": map[string]any{"full_name": "acme/widgets"}},
				"base": map[string]any{"ref": "main"},
			}},
	}, "@legion")
	bodySubject := contracts.GithubSubject("acme", "widgets", contracts.GithubBodyKind)
	if len(opened) != 2 || opened[1].Topic != bodySubject || opened[0].DedupeKey != opened[1].DedupeKey {
		t.Fatalf("the listener's envelopes of the opened pull request: %+v; want its own and its body copy on %s, of one key", opened, bodySubject)
	}
	tagPush := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "push", Delivery: "body-copy-tag", EventID: "body-copy-tag",
		Body: map[string]any{"ref": "refs/tags/body", "before": "0000000000000000000000000000000000000000", "after": "2222222222222222222222222222222222222222",
			"repository": repository.body(), "sender": map[string]any{"login": "octocat"}, "pusher": map[string]any{"name": "octocat"}},
	}, "@legion")
	if len(tagPush) != 1 || tagPush[0].Topic == bodySubject || !strings.HasSuffix(tagPush[0].Topic, ".body") {
		t.Fatalf("control: the listener's envelopes of the push to tag body: %+v; want one, whose own subject ends in .body", tagPush)
	}
	for _, envelope := range append(opened, tagPush...) {
		if err := store.Client(telemetrytest.Connect).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+busRows(t, []contracts.Envelope{envelope})); err != nil {
			t.Fatalf("insert %s as the reader: %v", envelope.Topic, err)
		}
	}
	if got, want := store.Query(t, telemetrytest.Admin, "SELECT subject FROM events.bus WHERE startsWith(subject, 'notifications.github.') ORDER BY subject"),
		opened[1].Topic+"\n"+opened[0].Topic+"\n"+tagPush[0].Topic; got != want {
		t.Fatalf("events.bus holds the subjects %q, want every envelope's, the body copy's among them: %q", got, want)
	}
	if got, want := store.Query(t, telemetrytest.Admin, "SELECT fact_key, subject FROM events.github_deliveries ORDER BY fact_key"),
		"github.body-copy-opened\t"+opened[0].Topic+"\ngithub.body-copy-tag\t"+tagPush[0].Topic; got != want {
		t.Errorf("events.github_deliveries holds (fact_key, subject):\n%s\nwant each delivery once, on its own subject:\n%s", got, want)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.github_deliveries_public WHERE delivery_id = 'body-copy-opened'"); got != "1" {
		t.Errorf("legion_reader reads %s rows of the opened pull request, want 1", got)
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT sum(row_count) FROM events.bus_freshness WHERE lane = 'github'"); got != "2" {
		t.Errorf("events.bus_freshness counts %s rows of GitHub's lane, want the 2 deliveries", got)
	}
}
