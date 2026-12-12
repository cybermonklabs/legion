package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const copiedSecondDocument = "00000000-0000-4000-8000-000000000151"
const copiedBlockAddress = "ACME-1/notes#b"

func copiedInsertBlockSQL() string {
	return `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, position, changed_version, changed_at)
		values ($1::uuid, $2, $3, 'paragraph', 'digest', 'A block', 1, 1, '2026-01-01')`
}

func copiedAddressWorld(t *testing.T, database *store.Store) *ruleProjectFillWorld {
	t.Helper()
	w := seedCopiedBlockWriter(t, database, copiedBlockUpsert(t))
	w.project("BETA")
	w.issue("BETA-1", "BETA", 2)
	w.exec(`update projects set visibility = 'private' where key in ('ACME', 'BETA')`)
	w.exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'BETA-1', 'BETA', 'other', 'Other', 'doc', '{}')`, copiedSecondDocument)
	return w
}

func copiedAddressReaders(t *testing.T, w *ruleProjectFillWorld, source string, mayKeepFirst bool) {
	t.Helper()
	request, err := store.OpenRequestPool(t.Context(), w.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, request.Close)
	for _, sees := range [][]string{{"ACME"}, {"BETA"}, {"ACME", "BETA"}, {}} {
		ctx := store.WithViewer(t.Context(), model.Viewer{Open: true, Sees: sees})
		var base, head bool
		if err := request.QueryRow(ctx, `select exists (select from document_blocks b
			where b.node_id = $1 and dispatch_artifact_visible(b.artifact_id))`, copiedBlockAddress).Scan(&base); err != nil {
			t.Fatal(err)
		}
		if err := request.QueryRow(ctx, `select exists (select from refs where from_kind = 'other' and from_id = $1)`, source).Scan(&head); err != nil {
			t.Fatal(err)
		}
		want := base
		if mayKeepFirst && len(sees) == 1 && sees[0] == "BETA" {
			want = false
		}
		if head != want || (head && !base) {
			t.Errorf("viewer %v: base=%t head=%t want=%t", sees, base, head, want)
		}
	}
}

func testCopiedBlockOwnAddress(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"issue", "project", "session"} {
		t.Run(owner, func(t *testing.T) {
			t.Parallel()
			w := newRuleProjectFillWorld(t, storetest.Open(t))
			w.project("ACME")
			w.issue("ACME-1", "ACME", 1)
			var issue, project, session *string
			address, want := "ACME-1/notes#b", "ACME"
			projectKey, issueKey, sessionID := "ACME", "ACME-1", "address-session"
			switch owner {
			case "issue":
				issue, project = &issueKey, &projectKey
			case "project":
				project, address = &projectKey, "ACME/notes#b"
			case "session":
				session, address, want = &sessionID, "agent/address-session/notes#b", ""
			}
			w.exec(`insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, created_by)
				values ($1::uuid, $2, $3, $4, 'notes', 'Notes', 'doc', '{}')`, copiedWriterDocument, issue, project, session)
			w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'before-block', 'block', $1)`, address)
			w.exec(copiedBlockUpsert(t), copiedBlockArguments()...)
			if got := w.text(`select node_id from document_blocks where artifact_id = $1::uuid and block_id = 'b'`, copiedWriterDocument); got != address {
				t.Fatalf("the production block index stored %q, want %q", got, address)
			}
			if got := w.text(`select to_rule_project from refs where from_id = 'before-block'`); got != want {
				t.Fatalf("a preexisting citation holds %q, want %q", got, want)
			}
		})
	}
}

