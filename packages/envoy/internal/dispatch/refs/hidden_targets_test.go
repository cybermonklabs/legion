package refs

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	hiddenTargetsOutsiders = "acce5500-0000-4000-8000-000000000701"
	hiddenTargetsInsiders  = "acce5500-0000-4000-8000-000000000702"
	hiddenTargetsCited     = "acce5500-0000-4000-8000-000000000703"
	hiddenTargetsFree      = "acce5500-0000-4000-8000-000000000704"
)

func seedHiddenTargets(t *testing.T, visibility string) (requests *store.Pool, outsider, insider context.Context) {
	t.Helper()
	database := storetest.Open(t)
	const alice = `'{"kind":"user","id":"alice"}'`
	seedInOneTransaction(t, t.Context(), database.Pool, "hidden targets", []struct{ what, statement string }{
		{"create the projects", `insert into projects (key, name, default_assignee, owner, visibility) values
			('PUB', 'PUB', 'alice', null, 'public'), ('PRIV', 'PRIV', 'alice', 'alice', '` + visibility + `')`},
		{"create the issues", `insert into issues (key, project_key, number, title, created_by, rank)
			select p || '-' || n, p, n, 'Issue ' || n, ` + alice + `, 'U' || n
			from unnest(array['PUB', 'PRIV']) p cross join generate_series(1, 100) n`},
		{"create the comments", `insert into comments (id, issue_key, author, body) values
			('` + hiddenTargetsOutsiders + `', 'PUB-1', ` + alice + `, 'PRIV-1 PRIV-2'), ('` + hiddenTargetsInsiders + `', 'PUB-1', ` + alice + `, 'PRIV-1 PRIV-2')`},
		{"cite two issues of PRIV from each", `insert into refs (from_kind, from_id, to_kind, to_id)
			select 'comment', c.id::text, 'issue', cited from comments c cross join unnest(array['PRIV-1', 'PRIV-2']) cited`},
		{"create the documents", `insert into artifacts (id, project_key, slug, name, kind, created_by) values
			('` + hiddenTargetsCited + `', 'PUB', 'cited', 'cited', 'doc', ` + alice + `), ('` + hiddenTargetsFree + `', 'PUB', 'free', 'free', 'doc', ` + alice + `)`},
		{"cite one of them from PRIV", `with citing as (insert into comments (issue_key, author, body) values ('PRIV-1', ` + alice + `, 'the document') returning id)
			insert into refs (from_kind, from_id, to_kind, to_id) select 'comment', id::text, 'artifact', 'PUB/cited' from citing`},
	})
	sees := func(projects ...string) context.Context {
		return store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: projects})
	}
	if visibility == "public" {
		return storetest.RequestAsReleased(t, database).Pool, sees("PUB"), sees("PRIV", "PUB")
	}
	const target = `(to_kind <> 'issue' or split_part(to_id, '-', 1) = ` + seenProject + `)`
	hideRows(t, database.Pool, "refs", target+` and (from_kind <> 'comment' or
		(select split_part(c.issue_key, '-', 1) from comments c where c.id::text = refs.from_id) = `+seenProject+`)`)
	hideRows(t, database.Pool, "block_refs", target)
	hideRows(t, database.Pool, "comment_block_refs", target)
	return storetest.Request(t, database).Pool, sees("PUB"), sees("PRIV", "PUB")
}

const seenProject = `any(string_to_array(current_setting('dispatch.viewer_sees', true), ','))`

func hideRows(t *testing.T, pool *store.Pool, table, seen string) {
	t.Helper()
	if storetest.PolicyOn(t, pool, table) {
		return
	}
	for _, statement := range []string{
		`alter table ` + table + ` enable row level security`,
		`create policy rows_of_seen_projects on ` + table + ` to ` + store.RequestRole + ` using (` + seen + `)`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("hide rows of %s: %v", table, err)
		}
	}
}

func inHiddenTargetsWrite(t *testing.T, ctx context.Context, requests *store.Pool, write func(pgx.Tx)) {
	t.Helper()
	tx, err := requests.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	write(tx)
}

func issueTargets(project string, from, to int) []Target {
	var targets []Target
	for number := from; number <= to; number++ {
		targets = append(targets, Target{Kind: "issue", ID: project + "-" + strconv.Itoa(number)})
	}
	return targets
}

