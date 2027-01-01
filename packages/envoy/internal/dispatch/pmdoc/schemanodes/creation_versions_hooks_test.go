//go:build testhooks

package schemanodes

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const firstTextOfLinkedImages = `
with moved as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}', '27'::jsonb)
    where ((kind = 'supertag' and id in ('component', 'conclusion'))
        or (kind = 'attribute' and id in (
            'plan_task/pull_request', 'plan_task/workspace',
            'requirement/kind', 'requirement/under', 'requirement/supports', 'requirement/about',
            'requirement/base', 'requirement/removes',
            'check/statement', 'check/procedure', 'check/runner', 'check/selector', 'check/job',
            'check/time_limit', 'check/base', 'check/removes',
            'component/name', 'component/kind', 'component/under', 'component/joins',
            'component/base', 'component/removes',
            'conclusion/statement', 'conclusion/difference', 'conclusion/no_statement')))
      and (attributes->>'creatable_since')::int = 26
    returning kind, id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', '27', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from moved order by kind, id;

with moved as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '27'::jsonb)
    where kind = 'attribute' and id = 'plan_task/needs'
      and (attributes->>'issue_tree_creatable_since')::int = 26
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'issue_tree_creatable_since', 'value', '27', now(),
       '{"kind":"system","id":"block-schema-linked-images"}'::jsonb, 0, null, true
from moved;`

const moveCreations = `
update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', to_jsonb($1::int))
where (kind, id) in (('supertag', 'component'), ('attribute', 'plan_task/pull_request'));
`

const moveIssueTreeCreation = `
update graph_nodes set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', to_jsonb($1::int))
where kind = 'attribute' and id = 'plan_task/needs'`

type stagedCreations struct{ component, pullRequest, issueTreeNeeds int }

func creationsOf(t *testing.T, schema pmdoc.BlockSchema) stagedCreations {
	t.Helper()
	var held stagedCreations
	for _, typ := range schema.Types {
		switch typ.Name {
		case "component":
			held.component = typ.CreatableSince
		case "plan_task":
			held.pullRequest = typ.Attributes.Get("pull_request").CreatableSince
			held.issueTreeNeeds = typ.Attributes.Get("needs").IssueTreeCreatableSince
		}
	}
	return held
}

// The migration of the linked images leaves the numbers of the staged creations as a running
// release serves them, and its first text moved them. This build serves its own manifest from
// either store, and from one whose numbers are lower. A store whose numbers are higher puts those
// creations off.
//
//nolint:paralleltest // it installs pmdoc's process-wide block schema.
func TestThisBuildServesItsOwnCreationsFromAStoreOfEitherText(t *testing.T) {
	ctx := context.Background()
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	own := decodeSchema(t, pmdoc.SchemaJSON())
	built := pmdoc.BuiltSchemaVersion()
	release := creationsOf(t, own)
	for _, row := range []struct {
		name         string
		moves        func(exec func(sql string, args ...any))
		stored, want stagedCreations
	}{
		{"the migration as it stands", func(func(string, ...any)) {}, stagedCreations{26, 26, 26}, release},
		{"the migration's first text", func(exec func(string, ...any)) { exec(firstTextOfLinkedImages) }, stagedCreations{27, 27, 27}, release},
		{"higher numbers", func(exec func(string, ...any)) {
			exec(moveCreations, built+2)
			exec(moveIssueTreeCreation, built+2)
		}, stagedCreations{built + 2, built + 2, built + 2}, stagedCreations{built + 2, built + 2, built + 2}},
		{"lower numbers", func(exec func(string, ...any)) {
			exec(moveCreations, 23)
			exec(moveIssueTreeCreation, 23)
		}, stagedCreations{23, 23, 23}, release},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := storetest.Open(t).Pool
			row.moves(func(sql string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("move the store's creations: %v", err)
				}
			})
			stored, err := Read(ctx, pool)
			if err != nil {
				t.Fatalf("read the store's schema: %v", err)
			}
			if held := creationsOf(t, stored); held != row.stored {
				t.Fatalf("the store holds the creations %+v, want %+v", held, row.stored)
			}
			if err := InstallFromStore(ctx, pool); err != nil {
				t.Fatalf("install the store's schema: %v", err)
			}
			served := decodeSchema(t, pmdoc.SchemaJSON())
			if created := creationsOf(t, served); created != row.want {
				t.Errorf("from a store that holds %+v this build serves the creations %+v, want %+v", row.stored, created, row.want)
			}
			text, wanted := encodeSchema(t, served), encodeSchema(t, own)
			t.Logf("store %+v: serves %+v at version %d", row.stored, creationsOf(t, served), served.Version)
			if row.want == release && string(text) != string(wanted) {
				t.Errorf("this build serves\n%s\nwant its own manifest\n%s", text, wanted)
			}
			if pmdoc.CanIntroduceQualifiedPlanNeed() != (row.want.issueTreeNeeds <= built) {
				t.Errorf("a need into another issue can be introduced: %t, with the creation at %d in a build of %d", pmdoc.CanIntroduceQualifiedPlanNeed(), row.want.issueTreeNeeds, built)
			}
		})
	}
}

