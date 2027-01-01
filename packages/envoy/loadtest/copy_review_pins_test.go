package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// pinnedReview is an approval of one version of a document of its own, which has two versions. Its
// pin is the digest of the reviewed version's text ("own"), of another text ("other") or empty, and
// source says who wrote it. The reviewed text names an issue where named is set, so a replica's
// says another key. form says how the reviewed version is stored: whole where it is empty, or as a
// delta that reads as its text ("delta"), copies a range its base does not hold ("range"), builds
// half a character ("half") or records a digest that is no text's ("sentinel").
type pinnedReview struct {
	name, project string
	named         bool
	version       int
	pin, source   string
	form          string
}

var pinnedReviews = []pinnedReview{
	{name: "insert", project: "PIN", version: 1, pin: "own", source: "insert"},
	{name: "insert-named", project: "PIN", named: true, version: 1, pin: "own", source: "insert"},
	{name: "backfill", project: "PIN", version: 1, pin: "own", source: "backfill"},
	{name: "backfill-named", project: "PIN", named: true, version: 1, pin: "own", source: "backfill"},
	{name: "empty", project: "PIN", version: 1},
	{name: "empty-named", project: "PIN", named: true, version: 1},
	{name: "other", project: "PIN", version: 1, pin: "other", source: "insert"},
	{name: "other-named", project: "PIN", named: true, version: 1, pin: "other", source: "backfill"},
	{name: "gone", project: "PIN", version: 9, pin: "other", source: "insert"},
	{name: "gone-empty", project: "PIN", version: 9},
	{name: "delta", project: "PIN", version: 1, pin: "own", source: "backfill", form: "delta"},
	{name: "private-insert", project: "PRV", named: true, version: 1, pin: "own", source: "insert"},
	{name: "private-backfill", project: "PRV", named: true, version: 1, pin: "own", source: "backfill"},
	{name: "private-empty", project: "PRV", named: true, version: 1},
}

func (p pinnedReview) unreadable() bool {
	return p.version != 1 || p.form == "range" || p.form == "half" || p.form == "sentinel"
}

// pinnedSource is what the source holds of each pinned review, by its name: the document, the text
// of the document's first version as the server wrote it, and the pin.
type pinnedSource struct{ document, text, pin map[string]string }

const reviewPinTrigger = "artifact_reviews_content_sha256_insert"

