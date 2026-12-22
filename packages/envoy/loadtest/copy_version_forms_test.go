package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// copyVersionForm is the form row of a delta version as the test reads it.
type copyVersionForm struct {
	versionID string
	delta     string
	base      int
	sum       []byte
	length    int
}

// TestTheCopyReplacesThePrivateInsertsOfADeltaVersion writes, through the server, a spec of a
// private project and one of a public project, each edited once, and stores each spec's first
// version as the reverse delta versions.Encode builds from its second, which the server reads
// back. After the copy at multiple 2 the string the private delta inserted is in no version row
// and no form row; the private delta keeps its copies, its count of inserts, each insert's byte
// length, its base and its text length; and it and its replica read back through versions.Text,
// which checks a delta's length and SHA-256, at one text of the original's length. The public
// delta and its replica read as they were written.
func TestTheCopyReplacesThePrivateInsertsOfADeltaVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const marker = "QuokkaLedgerSentinel"
	markerLower := strings.ToLower(marker)

	var privArt, pubArt string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		privArt = writeEditedSpec(t, ctx, handler, database.Pool, "VPRIV", "Shared opening line.", marker)
		pubArt = writeEditedSpec(t, ctx, handler, database.Pool, "VPUB", "Shared opening line.", "public words")
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'VPRIV'`); err != nil {
		t.Fatalf("mark VPRIV private: %v", err)
	}
	privWhole := storeFirstVersionAsDelta(t, ctx, database, privArt)
	pubWhole := storeFirstVersionAsDelta(t, ctx, database, pubArt)
	privBefore := readDeltaForm(t, ctx, database.Pool, privArt)
	pubBefore := readDeltaForm(t, ctx, database.Pool, pubArt)
	if !strings.Contains(privBefore.delta, marker) {
		t.Fatalf("the private delta %s inserts no %q, so the test checks no private insert", privBefore.delta, marker)
	}
	if copies, inserts := countDeltaOps(t, privBefore.delta); copies == 0 || inserts == 0 {
		t.Fatalf("the private delta %s holds %d copies and %d inserts, want at least one of each", privBefore.delta, copies, inserts)
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	for _, table := range []string{"artifact_version_forms", "artifact_versions"} {
		var held int
		if err := database.Pool.QueryRow(ctx, `select count(*) from `+quoteIdent(table)+` t where strpos(lower(row_to_json(t)::text), $1) > 0`, markerLower).Scan(&held); err != nil {
			t.Fatalf("read %s after the copy: %v", table, err)
		}
		if held > 0 {
			t.Errorf("%s: %d rows still hold the private string %q after the copy", table, held, marker)
		}
	}

	privAfter := readDeltaForm(t, ctx, database.Pool, privArt)
	if privAfter.versionID != privBefore.versionID || privAfter.base != privBefore.base || privAfter.length != privBefore.length {
		t.Errorf("the private delta row is version %s, base %d, text length %d after the copy; want %s, %d, %d",
			privAfter.versionID, privAfter.base, privAfter.length, privBefore.versionID, privBefore.base, privBefore.length)
	}
	compareScrubbedDelta(t, privBefore.delta, privAfter.delta)

	privText := readDeltaVersion(t, ctx, database.Pool, privArt)
	if len(privText) != len(privWhole) || strings.Count(privText, "\n") != strings.Count(privWhole, "\n") {
		t.Errorf("the private delta version reads %d bytes in %d lines after the copy, want %d in %d: %q",
			len(privText), strings.Count(privText, "\n"), len(privWhole), strings.Count(privWhole, "\n"), privText)
	}
	privReplica := replicaOf(t, ctx, database.Pool, privArt)
	if got := readDeltaVersion(t, ctx, database.Pool, privReplica); got != privText {
		t.Errorf("the private delta version's replica reads %q, want its source's %q", got, privText)
	}
	compareReplicaForm(t, ctx, database.Pool, privAfter, readDeltaForm(t, ctx, database.Pool, privReplica))

	pubAfter := readDeltaForm(t, ctx, database.Pool, pubArt)
	if pubAfter.versionID != pubBefore.versionID || pubAfter.delta != pubBefore.delta || pubAfter.base != pubBefore.base ||
		!bytes.Equal(pubAfter.sum, pubBefore.sum) || pubAfter.length != pubBefore.length {
		t.Errorf("the public delta row is %+v after the copy, want it unchanged: %+v", pubAfter, pubBefore)
	}
	if got := readDeltaVersion(t, ctx, database.Pool, pubArt); got != pubWhole {
		t.Errorf("the public delta version reads %q after the copy, want %q", got, pubWhole)
	}
	pubReplica := replicaOf(t, ctx, database.Pool, pubArt)
	if got := readDeltaVersion(t, ctx, database.Pool, pubReplica); got != pubWhole {
		t.Errorf("the public delta version's replica reads %q, want %q", got, pubWhole)
	}
	compareReplicaForm(t, ctx, database.Pool, pubAfter, readDeltaForm(t, ctx, database.Pool, pubReplica))
}

// TestTheCopyRefusesAReplicaDeltaVersionItBreaks writes two public specs, each edited once, and
// stores each spec's first version as the delta versions.Encode builds from its second. VREF's
// spec names its own issue in the text its delta copies from; VREF's next number is 10, so the
// multiply gives the issue's replica the key VREF-10, one byte longer than VREF-1, and rewrites it
// in the replica's second version, which leaves the replica's delta building other bytes. VBAD's
// delta copies a range its base does not hold, so it reads as corrupt in the source already. The
// copy at multiple 2 refuses, naming the replica of VREF's delta version and the step the
// server's reader refuses, and names no replica of VBAD's, which it writes as corrupt as its
// source.
func TestTheCopyRefusesAReplicaDeltaVersionItBreaks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var refArt, badArt string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		refArt = writeEditedSpec(t, ctx, handler, database.Pool, "VREF", "This spec follows VREF-1 closely.", "public words")
		badArt = writeEditedSpec(t, ctx, handler, database.Pool, "VBAD", "Shared opening line.", "public words")
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := database.Pool.Exec(ctx, `update projects set next_number = 10 where key = 'VREF'`); err != nil {
		t.Fatalf("move VREF's next number: %v", err)
	}
	storeFirstVersionAsDelta(t, ctx, database, refArt)
	storeFirstVersionAsDelta(t, ctx, database, badArt)
	if _, err := database.Pool.Exec(ctx, `
		update artifact_version_forms f set delta = jsonb_set(f.delta, '{0}', '[0, 100000]')
		  from artifact_versions v
		 where f.version_id = v.id and v.artifact_id = $1::uuid and v.number = 1`, badArt); err != nil {
		t.Fatalf("make VBAD's delta copy a range its base does not hold: %v", err)
	}
	if _, err := versions.Text(ctx, database.Pool, badArt, 1); !errors.Is(err, versions.ErrCorruptVersion) {
		t.Fatalf("VBAD's delta version reads with error %v before the copy, want versions.ErrCorruptVersion", err)
	}
	refVersion := readDeltaForm(t, ctx, database.Pool, refArt).versionID
	refReplica, badReplica := replicaOf(t, ctx, database.Pool, refArt), replicaOf(t, ctx, database.Pool, badArt)

	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err == nil {
		_, read := versions.Text(ctx, database.Pool, refReplica, 1)
		t.Fatalf("the copy went on, and version 1 of VREF's replica %s reads with error %v", refReplica, read)
	}
	t.Logf("the copy refused: %v", err)
	for _, named := range []string{refReplica, refVersion, "step 1"} {
		if !strings.Contains(err.Error(), named) {
			t.Errorf("the copy's refusal names no %q: %v", named, err)
		}
	}
	if strings.Contains(err.Error(), badReplica) {
		t.Errorf("the copy's refusal names VBAD's replica %s, whose source reads as corrupt too: %v", badReplica, err)
	}
	if _, read := versions.Text(ctx, database.Pool, badReplica, 1); !errors.Is(read, versions.ErrCorruptVersion) {
		t.Errorf("version 1 of VBAD's replica %s reads with error %v, want versions.ErrCorruptVersion as its source", badReplica, read)
	}
	if got := readDeltaVersion(t, ctx, database.Pool, refArt); !strings.Contains(got, "VREF-1 ") {
		t.Errorf("VREF's delta version reads %q after the refused copy, want its source text", got)
	}
}

// writeEditedSpec writes project with one issue whose spec has the line opening, then a line
// holding words, then edits that second line away, so the spec's document holds two versions,
// and answers the document's id.
func writeEditedSpec(t *testing.T, ctx context.Context, handler http.Handler, pool *store.Pool, project, opening, words string) string {
	t.Helper()
	line := "The older line holds " + words + "."
	copyTestPost(t, handler, "/api/v1/projects", `{"key":"`+project+`","name":"Delta source"}`)
	raw := copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"Delta version source","spec":%q}`,
		project, "# Spec\n\n"+opening+"\n\n"+line+"\n\nShared closing line.\n"))
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &issue); err != nil {
		t.Fatalf("read %s's issue from %s: %v", project, raw, err)
	}
	var spec string
	if err := pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, issue.Key).Scan(&spec); err != nil {
		t.Fatalf("read the spec of %s: %v", issue.Key, err)
	}
	copyTestPost(t, handler, "/api/v1/artifacts/"+spec+"/edits",
		fmt.Sprintf(`{"ops":[{"op":"replace","find":%q,"with":"The newer line holds plain words."}]}`, line))
	return spec
}