func encodeSchema(t *testing.T, value pmdoc.BlockSchema) []byte {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode a block schema: %v", err)
	}
	return text
}

// The store carries dormant creation versions from earlier releases. The current build
// creates the task-form fields and keeps the defect reference staged.
//
//nolint:paralleltest // it installs pmdoc's process-wide block schema.
func TestThisBuildCreatesByItsOwnNumbersFromTheStoreOfAnEarlierBuild(t *testing.T) {
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	own := string(pmdoc.SchemaJSON())
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	stored, err := Read(ctx, pool)
	if err != nil {
		t.Fatalf("read the store's schema: %v", err)
	}
	fields := []string{"role", "agent", "model", "fixes_defect", "attests"}
	creations := func(schema pmdoc.BlockSchema) map[string]int {
		held := map[string]int{}
		for _, typ := range schema.Types {
			if typ.Name != "plan_task" {
				continue
			}
			for _, field := range fields {
				held[field] = typ.Attributes.Get(field).CreatableSince
			}
		}
		return held
	}
	for field, since := range creations(stored) {
		if since != 25 {
			t.Errorf("the store creates plan_task.%s from %d, want 25", field, since)
		}
	}
	if err := InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the store's schema: %v", err)
	}
	for field, since := range creations(decodeSchema(t, pmdoc.SchemaJSON())) {
		want := 27
		if field == "fixes_defect" {
			want = 29
		}
		if since != want {
			t.Errorf("this build serves plan_task.%s as created from %d, want %d", field, since, want)
		}
	}
	served, err := json.Marshal(decodeSchema(t, pmdoc.SchemaJSON()))
	if err != nil {
		t.Fatal(err)
	}
	wanted, err := json.Marshal(decodeSchema(t, []byte(own)))
	if err != nil {
		t.Fatal(err)
	}
	if string(served) != string(wanted) {
		t.Errorf("from the store this build serves\n%s\nwant its own manifest\n%s", served, wanted)
	}
	if version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(); version != 28 || creatable != 27 {
		t.Errorf("this build serves schema version %d and creates up to %d, want 28 and 27", version, creatable)
	}
}

// CreateHeldPlanFields opens plan_task's role, agent, model, fixes_defect and attests from the
// store's version, 25, and moves nothing else of what this build serves: the other staged elements
// stay staged. Off again, the build serves its own manifest again.
//
//nolint:paralleltest // it installs pmdoc's process-wide block schema and sets what the process creates.
func TestTheHeldPlanFieldsOpenAloneWhereTheProcessIsTold(t *testing.T) {
	ctx := context.Background()
	pool := storetest.Open(t).Pool
	own := decodeSchema(t, pmdoc.SchemaJSON())
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	testcleanup.Add(t, func() { pmdoc.CreateHeldPlanFields(false) })
	held := []string{"role", "agent", "model", "fixes_defect", "attests"}
	opened := decodeSchema(t, pmdoc.SchemaJSON())
	for _, typ := range opened.Types {
		if typ.Name != "plan_task" {
			continue
		}
		for index := range typ.Attributes {
			if slices.Contains(held, typ.Attributes[index].Name) {
				typ.Attributes[index].CreatableSince = 25
			}
		}
	}
	for _, step := range []struct {
		name string
		on   bool
		want pmdoc.BlockSchema
	}{{"before", false, own}, {"on", true, opened}, {"off again", false, own}} {
		pmdoc.CreateHeldPlanFields(step.on)
		if err := InstallFromStore(ctx, pool); err != nil {
			t.Fatalf("%s: install the store's schema: %v", step.name, err)
		}
		if served, want := encodeSchema(t, decodeSchema(t, pmdoc.SchemaJSON())), encodeSchema(t, step.want); string(served) != string(want) {
			t.Errorf("%s: this build serves\n%s\nwant\n%s", step.name, served, want)
		}
		if creatable := pmdoc.SchemaCreatable(); creatable != 27 {
			t.Errorf("%s: this build creates up to schema version %d, want 27", step.name, creatable)
		}
	}
}

