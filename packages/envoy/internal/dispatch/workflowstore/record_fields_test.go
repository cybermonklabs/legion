package workflowstore

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestEveryNameARecordWriteChangesIsAFieldOfItsRecord(t *testing.T) {
	at := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	commit := strings.Repeat("a", 40)
	fix := StepWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Project: new("LEG"), Task: new("default"), Kind: new(StepKindStep),
		Place: new(1), Role: new("implementer"), Type: new("fix"), Agent: new("omp"), Session: new("session-1"),
		Model: new("model-a"), SetModel: new("model-a"), Profile: new("rebuilt"), Generation: new(int64(1)),
		Answers: &[]StepAnswer{{Model: "model-a", Calls: 2}}, StartedAt: new(at), EndedAt: new(at.Add(time.Minute)),
		StartOrdinal: new(int64(1)),
		Result:       new(ResultFailed), ReturnedTo: new(1), Report: new(uuid.NewString()),
		StartCommit: new(commit), EndCommit: new(commit), FixCheck: new("check-1"),
		Experiment:  &StepExperiment{Experiment: "exp", Variant: "a"},
		PullRequest: &StepPullRequest{Repo: "cybermonklabs/legion", Number: 9599},
	}
	retro := StepWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Task: new("default"), Kind: new(StepKindRetro), Place: new(0),
		Role: new("retro"), Generation: new(int64(1)), Rating: &StepRating{Rating: 4, Reason: "it held"},
	}
	requireEveryFieldStated(t, []any{fix, retro})
	for _, write := range []StepWrite{fix, retro} {
		_, stated, err := write.attributes()
		if err != nil {
			t.Fatalf("state the step write %+v: %v", write, err)
		}
		requireRecordFields(t, "model.StepRecord", reflect.TypeFor[model.StepRecord](), stated, "project", "start_ordinal")
	}

	owner := PlanWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Project: new("LEG"), Source: new(PlanSourceOwner), Generation: new(int64(1)),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 2},
		Tasks:    []PlanTask{{ID: "default", Steps: []string{"implementer"}, Needs: &[]string{}}},
	}
	grouped := PlanWrite{
		ID: uuid.NewString(), Issue: "LEG-1", Group: "owner", Source: new(PlanSourceOwner), Generation: new(int64(1)),
		ProductionCheckRole: new("tester"),
		Document:            PlanDocument{ArtifactID: uuid.NewString(), Version: 2},
		Tasks:               []PlanTask{{ID: "default", Role: "implementer"}},
	}
	edited := grouped
	edited.TextEditBaseVersion = new(1)
	cancelled := grouped
	cancelled.Tasks, cancelled.CancelAll = []PlanTask{}, true
	defaulted := owner
	defaulted.Source, defaulted.Document = new(PlanSourceDefault), PlanDocument{}
	taskPlan := owner
	taskPlan.Group = "owner"
	taskPlan.Tasks = []PlanTask{{ID: "work", Role: "implementer"}}
	passedOver := taskPlan
	passedOver.Source, passedOver.Document, passedOver.Group, passedOver.PassesOverOwner = new(PlanSourceDefault), PlanDocument{}, "default", true
	requireEveryFieldStated(t, []any{owner, defaulted, taskPlan, passedOver, grouped, edited, cancelled})
	for _, write := range []PlanWrite{owner, defaulted, taskPlan, passedOver, grouped, edited, cancelled} {
		_, stated, err := write.attributes()
		if err != nil {
			t.Fatalf("state the plan write %+v: %v", write, err)
		}
		if write.Group != "" && !slices.ContainsFunc(stated, func(a attribute) bool {
			return a.name == "plan_group" && a.text == write.Group
		}) {
			t.Error("a task-form write did not state its plan_group")
		}
		for _, field := range []struct {
			name   string
			stated bool
		}{
			{"production_check_role", write.ProductionCheckRole != nil},
			{"text_edit_receipt", write.TextEditBaseVersion != nil},
		} {
			if got := slices.ContainsFunc(stated, func(a attribute) bool { return a.name == field.name }); got != field.stated {
				t.Errorf("plan write %+v states %s: %t, want %t", write, field.name, got, field.stated)
			}
		}
		// The node keeps the versioned receipt; the record projects its base version, not the receipt.
		requireRecordFields(t, "model.PlanRecord", reflect.TypeFor[model.PlanRecord](), stated, "project", "text_edit_receipt")
	}
}

