package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const copiedCommentSource = "00000000-0000-4000-8000-000000000111"
const copiedRaceReferenceSource = "00000000-0000-4000-8000-000000000112"

func copiedSourceWorld(t *testing.T) *ruleProjectFillWorld {
	t.Helper()
	w := seedCopiedBlockWriter(t, storetest.Open(t), copiedBlockUpsert(t))
	w.project("BETA")
	w.issue("BETA-1", "BETA", 2)
	w.exec(`insert into comments (id, issue_key, author, body) values ($1::uuid, 'ACME-1', '{"kind":"user","id":"alice"}', 'A comment')`, copiedCommentSource)
	return w
}

const copiedCommentChildInsert = `insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
	values ('00000000-0000-4000-8000-000000000111', 'b', 'comment/00000000-0000-4000-8000-000000000111#b', 1, 'paragraph', 'sum', 'A child', 1, '2026-01-01')`

const copiedRefInsert = `insert into refs (from_kind, from_id, to_kind, to_id)
	values ('artifact', '00000000-0000-4000-8000-000000000112', $1, $2)`

const copiedReferenceCopy = `select to_rule_project from refs where from_id = '00000000-0000-4000-8000-000000000112'`

type copiedSourceRace struct {
	seed                            func(*ruleProjectFillWorld)
	source, child, read             string
	sourceArgs, childArgs           []any
	want                            string
	childFirstWait, sourceFirstWait bool
	after                           func(*ruleProjectFillWorld)
}

func copiedRunSourceRace(t *testing.T, race copiedSourceRace, sourceFirst bool) {
	t.Helper()
	w := copiedSourceWorld(t)
	if race.seed != nil {
		race.seed(w)
	}
	first, second := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
	defer first.Rollback(context.Background())
	defer second.Rollback(context.Background())
	firstSQL, secondSQL, firstArgs, secondArgs := race.child, race.source, race.childArgs, race.sourceArgs
	mustWait := race.childFirstWait
	if sourceFirst {
		firstSQL, secondSQL, firstArgs, secondArgs = race.source, race.child, race.sourceArgs, race.childArgs
		mustWait = race.sourceFirstWait
	}
	copiedProjectExec(t, first, firstSQL, firstArgs...)
	pid := second.Conn().PgConn().PID()
	finished := make(chan error, 1)
	go func() { finished <- copiedStatementThenCommit(t.Context(), second, secondSQL, secondArgs...) }()
	var completed, waited bool
	var secondErr error
	testwait.Until(t, "the second source/child operation to finish or enter an observed row wait", func() (bool, bool) {
		select {
		case secondErr = <-finished:
			completed = true
			return true, true
		default:
		}
		var err error
		waited, err = storetest.QueuedBehind(t.Context(), first, pid)
		if err != nil {
			t.Fatal(err)
		}
		return waited, waited
	})
	if mustWait && !waited {
		t.Fatalf("the lock-bearing operation completed without its required wait: %v", secondErr)
	}
	copiedProjectCommit(t, first)
	if !completed {
		secondErr = testwait.Receive(t, "the second source/child operation after its predecessor", finished)
	}
	if secondErr != nil {
		t.Fatalf("source/child pair: %v", secondErr)
	}
	if got := w.text(race.read); got != "" && got != race.want {
		t.Fatalf("copy=%q, want empty or %q, never a stale project", got, race.want)
	}
	if race.after != nil {
		race.after(w)
	}
	w.run(w.fill(7))
	if got := w.text(race.read); got != race.want {
		t.Fatalf("copy after the pass=%q, want %q", got, race.want)
	}
}