func testCopiedBlockTwoProjects(t *testing.T) {
	t.Parallel()
	w := copiedAddressWorld(t, storetest.Open(t))
	w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'address', 'block', $1)`, copiedBlockAddress)
	w.exec(copiedInsertBlockSQL(), copiedSecondDocument, "b", copiedBlockAddress)
	if got := w.text(`select to_rule_project from refs where from_id = 'address'`); got != "" {
		t.Fatalf("an address in two projects holds %q", got)
	}
	copiedAddressReaders(t, w, "address", false)
	holder := copiedProjectTx(t, w.database)
	defer holder.Rollback(context.Background())
	copiedProjectExec(t, holder, `delete from document_blocks where artifact_id = $1::uuid`, copiedSecondDocument)
	w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'skipped-address', 'block', $1)`, copiedBlockAddress)
	if got := w.text(`select to_rule_project from refs where from_id = 'skipped-address'`); got != "" {
		t.Fatalf("a skipped second match selected the first project's %q", got)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	copiedAddressReaders(t, w, "skipped-address", false)
	w.exec(`delete from document_blocks where artifact_id = $1::uuid`, copiedSecondDocument)
	if got := w.text(`select to_rule_project from refs where from_id = 'address'`); got != "ACME" {
		t.Fatalf("after removing the second match: %q", got)
	}
	copiedAddressReaders(t, w, "address", false)

	t.Run("a_later_block_changes_only_the_stale_link", func(t *testing.T) {
		t.Parallel()
		w := copiedAddressWorld(t, storetest.Open(t))
		w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'filled-address', 'block', $1)`, copiedBlockAddress)
		w.exec(`update artifacts set slug = 'renamed' where id = $1::uuid`, copiedWriterDocument)
		w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'empty-address', 'block', $1)`, copiedBlockAddress)
		w.exec(`alter table refs disable trigger a_rule_project_copy`)
		w.exec(`update refs set to_rule_project = null where from_id = 'empty-address'`)
		w.exec(`alter table refs enable trigger a_rule_project_copy`)
		before := w.text(`select xmin::text || '/' || ctid::text from refs where from_id = 'empty-address'`)
		w.exec(copiedInsertBlockSQL(), copiedSecondDocument, "b", copiedBlockAddress)
		if got := w.text(`select to_rule_project from refs where from_id = 'filled-address'`); got != "" {
			t.Fatalf("the second block kept the old copy %q", got)
		}
		if after := w.text(`select xmin::text || '/' || ctid::text from refs where from_id = 'empty-address'`); after != before {
			t.Fatalf("an already empty link was physically written: %s -> %s", before, after)
		}
		copiedAddressReaders(t, w, "filled-address", false)
	})
}

func testCopiedLinkSecondBlock(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"slug_change", "issue_move_keeping_slug", "hand_node_id_update"} {
		for _, linkFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/link_first_%t", change, linkFirst), func(t *testing.T) {
				t.Parallel()
				for _, head := range []bool{false, true} {
					database := openRuleProjectBase(t)
					if head {
						database = storetest.Open(t)
					}
					w := copiedAddressWorld(t, database)
					firstProject, secondProject := "ACME", "BETA"
					switch change {
					case "slug_change":
						w.exec(`update artifacts set slug = 'renamed' where id = $1::uuid`, copiedWriterDocument)
					case "issue_move_keeping_slug":
						w.exec(`update artifacts set issue_key = 'BETA-1' where id = $1::uuid`, copiedWriterDocument)
						w.exec(`update artifacts set issue_key = 'ACME-1' where id = $1::uuid`, copiedSecondDocument)
						firstProject, secondProject = "BETA", "ACME"
					case "hand_node_id_update":
						w.exec(copiedInsertBlockSQL(), copiedSecondDocument, "b", "BETA-1/other#b")
					}
					before := w.text(`select string_agg(ref_key, '|' order by id) from artifacts where id in ($1::uuid, $2::uuid)`, copiedWriterDocument, copiedSecondDocument)
					link, block := copiedProjectTx(t, database), copiedProjectTx(t, database)
					defer link.Rollback(context.Background())
					defer block.Rollback(context.Background())
					insertLink := func() {
						copiedProjectExec(t, link, `insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'raced-address', 'block', $1)`, copiedBlockAddress)
					}
					if linkFirst {
						insertLink()
					}
					if change == "hand_node_id_update" {
						copiedProjectExec(t, block, `update document_blocks set node_id = $1 where artifact_id = $2::uuid`, copiedBlockAddress, copiedSecondDocument)
					} else {
						copiedProjectExec(t, block, copiedInsertBlockSQL(), copiedSecondDocument, "b", copiedBlockAddress)
					}
					copiedProjectCommit(t, block)
					if !linkFirst {
						insertLink()
					}
					copiedProjectCommit(t, link)
					if change == "hand_node_id_update" && w.text(`select string_agg(ref_key, '|' order by id) from artifacts where id in ($1::uuid, $2::uuid)`, copiedWriterDocument, copiedSecondDocument) != before {
						t.Fatal("the hand node-id update changed a document address")
					}
					if !head {
						copiedAddressReaders(t, w, "raced-address", false)
						continue
					}
					want := ""
					if linkFirst {
						want = firstProject
					}
					if got := w.text(`select to_rule_project from refs where from_id = 'raced-address'`); got != want {
						t.Fatalf("before the pass: copy=%q want=%q", got, want)
					}
					if got := w.text(`select dispatch_rule_project_of_block_node($1)`, copiedBlockAddress); got != "" {
						t.Fatalf("a two-project lookup answered %q", got)
					}
					w.run(w.fill(7))
					if got := w.text(`select to_rule_project from refs where from_id = 'raced-address'`); got != want {
						t.Fatalf("the empty-only pass changed %q to %q", want, got)
					}
					if firstProject == "ACME" {
						copiedAddressReaders(t, w, "raced-address", linkFirst)
					} else {
						request, err := store.OpenRequestPool(t.Context(), database.Pool)
						if err != nil {
							t.Fatal(err)
						}
						testcleanup.Add(t, request.Close)
						for _, sees := range [][]string{{firstProject}, {secondProject}, {firstProject, secondProject}, {}} {
							var visible bool
							ctx := store.WithViewer(t.Context(), model.Viewer{Open: true, Sees: sees})
							if err := request.QueryRow(ctx, `select exists (select from refs where from_id = 'raced-address')`).Scan(&visible); err != nil {
								t.Fatal(err)
							}
							wantVisible := len(sees) > 0 && !(linkFirst && len(sees) == 1 && sees[0] == secondProject)
							if visible != wantVisible {
								t.Errorf("viewer %v: visible=%t want=%t", sees, visible, wantVisible)
							}
						}
					}
				}
			})
		}
	}
}

