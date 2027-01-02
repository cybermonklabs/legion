//go:build testhooks

package store

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	hiddenComment     = `insert into comments (id, issue_key, author, body) values ($1, 'HIDE-1', '{"kind":"user","id":"dave"}', 'A hidden comment.')`
	hiddenCommentNode = `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('comment', $1, 'comment', 'project', 'live', now(), '{"kind":"user","id":"dave"}', 0)`
)

type lostSource struct {
	fromKind, fromID, toKind, toID string
	marker                         string
}

var lostSources = map[string]struct {
	insert  string
	sources []lostSource
}{
	"graph_tuples": {
		insert: `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, $2, 'mentions', $3, $4, now(), '{"kind":"user","id":"carol"}', 0)`,
		sources: []lostSource{
			{"comment", linkingPost, "issue", "OPEN-900", ""}, {"comment", linkingPost, "value", "a word", ""}, {"person", "dave", "issue", "OPEN-900", ""},
			{"comment", lostItem, "issue", "OPEN-900", EveryProjectTarget}, {"later_kind", "later", "issue", "OPEN-900", EveryProjectTarget},
			{"comment", lostItem, "value", "a word", NobodyTarget}, {"comment", lostItem, "later_kind", "a word", NobodyTarget},
		},
	},
	"priority_tuples": {
		insert: `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ($1, $2, 'above', $3, $4, now(), '{"kind":"user","id":"carol"}', 0)`,
		sources: []lostSource{
			{"issue", "OPEN-1", "issue", "OPEN-900", ""}, {"list", "standing", "value", "a word", ""},
			{"issue", "OPEN-404", "issue", "OPEN-900", EveryProjectTarget}, {"later_kind", "later", "priority", "later", EveryProjectTarget},
			{"issue", "OPEN-404", "value", "a word", NobodyTarget}, {"issue", "OPEN-404", "later_kind", "a word", NobodyTarget},
		},
	},
	"refs": {
		insert: `insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, $3, $4) on conflict do nothing`,
		sources: []lostSource{
			{"artifact", linkingDocument, "issue", "OPEN-900", ""}, {"ask", linkingAsk, "issue", "OPEN-900", ""}, {"comment", linkingPost, "issue", "OPEN-900", ""},
			{"message", linkingMessage, "issue", "OPEN-900", ""}, {"issue", "OPEN-1", "issue", "OPEN-900", ""},
			{"ask", lostItem, "issue", "OPEN-900", EveryProjectTarget}, {"comment", lostItem, "issue", "OPEN-900", EveryProjectTarget},
			{"message", lostItem, "issue", "OPEN-900", EveryProjectTarget},
			{"artifact", lostItem, "issue", "OPEN-900", NobodyTarget}, {"later_kind", "later", "issue", "OPEN-900", NobodyTarget},
		},
	},
	"text_links": {
		insert: `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at) values ($1, $2, '', 'mentions', $3, $4, now())
			on conflict do nothing`,
		sources: []lostSource{
			{"artifact", linkingDocument, "issue", "OPEN-900", ""}, {"ask", linkingAsk, "issue", "OPEN-900", ""},
			{"comment", linkingPost, "issue", "OPEN-900", ""}, {"message", linkingMessage, "issue", "OPEN-900", ""},
			{"ask", lostItem, "issue", "OPEN-900", EveryProjectTarget}, {"comment", lostItem, "issue", "OPEN-900", EveryProjectTarget},
			{"message", lostItem, "issue", "OPEN-900", EveryProjectTarget}, {"artifact", lostItem, "issue", "OPEN-900", NobodyTarget},
		},
	},
}