// storeFirstVersionAsDelta stores version 1 of artifactID, whole until now, as the delta that
// versions.Encode builds from version 2, with its text's SHA-256 and byte length, and answers the
// text. The server reads it back before the copy.
func storeFirstVersionAsDelta(t *testing.T, ctx context.Context, database *store.Store, artifactID string) string {
	t.Helper()
	var first, second string
	if err := database.Pool.QueryRow(ctx, `
		select (select markdown from artifact_versions where artifact_id = $1::uuid and number = 1),
		       (select markdown from artifact_versions where artifact_id = $1::uuid and number = 2)`, artifactID).Scan(&first, &second); err != nil {
		t.Fatalf("read versions 1 and 2 of %s whole: %v", artifactID, err)
	}
	sum := sha256.Sum256([]byte(first))
	tag, err := database.Pool.Exec(ctx, `
		with form as (
		  insert into artifact_version_forms as f (version_id, text_form, delta_base, delta, text_sha256, text_length)
		  select v.id, 2, v.number + 1, $2::jsonb, $3, $4
		    from artifact_versions v
		   where v.artifact_id = $1::uuid and v.number = 1
		  on conflict (version_id) do update
		     set text_form = excluded.text_form, delta_base = excluded.delta_base, delta = excluded.delta,
		         text_sha256 = excluded.text_sha256, text_length = excluded.text_length
		  returning f.version_id
		)
		update artifact_versions v set markdown = null, content = null from form where v.id = form.version_id`,
		artifactID, string(versions.Encode(second, first)), sum[:], len(first))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store version 1 of %s as a delta: %v (%d rows)", artifactID, err, tag.RowsAffected())
	}
	if got := readDeltaVersion(t, ctx, database.Pool, artifactID); got != first {
		t.Fatalf("version 1 of %s reads %q as a delta, want %q", artifactID, got, first)
	}
	return first
}

