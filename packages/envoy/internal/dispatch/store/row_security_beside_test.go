package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
)

// The link reads that seedLinkReads and seedHiddenNeighbours store, each named by its pull request.
const (
	seenHead             = "acme/beside#1"
	hiddenHead           = "acme/shared#2"
	missingHead          = "acme/shared#3"
	unreadHead           = "acme/shared#4"
	closedRepositoryHead = "hush/own#5"
	hiddenInSeenRepo     = "acme/beside#6"
	hiddenOfSeenNumber   = "acme/other#1"
)

type besideHead struct {
	repo        string
	number      int
	issue       string
	wordsUnread bool
}

// storeHeadsBesideLinkReads stores each head as it came, with the claims that it settles to and the words of a whole read,
// and a link read beside it. A head with unread words is hidden wherever a hidden project names its repository. The
// queue keeps a repository's name in lower case, and a head keeps the spelling that it came with.
func storeHeadsBesideLinkReads(t *testing.T, tx pgx.Tx, heads ...besideHead) {
	t.Helper()
	for _, head := range heads {
		title, source := "Work", "none"
		if head.issue != "" {
			title, source = head.issue+": work", "title_body"
		}
		ownerExec(t, tx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source,
				attribution_complete, event_at, checked_at)
			values ($1, $2, 'beside-' || $2::integer, 'work', 'main', 'open', $3, nullif($4, ''), $5, $6, now(), now())`,
			head.repo, head.number, title, head.issue, source, !head.wordsUnread)
		ownerExec(t, tx, `insert into pull_request_link_reads (repo, number, generation, due_at) values (lower($1), $2::integer, $2::integer, now())`, head.repo, head.number)
	}
	ownerExec(t, tx, `select settle_pull_request_item_claim_marks(repo, number) from (select distinct repo, number from pull_request_item_claim_marks) marked`)
	ownerExec(t, tx, `update pull_request_items i set own_inputs = jsonb_build_object('version', $1::integer, 'head_sha', h.head_sha, 'base_ref', h.base_ref,
			'head_ref', h.head_ref, 'title', h.title, 'url', h.url, 'inputs', jsonb_build_object('TitleKeys', to_jsonb(array_remove(array[h.issue_key], null)), 'CitedIssues', '[]'::jsonb,
				'BranchKeys', '[]'::jsonb, 'CommitKeys', '[]'::jsonb, 'BodyTrailerKeys', '[]'::jsonb, 'CommitTrailerKeys', '[]'::jsonb, 'TitleOnlyKeys', '[]'::jsonb, 'HeadRepo', null))
		from pull_request_heads h where lower(h.repo) = i.repo and h.number = i.number and h.attribution_complete`, attributiontext.Version)
	ownerExec(t, tx, `select refresh_pull_request_item_claims(repo, number) from pull_request_items`)
}

func seedLinkReads(t *testing.T, tx pgx.Tx) {
	t.Helper()
	ownerExec(t, tx, `insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
		('BESIDE', 'Beside', 'alice', 'alice', 'public', 'acme/beside'), ('HUSHED', 'Hushed', 'hal', 'hal', 'private', 'hush/own')`)
	ownerExec(t, tx, `insert into issues (key, project_key, number, title, created_by, rank)
		select key || '-1', key, 1, 'Work', '{"kind":"user","id":"alice"}', 'U' from projects where key in ('BESIDE', 'HUSHED')`)
	storeHeadsBesideLinkReads(t, tx, besideHead{repo: "Acme/Beside", number: 1, issue: "BESIDE-1"}, besideHead{repo: "Acme/Shared", number: 2, issue: "HUSHED-1"},
		besideHead{repo: "Acme/Shared", number: 4, wordsUnread: true}, besideHead{repo: "Hush/Own", number: 5})
	ownerExec(t, tx, `insert into pull_request_link_reads (repo, number, generation, due_at) values ('acme/shared', 3, 3, now())`)
}

// seedHiddenNeighbours stores a hidden head in the repository of the head that everybody reads, and one with its number. A
// policy that compares only one of the two would show their link reads.
func seedHiddenNeighbours(t *testing.T, tx pgx.Tx) {
	t.Helper()
	storeHeadsBesideLinkReads(t, tx, besideHead{repo: "Acme/Beside", number: 6, issue: "HUSHED-1"}, besideHead{repo: "Acme/Other", number: 1, issue: "HUSHED-1"})
}

func everyLinkRead() []string {
	return []string{seenHead, hiddenInSeenRepo, hiddenOfSeenNumber, hiddenHead, missingHead, unreadHead, closedRepositoryHead}
}

// linkReadProblems are the readers who get other link reads than those beside the heads that they may read.
func linkReadProblems(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	var public []string
	if err := tx.QueryRow(t.Context(), `select array_agg(key order by key) from projects where visibility = 'public'`).Scan(&public); err != nil {
		t.Fatal(err)
	}
	var problems []string
	for _, reader := range []struct {
		name   string
		viewer Viewer
		want   []string
	}{
		{"a full member outside the private project", Viewer{Sees: public, Open: true}, []string{seenHead}},
		{"a full member who sees every project", Viewer{Sees: append(slices.Clone(public), "HUSHED"), EveryProject: true, Open: true}, everyLinkRead()},
		{"a member held to the public project", Viewer{Sees: []string{"BESIDE"}}, []string{seenHead}},
		{"a member held to the private project", Viewer{Sees: []string{"HUSHED"}}, []string{hiddenInSeenRepo, hiddenOfSeenNumber, hiddenHead}},
	} {
		if got := readLinkReadsAs(t, tx, reader.viewer); !slices.Equal(got, reader.want) {
			problems = append(problems, fmt.Sprintf("%s reads the link reads of %v, want %v", reader.name, got, reader.want))
		}
	}
	return problems
}

func asRequestOf(t *testing.T, tx pgx.Tx, viewer Viewer, read func(pgx.Tx)) {
	t.Helper()
	asReader, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer asReader.Rollback(t.Context())
	if err := SetViewer(t.Context(), asReader, viewer); err != nil {
		t.Fatal(err)
	}
	ownerExec(t, asReader, `set local role dispatch_app`)
	read(asReader)
}

func readLinkReadsAs(t *testing.T, tx pgx.Tx, viewer Viewer) []string {
	t.Helper()
	var held []string
	asRequestOf(t, tx, viewer, func(tx pgx.Tx) {
		if err := tx.QueryRow(t.Context(), `select coalesce(array_agg(repo || '#' || number order by repo, number), '{}') from pull_request_link_reads
			where repo in ('acme/beside', 'acme/other', 'acme/shared', 'hush/own')`).Scan(&held); err != nil {
			t.Fatal(err)
		}
	})
	return held
}

// owedReads are the answers of the reads that a request makes of the queue: the heads beside which it finds an owed read, the
// heads of the issue that merge_bot_claimed_heads calls unread, and the pull requests of the issue that the merge window takes.
func owedReads(t *testing.T, tx pgx.Tx, viewer Viewer) string {
	t.Helper()
	var said string
	asRequestOf(t, tx, viewer, func(tx pgx.Tx) {
		if err := tx.QueryRow(t.Context(), `select format('beside %s, unread %s, taken %s',
			array(select h.number from pull_request_heads h where h.repo in ('Acme/Beside', 'Acme/Shared', 'Hush/Own')
				and exists (select from pull_request_link_reads l where l.repo = lower(h.repo) and l.number = h.number) order by h.number),
			array(select c.number from merge_bot_claimed_heads('Acme/Beside', 'BESIDE-1', '{}', 1) c where c.unread),
			array(select p.number from merge_window_issue_pulls('BESIDE-1', array['acme/beside']) p))`).Scan(&said); err != nil {
			t.Fatal(err)
		}
	})
	return said
}

func TestALinkReadIsReadWhereItsHeadIs(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	t.Run("the reads of a request", func(t *testing.T) {
		inRolledBack(t, database, func(tx pgx.Tx) {
			seedLinkReads(t, tx)
			ownerExec(t, tx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('Acme/Beside', 'main', 'base', '{}', now())`)
			ownerExec(t, tx, `insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
				select repo, number, head_sha, event_at, 'BESIDE-1', true from pull_request_heads where repo = 'Acme/Beside'`)
			outside := Viewer{Sees: []string{"BESIDE"}, Open: true}
			if got, want := owedReads(t, tx, outside), "beside {1}, unread {1}, taken {}"; got != want {
				t.Errorf("while its read is owed: %s, want %s", got, want)
			}
			ownerExec(t, tx, `delete from pull_request_link_reads`)
			if got, want := owedReads(t, tx, outside), "beside {}, unread {}, taken {1}"; got != want {
				t.Errorf("once its read is done: %s, want %s", got, want)
			}
		})
	})
	t.Run("nothing is private", func(t *testing.T) {
		inRolledBack(t, database, func(tx pgx.Tx) {
			seedLinkReads(t, tx)
			seedHiddenNeighbours(t, tx)
			ownerExec(t, tx, `update projects set visibility = 'public' where visibility <> 'public'`)
			if got := readLinkReadsAs(t, tx, Viewer{Sees: []string{"BESIDE"}, Open: true}); !slices.Equal(got, everyLinkRead()) {
				t.Errorf("a full member reads the link reads of %v while nothing is private, want %v", got, everyLinkRead())
			}
		})
	})
	const heads = "exists (select from public.pull_request_heads h where "
	for _, control := range []struct {
		name, before, using string
		outside             []string
	}{
		{"the installed policy", "", "", nil},
		{"control: the heads read as their owner", `create function public.head_stands(repo text, number integer) returns boolean language sql stable security definer
			set search_path = pg_catalog, public as $$ select exists (select from pull_request_heads h where h.number = $2 and lower(h.repo) = lower($1)) $$`,
			"public.head_stands(repo, number)", []string{seenHead, hiddenInSeenRepo, hiddenOfSeenNumber, hiddenHead, unreadHead, closedRepositoryHead}},
		{"control: the repository alone", "", heads + "lower(h.repo) = lower(pull_request_link_reads.repo))", []string{seenHead, hiddenInSeenRepo}},
		{"control: the number alone", "", heads + "h.number = pull_request_link_reads.number)", []string{seenHead, hiddenOfSeenNumber}},
	} {
		t.Run(control.name, func(t *testing.T) {
			inRolledBack(t, database, func(tx pgx.Tx) {
				seedLinkReads(t, tx)
				seedHiddenNeighbours(t, tx)
				if control.using == "" {
					for _, problem := range linkReadProblems(t, tx) {
						t.Error(problem)
					}
					return
				}
				if control.before != "" {
					ownerExec(t, tx, control.before)
				}
				ownerExec(t, tx, `alter policy `+RowSecurityPolicyName+` on pull_request_link_reads using (`+control.using+`)`)
				want := fmt.Sprintf("a full member outside the private project reads the link reads of %v,", control.outside)
				if problems := linkReadProblems(t, tx); !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, want) }) {
					t.Errorf("the comparison finds %q, want one that begins %q", problems, want)
				}
			})
		})
	}
}
