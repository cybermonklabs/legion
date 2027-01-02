//go:build testhooks

package legion_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// TestLegionObservationsNameNothingHidden stores what a visible project's daemon reported of an issue and an ask of another
// project, in each field that can name one, in a member and in a field that Dispatch does not know, and in a known field with
// another form. While both projects are public every reader gets each value as it is stored. Once the other project is private,
// a reader outside it finds neither its issue nor its ask, and still finds the visible issue in the same values. The number of
// P0 holders is left out of both admissions for them, also of the one that names nothing hidden, and the daemon's reason for having
// no rank, which names the other project, is one fixed sentence. A hold names the visible issue alone that it rests on, and one that
// rests on hidden issues alone has no reason, so they find no change from one of these to the next. They find no change of the daemon's settings, and none of a tree
// that only went from one hidden issue to another, the first of them before the period. A member of both keeps the answer.
func TestLegionObservationsNameNothingHidden(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden work", nil)
	otherHidden := rig.Issue(t, apitest.PrivateTestProject, "More hidden work", nil)
	seen := rig.Issue(t, apitest.BrokerTestProject, "Visible work", nil)
	moved := rig.Issue(t, apitest.BrokerTestProject, "Work below one hidden issue, then another", nil)
	rooted := rig.Issue(t, apitest.BrokerTestProject, "Work whose tree is no text", nil)
	hiddenAsk := apitest.CreateReferenceAPIAsk(t, rig.Handler, hidden, "Which way does the hidden work go?").ID
	seenAsk := apitest.CreateReferenceAPIAsk(t, rig.Handler, seen, "Which way does the visible work go?").ID
	hiddenDocument := testserver.CreateProjectDocument(t, rig.Handler, apitest.PrivateTestProject, "hidden.md", "Hidden").ID
	seenDocument := testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "seen.md", "Seen").ID
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, moved, legion.FieldTree, fmt.Sprintf(`%q`, hidden), at.Add(-2*time.Hour))
	for index, row := range []struct{ issue, field, value string }{
		{legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"cap": 2, "p0Holders": 2, "active": [%[1]q, %[2]q], "waiting": [%[1]q, %[2]q], "trees": [%[1]q],
			"blocked": [{"issue": %[2]q, "blockedBy": [%[1]q]}], "held": [{"issue": %[1]q, "reason": "design_gate"}, {"issue": %[2]q, "reason": "dispatch_blocker", "heldBy": [%[1]q, %[4]q]}],
			"rank": {"order": [%[1]q, %[2]q], "readAt": null, "unread": {"reason": "The Dispatch consumer cannot hear rank updates for [%[3]s] yet.",
			"since": "2026-12-20T08:30:00Z"}}, "unknownMember": %[1]q}`, hidden, seen, apitest.PrivateTestProject, moved)},
		{legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"cap": 2, "p0Holders": 1, "active": [%q]}`, seen)},
		{legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"held": [{"issue": %q, "reason": "dispatch_blocker", "heldBy": [%q]}]}`, seen, hidden)},
		{legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{"held": [{"issue": %q, "reason": "children_first", "heldBy": [%q]}]}`, seen, otherHidden)},
		{legion.AdmissionKey, legion.FieldSettings, fmt.Sprintf(`{"some_new_field": {"about": %q}}`, hidden)},
		{legion.AdmissionKey, legion.FieldSettings, fmt.Sprintf(`{"some_new_field": {"about": %q}}`, seen)},
		{hidden, legion.FieldPhase, `"implementing"`},
		{seen, legion.FieldPhase, `"testing"`},
		{seen, legion.FieldPhase, fmt.Sprintf(`{"issue": %q}`, hidden)},
		{seen, legion.FieldTree, fmt.Sprintf(`%q`, hidden)},
		{seen, legion.FieldTree, fmt.Sprintf(`%q`, seen)},
		{seen, legion.FieldTree, `null`},
		{moved, legion.FieldTree, fmt.Sprintf(`%q`, otherHidden)},
		{rooted, legion.FieldTree, fmt.Sprintf(`{"root": %q}`, hidden)},
		{seen, legion.FieldSlot, `1`},
		{seen, legion.FieldWaitingOn, fmt.Sprintf(`{"kind": "ask", "ask": %q}`, hiddenAsk)},
		{seen, legion.FieldWaitingOn, fmt.Sprintf(`{"kind": "ask", "ask": %q, "unknownMember": %q}`, seenAsk, hidden)},
		{seen, legion.FieldWaitingOn, fmt.Sprintf(`{"kind": "gate", "artifactId": %q, "gateVersion": 2}`, hiddenDocument)},
		{seen, legion.FieldWaitingOn, fmt.Sprintf(`{"kind": "gate", "artifactId": %q, "gateVersion": 2}`, seenDocument)},
		{seen, legion.ClaimFieldPrefix + "implementer", `"running"`},
		{seen, legion.InTurnFieldPrefix + "implementer", `true`},
		{seen, "unknown_field", fmt.Sprintf(`{"issue": %q}`, hidden)},
	} {
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, row.issue, row.field, row.value, at.Add(time.Duration(index)*time.Second))
	}
	stored, err := rig.Database.Pool.Query(t.Context(), `select value::text from legion_observations where project = $1 and observed_at >= $2 order by observed_at, id`, apitest.BrokerTestProject, at)
	if err != nil {
		t.Fatal(err)
	}
	values, err := pgx.CollectRows(stored, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	read := func(query string, inside bool) (string, core.PageForTest[apilegion.LegionObservationItemForTest]) {
		t.Helper()
		path := "/api/v2/projects/" + apitest.BrokerTestProject + "/legion/observations?from=2026-12-20T08:00:00Z&to=2026-12-20T10:00:00Z" + query
		response := rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		if inside {
			response = rig.AsPerson(t, http.MethodGet, path, nil)
		}
		apitest.RequireTaken(t, "GET "+path, response, http.StatusOK)
		return response.Body.String(), apitest.DecodeBody[core.PageForTest[apilegion.LegionObservationItemForTest]](t, response)
	}
	var public string
	for _, inside := range []bool{true, false} {
		body, answer := read("", inside)
		if len(answer.Items) != len(values) {
			t.Fatalf("the route gives %d changes while both projects are public, want %d: %s", len(answer.Items), len(values), body)
		}
		for index, item := range answer.Items {
			var want bytes.Buffer
			if err := json.Compact(&want, []byte(values[index])); err != nil {
				t.Fatal(err)
			}
			if string(item.Value) != want.String() {
				t.Errorf("the route gives %s of %q as %s while both projects are public, want the stored %s", item.Field, item.Issue, item.Value, want.String())
			}
		}
		public = body
	}

	rig.MakePrivate(t)
	if body, _ := read("", true); body != public {
		t.Errorf("the route changes the answer of a member of both projects: %s, want %s", body, public)
	}
	body, answer := read("", false)
	for _, named := range []string{hidden, otherHidden, hiddenAsk, hiddenDocument, "[" + apitest.PrivateTestProject + "]", "some_new_field"} {
		if strings.Contains(body, named) {
			t.Errorf("the route names %s to a reader outside its project: %s", named, body)
		}
	}
	got := make([]string, len(answer.Items))
	for index, item := range answer.Items {
		got[index] = item.Field + " " + string(item.Value)
	}
	want := []string{
		fmt.Sprintf(`admission {"active":[%[1]q],"blocked":[{"issue":%[1]q}],"cap":2,"held":[{"heldBy":[%[2]q],"issue":%[1]q,"reason":"dispatch_blocker"}],"rank":{"order":[%[1]q],"readAt":null,"unread":{"reason":"The daemon has no current delivery rank.","since":"2026-12-20T08:30:00Z"}},"waiting":[%[1]q]}`, seen, moved),
		fmt.Sprintf(`admission {"active":[%q],"cap":2}`, seen),
		fmt.Sprintf(`admission {"held":[{"issue":%q,"reason":""}]}`, seen),
		`phase "testing"`, `phase null`, `tree null`, fmt.Sprintf(`tree %q`, seen), `tree null`, `tree null`, `slot 1`,
		`waiting_on null`, fmt.Sprintf(`waiting_on {"ask":%q,"kind":"ask"}`, seenAsk),
		`waiting_on null`, fmt.Sprintf(`waiting_on {"artifactId":%q,"gateVersion":2,"kind":"gate"}`, seenDocument), `claim.implementer "running"`, `in_turn.implementer true`, `unknown_field null`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the route gives a reader outside\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if answer.Total != len(want) {
		t.Errorf("the route counts %d changes for a reader outside, want the %d that they get", answer.Total, len(want))
	}
	if last, paged := read(fmt.Sprintf("&limit=1&offset=%d", len(want)-1), false); len(paged.Items) != 1 || paged.Items[0].Field != "unknown_field" {
		t.Errorf("the route gives a reader outside %s as change %d, want the last one that they see", last, len(want))
	}
	if body, answer := read("&field="+legion.FieldSettings, false); answer.Total != 0 || len(answer.Items) != 0 {
		t.Errorf("the route gives a reader outside changes of the settings: %s", body)
	}
}

type observationStatementKey struct{}

type observationStatements struct {
	armed atomic.Bool
	most  atomic.Int64
	ended atomic.Int64
	after func()
}

func (s *observationStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if s.armed.Load() && strings.Contains(data.SQL, "observations") {
		return context.WithValue(ctx, observationStatementKey{}, true)
	}
	return ctx
}

func (s *observationStatements) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if read, _ := ctx.Value(observationStatementKey{}).(bool); !read {
		return
	}
	s.most.Store(max(s.most.Load(), data.CommandTag.RowsAffected()))
	if s.ended.Add(1) == 1 && s.after != nil {
		s.after()
	}
}

