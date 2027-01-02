package asks

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnAnswerLeavesNoMark(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	if _, err := database.Pool.Exec(ctx, `
		create function test_fact_owes_index() returns trigger language plpgsql as $$
		begin
			insert into ask_block_state (ask_id, owed_at, windows_owed_at) values (new.from_id::uuid, now(), now())
			on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
			insert into refs_forms_owed (kind, id, enqueued_at) values ('ask', new.from_id::uuid, now())
			on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = excluded.enqueued_at;
			return null;
		end $$;
		create trigger test_fact_owes_index after insert on graph_tuples
		for each row when (new.from_kind = 'ask' and new.kind = 'answer_state') execute function test_fact_owes_index();
	`); err != nil {
		t.Fatalf("mark a question when its state arrives in the graph: %v", err)
	}
	replacement := model.AskAnswer{User: alice.ID, Selected: []string{"Yes"}, At: followLockAt.Add(time.Hour)}
	for _, row := range []struct {
		name    string
		endings []Ending
	}{
		{"an answer that links an issue", []Ending{answered("FLOCK-2 does.")}},
		{"an answer that links nothing", []Ending{answered("The crew.")}},
		{"an answer in place of another", []Ending{answered("FLOCK-2 does."), NowReanswered(replacement, alice, nil, Given{User: alice.ID, At: followLockAt})}},
	} {
		id := seedAsk(t, database, question("Who follows?"))
		for _, ending := range row.endings {
			settleAsk(t, database, id, ending)
		}
		if waiting := waitingMarks(t, database, id); len(waiting) > 0 {
			t.Errorf("%s: the marks %v wait, want none", row.name, waiting)
		}
		if unmarked, err := refs.Unstamped(ctx, database.Pool, "ask", id); err != nil || unmarked {
			t.Errorf("%s: a link names no event: %t, %v", row.name, unmarked, err)
		}
	}
}

func waitingMarks(t *testing.T, database *store.Store, id string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'ask_block_state' from ask_block_state where ask_id = $1::text::uuid and owed_at is not null
		union all select 'refs_forms_owed' from refs_forms_owed where kind = 'ask' and id = $1::text::uuid
		union all select 'refs_decisions_forms_owed' from refs_decisions_forms_owed where kind = 'ask' and id = $1::text::uuid
		union all select 'refs_store_forms_owed' from refs_store_forms_owed where kind = 'ask' and id = $1::text::uuid
		union all select 'refs_result_forms_owed' from refs_result_forms_owed where kind = 'ask' and id = $1::text::uuid
		union all select 'refs_one_source_owed' from refs_one_source_owed where kind = 'ask' and id = $1::text::uuid
	`, id)
	if err != nil {
		t.Fatalf("read the marks of ask %s: %v", id, err)
	}
	waiting, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the marks of ask %s: %v", id, err)
	}
	return waiting
}

func TestARestoredAndRewordedQuestionIsIndexedWithItsNewWords(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document := seedDocument(t, database, "spec")
	named := model.AskApprovalDocument{ArtifactID: document, Name: "spec", Version: 1, RequestedVersion: 1}
	approval := func() New {
		ask := request(named)
		ask.Question = ApprovalQuestion([]model.AskApprovalDocument{named}, "FLOCK-2 is ready.")
		return ask
	}
	for _, row := range []struct {
		name       string
		ask, apart New
		before     Ending
		back, edit write
		words      string
	}{
		{
			name: "a block that comes back with other words", before: removed(),
			ask: blockQuestion(document), apart: blockQuestion(seedDocument(t, database, "plan")),
			back: settleTo(NowRestored(alice, followLockAt)),
			edit: func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
				return Reword(ctx, u, lock, id, Wording{
					Question: "Who follows the crew?", Options: []model.AskOption{{Label: "Yes"}}, Urgency: "normal", Settled: true,
				}, worker)
			},
			words: "Who follows the crew?",
		},
		{
			name: "an approval request that opens again and is renewed", before: withdrawn(),
			ask: approval(), apart: approval(),
			back: settleTo(NowReopened(alice, followLockAt)),
			edit: func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
				return RenewApproval(ctx, u, lock, id, Renewal{Documents: []model.AskApprovalDocument{named}, Summary: "The crew is ready."}, worker)
			},
			words: "The crew is ready.",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := seedAsk(t, database, row.ask)
			settleAsk(t, database, id, row.before)
			x := begin(t, database)
			back, opened, err := row.back(ctx, x.unsent, x.lock, id)
			if err != nil {
				t.Fatal(err)
			}
			edited, reworded, err := row.edit(ctx, x.unsent, x.lock, id)
			if err != nil {
				t.Fatal(err)
			}
			x.wrote(back, opened, nil)
			x.wrote(edited, reworded, nil)
			x.commit()

			rows, err := database.Pool.Query(ctx, `
				select excerpt from ask_blocks where ask_id = $1::uuid and type = $2 and removed_at is null
			`, id, refs.AskQuestionPart)
			if err != nil {
				t.Fatal(err)
			}
			indexed, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if len(indexed) != 1 || !strings.Contains(indexed[0], row.words) {
				t.Errorf("the index holds the question %q, want the new words %q alone", indexed, row.words)
			}
			links, err := refs.HeldTargets(ctx, database.Pool, "ask", id)
			if err != nil || slices.Contains(links, refs.Target{Kind: "issue", ID: "FLOCK-2"}) {
				t.Errorf("the question links %v (%v), want no link of its old words", links, err)
			}
			if waiting := waitingMarks(t, database, id); len(waiting) > 0 {
				t.Errorf("the marks %v wait, want none", waiting)
			}

			apart := seedAsk(t, database, row.apart)
			settleAsk(t, database, apart, row.before)
			for _, step := range []write{row.back, row.edit} {
				x := begin(t, database)
				x.wrote(step(ctx, x.unsent, x.lock, apart))
				x.commit()
			}
			if got, want := indexOf(t, database, id), indexOf(t, database, apart); got != want {
				t.Errorf("one transaction leaves the index\n%s\nand a transaction for each write leaves\n%s", got, want)
			}
		})
	}
}

func indexOf(t *testing.T, database *store.Store, id string) string {
	t.Helper()
	var index string
	if err := database.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
			'state', (select jsonb_build_array(revision, next_block, body_sha256) from ask_block_state where ask_id = $1::text::uuid),
			'parts', (select jsonb_agg(jsonb_build_array(block_id, position, type, excerpt, changed_revision) order by block_id)
			          from ask_blocks where ask_id = $1::text::uuid),
			'links of parts', (select jsonb_agg(jsonb_build_array(block_id, to_kind, to_id) order by block_id, to_kind, to_id)
			                   from ask_block_refs where ask_id = $1::text::uuid),
			'links', (select jsonb_agg(jsonb_build_array(to_kind, to_id) order by to_kind, to_id)
			          from refs where from_kind = 'ask' and from_id = $1::text))::text
	`, id).Scan(&index); err != nil {
		t.Fatalf("read the index of ask %s: %v", id, err)
	}
	return index
}