func requireEveryFieldStated(t *testing.T, writes []any) {
	t.Helper()
	of := reflect.TypeOf(writes[0])
	for index := range of.NumField() {
		if !slices.ContainsFunc(writes, func(write any) bool { return !reflect.ValueOf(write).Field(index).IsZero() }) {
			t.Errorf("no %s here states %s, so its name goes unchecked", of.Name(), of.Field(index).Name)
		}
	}
}

func requireRecordFields(t *testing.T, name string, record reflect.Type, stated []attribute, nodeOnly ...string) {
	t.Helper()
	fields := []string{}
	for index := range record.NumField() {
		fields = append(fields, strings.Split(record.Field(index).Tag.Get("json"), ",")[0])
	}
	names, want := []string{}, []string{}
	for _, field := range stated {
		names = append(names, field.name)
		if !slices.Contains(nodeOnly, field.name) {
			want = append(want, field.name)
		}
	}
	changed := RecordFields(names)
	if !slices.Equal(changed, want) {
		t.Errorf("RecordFields of %v = %v, want %v: every written record field", names, changed, want)
	}
	for _, field := range changed {
		if !slices.Contains(fields, field) {
			t.Errorf("a write can name %q in changed, which is no field of %s: its fields are %v", field, name, fields)
		}
	}
}

func TestAStepsRowHoldsEachValueInItsOwnJSONForm(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const id = "3f2b8c1e-5d4a-4e6f-8a7b-9c0d1e2f3a4b"
	start := startOf(retroOf(id), minute(0))
	start.Project = new("LEG")
	start.Generation = new(int64(math.MaxInt64))
	start.StartOrdinal = new(int64(9007199254740993))
	start.Answers = &[]StepAnswer{}
	put(t, pool, start, minute(0))
	values := []string{
		"issue=LEG-1", "project=LEG", "generation=9223372036854775807", "task=default", "kind=retro", "step=0", "role=implementer",
		"answers=[]", "start_ordinal=9007199254740993", "started_at=2026-11-16T10:00:00Z",
	}
	requireStoredNode(t, pool, "the start", KindStep, id, `{"kind": "retro", "role": "implementer", "step": 0, "task": "default", "issue": "LEG-1", `+
		`"answers": [], "project": "LEG", "generation": 9223372036854775807, "started_at": "2026-11-16T10:00:00Z", "start_ordinal": 9007199254740993}`, values)

	holdLaterMember(t, pool, KindStep, id)
	end := rated(endOf(retroOf(id), ResultFailed, minute(5)), 4, `It held <b> & "quoted" é.`)
	end.Model = new("vendor/model")
	end.ReturnedTo = new(0)
	put(t, pool, end, minute(5))
	values = append(values, "model=vendor/model", "result=failed", "ended_at=2026-11-16T10:05:00Z", "returned_to=0", "rating=4", `rating_reason=It held <b> & "quoted" é.`)
	requireStoredNode(t, pool, "the end", KindStep, id, `{"kind": "retro", "role": "implementer", "step": 0, "task": "default", "issue": "LEG-1", "model": "vendor/model", `+
		`"rating": 4, "result": "failed", "answers": [], "project": "LEG", "ended_at": "2026-11-16T10:05:00Z", "generation": 9223372036854775807, `+
		`"started_at": "2026-11-16T10:00:00Z", "returned_to": 0, "later_release": {"a": 12345678901234567890, "b": [1.50, null]}, `+
		`"rating_reason": "It held <b> & \"quoted\" é.", "start_ordinal": 9007199254740993}`, values)

	again := rated(endOf(start, ResultFailed, minute(9)), 2, "Another reason.")
	again.Project = new("OTHER")
	again.Generation = new(int64(2))
	again.StartOrdinal = new(int64(1))
	again.Answers = &[]StepAnswer{{Model: "vendor/other", Calls: 1}}
	again.Model = new("vendor/other")
	again.ReturnedTo = new(3)
	requireSetsNothing(t, pool, "a write of fields that the run holds", KindStep, id, func() { put(t, pool, again, minute(9)) })

	const answered = "5a6b7c8d-1e2f-4a3b-9c4d-5e6f7a8b9c0d"
	run := implementer(answered)
	run.Answers = &[]StepAnswer{{Model: "vendor/model<1>&2", Calls: math.MaxInt64}, {Model: "vendor/other", Calls: 1}}
	put(t, pool, run, minute(10))
	requireStoredNode(t, pool, "a run with answers", KindStep, answered, `{"kind": "step", "role": "implementer", "step": 2, "task": "default", "type": "implementation", `+
		`"agent": "legion-leg-leg-1-implementer", "issue": "LEG-1", "answers": [{"calls": 9223372036854775807, "model": "vendor/model<1>&2"}, `+
		`{"calls": 1, "model": "vendor/other"}], "generation": 1}`, []string{
		"issue=LEG-1", "generation=1", "task=default", "kind=step", "step=2", "role=implementer", "type=implementation", "agent=legion-leg-leg-1-implementer",
		`answers=[{"model":"vendor/model\u003c1\u003e\u00262","calls":9223372036854775807},{"model":"vendor/other","calls":1}]`,
	})
}

