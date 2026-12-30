package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// columnsHolding names each column of each table of the database, whatever its type, that holds one
// of words in some row.
func columnsHolding(t *testing.T, ctx context.Context, pool *store.Pool, words ...string) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var held []string
	for _, table := range tables {
		rows, err := pool.Query(ctx, fmt.Sprintf(`select distinct %s || '.' || e.key from %s t cross join lateral jsonb_each_text(to_jsonb(t)) e
			where e.value ~ $1 order by 1`, sqlLiteral(table), table), strings.Join(words, "|"))
		if err != nil {
			t.Fatalf("search %s: %v", table, err)
		}
		columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("search %s: %v", table, err)
		}
		held = append(held, columns...)
	}
	return held
}

// TestAPrivateReviewsPinSaysWhatItSaidOfItsText copies at multiple 2 a private review of each kind
// whose row the scrub writes. A pin that matches no version becomes a made-up digest, which matches
// no version either and is the same in each replica. An empty pin stays empty, though the review's
// actor changes. A pin that matches its version's text matches it in the copy, and where the
// document is private, no column of the copy holds the digest of a text the scrub replaced.
//
// The review of a public document is private through its ask, which only its author sees. No code
// of the server that writes such a review is known: the source is made by changing the visibility
// of the ask's node, which every constraint of the schema allows.
func TestAPrivateReviewsPinSaysWhatItSaidOfItsText(t *testing.T) {
	t.Parallel()
	const actor, trigger = "quarryman", "artifact_reviews_content_sha256_update"
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, p := range []pinnedReview{
		{name: "unmatched", project: "PRV", named: true, version: 1, pin: "other", source: "backfill"},
		{name: "empty", project: "PRV", named: true, version: 1},
		{name: "asked", project: "PIN", named: true, version: 1, pin: "own", source: "insert"},
		{name: "periwinkle", project: "PRV", named: true, version: 1, pin: "own", source: "insert"},
	} {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx, pool := t.Context(), database.Pool
			exec := func(statement string, args ...any) {
				t.Helper()
				if tag, err := pool.Exec(ctx, statement, args...); err != nil || tag.Update() && tag.RowsAffected() != 1 {
					t.Fatalf("%s: %d rows, %v", statement, tag.RowsAffected(), err)
				}
			}
			source := writePinnedReviews(t, database, []pinnedReview{p})
			document, pin := source.document[p.name], source.pin[p.name]
			original, err := versions.Texts(ctx, pool, document, []int{1, 2})
			if err != nil {
				t.Fatal(err)
			}
			originals := []string{textSum(original[1].Text), textSum(original[2].Text)}
			switch p.name {
			case "periwinkle":
				exec(`update projects set visibility = 'public' where key = 'PRV'`)
				t.Run("review the newest version", func(t *testing.T) {
					copyTestPost(t, newCopyTestServer(t, database), "/api/v1/artifacts/"+document+"/reviews", `{"state":"changes_requested","reason":"The crane stands still."}`)
				})
				if t.Failed() {
					t.FailNow()
				}
				exec(`update projects set visibility = 'private' where key = 'PRV'`)
				if held := columnsHolding(t, ctx, pool, originals...); !slices.Contains(held, "public.events.payload") || !slices.Contains(held, "public.artifact_reviews.content_sha256") {
					t.Fatalf("the source holds the digests of the document's texts in %v, want them in the review and in its event", held)
				}
			case "empty":
				exec(`update artifact_reviews set actor = jsonb_set(actor, '{id}', to_jsonb($2::text)) where artifact_id = $1::uuid`, document, actor)
			case "asked":
				var ask struct{ ID string }
				t.Run("write the ask", func(t *testing.T) {
					body := copyTestPost(t, newCopyTestServer(t, database), "/api/v1/issues/PIN-1/asks", `{"question":"Lift the crane?","urgency":"low","options":[{"label":"Yes","description":"Lift"}]}`)
					if err := json.Unmarshal(body, &ask); err != nil || ask.ID == "" {
						t.Fatalf("the written ask reads as %s: %v", body, err)
					}
				})
				if t.Failed() {
					t.FailNow()
				}
				exec(`update graph_nodes set visibility = 'author' where kind = 'ask' and id = $1`, ask.ID)
				exec(`update artifact_reviews set ask_id = $2::uuid where artifact_id = $1::uuid`, document, ask.ID)
			}
			exec(`alter table artifact_reviews enable always trigger ` + trigger)

			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
				CopyID: "private-pins", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
			}); err != nil {
				t.Fatalf("copy the source: %v", err)
			}

			var mode string
			if err := pool.QueryRow(ctx, `select tgenabled::text from pg_trigger where tgname = $1`, trigger).Scan(&mode); err != nil || mode != "A" {
				t.Errorf("the copy left %s in mode %q (%v), want A as before it", trigger, mode, err)
			}
			var made string
			for r, id := range []string{document, copyReplicaUUID(document, 1)} {
				review, err := docs.NewestReview(ctx, pool, id)
				if err != nil || review == nil {
					t.Fatalf("replica %d: the copy holds the review %s (%v)", r, inJSON(t, review), err)
				}
				texts, err := versions.Texts(ctx, pool, id, []int{1, 2})
				if err != nil || len(texts) != 2 {
					t.Fatalf("replica %d: the copy holds %d versions (%v), want 2", r, len(texts), err)
				}
				if got := pinWord(review.ContentSHA256Source); got != p.source {
					t.Errorf("replica %d: the copy says %q wrote the pin, want %q as its source", r, got, p.source)
				}
				got := pinWord(review.ContentSHA256)
				switch p.name {
				case "unmatched":
					if !digest.MatchString(got) || got == pin {
						t.Errorf("replica %d: the pin is %q, want a made-up digest in place of %s", r, got, pin)
					}
					for number, version := range texts {
						if got == textSum(version.Text) {
							t.Errorf("replica %d: the made-up pin is the digest of version %d", r, number)
						}
					}
					if r == 0 {
						made = got
					} else if got != made {
						t.Errorf("replica %d: the pin is %s, want %s as its source", r, got, made)
					}
				case "empty":
					if got != "" {
						t.Errorf("replica %d: the copy fills the empty pin with %s", r, got)
					}
					if review.Actor.ID == actor {
						t.Fatalf("replica %d: the scrub leaves the review's actor, so the case shows nothing", r)
					}
				case "asked", "periwinkle":
					if want := textSum(texts[review.Version].Text); got != want {
						t.Errorf("replica %d: the pin of version %d is %s, want %s, the digest of the text the copy holds", r, review.Version, got, want)
					}
					for number := range texts {
						if p.project == "PRV" && texts[number].Text == original[number].Text {
							t.Fatalf("replica %d: the scrub leaves version %d of the private document, so the case shows nothing", r, number)
						}
					}
				}
			}
			if p.name == "periwinkle" {
				if held := columnsHolding(t, ctx, pool, originals...); len(held) > 0 {
					t.Errorf("the copy holds the digest of a private document's original text in %v", held)
				}
			}
		})
	}
}
