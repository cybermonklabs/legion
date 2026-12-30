package refs

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func asOwnerInSave(t *testing.T, ctx context.Context, tx pgx.Tx, do func(q pgx.Tx) error) {
	t.Helper()
	if err := store.AsOwner(ctx, tx, store.OwnerWritesTextReferences, do); err != nil {
		t.Fatal(err)
	}
}

func hideLinksToUnseenIssues(t *testing.T, ctx context.Context, tx pgx.Tx) {
	t.Helper()
	if storetest.PolicyOn(t, tx, "refs") {
		return
	}
	asOwnerInSave(t, ctx, tx, func(q pgx.Tx) error {
		if _, err := q.Exec(ctx, `alter table refs enable row level security`); err != nil {
			return err
		}
		_, err := q.Exec(ctx, `create policy links_to_seen_issues on refs to `+store.RequestRole+` using (
			to_kind <> 'issue' or split_part(to_id, '-', 1) = any(string_to_array(current_setting('dispatch.viewer_sees', true), ',')))`)
		return err
	})
}

func storeSavedVersion(t *testing.T, ctx context.Context, tx pgx.Tx, number int, markdown string) {
	t.Helper()
	if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, '[{"kind":"user","id":"bob"}]')`, hiddenTargetsFree, number, markdown); err != nil {
		t.Fatal(err)
	}
}

// TestASaveWritesTheExcerptsOfLinksThatItsWriterMayNotSee: a document of PUB cites an issue of PRIV and one of PUB, and its
// second version moves the text at both. What the save moves, what it stores and what its event names are the same for a
// writer who misses PRIV as for one who sees it. Where the build has no row policy on refs yet, the test makes one for its
// own transaction, so that the writer's own role misses the link.
//
// Control: read in ExcerptsMoved, or write in ExcerptRecord or ClearExcerpts, on the request's own role.
func TestASaveWritesTheExcerptsOfLinksThatItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	requests, outsider, insider := seedHiddenTargets(t, "private")
	cut := func(opening string) cutText {
		return cutOf([]part{
			{id: "b1", nodeType: "paragraph", text: opening + " dispatch://PRIV-1 holds."},
			{id: "b2", nodeType: "paragraph", text: opening + " dispatch://PUB-2 holds."},
		}, "")
	}
	first, second := cut("At first"), cut("Later")
	hidden, shown := Target{Kind: "issue", ID: "PRIV-1"}, Target{Kind: "issue", ID: "PUB-2"}
	private, public := "PRIV", "PUB"
	type saved struct {
		Moved           []Target
		Named           model.ReferenceChanges
		Stored, Cleared []string
	}
	want := saved{
		Moved: []Target{hidden, shown},
		Named: model.ReferenceChanges{Targets: []model.ChangedReference{
			{Kind: "issue", ID: "PRIV-1", Project: &private}, {Kind: "issue", ID: "PUB-2", Project: &public},
		}},
		Stored:  []string{"PRIV-1 at 2: " + second.excerpts[hidden].Text, "PUB-2 at 2: " + second.excerpts[shown].Text},
		Cleared: []string{"PRIV-1 at 0: " + second.excerpts[hidden].Text, "PUB-2 at 0: " + second.excerpts[shown].Text},
	}
	for _, writer := range []struct {
		name string
		ctx  context.Context
		sees int
	}{{"a writer who misses PRIV", outsider, 0}, {"a writer who sees PRIV", insider, 1}} {
		inHiddenTargetsWrite(t, writer.ctx, requests, func(tx pgx.Tx) {
			hideLinksToUnseenIssues(t, writer.ctx, tx)
			stored := func() (links []string) {
				t.Helper()
				asOwnerInSave(t, writer.ctx, tx, func(q pgx.Tx) error {
					rows, err := q.Query(writer.ctx, `select to_id || ' at ' || coalesce(excerpt_version, 0) || ': ' || coalesce(excerpt_text, '')
						from refs where from_kind = 'artifact' and from_id = $1 order by to_id`, hiddenTargetsFree)
					if err != nil {
						return err
					}
					links, err = pgx.CollectRows(rows, pgx.RowTo[string])
					return err
				})
				return links
			}
			var did saved
			for index, version := range []cutText{first, second} {
				number := index + 1
				storeSavedVersion(t, writer.ctx, tx, number, version.markdown)
				replacement, err := PlanReplace(writer.ctx, tx, "artifact", hiddenTargetsFree, text.Refs(version.located), nil)
				if err != nil {
					t.Fatal(err)
				}
				moved, queue, err := planVersionExcerpts(writer.ctx, tx, replacement, hiddenTargetsFree, number, version.excerpts, false)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.RunWrite(writer.ctx, tx, func(b *store.WriteBatch) error {
					queue(b)
					return nil
				}); err != nil {
					t.Fatalf("%s, version %d: %v", writer.name, number, err)
				}
				did.Moved = moved
			}
			var err error
			if did.Named, err = CountedChanges(writer.ctx, tx, store.OwnerWritesTextReferences, did.Moved); err != nil {
				t.Fatal(err)
			}
			if own := countOf(t, writer.ctx, tx, `select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_id = 'PRIV-1'`, hiddenTargetsFree); own != writer.sees {
				t.Errorf("%s reads %d links to PRIV-1 on their own role, want %d", writer.name, own, writer.sees)
			}
			did.Stored = stored()
			if err := store.RunWrite(writer.ctx, tx, func(b *store.WriteBatch) error {
				ClearExcerpts(b, hiddenTargetsFree)
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			did.Cleared = stored()
			if !reflect.DeepEqual(did, want) {
				t.Errorf("%s: the save did %+v, want %+v", writer.name, did, want)
			}
		})
	}
}

// TestASaveNamesEachBlockItChangesOnceSomethingMayBeHidden: the second version of a document changes one of its two blocks.
// While a project is private, the save names that block whether or not a comment of the private project cites it, so the
// event tells nobody of the comment. While everything is public, it names the block only where something cites it.
//
// Control: leave store.MayHideSQL out of citedBlocks.
func TestASaveNamesEachBlockItChangesOnceSomethingMayBeHidden(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	changed := []Target{{Kind: "block", ID: "PUB/free#b2"}}
	for _, world := range []struct {
		visibility     string
		cited, uncited []Target
	}{{"private", changed, changed}, {"public", changed, nil}} {
		requests, outsider, insider := seedHiddenTargets(t, world.visibility)
		for _, writer := range []struct {
			name string
			ctx  context.Context
		}{{"a writer who misses PRIV", outsider}, {"a writer who sees PRIV", insider}} {
			for _, citation := range []struct {
				name string
				held bool
				want []Target
			}{{"cited from PRIV", true, world.cited}, {"cited by nothing", false, world.uncited}} {
				inHiddenTargetsWrite(t, writer.ctx, requests, func(tx pgx.Tx) {
					if citation.held {
						asOwnerInSave(t, writer.ctx, tx, func(q pgx.Tx) error {
							_, err := q.Exec(writer.ctx, `insert into refs (from_kind, from_id, to_kind, to_id)
								select 'comment', id::text, 'block', 'PUB/free#b2' from comments where issue_key = 'PRIV-1'`)
							return err
						})
					}
					var named []Target
					for index, body := range []string{"The second paragraph.", "The second paragraph, changed."} {
						markdown, blocks := documentOf([]part{
							{id: "b1", nodeType: "paragraph", text: "The first paragraph."},
							{id: "b2", nodeType: "paragraph", text: body},
						})
						storeSavedVersion(t, writer.ctx, tx, index+1, markdown)
						moved, _, _, err := IndexBlocks(writer.ctx, tx, versions.HeadForm, hiddenTargetsFree, index+1, at,
							markdown, blocks, text.ExtractAt(markdown, testOrigins), nil, testOrigins, TypedFacts{})
						if err != nil {
							t.Fatal(err)
						}
						named = moved
					}
					if !slices.Equal(named, citation.want) {
						t.Errorf("PRIV is %s, %s, the block is %s: the save names %v, want %v", world.visibility, writer.name, citation.name, named, citation.want)
					}
				})
			}
		}
	}
}