// TestARowWhoseSourceNobodyFindsKeepsItsWordsClosed: a row takes its project from the item that it starts at. Without that
// item it would fall to an owner, and every full member would read it. A row that is only a link is then for a reader who
// sees every project, and one that can hold words of the item is for nobody. The control exchanges the two conditions, and
// that reader then reads the words.
func TestARowWhoseSourceNobodyFindsKeepsItsWordsClosed(t *testing.T) {
	t.Parallel()
	for _, exchanged := range []bool{false, true} {
		t.Run(fmt.Sprintf("exchanged=%t", exchanged), func(t *testing.T) {
			t.Parallel()
			database, classes := openLateLinkStore(t)
			takes := map[string]string{"": "", EveryProjectTarget: EveryProjectTarget, NobodyTarget: NobodyTarget}
			if exchanged {
				takes[EveryProjectTarget], takes[NobodyTarget] = NobodyTarget, EveryProjectTarget
				for table := range lostSources {
					entry := classes[table]
					entry.EveryProjectWhen, entry.NobodyWhen = entry.NobodyWhen, entry.EveryProjectWhen
					classes[table] = entry
					stamp, err := classes.stampSQL(table)
					if err != nil {
						t.Fatal(err)
					}
					changeRow(t, database, stamp)
				}
			}
			changeRow(t, database, `insert into priority_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('list', 'standing', 'list', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0)`)
			for table, rows := range lostSources {
				metadata, err := RowSecurityMetadataFor(classes, table)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows.sources {
					changeRow(t, database, rows.insert, row.fromKind, row.fromID, row.toKind, row.toID)
					type state struct {
						marker                       string
						agrees, member, everyProject bool
					}
					var got state
					if err := database.Pool.QueryRow(t.Context(), `select coalesce((select marker from unnest($4::text[]) marker where marker = any(t.target_project_keys)), ''),
							(`+metadata.Complete+`) and not (`+rowSecurityExpectedKeyDifferenceSQL(metadata)+`), `+
						admitsLink(t, classes, table, "{HIDE,OPEN}")+`, `+admitsLink(t, classes, table, "{HIDE,OPEN,"+EveryProjectTarget+"}")+`
						from `+table+` t where from_kind = $1 and from_id = $2 and to_kind = $3`, row.fromKind, row.fromID, row.toKind, reservedTargets).
						Scan(&got.marker, &got.agrees, &got.member, &got.everyProject); err != nil {
						t.Fatalf("read the row of %s from the %s %s to a %s: %v", table, row.fromKind, row.fromID, row.toKind, err)
					}
					marker := takes[row.marker]
					if want := (state{marker: marker, agrees: true, member: marker == "", everyProject: marker != NobodyTarget}); got != want {
						t.Errorf("the row of %s from the %s %s to a %s: %+v, want %+v", table, row.fromKind, row.fromID, row.toKind, got, want)
					}
				}
			}
		})
	}
}

var outdatedMarkerRule = regexp.MustCompile(`(?s)if tg_op = 'UPDATE' and not was_unfilled then was_unfilled := .*?; end if;\n`)

// TestAMarkedRowTakesItsSourcesKeysOnceTheSourceIsThere: no server writes a row before its source, so the source's insert
// does not look for one. A row whose source is not there keeps its marker at each stamp. Beside its source the comparison of
// the stored keys names it, and its next stamp or a pass of the key fill gives it the keys of the source. A value keeps the
// keys that it copied, so its stamp has to count an outdated marker as no keys. The control takes that rule out: the value
// then has neither project nor marker, an outsider reads it, and the comparison no longer names it.
func TestAMarkedRowTakesItsSourcesKeysOnceTheSourceIsThere(t *testing.T) {
	t.Parallel()
	const issue = `insert into issues (key, project_key, number, title, rank, created_by)
		values ($1, 'HIDE', split_part($1, '-', 2)::int, 'Hidden later', 'V', '{"kind":"user","id":"dave"}')`
	rows := []struct{ table, fromKind, toKind, before, source string }{
		{"graph_tuples", "comment", "value", hiddenComment, hiddenCommentNode},
		{"graph_tuples", "comment", "issue", hiddenComment, hiddenCommentNode},
		{"priority_tuples", "issue", "issue", "", issue},
		{"refs", "comment", "issue", "", hiddenComment},
	}
	stampAgain := func(t *testing.T, database *Store, _ RowSecurityList, table string) {
		t.Helper()
		changeRow(t, database, `update `+table+` set project_key = project_key`)
	}
	fillAgain := func(t *testing.T, database *Store, classes RowSecurityList, table string) {
		t.Helper()
		statement, err := classes.fillStatement(table)
		if err != nil {
			t.Fatal(err)
		}
		markerCopyPass(t, database, statement)
	}
	for name, again := range map[string]func(*testing.T, *Store, RowSecurityList, string){"stamp": stampAgain, "key fill": fillAgain} {
		for _, ruled := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, rule=%t", name, ruled), func(t *testing.T) {
				t.Parallel()
				database, classes := openLateLinkStore(t)
				facts.LetRowsDiffer(t, database.Pool)
				changeRow(t, database, `delete from graph_tuples`)
				changeRow(t, database, insertHiddenIssue)
				if !ruled {
					stamp, err := classes.stampSQL("graph_tuples")
					if err != nil {
						t.Fatal(err)
					}
					without := outdatedMarkerRule.ReplaceAllString(stamp, "")
					if without == stamp {
						t.Fatal("control: the stamp of graph_tuples does not hold the rule that the test takes out")
					}
					changeRow(t, database, without)
				}
				place := 10
				for _, row := range rows {
					for _, perTransaction := range []int{1, 2} {
						place++
						id, target := fmt.Sprintf("6e000000-0000-4000-8000-0000000001%d", place), fmt.Sprintf("OPEN-9%d", place)
						if row.fromKind == "issue" {
							id = fmt.Sprintf("HIDE-%d", place)
						}
						if row.before != "" {
							changeRow(t, database, row.before, id)
						}
						want := func(when string, want lateLinkState) {
							t.Helper()
							if state := readLateLink(t, database, classes, row.table, row.toKind, target); state != want {
								t.Errorf("a row of %s to a %s, stored with %d statements a transaction, %s: %+v, want %+v", row.table, row.toKind, perTransaction, when, state, want)
							}
						}
						link := storedStatement{lostSources[row.table].insert, []any{row.fromKind, id, row.toKind, target}}
						source := storedStatement{row.source, []any{id}}
						if perTransaction == 1 {
							storeInOrder(t, database, 1, link)
							again(t, database, classes, row.table)
							want("before its source and after a second "+name, lateLinkState{agrees: true})
							storeInOrder(t, database, 1, source)
						} else {
							storeInOrder(t, database, 2, link, source)
						}
						want("beside its source", lateLinkState{})
						again(t, database, classes, row.table)
						want("beside its source and after a "+name, lateLinkState{agrees: true, outside: !ruled && row.toKind == "value", member: true})
					}
				}
			})
		}
	}
}

