package delivery

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func (r *itemProtectionRig) admittedNumbers(t *testing.T, as context.Context) ([]int, error) {
	t.Helper()
	var numbers []int
	if err := r.pool.QueryRow(r.ctx, `select array_agg(number order by number) from delivery_pull_requests where repo = $1`, gadgetsRepo).Scan(&numbers); err != nil {
		t.Fatal(err)
	}
	return r.admittedOf(as, numbers)
}

func (r *itemProtectionRig) admittedOf(as context.Context, numbers []int) ([]int, error) {
	rows, err := r.requests.Query(as, `select number
		from public.pull_request_items_admission(array_fill($1::text, array[cardinality($2::integer[])]), $2::integer[])
		where admitted order by number`, gadgetsRepo, numbers)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

// The rule works a pull request's claims out in one large statement for each. A list takes the stored claims, which are
// the same, and leaves the statement to a pull request with a pending mark or with claims that nobody has read.
func TestAListReadDecidesByStoredClaims(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	seedAdmissionItems(t, rig)
	rig.settle(t)
	var stored, differ int
	if err := rig.pool.QueryRow(rig.ctx, `
		select count(*), count(*) filter (where (held.issue_keys, held.unread, held.own_claimed, held.words_unread)
			is distinct from (rule.issue_keys, rule.unread, rule.own_claimed, rule.words_unread))
		from pull_request_items i
		cross join lateral public.pull_request_item_current_claims(i.repo, i.number) held
		cross join lateral public.pull_request_item_claims(i.repo, i.number) rule
		where not i.item_claims_unread`).Scan(&stored, &differ); err != nil {
		t.Fatal(err)
	}
	if stored < 4 || differ != 0 {
		t.Fatalf("%d of %d items hold claims that the rule does not give, want at least 4 items and no difference", differ, stored)
	}
	readers := []struct {
		who string
		as  context.Context
	}{{"an outsider", rig.outsider}, {"a member of the hidden project", rig.both}, {"a reader of every project", rig.everyone}}
	want := make([][]int, len(readers))
	for index, reader := range readers {
		numbers, err := rig.admittedNumbers(t, reader.as)
		if err != nil {
			t.Fatalf("%s: %v", reader.who, err)
		}
		want[index] = numbers
	}
	if len(want[0]) == 0 || len(want[0]) >= len(want[2]) {
		t.Fatalf("an outsider reads %v and a reader of every project %v, so the list hides nothing", want[0], want[2])
	}

	claimMarkExec(t, rig.pool, `create or replace function public.pull_request_item_claims(p_repo text, p_number integer)
		returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
			cited_addresses text[])
		language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
		begin raise exception 'the claims of #% are worked out', p_number; end $$`)
	for index, reader := range readers {
		if numbers, err := rig.admittedNumbers(t, reader.as); err != nil || !reflect.DeepEqual(numbers, want[index]) {
			t.Errorf("%s reads %v (%v) from stored claims, want %v", reader.who, numbers, err, want[index])
		}
	}
	rig.link(t, hiddenIssue, firstSourceURL(901)+"/commits")
	_, err := rig.admittedNumbers(t, rig.outsider)
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Message != "the claims of #901 are worked out" {
		t.Errorf("a list with a pending mark on #901 answers %v, want the claims of #901 worked out", err)
	}
}

func TestAQueuedPullRequestIsDecidedByTheRule(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const number = 951
	rig.link(t, hiddenIssue, firstSourceURL(number))
	rig.settle(t)
	if err := QueueObservedPullRequest(rig.ctx, rig.pool, gadgetsRepo, number); err != nil {
		t.Fatal(err)
	}
	var stored, held []string
	if err := rig.pool.QueryRow(rig.ctx, `select i.item_claim_issue_keys, c.issue_keys
		from pull_request_items i cross join lateral public.pull_request_item_current_claims(i.repo, i.number) c
		where i.repo = $1 and i.number = $2 and not exists (
			select from pull_request_item_claim_marks m where m.repo = i.repo and m.number = i.number)`, gadgetsRepo, number).Scan(&stored, &held); err != nil {
		t.Fatalf("read the queued item, which has no mark: %v", err)
	}
	if len(stored) != 0 || !reflect.DeepEqual(held, []string{hiddenIssue}) {
		t.Errorf("the queued item stores %v and is decided by %v, want nothing stored and the claim of %s", stored, held, hiddenIssue)
	}
}

func TestAListReadAsksOnceWhoNamesItsRepository(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	numbers := []int{941, 942, 943}
	for _, number := range numbers {
		claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, event_at)
			values ($1, $2, $3, 'work', 'main', 'merged', 'Unread work', $4, $5)`, gadgetsRepo, number, firstSourceHead(number), firstSourceURL(number), firstSourceMerged)
	}
	rig.settle(t)
	for _, statement := range []string{
		`create sequence public.repository_questions`,
		`alter function public.pull_request_repository_named_unseen(text, text[]) rename to repository_answer`,
		`create function public.pull_request_repository_named_unseen(p_repo text, p_projects text[]) returns boolean
			language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
			begin perform nextval('public.repository_questions'); return public.repository_answer(p_repo, p_projects); end $$`,
	} {
		claimMarkExec(t, rig.pool, statement)
	}
	questions := func(read func() (int, error)) (int, int) {
		t.Helper()
		claimMarkExec(t, rig.pool, `alter sequence public.repository_questions restart`)
		admitted, err := read()
		if err != nil {
			t.Fatal(err)
		}
		var asked int
		if err := rig.pool.QueryRow(rig.ctx, `select case when is_called then last_value else 0 end from public.repository_questions`).Scan(&asked); err != nil {
			t.Fatal(err)
		}
		return admitted, asked
	}
	listed, once := questions(func() (int, error) {
		admitted, err := rig.admittedOf(rig.both, numbers)
		return len(admitted), err
	})
	single, each := questions(func() (int, error) {
		rows, err := rig.requests.Query(rig.both, `select a.admitted from unnest($1::integer[]) n
			cross join lateral public.pull_request_item_admission($2, n) a where a.admitted`, numbers, gadgetsRepo)
		if err != nil {
			return 0, err
		}
		admitted, err := pgx.CollectRows(rows, pgx.RowTo[bool])
		return len(admitted), err
	})
	if listed != len(numbers) || single != len(numbers) || once != 1 || each != len(numbers) {
		t.Errorf("the list admits %d with %d questions, and one call each admits %d with %d; want %d admitted both times, with 1 question and with %d",
			listed, once, single, each, len(numbers), len(numbers))
	}
}