func testCopiedBlockHeldLink(t *testing.T) {
	t.Parallel()
	w := copiedAddressWorld(t, storetest.Open(t))
	w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'held-address', 'block', $1)`, copiedBlockAddress)
	holder, writer := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
	defer holder.Rollback(context.Background())
	defer writer.Rollback(context.Background())
	copiedProjectExec(t, holder, `select from refs where from_id = 'held-address' for update`)
	finished := make(chan error, 1)
	go func() {
		finished <- copiedStatementThenCommit(t.Context(), writer, copiedInsertBlockSQL(), copiedSecondDocument, "b", copiedBlockAddress)
	}()
	if err, early := storetest.WaitForQueuedBehind(t, holder, writer.Conn().PgConn().PID(), finished); early {
		t.Fatalf("the second block did not wait for the held link: %v", err)
	}
	copiedProjectCommit(t, holder)
	if err := testwait.Receive(t, "the second block after the held link", finished); err != nil {
		t.Fatal(err)
	}
	if got := w.text(`select to_rule_project from refs where from_id = 'held-address'`); got != "" {
		t.Fatalf("the newest link copy was not rechecked: %q", got)
	}
	copiedAddressReaders(t, w, "held-address", false)
}

func testCopiedLinksDroppedBlocks(t *testing.T) {
	t.Parallel()
	var deletion string
	for statement := range projectStatements(t, false) {
		if statement.Path != "" && containsCopiedBlockDelete(statement.SQL) {
			deletion = statement.SQL
		}
	}
	if deletion == "" {
		t.Fatal("the source inventory found no production block delete")
	}
	for _, linkFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(linkFirst), func(t *testing.T) {
			t.Parallel()
			w := copiedAddressWorld(t, storetest.Open(t))
			w.exec(`delete from document_blocks where artifact_id = $1::uuid`, copiedWriterDocument)
			w.exec(copiedInsertBlockSQL(), copiedWriterDocument, "c", "ACME-1/notes#c")
			w.exec(copiedInsertBlockSQL(), copiedWriterDocument, "b", copiedBlockAddress)
			w.exec(`analyze document_blocks`)
			w.exec(`create table removed_block_order (position bigint generated always as identity, block_id text not null)`)
			w.exec(`create function record_removed_block() returns trigger language plpgsql as $$
				begin insert into removed_block_order (block_id) values (old.block_id); return old; end $$`)
			w.exec(`create trigger a00_record_removed_block before delete on document_blocks for each row execute function record_removed_block()`)
			first, second := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
			defer first.Rollback(context.Background())
			defer second.Rollback(context.Background())
			linkSQL := `insert into refs (from_kind, from_id, to_kind, to_id)
				values ('other', 'ordered-links', 'block', 'ACME-1/notes#b'), ('other', 'ordered-links', 'block', 'ACME-1/notes#c')`
			firstSQL, secondSQL := deletion, linkSQL
			firstArgs, secondArgs := []any{copiedWriterDocument, []string{"c", "b"}}, []any(nil)
			if linkFirst {
				firstSQL, secondSQL, firstArgs, secondArgs = secondSQL, firstSQL, secondArgs, firstArgs
			}
			copiedProjectExec(t, first, firstSQL, firstArgs...)
			finished := make(chan error, 1)
			go func() { finished <- copiedStatementThenCommit(t.Context(), second, secondSQL, secondArgs...) }()
			if linkFirst {
				if err, early := storetest.WaitForQueuedBehind(t, first, second.Conn().PgConn().PID(), finished); early {
					t.Fatalf("the block deletion did not wait for the links' source locks: %v", err)
				}
				copiedProjectCommit(t, first)
				if err := testwait.Receive(t, "the block version after the link insert", finished); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := testwait.Receive(t, "the links skipping the deleted blocks", finished); err != nil {
					t.Fatal(err)
				}
				copiedProjectCommit(t, first)
			}
			if got := w.text(`select string_agg(block_id, ',' order by position) from removed_block_order`); got != "c,b" {
				t.Fatalf("the version deleted %q, want c before b against the link's b before c", got)
			}
			if wrong := w.number(`select count(*) from refs where from_id = 'ordered-links' and to_rule_project is not null`); wrong != 0 {
				t.Fatalf("%d links outlived their deleted blocks", wrong)
			}
			w.run(w.fill(7))
			if wrong := w.number(`select count(*) from refs r where from_id = 'ordered-links'
				and to_rule_project is distinct from dispatch_rule_project_of_block_node(to_id)`); wrong != 0 {
				t.Fatalf("%d links differ from their lookup after the pass", wrong)
			}
		})
	}
}

func containsCopiedBlockDelete(sql string) bool {
	return strings.Contains(sql, "delete from document_blocks where artifact_id = $1 and block_id = any($2)")
}

func testCopiedInsertCascadeSkips(t *testing.T) {
	t.Parallel()
	for _, table := range copiedProjectSources {
		if table == "workflow_tuples" {
			continue
		}
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			driveCopiedSourceInsert(t, database, table, true)
			if table == "events" || table == "going_requests" {
				return
			}
			w := newRuleProjectFillWorld(t, database)
			dependent, column, predicate := "refs", "to_rule_project", "from_id = 'first'"
			switch table {
			case "check_results":
				dependent, column, predicate = "graph_nodes", "rule_project", "kind = 'result' and id = '00000000-0000-4000-8000-000000000041'"
			case "pull_request_heads":
				dependent, column, predicate = "pull_request_reads_owed", "rule_project", "repo = 'acme/first'"
			case "workflow_nodes":
				dependent, column, predicate = "workflow_tuples", "from_rule_project", "from_id = 'first'"
			}
			read := "select " + column + " from " + dependent + " where " + predicate
			if got := w.text(read); got != "" {
				t.Fatalf("the skipped dependent acquired %q", got)
			}
			w.run(w.fill(7))
			if got := w.text(read); got != "ACME" {
				t.Fatalf("the next pass left the skipped %s dependent at %q", table, got)
			}
		})
	}
	t.Run("a_parent_copy_held_for_key_share", func(t *testing.T) {
		t.Parallel()
		w := copiedSourceWorld(t)
		w.exec(`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('step', 'before-issue', 'step', 'project', 'live', '{"issue":"ACME-3"}', now(), '{}', 0)`)
		holder := copiedProjectTx(t, w.database)
		defer holder.Rollback(context.Background())
		copiedProjectExec(t, holder, `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('step', 'before-issue', 'state', 'value', 'live', now(), '{}', 0)`)
		writer := copiedProjectTx(t, w.database)
		defer writer.Rollback(context.Background())
		copiedProjectExec(t, writer, `set local lock_timeout = '1s'`)
		copiedProjectExec(t, writer, `insert into issues (key, project_key, number, title, created_by, rank) values ('ACME-3', 'ACME', 3, 'Late', '{}', 'a0003')`)
		copiedProjectCommit(t, writer)
		if got := w.text(`select rule_project from workflow_nodes where id = 'before-issue'`); got != "" {
			t.Fatalf("the held parent copy was not skipped: %q", got)
		}
		copiedProjectCommit(t, holder)
		w.run(w.fill(7))
		if got := w.text(`select rule_project from workflow_nodes where id = 'before-issue'`); got != "ACME" {
			t.Fatalf("the next pass left the skipped parent at %q", got)
		}
		if got := w.text(`select from_rule_project from workflow_tuples where from_id = 'before-issue'`); got != "ACME" {
			t.Fatalf("the next pass left the key-share holder's child at %q", got)
		}
	})
	t.Run("without_skip_locked_the_insert_is_refused", func(t *testing.T) {
		t.Parallel()
		w := copiedSourceWorld(t)
		w.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('other', 'held-insert-target', 'issue', 'ACME-3')`)
		definition := w.text(`select pg_get_functiondef('dispatch_rule_project_repair(text,jsonb,text)'::regprocedure)`)
		if strings.Count(definition, "' skip locked'") != 1 {
			t.Fatal("the insert cascade has no unique skip-locked control")
		}
		w.exec(strings.Replace(definition, "' skip locked'", "''", 1))
		holder, writer := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
		defer holder.Rollback(context.Background())
		defer writer.Rollback(context.Background())
		copiedProjectExec(t, holder, `select from refs where from_id = 'held-insert-target' for update`)
		copiedProjectExec(t, writer, `set local lock_timeout = '1s'`)
		_, err := writer.Exec(t.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
			values ('ACME-3', 'ACME', 3, 'A source without the skip', '{}', 'a0003')`)
		if copiedProjectSQLState(err) != "55P03" {
			t.Fatalf("the control insert without SKIP LOCKED: %v", err)
		}
	})
}