func testCopiedProjectSourceRaces(t *testing.T) {
	cases := map[string]copiedSourceRace{
		"citation_against_block_address_change": {
			source: `update document_blocks set node_id = 'ACME-1/notes#renamed' where artifact_id = $1::uuid and block_id = 'b'`, sourceArgs: []any{copiedWriterDocument},
			child: copiedRefInsert, childArgs: []any{"block", "ACME-1/notes#b"}, read: copiedReferenceCopy, childFirstWait: true,
		},
		"link_insert_against_block_delete": {
			source: `delete from document_blocks where artifact_id = $1::uuid and block_id = 'b'`, sourceArgs: []any{copiedWriterDocument},
			child: copiedRefInsert, childArgs: []any{"block", "ACME-1/notes#b"}, read: copiedReferenceCopy, childFirstWait: true,
		},
		"citation_against_document_removal": {
			source: `delete from artifacts where id = $1::uuid`, sourceArgs: []any{copiedWriterDocument},
			child: copiedRefInsert, childArgs: []any{"artifact", "ACME-1/notes"}, read: copiedReferenceCopy, childFirstWait: true,
		},
		"child_insert_against_source_key_change": {
			source: `update comments set issue_key = 'BETA-1' where id = $1::uuid`, sourceArgs: []any{copiedCommentSource},
			child: copiedCommentChildInsert, read: `select rule_project from comment_blocks where comment_id = '` + copiedCommentSource + `'`, want: "BETA", childFirstWait: true, sourceFirstWait: true,
		},
		"issue_project_change_against_comment_block_insert": {
			source: `update issues set project_key = 'BETA' where key = 'ACME-1'`,
			child:  copiedCommentChildInsert, read: `select rule_project from comment_blocks where comment_id = '` + copiedCommentSource + `'`, want: "BETA", childFirstWait: true, sourceFirstWait: true,
		},
		"link_insert_against_target_make": {
			source: `insert into issues (key, project_key, number, title, created_by, rank) values ('ACME-3', 'ACME', 3, 'A later target', '{}', 'a0003')`,
			child:  copiedRefInsert, childArgs: []any{"issue", "ACME-3"}, read: copiedReferenceCopy, want: "ACME",
			after: func(w *ruleProjectFillWorld) {
				t := w.t
				excerpt := copiedProjectTx(t, w.database)
				defer excerpt.Rollback(context.Background())
				copiedProjectExec(t, excerpt, `update refs set excerpt_text = 'Only the excerpt changed' where from_id = $1`, copiedRaceReferenceSource)
				if got := copiedProjectValue(t, excerpt, copiedReferenceCopy); got != "" {
					t.Fatalf("an excerpt-only update repaired the raced copy: %q", got)
				}
				probe := copiedProjectTx(t, w.database)
				defer probe.Rollback(context.Background())
				copiedProjectExec(t, probe, `select from issues where key = 'ACME-3' for update nowait`)
				copiedProjectCommit(t, probe)
				copiedProjectCommit(t, excerpt)
			},
		},
		"ordinary_update_against_source_delete": {
			seed:   func(w *ruleProjectFillWorld) { w.exec(copiedRefInsert, "block", "ACME-1/notes#b") },
			source: `delete from document_blocks where artifact_id = $1::uuid and block_id = 'b'`, sourceArgs: []any{copiedWriterDocument},
			child: `update refs set excerpt_text = 'A changed excerpt' where from_id = '` + copiedRaceReferenceSource + `'`, read: copiedReferenceCopy, childFirstWait: true, sourceFirstWait: true,
		},
	}
	for name, race := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, sourceFirst := range []bool{false, true} {
				t.Run(fmt.Sprint(sourceFirst), func(t *testing.T) { t.Parallel(); copiedRunSourceRace(t, race, sourceFirst) })
			}
		})
	}
	t.Run("child_insert_against_source_appearing", testCopiedSourceAppearsThenMoves)
	t.Run("citation_against_rename", testCopiedProjectCitationRenames)
	t.Run("issue_project_changes_on_both_ends_of_a_link", testCopiedProjectBothIssueEnds)
	t.Run("reads_owed_against_head_issue_change", testCopiedProjectHeadIssueRaces)
	t.Run("two_step_writes_of_one_node_complete", testCopiedProjectStepWrites)
	t.Run("node_insert_against_newer_part_of", testCopiedProjectNodePartOf)
	t.Run("part_of_against_part_of", testCopiedProjectPartOfWriters)
	t.Run("a_newest_part_of_tuple_held_with_no_change", testCopiedProjectHeldNewestPartOf)
	t.Run("a_lookup_skips_a_source_held_with_no_change", testCopiedProjectHeldWorkflowNode)
	t.Run("a_source_and_its_child_in_one_statement", testCopiedProjectOneStatement)
	t.Run("a_request_role_write_arms_statement_answers_as_the_base", testCopiedProjectRequestArms)
	t.Run("a_write_above_read_committed", testCopiedProjectIsolationMatrix)
}

func testCopiedProjectCitationRenames(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"old", "new"} {
		race := copiedSourceRace{source: `update artifacts set slug = 'renamed' where id = $1::uuid`, sourceArgs: []any{copiedWriterDocument}, child: copiedRefInsert, childArgs: []any{"artifact", "ACME-1/notes"}, read: copiedReferenceCopy, childFirstWait: target == "old"}
		if target == "new" {
			race.childArgs = []any{"artifact", "ACME-1/renamed"}
			race.want = "ACME"
		}
		for _, sourceFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("document/%s/%t", target, sourceFirst), func(t *testing.T) { t.Parallel(); copiedRunSourceRace(t, race, sourceFirst) })
		}
	}
	for _, key := range []string{"old", "new"} {
		race := copiedSourceRace{seed: func(w *ruleProjectFillWorld) { w.issue("ACME-3", "ACME", 3) }, source: `update issues set key = 'ACME-9' where key = 'ACME-3'`, child: copiedRefInsert, childArgs: []any{"issue", "ACME-3"}, read: copiedReferenceCopy, childFirstWait: key == "old"}
		if key == "new" {
			race.childArgs = []any{"issue", "ACME-9"}
			race.want = "ACME"
		}
		for _, sourceFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("issue/%s/%t", key, sourceFirst), func(t *testing.T) { t.Parallel(); copiedRunSourceRace(t, race, sourceFirst) })
		}
	}
	for _, key := range []string{"old", "new"} {
		race := copiedSourceRace{seed: func(w *ruleProjectFillWorld) {
			w.exec(`insert into pull_request_heads(repo, number, head_sha, state, issue_key) values ('acme/old',1,'abc','open','ACME-1')`)
		},
			source: `update pull_request_heads set repo = 'acme/new' where repo = 'acme/old' and number = 1`,
			child:  `insert into pull_request_reads_owed(repo, number, reason) values ($1,1,'failure') on conflict(repo,number) do update set reason=excluded.reason`, childArgs: []any{"acme/old"}, read: `select rule_project from pull_request_reads_owed where repo='acme/old' and number=1`, childFirstWait: key == "old"}
		if key == "new" {
			race.childArgs = []any{"acme/new"}
			race.read = `select rule_project from pull_request_reads_owed where repo='acme/new' and number=1`
			race.want = "ACME"
		}
		for _, sourceFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("head/%s/%t", key, sourceFirst), func(t *testing.T) { t.Parallel(); copiedRunSourceRace(t, race, sourceFirst) })
		}
	}
}