// writePinnedReviews writes projects PIN and PRV with the document and the review of each of
// pinned. The trigger that pins a new review fires in every session afterwards, so a copy that puts
// back the usual mode in place of that is seen.
func writePinnedReviews(t *testing.T, database *store.Store, pinned []pinnedReview) pinnedSource {
	t.Helper()
	ctx, pool := t.Context(), database.Pool
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	writeSmallCopySource(t, database, "PIN", 2)
	writeSmallCopySource(t, database, "PRV", 2)
	t.Run("write the documents", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for _, p := range pinned {
			text := "The crane of the harbour stands still."
			if p.named {
				text = "The crane of the harbour waits for " + p.project + "-2."
			}
			body, err := json.Marshal(map[string]string{"name": p.name + ".md", "content": text + "\n\nIts checklist is " + p.name + ".\n"})
			if err != nil {
				t.Fatal(err)
			}
			copyTestPost(t, handler, "/api/v1/issues/"+p.project+"-1/artifacts", string(body))
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	source := pinnedSource{document: map[string]string{}, text: map[string]string{}, pin: map[string]string{}}
	exec(`alter table artifact_reviews disable trigger ` + reviewPinTrigger)
	for _, p := range pinned {
		var id string
		if err := pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and name = $2`, p.project+"-1", p.name+".md").Scan(&id); err != nil {
			t.Fatal(err)
		}
		exec(`insert into artifact_versions (artifact_id, number, markdown, authors)
			select artifact_id, 2, $2, authors from artifact_versions where artifact_id = $1::uuid and number = 1`, id, "É, the newest text of "+p.name+".\n")
		stored, err := versions.Text(ctx, pool, id, 1)
		if err != nil {
			t.Fatal(err)
		}
		source.document[p.name], source.text[p.name] = id, stored.Text
		if p.form != "" {
			storeVersionAsDelta(t, ctx, pool, id, 1)
		}
		form := `update artifact_version_forms f set %s from artifact_versions v where v.id = f.version_id and v.artifact_id = $1::uuid and v.number = 1`
		switch p.form {
		case "range":
			exec(fmt.Sprintf(form, `delta = '[[0, 100000]]'`), id)
		case "half":
			exec(fmt.Sprintf(form, `delta = '[[0, 1]]', text_sha256 = sha256('\xc3'), text_length = 1`), id)
		case "sentinel":
			exec(fmt.Sprintf(form, `text_sha256 = sha256('no text')`), id)
		}
		if _, err := versions.Text(ctx, pool, id, p.version); (err != nil) != p.unreadable() {
			t.Fatalf("%s: the reviewed version reads with error %v, want an error %t", p.name, err, p.unreadable())
		}
		switch {
		case p.pin == "other":
			source.pin[p.name] = textSum("Another text than that of " + p.name)
		case p.form == "half":
			source.pin[p.name] = textSum("\xc3")
		case p.pin == "own":
			source.pin[p.name] = textSum(stored.Text)
		}
		exec(`insert into artifact_reviews (artifact_id, version, state, kind, actor, reason, event_seq, content_sha256, content_sha256_source)
			values ($1::uuid, $2, 'approved', 'person', '{"kind":"user","id":"alice"}', 'It lifts.', 1, nullif($3, ''), nullif($4, ''))`, id, p.version, source.pin[p.name], p.source)
	}
	exec(`alter table artifact_reviews enable always trigger ` + reviewPinTrigger)
	exec(`update projects set visibility = 'private' where key = 'PRV'`)
	return source
}

func pinWord(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func inJSON(t *testing.T, v any) string {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// TestAReplicasReviewPinsItsOwnText copies pinnedReviews at multiple 3, one project of them
// private. Each review and each replica of it then says who wrote its pin as its source does, and
// is its source's in all else. An empty pin stays empty. A pin that matched its version's text is
// the digest of the text the copy holds of that version, and every other pin is the source's.
//
// The copy stops twice, before and after it writes the first replica's reviews. The trigger that
// pins a new review is paused at both, and fires after the copy in the mode it had: a review made
// through the server then pins the newest version. The document's own read answers each review now,
// and at a cut before that new review, as it answers its source's, with no pin at the cut for one
// that a backfill wrote. The server's backfill finds the replicas of the empty pins it finds in the
// source, and no other.
func TestAReplicasReviewPinsItsOwnText(t *testing.T) {
	t.Parallel()
	const multiple = 3
	database := storetest.Open(t)
	ctx := context.Background()
	pool := database.Pool
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	read := func(query string, args ...any) string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, query, args...).Scan(&out); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return out
	}

	source := writePinnedReviews(t, database, pinnedReviews)
	document, text, pin := source.document, source.text, source.pin
	const modes = `select string_agg(tgrelid::regclass || ' ' || tgname || ' ' || tgenabled::text, e'\n' order by tgrelid, tgname) from pg_trigger where not tgisinternal`
	before := read(modes)
	reviews := func() map[string]model.ArtifactReview {
		t.Helper()
		held := map[string]model.ArtifactReview{}
		for name, id := range document {
			for r := range multiple {
				at := id
				if r > 0 {
					at = copyReplicaUUID(id, r)
				}
				review, err := docs.NewestReview(ctx, pool, at)
				if err != nil {
					t.Fatal(err)
				}
				if review != nil {
					held[fmt.Sprintf("%s/%d", name, r)] = *review
				}
			}
		}
		return held
	}
	original := reviews()

	meta, err := loadCopyTableMeta(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	order, _ := copyReplicatedTables(meta)
	place := slices.Index(order, "artifact_reviews")
	for _, table := range []string{"artifact_versions", "artifact_version_forms"} {
		if at := slices.Index(order, table); at < 0 || at > place {
			t.Errorf("the copy writes %s at place %d and artifact_reviews at %d, so a replica's review is written before its text", table, at, place)
		}
	}
	opts := copyOptions{CopyID: "review-pins", Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	for _, stop := range []struct{ after, replicas int }{{place, 0}, {1, 1}} {
		opts.StopAfterSteps = stop.after
		if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
			t.Fatalf("the copy to stop beside the first replica's reviews ended with %v", err)
		}
		if held := len(reviews()); held != (1+stop.replicas)*len(pinnedReviews) {
			t.Fatalf("the stopped copy holds %d reviews, want those of the source and %d replicas", held, stop.replicas)
		}
		if mode := read(`select tgenabled::text from pg_trigger where tgname = $1`, reviewPinTrigger); mode != "D" {
			t.Errorf("the stopped multiply has %s in mode %s, want it paused for the replicas' reviews", reviewPinTrigger, mode)
		}
	}
	opts.StopAfterSteps = 0
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}
	after := strings.Split(read(modes), "\n")
	if lost := slices.DeleteFunc(strings.Split(before, "\n"), func(trigger string) bool { return slices.Contains(after, trigger) }); len(lost) > 0 {
		t.Errorf("the copy left these triggers of the source in another mode: %q", lost)
	}
	exec(`insert into project_access (project_key, principal_kind, principal, added_by)
		select p, 'person', 'alice', '{"kind":"user","id":"alice"}'::jsonb from unnest($1::text[]) p on conflict do nothing`, record.PrivateProjects)

	copied := reviews()
	want := map[string]string{}
	each := func(check func(p pinnedReview, r int, id, at string)) {
		for _, p := range pinnedReviews {
			for r := range multiple {
				id := document[p.name]
				if r > 0 {
					id = copyReplicaUUID(id, r)
				}
				check(p, r, id, fmt.Sprintf("%s/%d", p.name, r))
			}
		}
	}
	each(func(p pinnedReview, r int, id, at string) {
		got, held := copied[at]
		if !held {
			t.Fatalf("%s: the copy holds no review of the document", at)
		}
		want[at] = pin[p.name]
		stored, err := versions.Text(ctx, pool, id, p.version)
		if (err != nil) != p.unreadable() {
			t.Fatalf("%s: the reviewed version reads with error %v, want an error %t as before the copy", at, err, p.unreadable())
		}
		if err == nil {
			if rewritten := stored.Text != text[p.name]; rewritten != (p.named && (r > 0 || p.project == "PRV")) {
				t.Fatalf("%s: the copy holds other text than the source: %t, so the case shows nothing", at, rewritten)
			}
			if p.pin == "own" {
				want[at] = textSum(stored.Text)
			}
		}
		if now := pinWord(got.ContentSHA256Source); now != p.source {
			t.Errorf("%s: the copy says %q wrote the pin, want %q as its source", at, now, p.source)
		}
		if now := pinWord(got.ContentSHA256); now != want[at] {
			switch {
			case p.pin == "":
				t.Errorf("%s: the copy fills the empty pin with %s", at, now)
			case want[at] != pin[p.name]:
				t.Errorf("%s: the pin is %s, want %s, the digest of the text the copy holds (the source's pin is %s)", at, now, want[at], pin[p.name])
			default:
				t.Errorf("%s: the pin is %s, want %s as its source", at, now, want[at])
			}
		}
		from := original[p.name+"/0"]
		from.CreatedAt = from.CreatedAt.Add(copyShiftDuration(record.TimeShiftSeconds))
		if r > 0 {
			from = copied[p.name+"/0"]
			from.ID, from.ArtifactID = got.ID, id
		}
		from.ContentSHA256, from.ContentSHA256Source, from.Reason = got.ContentSHA256, got.ContentSHA256Source, got.Reason
		if !reflect.DeepEqual(got, from) {
			t.Errorf("%s: the review is %s, want %s as its source, but for its pin", at, inJSON(t, got), inJSON(t, from))
		}
	})
	if held := read(`select count(*)::text from artifact_reviews`); held != fmt.Sprint(multiple*len(pinnedReviews)) {
		t.Errorf("the copy holds %s reviews, want each of the %d and its replicas", held, len(pinnedReviews))
	}

	t.Run("the server reads and writes the copy", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		approval := func(id, query string) model.ArtifactApproval {
			t.Helper()
			var held struct{ Approval *model.ArtifactApproval }
			if err := json.Unmarshal(copyTestSend(t, handler, http.MethodGet, "/api/v1/artifacts/"+id+query, ""), &held); err != nil {
				t.Fatal(err)
			}
			if held.Approval == nil {
				t.Fatalf("document %s reads no approval", id)
			}
			return *held.Approval
		}
		now := map[string]model.ArtifactApproval{}
		each(func(p pinnedReview, r int, id, at string) {
			got, first := approval(id, ""), now[p.name+"/0"]
			now[at] = got
			if pinWord(got.ContentSHA256) != want[at] || pinWord(got.ContentSHA256Source) != p.source || got.Version == nil || *got.Version != p.version {
				t.Errorf("%s: the document reads the approval %s, want version %d with the pin %q by %q", at, inJSON(t, got), p.version, want[at], p.source)
			}
			if r > 0 && (got.State != first.State || got.LatestVersion != first.LatestVersion) {
				t.Errorf("%s: the document reads %s at newest version %d, want %s at %d as its source", at, got.State, got.LatestVersion, first.State, first.LatestVersion)
			}
		})
		var cut time.Time
		if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&cut); err != nil {
			t.Fatal(err)
		}
		each(func(p pinnedReview, r int, id, at string) {
			if p.name != "backfill-named" {
				return
			}
			copyTestPost(t, handler, "/api/v1/artifacts/"+id+"/reviews", `{"state":"changes_requested","reason":"The crane stands still."}`)
			newest, err := versions.Text(ctx, pool, id, 2)
			if err != nil {
				t.Fatal(err)
			}
			if got := approval(id, ""); got.Version == nil || *got.Version != 2 || pinWord(got.ContentSHA256) != textSum(newest.Text) || pinWord(got.ContentSHA256Source) != "insert" {
				t.Errorf("%s: after a review made in the copy the document reads the approval %s, want version 2 with its text's digest by insert", at, inJSON(t, got))
			}
		})
		each(func(p pinnedReview, r int, id, at string) {
			then, expected := approval(id, "?as_of="+url.QueryEscape(cut.UTC().Format(time.RFC3339Nano))), now[at]
			if p.source == "backfill" {
				expected.ContentSHA256, expected.ContentSHA256Source = nil, nil
			}
			if !reflect.DeepEqual(then, expected) {
				t.Errorf("%s: the document reads the approval %s at the cut, want %s", at, inJSON(t, then), inJSON(t, expected))
			}
		})
	})

	empty := 0
	for _, p := range pinnedReviews {
		if p.pin == "" && !p.unreadable() {
			empty++
		}
	}
	filled, err := docs.FillReviewContentHashes(ctx, pool)
	if wanted := (docs.ReviewHashFill{Filled: multiple * empty, Unhashable: multiple}); err != nil || filled != wanted {
		t.Errorf("the server's backfill of the copy = %+v, %v, want %+v: each empty pin of the source and of its replicas", filled, err, wanted)
	}
	backfilled := reviews()
	each(func(p pinnedReview, r int, id, at string) {
		if p.pin != "" || p.unreadable() {
			return
		}
		stored, err := versions.Text(ctx, pool, id, p.version)
		if err != nil {
			t.Fatal(err)
		}
		if got := backfilled[at]; pinWord(got.ContentSHA256) != textSum(stored.Text) || pinWord(got.ContentSHA256Source) != "backfill" {
			t.Errorf("%s: after the server's backfill the pin is %q by %q, want its text's digest by backfill", at, pinWord(got.ContentSHA256), pinWord(got.ContentSHA256Source))
		}
	})
}

// TestAReviewOfAnUnreadableVersionKeepsItsPin copies at multiple 2 a review of each delta version
// that the server cannot read, with the error it gives for each, and stops the copy at the table
// after the reviews. The review's replica holds its source's pin and source, and stands to the
// digest that its version records as its source does: the pin is that digest, or, where the version
// records a digest that is no text's, another.
func TestAReviewOfAnUnreadableVersionKeepsItsPin(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, pool := t.Context(), database.Pool
	refusal := map[string]string{"range": "XX001", "half": "22021", "sentinel": "XX001"}
	var pinned []pinnedReview
	for _, form := range slices.Sorted(maps.Keys(refusal)) {
		pinned = append(pinned,
			pinnedReview{name: form + "-insert", project: "PIN", version: 1, pin: "own", source: "insert", form: form},
			pinnedReview{name: form + "-backfill", project: "PIN", version: 1, pin: "own", source: "backfill", form: form})
	}
	source := writePinnedReviews(t, database, pinned)
	meta, err := loadCopyTableMeta(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	order, _ := copyReplicatedTables(meta)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "unreadable-pins", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
		StopAfterSteps: slices.Index(order, "artifact_reviews") + 2,
	}); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the copy to stop at the table after the reviews ended with %v", err)
	}
	for _, p := range pinned {
		for r, id := range []string{source.document[p.name], copyReplicaUUID(source.document[p.name], 1)} {
			var refused *pgconn.PgError
			if _, err := versions.Text(ctx, pool, id, 1); !errors.As(err, &refused) || refused.Code != refusal[p.form] {
				t.Errorf("%s/%d: the reviewed version reads with %v, want SQLSTATE %s", p.name, r, err, refusal[p.form])
			}
			review, err := docs.NewestReview(ctx, pool, id)
			if err != nil || review == nil {
				t.Fatalf("%s/%d: the copy holds the review %s (%v)", p.name, r, inJSON(t, review), err)
			}
			if pinWord(review.ContentSHA256) != source.pin[p.name] || pinWord(review.ContentSHA256Source) != p.source {
				t.Errorf("%s/%d: the pin is %q by %q, want %q by %q as its source", p.name, r, pinWord(review.ContentSHA256), pinWord(review.ContentSHA256Source), source.pin[p.name], p.source)
			}
			var recorded string
			if err := pool.QueryRow(ctx, `select artifact_version_text_sha256($1::uuid, 1)`, id).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if matches := recorded == source.pin[p.name]; matches != (p.form != "sentinel") {
				t.Errorf("%s/%d: the version records the digest %s, which is the source's pin: %t", p.name, r, recorded, matches)
			}
		}
	}
}
