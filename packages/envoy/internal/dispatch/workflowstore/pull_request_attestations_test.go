package workflowstore

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func namedAttestationWrite(repo string, number int) AttestationWrite {
	write := testerOfA(uuid.NewString())
	write.PullRequest = &StepPullRequest{Repo: repo, Number: number}
	return write
}

func TestAnAttestationKeyAppendsItsPullRequest(t *testing.T) {
	pool := storetest.Open(t).Pool
	old := putAttestation(t, pool, testerOfA(uuid.NewString()), minute(0))
	if old.ID != "LEG-1/1/a/c/1" {
		t.Fatalf("unnamed key = %q", old.ID)
	}
	write := namedAttestationWrite("AcMe/WidGets", 12)
	if got := putAttestation(t, pool, write, minute(1)).ID; got != "LEG-1/1/a/c/1/acme/widgets/12" {
		t.Fatalf("named key = %q, want LEG-1/1/a/c/1/acme/widgets/12", got)
	}
}

func TestANamedAttestationOrdersWritesByAttemptThenEntry(t *testing.T) {
	pool := storetest.Open(t).Pool
	write := namedAttestationWrite("acme/widgets", 12)
	write.Attempt, write.Entry = 5, 3
	first := putAttestation(t, pool, write, minute(0))
	if first.ID != "LEG-1/1/a/c/1/acme/widgets/12" {
		t.Errorf("write uses key %q, want named record", first.ID)
	}
	for i, row := range []struct {
		attempt, entry int64
		verdict, want  string
	}{
		{4, 20, VerdictRead, VerdictFail}, {5, 2, VerdictRead, VerdictFail},
		{5, 3, VerdictPass, VerdictPass}, {5, 4, VerdictFail, VerdictFail},
		{6, 0, VerdictPass, VerdictPass},
	} {
		write.Attempt, write.Entry, write.Verdict = row.attempt, row.entry, row.verdict
		got := putAttestation(t, pool, write, minute(i+1))
		if got.Verdict != row.want || got.ID != first.ID {
			t.Errorf("attempt %d entry %d: got %s at %s, want %s at %s", row.attempt, row.entry, got.Verdict, got.ID, row.want, first.ID)
		}
	}
}

func TestCurrentAndSavedPullAttestationsShareTheRevocationOrder(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, derivedFails := range []bool{false, true} {
		for _, derivedFirst := range []bool{false, true} {
			for _, want := range []struct {
				name           string
				attempt, entry int64
				revokes        bool
			}{
				{"older attempt", 1, 99, false},
				{"older entry", 2, 4, false},
				{"equal", 2, 5, true},
				{"newer entry", 2, 6, true},
				{"newer attempt", 3, 0, true},
			} {
				t.Run(fmt.Sprintf("derived failure %t/derived first %t/%s", derivedFails, derivedFirst, want.name), func(t *testing.T) {
					pass := namedAttestationWrite("acme/widgets", 12)
					pass.Issue = "LEG-" + uuid.NewString()
					pass.Attempt, pass.Entry, pass.Verdict = 2, 5, VerdictPass
					fail := namedAttestationWrite("acme/widgets", 13)
					fail.Issue, fail.Attempt, fail.Entry = pass.Issue, want.attempt, want.entry
					fail.ReadHead = commitOf("d")
					before, after := attestationOf(pass, minute(0)), attestationOf(fail, minute(1))
					legacy, derived := fail, before
					if derivedFails {
						legacy, derived = pass, after
					}
					derived.Writer = model.Actor{Kind: "system", ID: "dispatch-task-workflow"}
					if derivedFirst {
						if got, err := readAttestations(t.Context(), pool, pass.Issue, nil, nil, map[string]Attestation{derived.ID: derived}); err != nil ||
							!reflect.DeepEqual(got, []Attestation{derived}) {
							t.Fatalf("read with the derived fact alone = %+v, %v", got, err)
						}
					}
					storedAt := before.WrittenAt
					if !derivedFails {
						storedAt = after.WrittenAt
					}
					written := putAttestation(t, pool, legacy, storedAt)
					if !derivedFirst && !reflect.DeepEqual(issueAttestations(t, pool, pass.Issue), []Attestation{written}) {
						t.Fatal("the stored fact did not stand before the other source arrived")
					}
					if derivedFails {
						before, after = written, derived
					} else {
						before, after = derived, written
					}
					if want.revokes {
						id, pull := before.ID, before.PullRequest
						before = after
						before.ID, before.PullRequest = id, pull
					}
					rows, err := readAttestations(t.Context(), pool, pass.Issue, nil, nil, map[string]Attestation{derived.ID: derived})
					if err != nil || !reflect.DeepEqual(rows, []Attestation{before, after}) {
						t.Fatalf("combined read = %+v, %v; want %+v", rows, err, []Attestation{before, after})
					}
					if kept := issueAttestations(t, pool, pass.Issue); !reflect.DeepEqual(kept, []Attestation{written}) {
						t.Fatalf("the derived fact changed saved rows: %+v", kept)
					}
				})
			}
		}
	}
}