// TestAWriteCountsTheTargetsThatItsWriterMayNotSee: a text of PUB keeps one link to an issue of PRIV, loses one and
// gains one. What the write takes back, what it stores and what its event names are the same for a writer who misses
// PRIV as for one who sees it. Where the build has no row policy on a table of links yet, each test here makes one in its
// own database, so that the writer's own role misses the link.
//
// Control: read the held targets or the changed ones on the request's own role, as the first check does.
func TestAWriteCountsTheTargetsThatItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	requests, outsider, insider := seedHiddenTargets(t, "private")
	type written struct {
		Changed []Target
		Named   model.ReferenceChanges
		Stored  []Target
		Queued  []Target
	}
	write := func(ctx context.Context, comment string) (did written, own []Target) {
		inHiddenTargetsWrite(t, ctx, requests, func(tx pgx.Tx) {
			var err error
			if own, err = scanTargets(tx.Query(ctx, heldTargetsStatement, "comment", comment, nodeKinds)); err != nil {
				t.Fatal(err)
			}
			b := &pgx.Batch{}
			if err := QueueHeldTargets(ctx, tx, b, "comment", comment, &did.Queued); err != nil {
				t.Fatal(err)
			}
			if err := tx.SendBatch(ctx, b).Close(); err != nil {
				t.Fatal(err)
			}
			if did.Changed, err = replaceRefs(ctx, tx, "comment", comment, []text.Ref{{Kind: "issue", ID: "PRIV-1"}, {Kind: "issue", ID: "PRIV-3"}}, nil, true); err != nil {
				t.Fatal(err)
			}
			if did.Named, err = CountedChanges(ctx, tx, store.OwnerWritesTextReferences, did.Changed); err != nil {
				t.Fatal(err)
			}
			if did.Stored, err = HeldTargets(ctx, tx, "comment", comment); err != nil {
				t.Fatal(err)
			}
			byID := func(a, b Target) int { return strings.Compare(a.ID, b.ID) }
			slices.SortFunc(did.Stored, byID)
			slices.SortFunc(did.Queued, byID)
		})
		return did, own
	}
	project := "PRIV"
	want := written{
		Changed: []Target{{Kind: "issue", ID: "PRIV-2"}, {Kind: "issue", ID: "PRIV-3"}},
		Named: model.ReferenceChanges{Targets: []model.ChangedReference{
			{Kind: "issue", ID: "PRIV-2", Project: &project}, {Kind: "issue", ID: "PRIV-3", Project: &project},
		}},
		Stored: []Target{{Kind: "issue", ID: "PRIV-1"}, {Kind: "issue", ID: "PRIV-3"}},
		Queued: []Target{{Kind: "issue", ID: "PRIV-1"}, {Kind: "issue", ID: "PRIV-2"}},
	}
	for _, writer := range []struct {
		name    string
		ctx     context.Context
		comment string
		sees    int
	}{{"a writer who misses PRIV", outsider, hiddenTargetsOutsiders, 0}, {"a writer who sees PRIV", insider, hiddenTargetsInsiders, 2}} {
		did, own := write(writer.ctx, writer.comment)
		if len(own) != writer.sees {
			t.Errorf("%s reads %d of the 2 links on their own role, want %d", writer.name, len(own), writer.sees)
		}
		if !reflect.DeepEqual(did, want) {
			t.Errorf("%s: %+v\nwant %+v", writer.name, did, want)
		}
	}
}

// TestTheLimitCountsWhatTheRequestsWriterSees: a write names as many issues of PUB as an event lists, and one of PRIV.
// The kind is cut only for a writer who sees all of them, or the cut would tell the other that a key they guessed is
// real. It is the same where two parts of the write pass the limit together alone.
//
// Control: count every target in withinLimit, or in MergeChanges.
func TestTheLimitCountsWhatTheRequestsWriterSees(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		visibility string
		cut        []bool
	}{{"private", []bool{false, true}}, {"public", []bool{true, true}}} {
		requests, outsider, insider := seedHiddenTargets(t, test.visibility)
		if test.visibility == "public" {
			outsider = insider
		}
		for index, ctx := range []context.Context{outsider, insider} {
			inHiddenTargetsWrite(t, ctx, requests, func(tx pgx.Tx) {
				count := func(targets []Target) model.ReferenceChanges {
					t.Helper()
					changes, err := CountedChanges(ctx, tx, store.OwnerWritesTextReferences, targets)
					if err != nil {
						t.Fatal(err)
					}
					return changes
				}
				hidden := issueTargets("PRIV", 1, 1)
				merged, err := MergeChanges(ctx, tx, count(issueTargets("PUB", 1, 60)), count(slices.Concat(issueTargets("PUB", 61, CountedChangeLimit), hidden)))
				if err != nil {
					t.Fatal(err)
				}
				for how, changes := range map[string]model.ReferenceChanges{
					"counted in one list": count(slices.Concat(issueTargets("PUB", 1, CountedChangeLimit), hidden)), "merged from two": merged,
				} {
					if changes.Truncated() != test.cut[index] {
						t.Errorf("PRIV %s, writer %d, %s: the kinds %v are cut, want a cut %t", test.visibility, index, how, changes.TruncatedKinds, test.cut[index])
					}
					if test.cut[index] {
						continue
					}
					if len(changes.Targets) != CountedChangeLimit || len(changes.Beside) != 1 || changes.Beside[0].ID != "PRIV-1" {
						t.Errorf("PRIV %s, writer %d, %s: %d targets and %+v beside, want %d and PRIV-1 alone",
							test.visibility, index, how, len(changes.Targets), changes.Beside, CountedChangeLimit)
					}
				}
			})
		}
	}
}

func countOf(t *testing.T, ctx context.Context, q store.Queryer, statement string, args ...any) (count int) {
	t.Helper()
	if err := q.QueryRow(ctx, statement, args...).Scan(&count); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return count
}

