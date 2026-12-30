package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func readStrings(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) []string {
	t.Helper()
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func columnsHolding(t *testing.T, ctx context.Context, pool *store.Pool, words ...string) []string {
	t.Helper()
	var held, slow []string
	for _, table := range readStrings(t, ctx, pool, `select format('%I.%I', n.nspname, c.relname) from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') order by 1`) {
		at := time.Now()
		held = append(held, readStrings(t, ctx, pool, fmt.Sprintf(`select distinct %s || '.' || e.key from %s t cross join lateral jsonb_each_text(to_jsonb(t)) e
			where e.value ~ $1 order by 1`, sqlLiteral(table), table), strings.Join(words, "|"))...)
		slow = append(slow, fmt.Sprintf("%8.3f s %s", time.Since(at).Seconds(), table))
	}
	slices.Sort(slow)
	slices.Reverse(slow)
	t.Logf("MARK %d tables, the slowest %q", len(slow), slow[:12])
	return held
}

func uploadTestFile(t *testing.T, handler http.Handler, issue, name, content string) {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("name", name); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="` + name + `"`}, "Content-Type": {"application/octet-stream"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("upload %s -> %d: %s", name, rec.Code, rec.Body.String())
	}
}

// TestNoCopyHoldsTheDigestOfAPrivateText copies at multiple 2 a private project whose events name
// the digests of its texts in each way the server writes them: the review of a document, the rename
// of a reviewed document, and the upload and the new version of a file. The source also holds two
// events that this server does not write: the removal of a reviewed document, whose payload is the
// document as it stood, and an artifact.digest, which the Legion daemon reads, with one digest
// behind a prefix.
//
// No column of the copy then holds the digest of any of those texts, alone or in a longer value,
// since a digest tells who guesses a text that the guess is right. Each event still names a digest
// in its place, equal ones where they were equal, and says who wrote a review's pin as its source
// does. The events of a public issue keep the digest of its file, which a private issue holds too.
func TestNoCopyHoldsTheDigestOfAPrivateText(t *testing.T) {
	t.Parallel()
	const (
		periwinkle = "periwinkle"
		first      = "\x00The first bytes of the periwinkle chart."
		second     = "\x00The second bytes of the periwinkle chart."
		shared     = "\x00The bytes of a chart that a public issue holds too."
	)
	begun := time.Now()
	mark := func(step string) { t.Logf("MARK %6.1f s after %s", time.Since(begun).Seconds(), step) }
	database := storetest.Open(t)
	mark("open")
	ctx, pool := t.Context(), database.Pool
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	source := writePinnedReviews(t, database, []pinnedReview{{name: periwinkle, project: "PRV", named: true, version: 1, pin: "own", source: "insert"}})
	document := source.document[periwinkle]
	mark("the source")
	exec(`update projects set visibility = 'public' where key = 'PRV'`)
	t.Run("write the events", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/artifacts/"+document+"/reviews", `{"state":"changes_requested","reason":"The crane stands still."}`)
		copyTestSend(t, handler, http.MethodPatch, "/api/v1/artifacts/"+document, `{"name":"periwinkle-chart.md"}`)
		uploadTestFile(t, handler, "PRV-1", "chart.bin", first)
		uploadTestFile(t, handler, "PRV-1", "chart.bin", second)
		uploadTestFile(t, handler, "PRV-1", "shared.bin", shared)
		uploadTestFile(t, handler, "PIN-1", "shared.bin", shared)
	})
	if t.Failed() {
		t.FailNow()
	}
	exec(`update projects set visibility = 'private' where key = 'PRV'`)

	original, err := versions.Texts(ctx, pool, document, []int{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	digests := []string{textSum(original[1].Text), textSum(original[2].Text), textSum(first), textSum(second)}
	plant := func(eventType, from, payload string, args ...any) {
		t.Helper()
		exec(`insert into events (issue_key, seq, type, actor, payload, notify)
			select e.issue_key, (select max(seq) + 1 from events where issue_key = e.issue_key), '`+eventType+`', e.actor, `+payload+`, false
			from events e where e.type = '`+from+`'`, args...)
	}
	plant("artifact.removed", "artifact.renamed", `jsonb_build_object('artifact', e.payload->'artifact')`)
	plant("artifact.digest", "artifact.changes_requested", `jsonb_build_object('artifact_id', $1::text, 'version', 2, 'approval_current', true,
		'content_sha256', $2::text, 'approved_sha256', $2::text, 'named_sha256', 'sha256:' || $3::text)`, document, digests[1], digests[0])
	named := func(words []string) []string {
		return readStrings(t, ctx, pool, `select e.type || ' ' || d.value from events e
			cross join lateral jsonb_path_query(e.payload, 'strict $.** ? (@.type() == "string" && @ like_regex "^[0-9a-f]{64}$")') p
			cross join lateral (select p #>> '{}') d(value) where e.issue_key not like 'PIN-%' and (cardinality($1::text[]) = 0 or d.value = any($1::text[])) order by e.id, 1`, words)
	}
	mark("the events")
	before, private := named([]string{}), named(digests)
	types := map[string]bool{}
	for _, held := range private {
		eventType, _, _ := strings.Cut(held, " ")
		types[eventType] = true
	}
	for _, eventType := range []string{"artifact.changes_requested", "artifact.renamed", "artifact.created", "artifact.version", "artifact.removed", "artifact.digest"} {
		if !types[eventType] {
			t.Fatalf("the source's events name the digests of the private texts in %v, want %s among them", private, eventType)
		}
	}
	if tokens := readStrings(t, ctx, pool, `select p #>> '{}' from events e cross join lateral jsonb_path_query(e.payload, '$.**.token') p`); !slices.Contains(tokens, model.FileVersionToken(textSum(first))) {
		t.Fatalf("the source's events name the tokens %v, want that of the uploaded file among them", tokens)
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		CopyID: "private-digests", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copy the source: %v", err)
	}
	mark("the copy")

	copied, err := versions.Texts(ctx, pool, document, []int{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	for number := range original {
		if copied[number].Text == original[number].Text {
			t.Fatalf("the scrub leaves version %d of the private document, so the case shows nothing", number)
		}
	}
	if held := columnsHolding(t, ctx, pool, digests...); len(held) > 0 {
		t.Errorf("the copy holds the digest of a private text in %v, in the events %v", held, named(digests))
	}
	mark("the search of every column")
	shape := func(held []string) []string {
		first := map[string]int{}
		out := make([]string, len(held))
		for i, line := range held {
			eventType, digest, _ := strings.Cut(line, " ")
			if _, seen := first[digest]; !seen {
				first[digest] = len(first)
			}
			out[i] = fmt.Sprintf("%s %d", eventType, first[digest])
		}
		return out
	}
	after := named([]string{})
	if want, got := shape(before), shape(after[:min(len(before), len(after))]); !slices.Equal(got, want) {
		t.Errorf("the source's events in the copy name the digests %v, want %v: each in its place, equal where they were equal", got, want)
	}
	for r := range 2 {
		held := readStrings(t, ctx, pool, `select e.payload #>> '{artifact,versions,0,sha256}' from events e
			where e.type = 'artifact.created' and e.payload #>> '{artifact,name}' = 'shared.bin' and e.issue_key = $1`, replicaKey(t, "PIN-1", 2, r))
		if !slices.Equal(held, []string{textSum(shared)}) {
			t.Errorf("replica %d of the public issue names the digests %v of its file, want %s as its source", r, held, textSum(shared))
		}
	}
	if held := readStrings(t, ctx, pool, `select e.issue_key from events e where e.payload::text like '%' || $1 || '%' and e.issue_key not like 'PIN-%'`, textSum(shared)); len(held) > 0 {
		t.Errorf("the events of the private issues %v name the digest of a file that a public issue holds too", held)
	}
	sources := readStrings(t, ctx, pool, `select distinct coalesce(p #>> '{}', '') from events e
		cross join lateral jsonb_path_query(e.payload, '$.**.content_sha256_source') p order by 1`)
	if !slices.Equal(sources, []string{"insert"}) {
		t.Errorf("the copy's events say %q wrote the pins, want insert as in the source", sources)
	}
	if bad := slices.DeleteFunc(readStrings(t, ctx, pool, `select distinct coalesce(p #>> '{}', '') from events e
		cross join lateral jsonb_path_query(e.payload, 'strict $.** ? (@.type() == "object").keyvalue() ? (@.key like_regex "sha256$" && @.key != "named_sha256").value') p order by 1`),
		regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString); len(bad) > 0 {
		t.Errorf("the copy's events hold %q where a digest belongs", bad)
	}
	mark("the rest")
	t.Errorf("MARK measured only")
}

// TestAPrivateDigestIsMadeUpFromItselfAlone gives the scrub payloads with digests in several fields.
// A digest of 64 hex digits in a field for a SHA-256 becomes another one, which the copy's seed and
// the digest alone decide: the same in each row, and so in a scrub that resumes. A value of another
// form there is replaced as a text is. The ids of Git's commits stay.
func TestAPrivateDigestIsMadeUpFromItselfAlone(t *testing.T) {
	t.Parallel()
	digest, commit := textSum("a private text"), textSum("a private text")[:40]
	scrub := func(field, value string, seed, row uint64) string {
		t.Helper()
		out, err := replacePrivateJSON([]byte(`{"artifact":{"`+field+`":"`+value+`"}}`), row, nil, copyKept{fields: copyRules["events"].KeptJSONFields, seed: seed})
		if err != nil {
			t.Fatal(err)
		}
		var held struct{ Artifact map[string]string }
		if err := json.Unmarshal(out, &held); err != nil {
			t.Fatal(err)
		}
		return held.Artifact[field]
	}
	made := scrub("content_sha256", digest, 7, 1)
	if made == digest || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(made) {
		t.Fatalf("the digest %s becomes %q, want another digest", digest, made)
	}
	for _, field := range []string{"content_sha256", "approved_sha256", "sha256"} {
		if again := scrub(field, digest, 7, 2); again != made {
			t.Errorf("the digest becomes %s in the field %s of another row, want %s as in the first", again, field, made)
		}
	}
	if other := scrub("content_sha256", digest, 8, 1); other == made {
		t.Errorf("the digest becomes %s in a copy with another seed too", other)
	}
	for _, value := range []string{"sha256:" + digest, digest[:40], digest[:63], strings.ToUpper(digest)} {
		if out := scrub("content_sha256", value, 7, 1); out == value || strings.Contains(out, digest[:40]) || len(out) == 64 && scrubDigestRE.MatchString(out) {
			t.Errorf("the value %s of a digest's field becomes %q, want made-up text", value, out)
		}
	}
	for field, value := range map[string]string{"head_sha": commit, "commit": digest, "content_sha256_source": "backfill"} {
		if out := scrub(field, value, 7, 1); out != value {
			t.Errorf("the scrub makes %q of the %s %s, want it kept", out, field, value)
		}
	}
}