// readDeltaForm reads the form row of version 1 of artifactID, which must be a delta row.
func readDeltaForm(t *testing.T, ctx context.Context, pool *store.Pool, artifactID string) copyVersionForm {
	t.Helper()
	var f copyVersionForm
	if err := pool.QueryRow(ctx, `
		select f.version_id::text, f.delta::text, f.delta_base, f.text_sha256, f.text_length
		  from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		 where v.artifact_id = $1::uuid and v.number = 1 and v.markdown is null and f.text_form = 2`, artifactID).Scan(&f.versionID, &f.delta, &f.base, &f.sum, &f.length); err != nil {
		t.Fatalf("read the delta form row of version 1 of %s: %v", artifactID, err)
	}
	return f
}

// readDeltaVersion reads version 1 of artifactID through the server's accessor, which refuses a
// delta whose rebuilt text does not match its recorded length and SHA-256.
func readDeltaVersion(t *testing.T, ctx context.Context, pool *store.Pool, artifactID string) string {
	t.Helper()
	stored, err := versions.Text(ctx, pool, artifactID, 1)
	if err != nil {
		t.Fatalf("read version 1 of %s through versions.Text: %v", artifactID, err)
	}
	if stored.File {
		t.Fatalf("version 1 of %s reads as a file version, want its delta's text", artifactID)
	}
	return stored.Text
}