// TestADocumentThatOnlyAHiddenCommentLinksToIsCited: an empty document leaves with its writer, unless something links to
// it, also a comment that the writer may not see.
//
// Control: read the links on the request's own role, as the first check does.
func TestADocumentThatOnlyAHiddenCommentLinksToIsCited(t *testing.T) {
	t.Parallel()
	requests, outsider, insider := seedHiddenTargets(t, "private")
	for _, writer := range []struct {
		name string
		ctx  context.Context
		sees int
	}{{"a writer who misses PRIV", outsider, 0}, {"a writer who sees PRIV", insider, 1}} {
		inHiddenTargetsWrite(t, writer.ctx, requests, func(tx pgx.Tx) {
			if own := countOf(t, writer.ctx, tx, `select count(*) from refs where to_kind = 'artifact' and to_id = 'PUB/cited'`); own != writer.sees {
				t.Errorf("%s reads %d links to the document on their own role, want %d", writer.name, own, writer.sees)
			}
			for _, document := range []struct {
				id, refKey string
				want       bool
			}{{hiddenTargetsCited, "PUB/cited", true}, {hiddenTargetsFree, "PUB/free", false}} {
				cited, err := DocumentIsCited(writer.ctx, tx, document.id, document.refKey)
				if err != nil {
					t.Fatal(err)
				}
				if cited != document.want {
					t.Errorf("%s: %s is cited: %t, want %t", writer.name, document.refKey, cited, document.want)
				}
			}
		})
	}
}

// TestAWriteTakesBackTheHiddenLinksOfItsBlocks: a document and a comment of PUB lose the block link to an issue of PRIV that
// their next text no longer names, whoever writes it.
//
// Control: read the links in ReadBlockIndex or heldItemBlockLinks, or delete them, on the request's own role.
func TestAWriteTakesBackTheHiddenLinksOfItsBlocks(t *testing.T) {
	t.Parallel()
	requests, outsider, insider := seedHiddenTargets(t, "private")
	const linked, unlinked = "This rests on dispatch://PRIV-1 today.", "This rests on nothing."
	at := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	for _, writer := range []struct {
		name string
		ctx  context.Context
		sees int
	}{{"a writer who misses PRIV", outsider, 0}, {"a writer who sees PRIV", insider, 1}} {
		for _, item := range []struct {
			name, count, id string
			index           func(tx pgx.Tx, body string) ([]Target, error)
		}{
			{"a document", `select count(*) from block_refs where artifact_id = $1 and to_id = 'PRIV-1'`, hiddenTargetsFree, func(tx pgx.Tx, body string) ([]Target, error) {
				number := 1
				if body == unlinked {
					number = 2
				}
				version := renderTypedVersion(t, body+"\n")
				if _, err := tx.Exec(writer.ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1, $2, $3, '[{"kind":"user","id":"bob"}]')`, hiddenTargetsFree, number, version.markdown); err != nil {
					return nil, err
				}
				moved, _, _, err := IndexBlocks(writer.ctx, tx, versions.HeadForm, hiddenTargetsFree, number, at,
					version.markdown, version.blocks, version.located, version.pointers, text.Origins{}, TypedFacts{})
				return moved, err
			}},
			{"a comment", `select count(*) from comment_block_refs where comment_id = $1 and to_id = 'PRIV-1'`, hiddenTargetsOutsiders, func(tx pgx.Tx, body string) ([]Target, error) {
				return IndexItem(writer.ctx, tx, ItemComment, hiddenTargetsOutsiders, body, testOrigins, at, text.ExtractAt(body, testOrigins), nil)
			}},
		} {
			inHiddenTargetsWrite(t, writer.ctx, requests, func(tx pgx.Tx) {
				stored := func(when string, own, want int) {
					t.Helper()
					if got := countOf(t, writer.ctx, tx, item.count, item.id); got != own {
						t.Errorf("%s, %s, %s: they read %d links to PRIV-1 on their own role, want %d", writer.name, item.name, when, got, own)
					}
					if err := store.AsOwner(writer.ctx, tx, store.OwnerWritesTextReferences, func(q pgx.Tx) error {
						if got := countOf(t, writer.ctx, q, item.count, item.id); got != want {
							t.Errorf("%s, %s, %s: %d links to PRIV-1 are stored, want %d", writer.name, item.name, when, got, want)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				for _, step := range []struct {
					when, body string
					own, want  int
				}{{"with the link", linked, writer.sees, 1}, {"without it", unlinked, 0, 0}} {
					moved, err := item.index(tx, step.body)
					if err != nil {
						t.Fatalf("%s, %s, %s: %v", writer.name, item.name, step.when, err)
					}
					moved = slices.DeleteFunc(moved, func(target Target) bool { return target.Kind == "block" })
					if !slices.Equal(slices.Compact(moved), []Target{{Kind: "issue", ID: "PRIV-1"}}) {
						t.Errorf("%s, %s, %s: the index moved %v, want PRIV-1", writer.name, item.name, step.when, moved)
					}
					stored(step.when, step.own, step.want)
				}
			})
		}
	}
}