func TestSavedAttestationRevokesAnotherPullUntilItsRunIsCorrected(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, verdict := range []string{VerdictRead, VerdictFail} {
		t.Run(verdict, func(t *testing.T) {
			own := namedAttestationWrite("acme/widgets", 12)
			own.Issue = "LEG-" + uuid.NewString()
			own.Attempt, own.Entry, own.Verdict = 2, 5, VerdictPass
			current := attestationOf(own, minute(0))
			current.Writer = model.Actor{Kind: "system", ID: "dispatch-task-workflow"}

			other := namedAttestationWrite("acme/widgets", 13)
			other.Issue = own.Issue
			other.Attempt, other.Entry, other.Verdict = 2, 5, VerdictPass
			otherPass := putAttestation(t, pool, other, minute(1))

			own.Verdict = verdict
			own.ReadHead = commitOf("d")
			revocation := putAttestation(t, pool, own, minute(2))
			revocation.ID, revocation.PullRequest = otherPass.ID, otherPass.PullRequest
			check := func(wantOther Attestation) {
				t.Helper()
				rows, err := readAttestations(t.Context(), pool, own.Issue, nil, nil, map[string]Attestation{current.ID: current})
				if err != nil || !reflect.DeepEqual(rows, []Attestation{current, wantOther}) {
					t.Fatalf("combined read = %+v, %v; want %+v", rows, err, []Attestation{current, wantOther})
				}
			}
			check(revocation)

			own.Verdict = VerdictPass
			putAttestation(t, pool, own, minute(3))
			check(otherPass)
		})
	}
}

func TestAnEarlierDispatchListsNoAttestationThatNamesAPullRequest(t *testing.T) {
	pool := storetest.Open(t).Pool
	unnamed := putAttestation(t, pool, testerOfA(uuid.NewString()), minute(0))
	write := namedAttestationWrite("acme/widgets", 12)
	putAttestation(t, pool, write, minute(1))
	old := earlierAttestationRead(t, pool, "LEG-1")
	if len(old) != 1 || old[0].Step != unnamed.Step {
		t.Fatalf("earlier build lists %+v; want only the unnamed step %s", old, unnamed.Step)
	}
	if got := issueAttestations(t, pool, "LEG-1"); len(got) != 2 {
		t.Fatalf("current build lists %d records; want named and unnamed", len(got))
	}
}

func earlierAttestationRead(t *testing.T, q store.Queryer, issue string) []Attestation {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		with latest_plans as (
			select distinct on (p.attributes->>'generation')
				p.attributes->>'generation' as generation, p.attributes->'tasks' as tasks
			from workflow_tuples t
			join workflow_nodes p on p.kind = t.from_kind and p.id = t.from_id
			where t.to_kind = 'issue' and t.to_id = $1 and t.kind = 'part_of'
				and t.from_kind = 'plan' and t.asserted and $2::text is null
			order by p.attributes->>'generation', p.made_at desc, p.id desc
		), task_blocks as (
			select p.generation, jsonb_object_agg(task.id, coalesce(task.block_id, '')) as ids,
				bool_or(task.block_id <> '') as scoped
			from latest_plans p
			cross join lateral jsonb_to_recordset(p.tasks) as task(id text, block_id text)
			group by p.generation
		)
		select n.id, n.attributes, written.who, written.at
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join task_blocks p on p.generation = n.attributes->>'generation'
		cross join lateral (
			select v.who, v.at from workflow_tuples v
			where v.from_kind = n.kind and v.from_id = n.id and v.to_kind = 'value' and v.asserted
			order by v.seq desc
			limit 1
		) written
		where t.to_kind = 'issue' and t.to_id = $1 and t.kind = 'part_of'
			and t.from_kind = 'attestation' and t.asserted
			and ($2::text is null or n.id = $2)
			and (
				$2::text is not null
				or (not coalesce(p.scoped, false)
					and coalesce(n.attributes->>'task_block_id', '') = ''
					and coalesce(n.attributes->>'attester_block_id', '') = '')
				or (n.attributes->>'task_block_id' <> '' and n.attributes->>'attester_block_id' <> ''
					and p.ids->>(n.attributes->>'task') = n.attributes->>'task_block_id'
					and p.ids->>(n.attributes->>'attester') = n.attributes->>'attester_block_id')
			)
	`, issue, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []Attestation
	for rows.Next() {
		var id string
		var attributes, writer []byte
		var at time.Time
		if err := rows.Scan(&id, &attributes, &writer, &at); err != nil {
			t.Fatal(err)
		}
		row, err := attestationFrom(id, attributes, writer, at)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}