// replicaOf is the id replica 1 gives the row whose id is id.
func replicaOf(t *testing.T, ctx context.Context, pool *store.Pool, id string) string {
	t.Helper()
	var replica string
	if err := pool.QueryRow(ctx, `select md5($1 || ':1')::uuid::text`, id).Scan(&replica); err != nil {
		t.Fatalf("name replica 1 of %s: %v", id, err)
	}
	return replica
}

// compareReplicaForm fails unless replica, the delta form row of a replica's version, names the
// replica of source's version, as the copy names the replica of each version row, and holds
// source's delta, base, SHA-256 and text length.
func compareReplicaForm(t *testing.T, ctx context.Context, pool *store.Pool, source, replica copyVersionForm) {
	t.Helper()
	want := replicaOf(t, ctx, pool, source.versionID)
	if replica.versionID != want || replica.delta != source.delta || replica.base != source.base ||
		!bytes.Equal(replica.sum, source.sum) || replica.length != source.length {
		t.Errorf("replica 1's delta form row is %+v, want its source's %+v under version id %s", replica, source, want)
	}
}

// countDeltaOps counts the copies and the inserts of a stored delta.
func countDeltaOps(t *testing.T, delta string) (copies, inserts int) {
	t.Helper()
	for _, op := range deltaOps(t, delta) {
		if op[0] == '"' {
			inserts++
		} else {
			copies++
		}
	}
	return copies, inserts
}

func deltaOps(t *testing.T, delta string) []json.RawMessage {
	t.Helper()
	var ops []json.RawMessage
	if err := json.Unmarshal([]byte(delta), &ops); err != nil {
		t.Fatalf("decode the delta %s: %v", delta, err)
	}
	return ops
}

// compareScrubbedDelta fails unless after holds before's operations in before's order: each
// copy as it was, and each insert as a string of the same byte length, other than before's.
func compareScrubbedDelta(t *testing.T, before, after string) {
	t.Helper()
	was, is := deltaOps(t, before), deltaOps(t, after)
	if len(is) != len(was) {
		t.Fatalf("the private delta holds %d operations after the copy, want %d: %s, was %s", len(is), len(was), after, before)
	}
	for i := range was {
		if was[i][0] != '"' {
			if !bytes.Equal(is[i], was[i]) {
				t.Errorf("operation %d of the private delta is %s after the copy, want the copy %s", i, is[i], was[i])
			}
			continue
		}
		var old, replaced string
		if err := json.Unmarshal(was[i], &old); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(is[i], &replaced); err != nil {
			t.Errorf("operation %d of the private delta is %s after the copy, want an insert: %v", i, is[i], err)
			continue
		}
		if len(replaced) != len(old) || replaced == old {
			t.Errorf("insert %d of the private delta is %q (%d bytes) after the copy, want other text of %q's %d bytes", i, replaced, len(replaced), old, len(old))
		}
	}
}