func TestAPlansRowHoldsEachValueInItsOwnJSONForm(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const id = "7c1d2e3f-4a5b-4c6d-8e7f-0a1b2c3d4e5f"
	const artifact = "8d2e3f4a-5b6c-4d7e-9f80-1b2c3d4e5f60"
	putPlan(t, pool, defaultPlan(id, "LEG-1", 1), minute(0))
	values := []string{
		"issue=LEG-1", "generation=1", "source=default", "artifact_id=", "version=0",
		`tasks=[{"id":"default","steps":["planner","implementer","tester","reviewer","acceptance:owner"],"guidance":{"skills":"","docs":""},"role_prompt":null}]`,
	}
	requireStoredNode(t, pool, "the default plan", KindPlan, id, `{"issue": "LEG-1", "tasks": [{"id": "default", `+
		`"steps": ["planner", "implementer", "tester", "reviewer", "acceptance:owner"], "guidance": {"docs": "", "skills": ""}, "role_prompt": null}], `+
		`"source": "default", "version": 0, "generation": 1, "artifact_id": ""}`, values)

	holdLaterMember(t, pool, KindPlan, id)
	owner := defaultPlan(id, "LEG-1", 1)
	owner.Source = new(PlanSourceOwner)
	owner.Document = PlanDocument{ArtifactID: artifact, Version: 1}
	owner.Group = "owner"
	owner.ProductionCheckRole = new("")
	owner.Tasks = []PlanTask{{ID: "default", Role: "implementer", Text: "Move <a> & <b>."}}
	putPlan(t, pool, owner, minute(1))
	const ownerTasks = `tasks=[{"id":"default","role":"implementer","text":"Move \u003ca\u003e \u0026 \u003cb\u003e.","guidance":{"skills":"","docs":""},"role_prompt":null}]`
	values = append(values, "source=owner", "artifact_id="+artifact, "version=1", "plan_group=owner", "production_check_role=", ownerTasks)
	requireStoredNode(t, pool, "the owner's plan", KindPlan, id, `{"issue": "LEG-1", "tasks": [{"id": "default", "role": "implementer", "text": "Move <a> & <b>.", `+
		`"guidance": {"docs": "", "skills": ""}, "role_prompt": null}], "source": "owner", "version": 1, "generation": 1, "plan_group": "owner", `+
		`"artifact_id": "8d2e3f4a-5b6c-4d7e-9f80-1b2c3d4e5f60", "later_release": {"a": 12345678901234567890, "b": [1.50, null]}, "production_check_role": ""}`, values)

	edited := owner
	edited.Document.Version = 2
	edited.ProductionCheckRole = new("tester")
	edited.TextEditBaseVersion = new(1)
	putPlan(t, pool, edited, minute(2))
	values = append(values, "source=owner", "artifact_id="+artifact, "version=2", "production_check_role=tester", `text_edit_receipt={"version":2,"base_version":1}`, ownerTasks)
	requireStoredNode(t, pool, "the text edit", KindPlan, id, `{"issue": "LEG-1", "tasks": [{"id": "default", "role": "implementer", "text": "Move <a> & <b>.", `+
		`"guidance": {"docs": "", "skills": ""}, "role_prompt": null}], "source": "owner", "version": 2, "generation": 1, "plan_group": "owner", `+
		`"artifact_id": "8d2e3f4a-5b6c-4d7e-9f80-1b2c3d4e5f60", "later_release": {"a": 12345678901234567890, "b": [1.50, null]}, `+
		`"text_edit_receipt": {"version": 2, "base_version": 1}, "production_check_role": "tester"}`, values)

	identified := edited
	identified.TextEditBaseVersion = nil
	identified.Tasks = []PlanTask{{ID: "default", BlockID: "b-1", Role: "implementer"}}
	putPlan(t, pool, identified, minute(3))
	values = append(values, "version=2",
		`tasks=[{"id":"default","block_id":"b-1","role":"implementer","text":"Move \u003ca\u003e \u0026 \u003cb\u003e.","guidance":{"skills":"","docs":""},"role_prompt":null}]`)
	requireStoredNode(t, pool, "the block id", KindPlan, id, `{"issue": "LEG-1", "tasks": [{"id": "default", "role": "implementer", "text": "Move <a> & <b>.", `+
		`"block_id": "b-1", "guidance": {"docs": "", "skills": ""}, "role_prompt": null}], "source": "owner", "version": 2, "generation": 1, "plan_group": "owner", `+
		`"artifact_id": "8d2e3f4a-5b6c-4d7e-9f80-1b2c3d4e5f60", "later_release": {"a": 12345678901234567890, "b": [1.50, null]}, `+
		`"text_edit_receipt": {"version": 2, "base_version": 1}, "production_check_role": "tester"}`, values)

	requireSetsNothing(t, pool, "the same version again", KindPlan, id, func() { putPlan(t, pool, identified, minute(4)) })
	requireSetsNothing(t, pool, "a lower version", KindPlan, id, func() { putPlan(t, pool, owner, minute(5)) })
}