func testCopiedProjectBothIssueEnds(t *testing.T) {
	t.Parallel()
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprint(reverse), func(t *testing.T) {
			t.Parallel()
			w := copiedSourceWorld(t)
			w.project("GAMMA")
			w.project("DELTA")
			w.exec(`insert into issue_links(issue_key,kind,target_key) values ('ACME-1','blocked_by','BETA-1')`)
			first, second := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
			defer first.Rollback(context.Background())
			defer second.Rollback(context.Background())
			left, right := `update issues set project_key='GAMMA' where key='ACME-1'`, `update issues set project_key='DELTA' where key='BETA-1'`
			if reverse {
				left, right = right, left
			}
			copiedProjectExec(t, first, left)
			pid := second.Conn().PgConn().PID()
			done := make(chan error, 1)
			go func() { done <- copiedStatementThenCommit(t.Context(), second, right) }()
			if err, early := storetest.WaitForQueuedBehind(t, first, pid, done); early {
				t.Fatalf("the second end did not wait for its shared link: %v", err)
			}
			copiedProjectCommit(t, first)
			if err := testwait.Receive(t, "the second issue project's cascade", done); err != nil {
				t.Fatal(err)
			}
			if got := w.text(`select rule_project||'|'||target_rule_project from issue_links where issue_key='ACME-1' and target_key='BETA-1'`); got != "GAMMA|DELTA" {
				t.Fatalf("link copies=%q", got)
			}
		})
	}
}

func testCopiedProjectHeadIssueRaces(t *testing.T) {
	t.Parallel()
	for _, sourceFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(sourceFirst), func(t *testing.T) {
			t.Parallel()
			copiedRunSourceRace(t, copiedSourceRace{
				seed: func(w *ruleProjectFillWorld) {
					w.exec(`insert into pull_request_heads(repo,number,head_sha,state,issue_key) values ('acme/widgets',1,'abc','open','ACME-1')`)
				},
				source: `update pull_request_heads set issue_key='BETA-1' where repo='acme/widgets' and number=1`,
				child:  `insert into pull_request_reads_owed(repo,number,reason) values ('acme/widgets',1,'failure') on conflict(repo,number) do update set reason=excluded.reason`,
				read:   `select rule_project from pull_request_reads_owed where repo='acme/widgets' and number=1`, want: "BETA", childFirstWait: true, sourceFirstWait: true,
			}, sourceFirst)
		})
	}
}

func testCopiedSourceAppearsThenMoves(t *testing.T) {
	t.Parallel()
	for _, sourceFirst := range []bool{false, true} {
		for _, operation := range []string{"change", "delete"} {
			t.Run(fmt.Sprintf("%s/source_first_%t", operation, sourceFirst), func(t *testing.T) {
				t.Parallel()
				w := copiedSourceWorld(t)
				child, source := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
				defer child.Rollback(context.Background())
				defer source.Rollback(context.Background())
				insertSource := func() {
					copiedProjectExec(t, source, `insert into issues (key, project_key, number, title, created_by, rank)
						values ('ACME-3', 'ACME', 3, 'A source appearing during its child', '{}', 'a0003')`)
				}
				if sourceFirst {
					insertSource()
				}
				copiedProjectExec(t, child, copiedRefInsert, "issue", "ACME-3")
				if !sourceFirst {
					insertSource()
				}
				copiedProjectCommit(t, source)
				want := "BETA"
				if operation == "delete" {
					w.exec(`delete from issues where key = 'ACME-3'`)
					want = ""
				} else {
					w.exec(`update issues set project_key = 'BETA' where key = 'ACME-3'`)
				}
				if got := copiedProjectValue(t, child, copiedReferenceCopy); got != "" && got != want {
					t.Fatalf("the still-open child retained the vanished source's project %q", got)
				}
				copiedProjectCommit(t, child)
				if got := w.text(copiedReferenceCopy); got != "" && got != want {
					t.Fatalf("the committed child retained a stale project %q", got)
				}
				w.run(w.fill(7))
				if got := w.text(copiedReferenceCopy); got != want {
					t.Fatalf("after the pass: copy=%q want=%q", got, want)
				}
			})
		}
	}
}
