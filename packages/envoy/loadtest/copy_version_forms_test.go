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
	privWhole := storeVersionAsDelta(t, ctx, database.Pool, privArt, 1)
	pubWhole := storeVersionAsDelta(t, ctx, database.Pool, pubArt, 1)
	privBefore := readDeltaForm(t, ctx, database.Pool, privArt, 1)
	pubBefore := readDeltaForm(t, ctx, database.Pool, pubArt, 1)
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

	privAfter := readDeltaForm(t, ctx, database.Pool, privArt, 1)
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
	compareReplicaForm(t, ctx, database.Pool, privAfter, readDeltaForm(t, ctx, database.Pool, privReplica, 1))

	pubAfter := readDeltaForm(t, ctx, database.Pool, pubArt, 1)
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
	compareReplicaForm(t, ctx, database.Pool, pubAfter, readDeltaForm(t, ctx, database.Pool, pubReplica, 1))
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
	storeVersionAsDelta(t, ctx, database.Pool, refArt, 1)
	storeVersionAsDelta(t, ctx, database.Pool, badArt, 1)
	if _, err := database.Pool.Exec(ctx, `
		update artifact_version_forms f set delta = jsonb_set(f.delta, '{0}', '[0, 100000]')
		  from artifact_versions v
		 where f.version_id = v.id and v.artifact_id = $1::uuid and v.number = 1`, badArt); err != nil {
		t.Fatalf("make VBAD's delta copy a range its base does not hold: %v", err)
	}
	if _, err := versions.Text(ctx, database.Pool, badArt, 1); !errors.Is(err, versions.ErrCorruptVersion) {
		t.Fatalf("VBAD's delta version reads with error %v before the copy, want versions.ErrCorruptVersion", err)
	}
	refVersion := readDeltaForm(t, ctx, database.Pool, refArt, 1).versionID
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

// TestTheScrubRecordsEveryVersionOfAPrivateDocumentWhoseLaterVersionIsADelta writes, through the
// server, a spec of a private project edited twice, and stores its second version as the delta
// versions.Encode builds from its third and its first as the delta it builds from its second
// (storeVersionAsDelta), so version 1's delta applies to a delta version. It replaces the text of
// the private version rows (scrubTableTextCols) and then runs rehashPrivateVersionForms, which
// replaces the strings each delta inserts itself, so the scrub of the form rows' TextCols is left
// out. Then the private string is in no version row and no form row; each delta keeps its copies
// and the byte length of each insert, which holds other text; and each version reads through
// versions.Text, which checks each step's length and SHA-256, as other text of its original's byte
// length and lines, at the length and SHA-256 its form row records.
func TestTheScrubRecordsEveryVersionOfAPrivateDocumentWhoseLaterVersionIsADelta(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const marker = "WombatQuillSentinel"
	var spec string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		spec = writeEditedSpec(t, ctx, handler, database.Pool, "VDEEP", "Shared opening line.", marker)
		copyTestPost(t, handler, "/api/v1/artifacts/"+spec+"/edits",
			`{"ops":[{"op":"replace","find":"The newer line holds plain words.","with":"The newest line holds other words."}]}`)
	})
	if t.Failed() {
		t.FailNow()
	}
	newest, err := versions.Text(ctx, database.Pool, spec, 3)
	if err != nil {
		t.Fatalf("read version 3 of the spec, its second edit: %v", err)
	}
	originals := map[int]string{1: storeVersionAsDelta(t, ctx, database.Pool, spec, 1), 3: newest.Text}
	originals[2] = storeVersionAsDelta(t, ctx, database.Pool, spec, 2)
	before := map[int]string{1: readDeltaForm(t, ctx, database.Pool, spec, 1).delta, 2: readDeltaForm(t, ctx, database.Pool, spec, 2).delta}
	if !strings.Contains(before[1], marker) {
		t.Fatalf("version 1's delta %s inserts no %q, so the test checks no private insert", before[1], marker)
	}

	private := []string{"VDEEP"}
	types, err := loadColumnTypes(ctx, database.Pool)
	if err != nil {
		t.Fatalf("loadColumnTypes: %v", err)
	}
	if err := scrubTableTextCols(ctx, database.Pool, "artifact_versions", copyRules["artifact_versions"], types["artifact_versions"], private, 7); err != nil {
		t.Fatalf("scrub the private version rows: %v", err)
	}
	if err := rehashPrivateVersionForms(ctx, database.Pool, private, 7); err != nil {
		t.Fatalf("rehashPrivateVersionForms: %v", err)
	}

	for _, table := range []string{"artifact_version_forms", "artifact_versions"} {
		var held int
		if err := database.Pool.QueryRow(ctx, `select count(*) from `+quoteIdent(table)+` t where strpos(lower(row_to_json(t)::text), $1) > 0`, strings.ToLower(marker)).Scan(&held); err != nil {
			t.Fatalf("read %s after the scrub: %v", table, err)
		}
		if held > 0 {
			t.Errorf("%s: %d rows still hold the private string %q after the scrub", table, held, marker)
		}
	}
	for number := 1; number <= 3; number++ {
		stored, err := versions.Text(ctx, database.Pool, spec, number)
		if err != nil {
			t.Errorf("version %d reads with error %v after the scrub", number, err)
			continue
		}
		original := originals[number]
		if stored.Text == original || len(stored.Text) != len(original) || strings.Count(stored.Text, "\n") != strings.Count(original, "\n") {
			t.Errorf("version %d reads %q after the scrub, want other text of %q's %d bytes in %d lines", number, stored.Text, original, len(original), strings.Count(original, "\n"))
		}
		if number == 3 {
			continue
		}
		form := readDeltaForm(t, ctx, database.Pool, spec, number)
		sum := sha256.Sum256([]byte(stored.Text))
		if form.length != len(stored.Text) || !bytes.Equal(form.sum, sum[:]) {
			t.Errorf("version %d's form row records length %d and SHA-256 %x, want %d and %x, the text it reads", number, form.length, form.sum, len(stored.Text), sum)
		}
		compareScrubbedDelta(t, before[number], form.delta)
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

// readDeltaForm reads the form row of version number of artifactID, which must be a delta row.
func readDeltaForm(t *testing.T, ctx context.Context, pool *store.Pool, artifactID string, number int) copyVersionForm {
	t.Helper()
	var f copyVersionForm
	if err := pool.QueryRow(ctx, `
		select f.version_id::text, f.delta::text, f.delta_base, f.text_sha256, f.text_length
		  from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		 where v.artifact_id = $1::uuid and v.number = $2 and v.markdown is null and f.text_form = 2`, artifactID, number).Scan(&f.versionID, &f.delta, &f.base, &f.sum, &f.length); err != nil {
		t.Fatalf("read the delta form row of version %d of %s: %v", number, artifactID, err)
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