func TestAnAttestationsRowHoldsEachValueInItsOwnJSONForm(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	const id = "LEG-1/1/a/c/1"
	first := testerOfA("9e3f4a5b-6c7d-4e8f-8091-2c3d4e5f6071")
	first.Entry, first.Attempt, first.Report = 0, 0, ""
	putAttestation(t, pool, first, minute(0))
	values := []string{
		"issue=LEG-1", "project=LEG", "generation=1", "task=a", "attester=c", "place=1", "run=9e3f4a5b-6c7d-4e8f-8091-2c3d4e5f6071",
		"entry=0", "attempt=0", "source_head=" + commitOf("a"), "read_head=" + commitOf("c"), "verdict=fail", "report=",
	}
	for _, node := range []struct{ kind, id string }{{KindAttestationRun, id + "/0/0"}, {KindAttestation, id}} {
		requireStoredNode(t, pool, "the first attempt", node.kind, node.id, `{"run": "9e3f4a5b-6c7d-4e8f-8091-2c3d4e5f6071", "task": "a", "entry": 0, "issue": "LEG-1", `+
			`"place": 1, "report": "", "attempt": 0, "project": "LEG", "verdict": "fail", "attester": "c", "read_head": "`+commitOf("c")+`", `+
			`"generation": 1, "source_head": "`+commitOf("a")+`"}`, values)
	}

	holdLaterMember(t, pool, KindAttestation, id)
	second := first
	second.Attempt, second.Verdict, second.Report = 1, VerdictPass, "af405b6c-7d8e-4f90-81a2-3d4e5f607182"
	putAttestation(t, pool, second, minute(1))
	values = append(values, "attempt=1", "verdict=pass", "report=af405b6c-7d8e-4f90-81a2-3d4e5f607182")
	requireStoredNode(t, pool, "the second attempt", KindAttestation, id, `{"run": "9e3f4a5b-6c7d-4e8f-8091-2c3d4e5f6071", "task": "a", "entry": 0, "issue": "LEG-1", `+
		`"place": 1, "report": "af405b6c-7d8e-4f90-81a2-3d4e5f607182", "attempt": 1, "project": "LEG", "verdict": "pass", "attester": "c", "read_head": "`+commitOf("c")+`", `+
		`"generation": 1, "source_head": "`+commitOf("a")+`", "later_release": {"a": 12345678901234567890, "b": [1.50, null]}}`, values)

	requireSetsNothing(t, pool, "the first attempt again", KindAttestation, id, func() { putAttestation(t, pool, first, minute(2)) })
}