//nolint:paralleltest // it installs pmdoc's process-wide block schema.
func TestTheInstalledSchemaKeepsAnAuthoredCheckAndNamedDelivery(t *testing.T) {
	const deliveryPlan = `:::plan_task{#work role="implementer"}
Implement and publish the change.
:::

:::plan_task{#independent role="reviewer" needs="dispatch://ACME-1/artifact/plan-md#b-work" attests="dispatch://ACME-1/artifact/plan-md#b-work"}
Review the exact pull request head independently.
:::

:::plan_task{#deliver role="merger" merge_of="work" needs="dispatch://ACME-1/artifact/plan-md#b-work dispatch://ACME-1/artifact/plan-md#b-independent"}
Deliver the reviewed input to the protected base.
:::
`
	const checkRef = "dispatch://ACME-1/artifact/verification-md#b-main"
	const checkedPlan = deliveryPlan + `
:::plan_task{#check-main needs="dispatch://ACME-1/artifact/plan-md#b-deliver" check="` + checkRef + `"}
Verify the assigned check after delivery.
:::
`
	ctx := t.Context()
	database := storetest.OpenThroughMigration(t, 20270101011039)
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	previous, err := Read(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the graph of the named-delivery release: %v", err)
	}
	if err := pmdoc.Install(previous); err != nil {
		t.Fatalf("install the graph of the named-delivery release: %v", err)
	}
	legacy, _, _, err := pmdoc.ParseWritten(deliveryPlan, nil)
	if err != nil {
		t.Fatalf("write the named delivery under the previous graph: %v", err)
	}
	if since := pmdoc.DocumentSince(legacy); since != 27 {
		t.Fatalf("the named delivery needs schema %d, want 27", since)
	}
	if _, err := pmdoc.Parse(checkedPlan); !errors.Is(err, pmdoc.ErrUnknownElement) || !strings.Contains(err.Error(), `attribute "check"`) {
		t.Fatalf("the previous graph read the authored check with %v, want an unknown check attribute", err)
	}

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the named-delivery store: %v", err)
	}
	if err := InstallFromStore(ctx, database.Pool); err != nil {
		t.Fatalf("install the migrated graph: %v", err)
	}
	held, err := pmdoc.Parse(checkedPlan)
	if err != nil {
		t.Fatalf("read the authored check under the migrated graph: %v", err)
	}
	if _, _, _, err := pmdoc.ParseWritten(checkedPlan, nil); !errors.Is(err, pmdoc.ErrSchema) ||
		!strings.Contains(err.Error(), `reads attribute "check" of typed block "plan_task" but cannot write it yet`) {
		t.Errorf("create an authored check under the reader: %v, want a creation refusal for check", err)
	}
	if pmdoc.CanIntroduceQualifiedPlanNeed() {
		t.Error("the reader allows a new need into another issue")
	}
	const defect = ":::plan_task{#fix fixes_defect=\"13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c\"}\nFix the defect.\n:::\n"
	if _, _, _, err := pmdoc.ParseWritten(defect, nil); !errors.Is(err, pmdoc.ErrSchema) || !strings.Contains(err.Error(), "cannot write it yet") {
		t.Errorf("create a defect reference under the reader: %v, want a creation refusal", err)
	}
	_, _, saved, err := pmdoc.ParseWritten(strings.Replace(checkedPlan, "Implement and", "Implement safely and", 1), held)
	if err != nil {
		t.Fatalf("save the edited plan with a held check: %v", err)
	}
	reopened, err := pmdoc.Parse(saved.Markdown)
	if err != nil {
		t.Fatalf("reread the saved plan: %v", err)
	}
	if len(reopened.Children) != 4 || reopened.Children[2].ID() != "deliver" || reopened.Children[3].ID() != "check-main" {
		t.Fatalf("reread the delivery and check blocks: %s", saved.Markdown)
	}
	delivery := pmdoc.PlanTaskOf(reopened.Children[2])
	if mergeOf, ok := delivery.MergeOf(); !ok || mergeOf != "work" {
		t.Errorf("reread delivery merge_of = %q, want work", mergeOf)
	}
	check := pmdoc.PlanTaskOf(reopened.Children[3])
	if references, ok := check.Check(); !ok || !slices.Equal(references, []string{checkRef}) {
		t.Errorf("reread authored check = %q, want %q", references, checkRef)
	}
	if role, ok := check.Role(); ok {
		t.Errorf("reread an explicit role %q on the task that omitted it", role)
	}
	if !strings.Contains(saved.Markdown, "Implement safely and publish the change.") {
		t.Errorf("the saved plan lost the prose edit: %s", saved.Markdown)
	}
	since := pmdoc.DocumentSince(reopened)
	if since != 28 {
		t.Errorf("the checked plan needs schema %d, want 28", since)
	}
	if err := pmdoc.Install(previous); err != nil {
		t.Fatalf("reinstall the graph of the named-delivery release: %v", err)
	}
	if err := pmdoc.AdmitDeclared(since, saved.Markdown); !errors.Is(err, pmdoc.ErrUnknownElement) {
		t.Errorf("the previous reader admitted a stored plan holding check with %v", err)
	}
}
