package cievents

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A copy subject is the GitHub lane's repository prefix, then ci, the event and the delivery's
// action or a status's state, each name one subject token: what the listener's copy publishes on
// (INFRA-3663/ci-on-github-lane's contracts.GithubCICopySubject). Mutant: the event and token joined
// without ci (fails).
func TestACICopySubjectIsTheGitHubLanesCISubjectOfTheEventAndItsAction(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ owner, repo, event, token, want string }{
		{"octo-org", "octo-repo", "workflow_job", "completed", "notifications.github.octo-org.octo-repo.ci.workflow_job.completed"},
		{"octo-org", "octo-repo", "status", "success", "notifications.github.octo-org.octo-repo.ci.status.success"},
		{"octo.org", "octo repo", "check_run", "re.requested", "notifications.github.octo_org.octo_repo.ci.check_run.re_requested"},
	} {
		if got := CICopySubject(row.owner, row.repo, row.event, row.token); got != row.want {
			t.Errorf("CICopySubject(%q, %q, %q, %q) = %q, want %q", row.owner, row.repo, row.event, row.token, got, row.want)
		}
	}
	for event, body := range map[string]string{
		"check_run": `{"action":"completed","state":"ignored"}`,
		"status":    `{"action":"ignored","state":"failure"}`,
	} {
		want := map[string]string{"check_run": "completed", "status": "failure"}[event]
		if got := copyToken(event, []byte(body)); got != want {
			t.Errorf("copyToken(%q, %s) = %q, want %q", event, body, got, want)
		}
	}
}

// A replay message is decoded as the delivery it stands for, on that delivery's copy subject: its
// kind's event and the original body's action, or a status's state. Mutant: the CI lane's subject
// kept (notifications.ci.<owner>.<repo>.<kind>; fails).
func TestAReplayStandsForItsDeliveryOnTheDeliverysCopySubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ kind, body, want string }{
		{contracts.GithubCheckRun, `{"action":"completed","check_run":{"id":7}}`, "notifications.github.octo-org.octo-repo.ci.check_run.completed"},
		{contracts.GithubStatusKind, `{"state":"success","sha":"abc"}`, "notifications.github.octo-org.octo-repo.ci.status.success"},
	} {
		item := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
			Kind: row.kind, Repo: "octo-org/octo-repo", Reason: contracts.RepairReplay, Delivery: "delivery-replayed",
			ReplayOf: &contracts.ReplayOf{PublishedAt: time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC), StreamEpoch: applyEpoch, StreamSeq: 9},
			Body:     json.RawMessage(row.body),
		})
		msg, err := Decode(envelopeRaw(t, item, applyEpoch, 20))
		if err != nil || !msg.Replayed || msg.Kind != row.kind || msg.ID != "delivery-replayed" || msg.Envelope.Topic != row.want {
			t.Errorf("the replay of a %s = kind %q, id %q, replayed %t, topic %q, %v; want the delivery on %s",
				row.kind, msg.Kind, msg.ID, msg.Replayed, msg.Envelope.Topic, err, row.want)
		}
		if msg.Envelope.DedupeKey != "github-ci.delivery-replayed" {
			t.Errorf("replay dedupe key = %q, want the GitHub CI copy key", msg.Envelope.DedupeKey)
		}
	}
}