func TestAStepTextThatPostgreSQLCannotHoldIsRefusedByItsStatement(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	for _, row := range []struct{ name, reason, statement, code string }{
		{"U+0000, which the row refuses", "a\x00b", "", "22P05"},
		{"a byte that is not UTF-8, which the log refuses", "a\xffb", "append step tuples: ", "22021"},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := uuid.NewString()
			_, err := tryPut(pool, rated(retroOf(id), 4, row.reason), minute(0))
			var refused *pgconn.PgError
			if start := "write step " + id + ": " + row.statement + "ERROR: "; !errors.As(err, &refused) || refused.Code != row.code || !strings.HasPrefix(err.Error(), start) {
				t.Errorf("the write answers %v, want an error of SQLSTATE %s that starts %q", err, row.code, start)
			}
			if nodes := countNodes(t, pool, id); nodes != 0 {
				t.Errorf("the refused write left %d nodes, want none", nodes)
			}
		})
	}
}

type patchTx struct {
	pgx.Tx
	patches []string
}

func (tx *patchTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "update workflow_nodes") {
		tx.patches = append(tx.patches, string(args[2].([]byte)))
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func TestAWriteSendsTheJSONBytesOfTheValuesItSets(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	opened, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Rollback(ctx)
	tx := &patchTx{Tx: opened}

	retro := rated(endOf(startOf(retroOf(uuid.NewString()), minute(0)), ResultFailed, minute(5)), 4, `It held <b> & "quoted" é.`)
	retro.Generation = new(int64(math.MaxInt64))
	retro.StartOrdinal = new(int64(9007199254740993))
	retro.ReturnedTo = new(0)
	retro.Answers = &[]StepAnswer{}
	answered := implementer(uuid.NewString())
	answered.Answers = &[]StepAnswer{{Model: "vendor/model<1>&2", Calls: math.MaxInt64}}
	for _, write := range []StepWrite{retro, answered, answered} {
		if _, _, err := PutStep(ctx, tx, write, daemon, minute(5)); err != nil {
			t.Fatal(err)
		}
	}

	defaulted := defaultPlan(uuid.NewString(), "LEG-1", 1)
	cancelled := defaulted
	cancelled.Source = new(PlanSourceOwner)
	cancelled.Document = PlanDocument{ArtifactID: "8d2e3f4a-5b6c-4d7e-9f80-1b2c3d4e5f60", Version: 1}
	cancelled.Tasks, cancelled.CancelAll = []PlanTask{}, true
	edited := cancelled
	edited.Document.Version = 2
	edited.TextEditBaseVersion = new(1)
	edited.Tasks, edited.CancelAll = []PlanTask{{ID: "default", Role: "implementer", Text: "Move <a> & <b>."}}, false
	for _, write := range []PlanWrite{defaulted, cancelled, edited} {
		if _, _, err := PutPlan(ctx, tx, write, daemon, minute(5)); err != nil {
			t.Fatal(err)
		}
	}

	want := []string{
		`{"answers":[],"ended_at":"2026-11-16T10:05:00Z","generation":9223372036854775807,"issue":"LEG-1","kind":"retro","rating":4,` +
			`"rating_reason":"It held \u003cb\u003e \u0026 \"quoted\" é.","result":"failed","returned_to":0,"role":"implementer",` +
			`"start_ordinal":9007199254740993,"started_at":"2026-11-16T10:00:00Z","step":0,"task":"default"}`,
		`{"agent":"legion-leg-leg-1-implementer","answers":[{"model":"vendor/model\u003c1\u003e\u00262","calls":9223372036854775807}],` +
			`"generation":1,"issue":"LEG-1","kind":"step","role":"implementer","step":2,"task":"default","type":"implementation"}`,
		`{"artifact_id":"","generation":1,"issue":"LEG-1","source":"default","tasks":[{"id":"default",` +
			`"steps":["planner","implementer","tester","reviewer","acceptance:owner"],"guidance":{"skills":"","docs":""},"role_prompt":null}],"version":0}`,
		`{"artifact_id":"8d2e3f4a-5b6c-4d7e-9f80-1b2c3d4e5f60","source":"owner","tasks":[],"version":1}`,
		`{"artifact_id":"8d2e3f4a-5b6c-4d7e-9f80-1b2c3d4e5f60","source":"owner","tasks":[{"id":"default","role":"implementer",` +
			`"text":"Move \u003ca\u003e \u0026 \u003cb\u003e.","guidance":{"skills":"","docs":""},"role_prompt":null}],` +
			`"text_edit_receipt":{"version":2,"base_version":1},"version":2}`,
	}
	if !slices.Equal(tx.patches, want) {
		t.Errorf("the writes send\n%s\nwant\n%s", strings.Join(tx.patches, "\n"), strings.Join(want, "\n"))
	}
}

func holdLaterMember(t *testing.T, pool *store.Pool, kind, id string) {
	t.Helper()
	held, err := pool.Exec(t.Context(), `
		update workflow_nodes set attributes = attributes || $3::jsonb where kind = $1 and id = $2
	`, kind, id, `{"later_release": {"a": 12345678901234567890, "b": [1.50, null]}}`)
	if err != nil || held.RowsAffected() != 1 {
		t.Fatalf("give %s %s a member of a later release: %d rows, %v", kind, id, held.RowsAffected(), err)
	}
}

func storedAttributes(t *testing.T, pool *store.Pool, kind, id string) (attributes, version string) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `
		select attributes::text, xmin::text from workflow_nodes where kind = $1 and id = $2
	`, kind, id).Scan(&attributes, &version); err != nil {
		t.Fatalf("read the attributes of %s %s: %v", kind, id, err)
	}
	return attributes, version
}

