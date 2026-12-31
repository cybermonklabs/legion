//go:build testhooks

package schemanodes

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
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
			t.Logf("store %+v: serves %+v at version %d, SHA-256 %x; blocks.json %x", row.stored, creationsOf(t, served), served.Version, sha256.Sum256(text), sha256.Sum256(wanted))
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

// The store creates plan_task's role, agent, model, fixes_defect and attests from version 25, as
// the migrations of legion-envoy-v62.8.0 left it. This build serves its own numbers and creates none
// of them.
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
		if since != 27 {
			t.Errorf("this build serves plan_task.%s as created from %d, want 27", field, since)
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
	if version, creatable := pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(); version != 26 || creatable != 18 {
		t.Errorf("this build serves schema version %d and creates up to %d, want 26 and 18", version, creatable)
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
		if step.on && pmdoc.SchemaCreatable() != 25 {
			t.Errorf("%s: this build creates up to schema version %d, want 25", step.name, pmdoc.SchemaCreatable())
		}
	}
}