// TestAnItemThatIsCommittedDuringAStampLeavesItsRowClosed stops the stamp of a new row once it has decided on the markers,
// and commits the node that the row starts at. The row then has a marker beside the keys of the node, until its next stamp.
// In the control the stamp decides after it has read the sources of the row, which then has neither, so an outsider reads it.
func TestAnItemThatIsCommittedDuringAStampLeavesItsRowClosed(t *testing.T) {
	t.Parallel()
	const (
		table  = "graph_tuples"
		wait   = "perform pg_advisory_xact_lock(9703);\n"
		copied = "copy_pending := "
	)
	for _, readFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("sources read first=%t", readFirst), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openLateLinkStore(t)
			facts.LetRowsDiffer(t, database.Pool)
			changeRow(t, database, insertHiddenIssue)
			stamp, err := classes.stampSQL(table)
			if err != nil {
				t.Fatal(err)
			}
			decision := classes.markerSteps(table)
			if strings.Count(stamp, decision) != 1 || strings.Count(stamp, copied) != 1 {
				t.Fatal("the stamp does not decide on its markers once and look at its copied keys once")
			}
			waiting := strings.Replace(stamp, decision, decision+wait, 1)
			if readFirst {
				waiting = strings.Replace(strings.Replace(stamp, decision, "", 1), copied, wait+decision+copied, 1)
			}
			changeRow(t, database, waiting)
			for place, toKind := range []string{"value", "issue"} {
				id, target := fmt.Sprintf("6e000000-0000-4000-8000-00000000020%d", place), fmt.Sprintf("OPEN-92%d", place)
				changeRow(t, database, hiddenComment, id)
				holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(9703)`); err != nil {
					t.Fatal(err)
				}
				if _, err := holder.Exec(ctx, hiddenCommentNode, id); err != nil {
					t.Fatal(err)
				}
				writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
				written := startRowSecurityStatement(t, ctx, writer, lostSources[table].insert, "comment", id, toKind, target)
				if err, early := awaitBlockedBy(t, database, holderPID, writerPID, written); early {
					t.Fatalf("the stamp of the row did not wait: %v", err)
				}
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := finishPropagationRequest(t, writer, written, "the row once its node is committed"); err != nil {
					t.Fatal(err)
				}
				state := readLateLink(t, database, classes, table, toKind, target)
				if readFirst {
					if !state.outside {
						t.Errorf("control: a row to a %s whose stamp decides last: %+v, want one that an outsider reads", toKind, state)
					}
					continue
				}
				if want := (lateLinkState{}); state != want {
					t.Errorf("a row to a %s whose node is committed during its stamp: %+v, want %+v", toKind, state, want)
				}
				changeRow(t, database, `update `+table+` set project_key = project_key where from_id = $1`, id)
				if state, want := readLateLink(t, database, classes, table, toKind, target), (lateLinkState{agrees: true, member: true}); state != want {
					t.Errorf("a row to a %s after its next stamp: %+v, want %+v", toKind, state, want)
				}
			}
		})
	}
}

// TestTheNodeOfARemovedDocumentStaysInItsProject: a removal deletes the document and leaves its node, whose address still
// names the project.
func TestTheNodeOfARemovedDocumentStaysInItsProject(t *testing.T) {
	t.Parallel()
	database, classes := openLateLinkStore(t)
	metadata, err := RowSecurityMetadataFor(classes, "graph_nodes")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into artifacts (project_key, slug, name, kind, created_by) values ('HIDE', 'plan', 'Hidden', 'doc', '{"kind":"user","id":"dave"}')`)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'artifact', id, 'artifact', 'project', 'live', now(), '{"kind":"user","id":"dave"}', 0 from unnest(array['HIDE/plan', 'HIDE-7/notes']) id`)
	changeRow(t, database, `delete from artifacts where ref_key = 'HIDE/plan'`)
	contentWant(t, database, `select string_agg(id || ' ' || coalesce(subject_project, 'no project') || ' '
			|| case when (`+metadata.Complete+`) and not (`+rowSecurityExpectedKeyDifferenceSQL(metadata)+`) then 'agrees' else 'differs' end, ', ' order by id collate "C")
		from graph_nodes t where kind = 'artifact'`, "HIDE-7/notes HIDE agrees, HIDE/plan HIDE agrees")
}