// TestLegionObservationsAreHeldToSightInBatches stores more admissions than one batch holds, each of which differs from the one
// before it in a hidden issue and in the number of P0 holders alone, then one that a visible issue changed, and once more a hidden change. A reader outside finds
// the first admission and the visible change, with that count, and no statement gives the server more rows than one batch holds.
func TestLegionObservationsAreHeldToSightInBatches(t *testing.T) {
	t.Parallel()
	statements := &observationStatements{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: statements})
	apitest.SeedSnapshotReader(t, rig.Database)
	hidden, otherHidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden work", nil), rig.Issue(t, apitest.PrivateTestProject, "More hidden work", nil)
	seen := rig.Issue(t, apitest.BrokerTestProject, "Visible work", nil)
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	const stored = 2*apilegion.LegionObservationsBatchForTest + 1
	apitest.LegionExec(t, rig.Database, `insert into legion_observations (project, issue_key, field, value, observed_at)
		select $1::text, $2::text, $3::text, jsonb_build_object('cap', 2, 'p0Holders', place % 2, 'active', jsonb_build_array((array[$4::text, $5::text])[1 + place % 2])),
			$6::timestamptz + place * interval '1 second'
		from generate_series(1, $7::int) place`,
		apitest.BrokerTestProject, legion.AdmissionKey, legion.FieldAdmission, hidden, otherHidden, at, stored)
	for index, active := range []string{fmt.Sprintf(`[%q]`, seen), fmt.Sprintf(`[%q, %q]`, seen, hidden)} {
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap": 2, "p0Holders": %d, "active": %s}`, index, active), at.Add(time.Duration(stored+1+index)*time.Second))
	}
	rig.MakePrivate(t)
	want := []string{`{"cap":2}`, fmt.Sprintf(`{"active":[%q],"cap":2}`, seen)}
	statements.armed.Store(true)
	response := testserver.ReadObservationsAs(t, rig, "")
	statements.armed.Store(false)
	apitest.RequireTaken(t, "the read of the admissions", response, http.StatusOK)
	answer := apitest.DecodeBody[core.PageForTest[apilegion.LegionObservationItemForTest]](t, response)
	var got []string
	for _, item := range answer.Items {
		got = append(got, string(item.Value))
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") || answer.Total != len(want) {
		t.Errorf("the route gives %d admissions, %d in all:\n%s\nwant\n%s", len(got), answer.Total, strings.Join(got[:min(len(got), 5)], "\n"), strings.Join(want, "\n"))
	}
	if most := statements.most.Load(); most != apilegion.LegionObservationsBatchForTest {
		t.Errorf("one statement gave the server %d observations, want at most the %d of one batch", most, apilegion.LegionObservationsBatchForTest)
	}
}

