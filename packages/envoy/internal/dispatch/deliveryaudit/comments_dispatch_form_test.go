package deliveryaudit_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryaudit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestCommentsSQLReadsADeliveryOnDispatchsFormAsTheSessions holds comments.sql's reading of a
// recorded subject to model.DispatchFormSessionSQL's, and that to the Go grammar
// (native.ParseDispatchAgentSubject): comments.sql holds the builder's expression for d.subject,
// each comment's delivery to its claimant is recorded on one subject, Dispatch's form or a
// malformed one, project keys of five and ten characters and one with a digit, a session with a
// slash, one with an equals sign, a session at the byte bound and one past it among them, and the
// comment is addressed to the session the builder reads from that subject alone.
func TestCommentsSQLReadsADeliveryOnDispatchsFormAsTheSessions(t *testing.T) {
	if expression := model.DispatchFormSessionSQL("d.subject"); !strings.Contains(deliveryaudit.CommentsSQL, expression) {
		t.Errorf("comments.sql does not hold %s, model.DispatchFormSessionSQL's expression for d.subject", expression)
	}
	r := newRig(t)
	from := time.Now().Add(-time.Minute)
	r.call(t, http.MethodPost, "/api/v1/projects", "alice", "", map[string]any{"key": "ACME", "name": "Acme"}, http.StatusCreated)
	issue, _ := createIssue(t, r, "ACME", "Claimed", "A claimed issue.\n")
	claim(t, r, issue, "s-claimant")
	form := func(project, session string) string {
		t.Helper()
		subject, err := native.DispatchAgentSubject(project, session)
		if err != nil {
			t.Fatalf("build Dispatch's form of %s under %s: %v", session, project, err)
		}
		return subject
	}
	atTheBound := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	type delivery struct{ subject, session string }
	deliveries := map[string]delivery{}
	for i, d := range []delivery{
		{form(contracts.NoProject, "s-claimant"), "s-claimant"},
		{form("ACME", "s-claimant"), "s-claimant"},
		{form("ACME", atTheBound), atTheBound},
		{form("ACME", "s/claimant"), "s/claimant"},
		{form("INFRA", "s-claimant"), "s-claimant"},
		{form("ABCDEFGHIJ", "s-claimant"), "s-claimant"},
		{form("A1", "s-claimant"), "s-claimant"},
		{form("ACME", "s=claimant"), "s=claimant"},
		{"notifications.dispatch.agent.acme.s-claimant", ""},
		{"notifications.dispatch.agent.A.s-claimant", ""},
		{"notifications.dispatch.agent.ABCDEFGHIJK.s-claimant", ""},
		{"notifications.dispatch.agent.ACME.bad~session", ""},
		{"notifications.dispatch.agent.ACME.s.claimant", ""},
		{"notifications.dispatch.agent.ACME.*", ""},
		{"notifications.dispatch.agent.ACME." + atTheBound + "s", ""},
	} {
		deliveries[r.comment(t, "/api/v1/issues/"+issue+"/comments", "alice", "", map[string]any{"body": fmt.Sprintf("Delivery %d.", i)})] = d
	}
	r.publishAll(t)
	for comment, d := range deliveries {
		recorded, err := r.database.Pool.Exec(context.Background(), `
			update events set published_destinations = array_replace(published_destinations, $2, $3)
			where type = 'comment.created' and payload ->> 'id' = $1 and $2 = any(published_destinations)
		`, comment, contracts.LegacyAgentSubject("s-claimant"), d.subject)
		if err != nil || recorded.RowsAffected() != 1 {
			t.Fatalf("record comment %s's delivery to its claimant on %s: %d event(s), %v", comment, d.subject, recorded.RowsAffected(), err)
		}
	}
	rows := r.audit(t, from, time.Now().Add(time.Minute))
	for comment, d := range deliveries {
		if _, parsed, _ := native.ParseDispatchAgentSubject(d.subject); parsed != d.session {
			t.Errorf("the Go grammar reads %s as session %q, want %q", d.subject, parsed, d.session)
		}
		var named string
		if err := r.database.Pool.QueryRow(context.Background(), `select coalesce(`+model.DispatchFormSessionSQL("$1::text")+`, '')`, d.subject).Scan(&named); err != nil {
			t.Fatalf("read the session %s names: %v", d.subject, err)
		}
		if named != d.session {
			t.Errorf("model.DispatchFormSessionSQL reads %s as session %q, want %q", d.subject, named, d.session)
		}
		want := []string{}
		if d.session != "" {
			want = append(want, agent(d.session))
		}
		addressed := []string{}
		for _, row := range rowsFor(rows, comment) {
			if row["addressed"] == "true" {
				addressed = append(addressed, row["target"])
			}
		}
		if !slices.Equal(addressed, want) {
			t.Errorf("comments.sql reads the delivery on %s as addressed to %v, want %v", d.subject, addressed, want)
		}
		expect(t, targetRow(t, rows, comment, agent("s-claimant")), map[string]string{"owed_reasons": "claimant"})
	}
}