func requireStoredNode(t *testing.T, pool *store.Pool, after, kind, id, want string, values []string) {
	t.Helper()
	if attributes, _ := storedAttributes(t, pool, kind, id); attributes != want {
		t.Errorf("after %s the row of %s %s holds\n%s\nwant\n%s", after, kind, id, attributes, want)
	}
	var logged []string
	for _, tuple := range wholeLog(t, pool) {
		if tuple.fromKind == kind && tuple.fromID == id && tuple.toKind == KindValue {
			logged = append(logged, tuple.kind+"="+tuple.toID)
		}
	}
	if !slices.Equal(logged, values) {
		t.Errorf("after %s the log of %s %s states\n%s\nwant\n%s", after, kind, id, strings.Join(logged, "\n"), strings.Join(values, "\n"))
	}
}

func requireSetsNothing(t *testing.T, pool *store.Pool, what, kind, id string, write func()) {
	t.Helper()
	attributes, version := storedAttributes(t, pool, kind, id)
	log := wholeLog(t, pool)
	write()
	if held, after := storedAttributes(t, pool, kind, id); held != attributes || after != version {
		t.Errorf("%s moved the row of %s %s from version %s to %s, and its attributes from\n%s\nto\n%s", what, kind, id, version, after, attributes, held)
	}
	if after := wholeLog(t, pool); !reflect.DeepEqual(after, log) {
		t.Errorf("%s moved the log from %d tuples to %d, want no tuple", what, len(log), len(after))
	}
}