// TestLegionObservationsAreReadFromOneSnapshot stores a change while a reader's answer is being read, after its first statement. The
// answer neither counts nor gives it, and the next one does.
func TestLegionObservationsAreReadFromOneSnapshot(t *testing.T) {
	t.Parallel()
	statements := &observationStatements{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: statements})
	apitest.SeedSnapshotReader(t, rig.Database)
	seen := rig.Issue(t, apitest.BrokerTestProject, "Visible work", nil)
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, seen, legion.FieldPhase, `"implementing"`, at)
	rig.MakePrivate(t)
	statements.after = func() {
		statements.armed.Store(false)
		apitest.SeedLegionObservation(t, rig.Database, apitest.BrokerTestProject, seen, legion.FieldPhase, `"testing"`, at.Add(time.Second))
	}
	statements.armed.Store(true)
	for _, want := range []int{1, 2} {
		response := testserver.ReadObservationsAs(t, rig, "")
		apitest.RequireTaken(t, "the read of the changes", response, http.StatusOK)
		if answer := apitest.DecodeBody[core.PageForTest[apilegion.LegionObservationItemForTest]](t, response); answer.Total != want || len(answer.Items) != want {
			t.Errorf("an answer counts %d changes and gives %d, want %d: %s", answer.Total, len(answer.Items), want, response.Body)
		}
	}
	if statements.ended.Load() == 0 {
		t.Error("no change was stored while the first answer was read")
	}
}