func TestTheEventNamesWhoAnswered(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	gave := func(user string, at time.Time) model.AskAnswer {
		return model.AskAnswer{User: user, Selected: []string{}, Text: new("The crew."), At: at}
	}
	answer := NowAnswered(gave(" Bea@Example.com ", followLockAt), alice, nil)
	leaving := removed()
	leaving.from, leaving.change.KeepAnswer = StateAnswered, false
	named := model.AskApprovalDocument{ArtifactID: seedDocument(t, database, "spec"), Name: "spec", Version: 1, RequestedVersion: 1}
	bea := []string{"bea@example.com"}
	var emile string
	if err := database.Pool.QueryRow(ctx, `select user_threads_login('Émile@Example.com')`).Scan(&emile); err != nil {
		t.Fatalf("read how the database writes the login: %v", err)
	}
	for _, trigger := range []string{"enable", "disable"} {
		if _, err := database.Pool.Exec(ctx, `alter table asks `+trigger+` trigger user_threads_ask`); err != nil {
			t.Fatal(err)
		}
		block := blockQuestion(seedDocument(t, database, "plan-"+trigger))
		for _, row := range []struct {
			name    string
			ask     New
			endings []Ending
			want    []string
		}{
			{"an answer", question("Who follows?"), []Ending{answer}, bea},
			{"an answer of a login with a capital outside ASCII", question("Who follows?"),
				[]Ending{NowAnswered(gave("Émile@Example.com", followLockAt), alice, nil)}, []string{emile}},
			{"an answer in place of another", question("Who follows?"), []Ending{
				answer, NowReanswered(gave("BEA@example.com", followLockAt.Add(time.Hour)), alice, nil, Given{User: "bea@example.com", At: followLockAt}),
			}, bea},
			{"an approval that carries over", request(named), []Ending{NowCarried(gave("Bea@Example.com", followLockAt), alice)}, bea},
			{"an answer that comes back with its block", block, []Ending{answer, leaving, NowRestored(worker, followLockAt)}, bea},
			{"a withdrawal", question("Who follows?"), []Ending{withdrawn()}, []string{}},
		} {
			id := seedAsk(t, database, row.ask)
			for _, ending := range row.endings {
				settleAsk(t, database, id, ending)
			}
			var told []string
			if err := database.Pool.QueryRow(ctx, `
				select array(select jsonb_array_elements_text(payload->'thread_logins'))
				from events where payload->>'id' = $1 order by id desc limit 1
			`, id).Scan(&told); err != nil {
				t.Fatalf("%s, trigger %sd: read whom the event names: %v", row.name, trigger, err)
			}
			if !slices.Equal(told, row.want) {
				t.Errorf("%s, trigger %sd: the event names %q, want %q", row.name, trigger, told, row.want)
			}
		}
	}
}

func TestTwoEndingsOfOneTransactionLeaveTheMarksOfTheLast(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	replacement := model.AskAnswer{User: alice.ID, Selected: []string{"Yes"}, At: followLockAt.Add(time.Hour)}
	reanswered := settleTo(NowReanswered(replacement, alice, nil, Given{User: alice.ID, At: followLockAt}))
	for _, pair := range []struct {
		name          string
		first, second write
		leaves        string
	}{
		{"an answer, then another", settleTo(answered("FLOCK-2 does.")), reanswered, StateAnswered},
		{"a withdrawal, then a reopening", settleTo(withdrawn()), settleTo(NowReopened(alice, followLockAt)), StateOpen},
	} {
		id := seedAsk(t, database, question("Who follows?"))
		x := begin(t, database)
		x.wrote(pair.first(ctx, x.unsent, x.lock, id))
		x.wrote(pair.second(ctx, x.unsent, x.lock, id))
		x.commit()
		if left := storedAsk(t, database, id); left.State != pair.leaves {
			t.Errorf("%s: the question is %s, want %s", pair.name, left.State, pair.leaves)
		}
		if waiting := waitingMarks(t, database, id); len(waiting) > 0 {
			t.Errorf("%s: the marks %v wait, want none", pair.name, waiting)
		}
	}
}
