package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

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
// and no form row; the private version is still a delta on the same row and base, and it and its
// replica read back through versions.Text, which checks a delta's length and SHA-256, at one text
// of the original's bytes and lines, whose length and SHA-256 its form row records. The public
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
	privText := readDeltaVersion(t, ctx, database.Pool, privArt)
	compareCopiedDeltaForm(t, privBefore, privAfter, privText)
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

func TestPrivateCheckDeltaVersionsKeepTheirCopiedBlockIdentity(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const checkID = "quokkadeltacheck"
	const marker = "PrivateCheckDeltaQuokka7159"
	var artifact string
	t.Run("write and edit the verification", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"VCHK","name":"Private check versions"}`)
		copyTestPost(t, handler, "/api/v1/issues", `{"project":"VCHK","title":"A verification history"}`)
		copyTestPost(t, handler, "/api/v1/issues/VCHK-1/artifacts", fmt.Sprintf(
			`{"name":"verification.md","content":":::check{#%s surface=\"cli\" run=\"run %s\" negative_control=\"break %s\"}\nOlder body %s.\n:::\n"}`,
			checkID, marker, marker, marker))
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'VCHK-1' and role = 'verification'`).Scan(&artifact); err != nil {
			t.Fatal(err)
		}
		copyTestPost(t, handler, "/api/v1/artifacts/"+artifact+"/edits",
			fmt.Sprintf(`{"ops":[{"op":"replace","find":%q,"with":%q}]}`, "Older body "+marker+".", "Newer body "+marker+"."))
	})
	if t.Failed() {
		t.FailNow()
	}
	storeVersionAsDelta(t, ctx, database.Pool, artifact, 1)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'VCHK'`); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	var copiedID string
	if err := database.Pool.QueryRow(ctx, `select block_id from document_blocks where artifact_id = $1::uuid and type = 'check'`, artifact).Scan(&copiedID); err != nil {
		t.Fatal(err)
	}
	if copiedID == "" || copiedID == checkID {
		t.Fatalf("the private verification's block identity was not renamed: %q", copiedID)
	}
	for _, id := range []string{artifact, replicaOf(t, ctx, database.Pool, artifact)} {
		for number := 1; number <= 2; number++ {
			stored, err := versions.Text(ctx, database.Pool, id, number)
			if err != nil {
				t.Fatalf("read copied verification %s version %d: %v", id, number, err)
			}
			if strings.Contains(stored.Text, marker) || strings.Contains(stored.Text, checkID) ||
				!strings.Contains(stored.Text, ":::check{#"+copiedID+" ") || !strings.Contains(stored.Text, `surface="cli"`) {
				t.Errorf("verification %s version %d lost its check protocol or kept private text: %q", id, number, stored.Text)
			}
		}
	}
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
// (storeVersionAsDelta), so version 1's delta applies to a delta version. After the private scrub
// the private string is in no version row and no form row, and each version reads through
// versions.Text, which checks each step's length and SHA-256, as other text of its original's byte
// length and lines; each delta keeps its row and base and records the length and SHA-256 of the
// text it reads, and the versions that shared a line before share its made-up text after.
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
	before := map[int]copyVersionForm{1: readDeltaForm(t, ctx, database.Pool, spec, 1), 2: readDeltaForm(t, ctx, database.Pool, spec, 2)}
	if !strings.Contains(before[1].delta, marker) {
		t.Fatalf("version 1's delta %s inserts no %q, so the test checks no private insert", before[1].delta, marker)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'VDEEP'`); err != nil {
		t.Fatal(err)
	}

	if _, _, err := scrubPrivateData(ctx, database, nil, 7, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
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
	copied := map[int]string{}
	for number := 1; number <= 3; number++ {
		stored, err := versions.Text(ctx, database.Pool, spec, number)
		if err != nil {
			t.Errorf("version %d reads with error %v after the scrub", number, err)
			continue
		}
		copied[number] = stored.Text
		original := originals[number]
		if stored.Text == original || len(stored.Text) != len(original) || strings.Count(stored.Text, "\n") != strings.Count(original, "\n") {
			t.Errorf("version %d reads %q after the scrub, want other text of %q's %d bytes in %d lines", number, stored.Text, original, len(original), strings.Count(original, "\n"))
		}
		if number < 3 {
			compareCopiedDeltaForm(t, before[number], readDeltaForm(t, ctx, database.Pool, spec, number), stored.Text)
		}
	}
	sharedLine := func(text string, line int) string { return strings.Split(text, "\n")[line] }
	for _, line := range []int{2, 6} {
		for number := 1; number < 3; number++ {
			if sharedLine(originals[number], line) == sharedLine(originals[3], line) && sharedLine(copied[number], line) != sharedLine(copied[3], line) {
				t.Errorf("line %d, which versions %d and 3 shared, reads %q and %q after the scrub", line, number, sharedLine(copied[number], line), sharedLine(copied[3], line))
			}
		}
	}
}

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

func replicaOf(t *testing.T, ctx context.Context, pool *store.Pool, id string) string {
	t.Helper()
	var replica string
	if err := pool.QueryRow(ctx, `select md5($1 || ':1')::uuid::text`, id).Scan(&replica); err != nil {
		t.Fatalf("name replica 1 of %s: %v", id, err)
	}
	return replica
}

func compareReplicaForm(t *testing.T, ctx context.Context, pool *store.Pool, source, replica copyVersionForm) {
	t.Helper()
	want := replicaOf(t, ctx, pool, source.versionID)
	if replica.versionID != want || replica.delta != source.delta || replica.base != source.base ||
		!bytes.Equal(replica.sum, source.sum) || replica.length != source.length {
		t.Errorf("replica 1's delta form row is %+v, want its source's %+v under version id %s", replica, source, want)
	}
}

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

func compareCopiedDeltaForm(t *testing.T, before, after copyVersionForm, text string) {
	t.Helper()
	sum := sha256.Sum256([]byte(text))
	if after.versionID != before.versionID || after.base != before.base || after.length != len(text) || !bytes.Equal(after.sum, sum[:]) {
		t.Errorf("the private delta row is version %s on base %d recording %d bytes and SHA-256 %x after the copy, want version %s on base %d recording the %d bytes and SHA-256 %x of the text it reads",
			after.versionID, after.base, after.length, after.sum, before.versionID, before.base, len(text), sum)
	}
}

func TestPrivateVersionCopyParsesDirectivesAcrossArbitraryDeltaCuts(t *testing.T) {
	t.Parallel()
	const checkID = "quokkacutcheck"
	const marker = "PrivateCutQuokka7159"
	const source = ":::check{#quokkacutcheck surface=\"api\" run=\"PrivateCutQuokka7159\"}\nPrivateCutQuokka7159.\n:::\n"
	for _, tc := range []struct {
		name string
		cut  int
	}{
		{name: "middle of directive name", cut: len(":::ch")},
		{name: "middle of block id", cut: len(":::check{#quokka")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := context.Background()
			artifact := writeContextDeltaFixture(t, database, "DCUT", source, source,
				[]any{[]int{0, tc.cut}, source[tc.cut:]})
			_, beforeBlocks, err := docs.VersionBlocks(mustReadContextVersion(t, database, artifact, 1))
			if err != nil {
				t.Fatal(err)
			}
			if len(beforeBlocks) != 1 || beforeBlocks[0].ID != checkID || beforeBlocks[0].Type != "check" {
				t.Fatalf("the original full delta version does not contain the real check: %+v", beforeBlocks)
			}
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
				t.Fatalf("copy a source accepted by the full delta reader: %v", err)
			}
			for _, id := range []string{artifact, replicaOf(t, ctx, database.Pool, artifact)} {
				var indexedID string
				if err := database.Pool.QueryRow(ctx, `select block_id from document_blocks where artifact_id = $1::uuid and type = 'check'`, id).Scan(&indexedID); err != nil {
					t.Fatal(err)
				}
				if indexedID == "" || indexedID == checkID {
					t.Errorf("the private check ID was not mapped: %q", indexedID)
				}
				for number := 1; number <= 2; number++ {
					stored := mustReadContextVersion(t, database, id, number)
					_, blocks, err := docs.VersionBlocks(stored)
					if err != nil {
						t.Fatalf("parse copied full version %d after %s: %v", number, tc.name, err)
					}
					if len(blocks) != 1 || blocks[0].Type != "check" || blocks[0].ID != indexedID {
						t.Errorf("copied version %d does not join its real check index after %s: indexed=%q blocks=%+v", number, tc.name, indexedID, blocks)
					}
					if strings.Contains(stored.Text, marker) || strings.Contains(stored.Text, checkID) {
						t.Errorf("copied version %d retains private check prose or identity after %s", number, tc.name)
					}
					if len(stored.Text) != len(source) || strings.Count(stored.Text, "\n") != strings.Count(source, "\n") {
						t.Errorf("copied version %d changed its decoded byte or line counts after %s", number, tc.name)
					}
				}
			}
		})
	}
}

func TestPrivateVersionCopyUsesFullFencedCodeContext(t *testing.T) {
	t.Parallel()
	const marker = "production data loss"
	const opener = "```markdown\n"
	const example = ":::ask{#example urgency=\"high\" answered_by=\"production data loss\"}\nExample.\n:::\n"
	const oldText = opener + example + "```\n\nOutside.\n"
	const newText = opener + "Replacement.\n```\n\nOutside.\n"
	database := storetest.Open(t)
	ctx := context.Background()
	suffix := strings.Index(newText, "```\n\nOutside.")
	artifact := writeContextDeltaFixture(t, database, "DCODE", oldText, newText,
		[]any{[]int{0, len(opener)}, example, []int{suffix, len(newText) - suffix}})
	original := mustReadContextVersion(t, database, artifact, 1)
	_, originalBlocks, err := docs.VersionBlocks(original)
	if err != nil {
		t.Fatal(err)
	}
	if len(originalBlocks) != 0 {
		t.Fatalf("the original code example is not an actual typed block: %+v", originalBlocks)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{artifact, replicaOf(t, ctx, database.Pool, artifact)} {
		for number := 1; number <= 2; number++ {
			stored := mustReadContextVersion(t, database, id, number)
			_, blocks, err := docs.VersionBlocks(stored)
			if err != nil {
				t.Fatalf("read copied full version %d: %v", number, err)
			}
			if len(blocks) != 0 {
				t.Errorf("copied version %d promoted a fenced-code example into real typed blocks: %+v", number, blocks)
			}
			if strings.Contains(stored.Text, marker) {
				t.Errorf("copied version %d preserves private fenced-code prose: %q", number, marker)
			}
			want := newText
			if number == 1 {
				want = oldText
			}
			if len(stored.Text) != len(want) || strings.Count(stored.Text, "\n") != strings.Count(want, "\n") {
				t.Errorf("copied full version %d changed its byte or line counts", number)
			}
		}
	}
}

func TestPrivateVersionCopyKeepsDirectiveAfterCodeFenceDeltaInsert(t *testing.T) {
	t.Parallel()
	const checkID = "quokkafencecheck"
	const marker = "PrivateFenceQuokka7159"
	const prefix = "```text\nLiteral code.\n"
	const tail = "\nOutside.\n"
	const check = ":::check{#quokkafencecheck surface=\"cli\" run=\"PrivateFenceQuokka7159\"}\nPrivateFenceQuokka7159.\n:::\n"
	const inserted = "```\n\n" + check
	const oldText = prefix + inserted + tail
	const newText = prefix + "```\n" + tail
	database := storetest.Open(t)
	ctx := context.Background()
	tailAt := len(newText) - len(tail)
	artifact := writeContextDeltaFixture(t, database, "DFENCE", oldText, newText,
		[]any{[]int{0, len(prefix)}, inserted, []int{tailAt, len(tail)}})
	_, originalBlocks, err := docs.VersionBlocks(mustReadContextVersion(t, database, artifact, 1))
	if err != nil {
		t.Fatal(err)
	}
	if len(originalBlocks) != 1 || originalBlocks[0].Type != "check" || originalBlocks[0].ID != checkID {
		t.Fatalf("the original full delta version lost its check outside code: %+v", originalBlocks)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{artifact, replicaOf(t, ctx, database.Pool, artifact)} {
		historical := mustReadContextVersion(t, database, id, 1)
		_, blocks, err := docs.VersionBlocks(historical)
		if err != nil {
			t.Fatalf("parse the historical check after its inserted closing code fence: %v", err)
		}
		if len(blocks) != 1 || blocks[0].Type != "check" || blocks[0].ID == checkID || blocks[0].ID == "" {
			t.Errorf("the copied historical version lost its private check after the inserted closing code fence: %+v", blocks)
		}
		if strings.Contains(historical.Text, marker) || strings.Contains(historical.Text, checkID) {
			t.Errorf("the copied historical check keeps private content")
		}
		_, latestBlocks, err := docs.VersionBlocks(mustReadContextVersion(t, database, id, 2))
		if err != nil {
			t.Fatal(err)
		}
		if len(latestBlocks) != 0 {
			t.Errorf("the copied latest version invented a historical check: %+v", latestBlocks)
		}
	}
}

func writeContextDeltaFixture(t *testing.T, database *store.Store, project, oldText, newText string, ops []any) string {
	t.Helper()
	ctx := context.Background()
	var artifact string
	t.Run("write source document", func(t *testing.T) {
		writeSmallCopySource(t, database, project, 1)
		body, err := json.Marshal(map[string]string{"name": "context.md", "content": newText})
		if err != nil {
			t.Fatal(err)
		}
		copyTestPost(t, newCopyTestServer(t, database), "/api/v1/issues/"+project+"-1/artifacts", string(body))
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and slug = 'context-md'`, project+"-1").Scan(&artifact); err != nil {
			t.Fatal(err)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set number = 2, markdown = $2 where artifact_id = $1::uuid and number = 1`, artifact, newText); err != nil {
		t.Fatal(err)
	}
	base := mustReadContextVersion(t, database, artifact, 2)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	insert, args, err := versions.Insert(versions.InsertParams{
		Columns:       "artifact_id, number, authors, named",
		Values:        "$1::uuid, 1, '[]'::jsonb, true",
		Args:          []any{artifact},
		Markdown:      oldText,
		SchemaVersion: base.SchemaVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, insert, args...); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(ops)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(oldText))
	if _, err := tx.Exec(ctx, `update artifact_version_forms f
		set text_form = 2, delta_base = 2, delta = $2::jsonb, text_sha256 = $3, text_length = $4
		from artifact_versions v where v.id = f.version_id and v.artifact_id = $1::uuid and v.number = 1`,
		artifact, string(encoded), sum[:], len(oldText)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update artifact_versions set markdown = null, content = null where artifact_id = $1::uuid and number = 1`, artifact); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for number, want := range map[int]string{1: oldText, 2: newText} {
		stored := mustReadContextVersion(t, database, artifact, number)
		if stored.Text != want {
			t.Fatalf("the original full version %d does not reconstruct the intended fixture", number)
		}
		if _, _, err := docs.VersionBlocks(stored); err != nil {
			t.Fatalf("the original full version %d is not valid stored Markdown: %v", number, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, project); err != nil {
		t.Fatal(err)
	}
	return artifact
}

func mustReadContextVersion(t *testing.T, database *store.Store, artifact string, number int) versions.Stored {
	t.Helper()
	stored, err := versions.Text(context.Background(), database.Pool, artifact, number)
	if err != nil {
		t.Fatalf("read full version %d of %s through the real delta reader: %v", number, artifact, err)
	}
	if stored.File {
		t.Fatalf("full version %d of %s became a file", number, artifact)
	}
	return stored
}

// TestPrivateCheckHistoryKeepsItsWordDecisions writes a private Verification check through the
// server and edits it three times: its body from A to B, from B back to A, and then its branches
// alone. A result is recorded at each version with the digest of the check's recorded text there.
// The results read (GET /api/v1/issues/{key}/results) answers check_words_moved true only for the
// result at B. After the copy at multiple 2 it answers the same for the issue and its replica; each
// result's digest is that of its check's copied text at its version, versions 1 and 3 record one
// copied text and version 2 another, and no version or recorded text holds the check's private id
// or words.
func TestPrivateCheckHistoryKeepsItsWordDecisions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const checkID = "quokkahistorycheck"
	const marker = "PrivateHistoryQuokka7159"
	var artifact string
	t.Run("write and edit the verification", func(t *testing.T) {
		writeSmallCopySource(t, database, "VHIS", 1)
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/issues/VHIS-1/artifacts", fmt.Sprintf(
			`{"name":"verification.md","content":":::check{#%s surface=\"cli\" run=\"run %s\" branches=\"legion/VHIS-1-p1\"}\nAlpha body %s.\n:::\n"}`, checkID, marker, marker))
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'VHIS-1' and role = 'verification'`).Scan(&artifact); err != nil {
			t.Fatal(err)
		}
		for _, edit := range [][2]string{{"Alpha body", "Beta body"}, {"Beta body", "Alpha body"}} {
			copyTestPost(t, handler, "/api/v1/artifacts/"+artifact+"/edits", fmt.Sprintf(`{"ops":[{"op":"replace","find":%q,"with":%q}]}`, edit[0], edit[1]))
		}
		replaceCopyTestDocument(t, handler, "VHIS-1", artifact, "verification.md", func(markdown string) string {
			return strings.Replace(markdown, "legion/VHIS-1-p1", "legion/VHIS-1-p2", 1)
		})
	})
	if t.Failed() {
		t.FailNow()
	}
	for version := 1; version <= 4; version++ {
		recorded, err := refs.RecordedBlockTextAt(ctx, database.Pool, artifact, checkID, version)
		if err != nil || recorded == "" {
			t.Fatalf("version %d records no text of the check (%v), so no result can be stamped with it", version, err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
			values ('VHIS-1', 'VHIS-1', $1::uuid, $2, $3, $4, 'tester', $5, 'pass', '{"kind":"user","id":"alice"}', '', '')`,
			artifact, checkID, version, refs.BlockTextSum(recorded), fmt.Sprintf("%040d", version)); err != nil {
			t.Fatal(err)
		}
	}
	decisions := func(project, key string) map[int]bool {
		t.Helper()
		var owner string
		if err := database.Pool.QueryRow(ctx, `select owner from projects where key = $1`, project).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		var read struct {
			Checks []struct {
				Results []struct {
					CheckVersion    int   `json:"check_version"`
					CheckWordsMoved *bool `json:"check_words_moved"`
				} `json:"results"`
			} `json:"checks"`
		}
		copyProtocolRead(t, newCopyTestServer(t, database), "/api/v1/issues/"+key+"/results", owner, &read)
		if len(read.Checks) != 1 {
			t.Fatalf("%s's results read answers %d checks, want its one", key, len(read.Checks))
		}
		moved := map[int]bool{}
		for _, result := range read.Checks[0].Results {
			if result.CheckWordsMoved == nil {
				t.Fatalf("%s's result at version %d answers no check_words_moved", key, result.CheckVersion)
			}
			moved[result.CheckVersion] = *result.CheckWordsMoved
		}
		return moved
	}
	before := decisions("VHIS", "VHIS-1")
	if want := map[int]bool{1: false, 2: true, 3: false, 4: false}; !maps.Equal(before, want) {
		t.Fatalf("the source's results read answers check_words_moved %v, want %v, so the fixture holds no branches-only edit beside a moved body", before, want)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'VHIS'`); err != nil {
		t.Fatal(err)
	}
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	project := record.PrivateProjects[0]
	for replica := range 2 {
		key := replicaKey(t, project+"-1", 1, replica)
		if got := decisions(project, key); !maps.Equal(got, before) {
			t.Errorf("%s's results read answers check_words_moved %v after the copy, want the source's %v", key, got, before)
		}
	}
	for _, id := range []string{artifact, replicaOf(t, ctx, database.Pool, artifact)} {
		var copiedID string
		if err := database.Pool.QueryRow(ctx, `select block_id from document_blocks where artifact_id = $1::uuid and type = 'check'`, id).Scan(&copiedID); err != nil {
			t.Fatal(err)
		}
		recorded := map[int]string{}
		for version := 1; version <= 4; version++ {
			stored := mustReadContextVersion(t, database, id, version)
			if recorded[version], err = refs.RecordedBlockTextAt(ctx, database.Pool, id, copiedID, version); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{stored.Text, recorded[version]} {
				if strings.Contains(text, marker) || strings.Contains(text, checkID) || strings.Contains(text, "VHIS") {
					t.Errorf("version %d of %s keeps the check's private id or words: %q", version, id, text)
				}
			}
		}
		if recorded[1] == "" || recorded[1] != recorded[3] || recorded[2] == recorded[1] || recorded[4] == recorded[3] {
			t.Errorf("%s records copied check texts %v, want versions 1 and 3 alike, version 2 and 4 other", id, recorded)
		}
		rows, err := database.Pool.Query(ctx, `select check_block_id, check_version, check_sha256 from check_results where check_artifact_id = $1::uuid`, id)
		if err != nil {
			t.Fatal(err)
		}
		var block, digest string
		var version, results int
		for rows.Next() {
			if err := rows.Scan(&block, &version, &digest); err != nil {
				t.Fatal(err)
			}
			results++
			if block != copiedID || digest != refs.BlockTextSum(recorded[version]) {
				t.Errorf("%s's result at version %d names check %q with digest %s, want %q with the digest of its copied text", id, version, block, digest, copiedID)
			}
		}
		if err := rows.Err(); err != nil || results != 4 {
			t.Fatalf("%s holds %d results (%v), want 4", id, results, err)
		}
	}
}

// TestPrivateVersionCopyLeavesItsOriginalsForARetry gives a private project a spec whose first
// version is a delta and a document whose one stored version the stored-version reader refuses.
// The copy refuses, naming that version, and leaves the spec's versions and delta as written. Once
// the refused version is fixed, the same copy runs again from the originals and writes the spec's
// versions without its private words, at their original lengths, its first still a delta on its
// base that records the text it reads.
func TestPrivateVersionCopyLeavesItsOriginalsForARetry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const marker = "QuokkaRetrySentinel"
	var spec, notes string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		spec = writeEditedSpec(t, ctx, handler, database.Pool, "VRET", "Shared opening line.", marker)
		copyTestPost(t, handler, "/api/v1/issues/VRET-1/artifacts", `{"name":"notes.md","content":"Notes.\n"}`)
		if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'VRET-1' and slug = 'notes-md'`).Scan(&notes); err != nil {
			t.Fatal(err)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	originals := map[int]string{1: storeVersionAsDelta(t, ctx, database.Pool, spec, 1), 2: mustReadContextVersion(t, database, spec, 2).Text}
	before := readDeltaForm(t, ctx, database.Pool, spec, 1)
	const refused = ":::check{#quokkaretry}\nUnclosed " + marker + ".\n"
	if _, err := pmdoc.VersionSource(refused); err == nil {
		t.Fatalf("the stored-version reader reads %q, so the copy has no version to refuse", refused)
	}
	for _, statement := range []string{
		`update artifact_versions set markdown = '` + refused + `' where artifact_id = '` + notes + `'::uuid and number = 1`,
		`update projects set visibility = 'private' where key = 'VRET'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	opts := copyOptions{CopyID: "version-retry", Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "version 1 of document "+notes) {
		t.Fatalf("copy of a refused private version = %v, want a refusal naming version 1 of document %s", err, notes)
	}
	for number, want := range originals {
		if got := mustReadContextVersion(t, database, spec, number).Text; got != want {
			t.Errorf("version %d of the spec reads %q after the refused copy, want its original %q", number, got, want)
		}
	}
	if after := readDeltaForm(t, ctx, database.Pool, spec, 1); after.delta != before.delta || !bytes.Equal(after.sum, before.sum) || after.length != before.length {
		t.Errorf("the refused copy rewrote the spec's delta: %+v, want %+v", after, before)
	}
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = 'Fixed notes.\n' where artifact_id = $1::uuid and number = 1`, notes); err != nil {
		t.Fatal(err)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatalf("the copy run again: %v", err)
	}
	for number, original := range originals {
		copied := mustReadContextVersion(t, database, spec, number).Text
		if strings.Contains(copied, marker) || len(copied) != len(original) || strings.Count(copied, "\n") != strings.Count(original, "\n") {
			t.Errorf("version %d of the spec reads %q after the retry, want made-up text of %q's bytes and lines", number, copied, original)
		}
		if number == 1 {
			compareCopiedDeltaForm(t, before, readDeltaForm(t, ctx, database.Pool, spec, 1), copied)
		}
	}
}

// TestPublicVersionCopyRenamesAPrivateKeySplitByADeltaCut gives a public document a first version
// stored as a delta whose copy from its base ends inside a private project's key, so neither the
// delta's insert nor any single stored string holds the key whole. After the copy at multiple 2
// both of its versions read with the private key renamed as the copy renames it and every other
// byte as written.
func TestPublicVersionCopyRenamesAPrivateKeySplitByADeltaCut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const oldText = "Before PRIVK board after.\n"
	const newText = "Before PRIVK board later.\n"
	cut := strings.Index(oldText, "PRIVK") + len("PRI")
	artifact := writeContextDeltaFixture(t, database, "PUBK", oldText, newText, []any{[]int{0, cut}, oldText[cut:]})
	writeSmallCopySource(t, database, "PRIVK", 1)
	for _, statement := range []string{`update projects set visibility = 'public' where key = 'PUBK'`, `update projects set visibility = 'private' where key = 'PRIVK'`} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if len(record.PrivateProjects) != 1 || record.PrivateProjects[0] == "PRIVK" {
		t.Fatalf("the copy names the private projects %v, want PRIVK's new key", record.PrivateProjects)
	}
	for number, original := range map[int]string{1: oldText, 2: newText} {
		if got, want := mustReadContextVersion(t, database, artifact, number).Text, strings.ReplaceAll(original, "PRIVK", record.PrivateProjects[0]); got != want {
			t.Errorf("version %d of the public document reads %q after the copy, want %q", number, got, want)
		}
	}
}

func replaceCopyTestDocument(t *testing.T, handler http.Handler, issue, artifact, name string, edit func(string) string) {
	t.Helper()
	var current struct {
		Markdown string `json:"markdown"`
		Token    string `json:"token"`
	}
	if err := json.Unmarshal(copyTestRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact+"/text", ""), &current); err != nil {
		t.Fatalf("decode the text read of %s: %v", artifact, err)
	}
	next := edit(current.Markdown)
	if next == current.Markdown || current.Token == "" {
		t.Fatalf("the upload of %s changes nothing of %q, or its read answered no precondition token", name, current.Markdown)
	}
	body, err := json.Marshal(map[string]any{"name": name, "content": next, "precondition": map[string]string{"document": current.Token}})
	if err != nil {
		t.Fatal(err)
	}
	copyTestPost(t, handler, "/api/v1/issues/"+issue+"/artifacts", string(body))
}

func postCopyTestDocument(t *testing.T, handler http.Handler, issue, name, content string) string {
	t.Helper()
	body, err := json.Marshal(map[string]string{"name": name, "content": content})
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(copyTestPost(t, handler, "/api/v1/issues/"+issue+"/artifacts", string(body)), &created); err != nil || created.Artifact.ID == "" {
		t.Fatalf("read the document the upload of %s to %s made: %q (%v)", name, issue, created.Artifact.ID, err)
	}
	return created.Artifact.ID
}

func setCopyTestVersion(t *testing.T, ctx context.Context, database *store.Store, artifact string, number int, markdown string) {
	t.Helper()
	tag, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $3 where artifact_id = $1::uuid and number = $2 and markdown is not null`, artifact, number, markdown)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store version %d of %s as an older build wrote it: %d rows (%v)", number, artifact, tag.RowsAffected(), err)
	}
	if got := mustReadContextVersion(t, database, artifact, number).Text; got != markdown {
		t.Fatalf("version %d of %s reads %q, not the %q stored", number, artifact, got, markdown)
	}
}

type copyRefHead struct {
	repo, branch string
	number       int
}

func readCopyRefHeads(t *testing.T, ctx context.Context, q store.Queryer, issue string) []copyRefHead {
	t.Helper()
	rows, err := q.Query(ctx, `select repo, number, case when pull_request_head_in_repo(repo, number) then head_ref else '' end
		from pull_request_heads where issue_key = $1 and state = 'open' order by lower(repo), number`, issue)
	if err != nil {
		t.Fatalf("read the open heads of %s: %v", issue, err)
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (copyRefHead, error) {
		var head copyRefHead
		err := row.Scan(&head.repo, &head.number, &head.branch)
		return head, err
	})
	if err != nil {
		t.Fatalf("read the open heads of %s: %v", issue, err)
	}
	return heads
}

func pairCopyReplicaHeads(copied, replicas []copyRefHead) []copyRefHead {
	byRepo := map[string][]copyRefHead{}
	for _, head := range replicas {
		repo := strings.ToLower(head.repo)
		byRepo[repo] = append(byRepo[repo], head)
	}
	paired := make([]copyRefHead, 0, len(copied))
	for _, head := range copied {
		repo := strings.ToLower(head.repo)
		if len(byRepo[repo]) == 0 {
			return paired
		}
		paired, byRepo[repo] = append(paired, byRepo[repo][0]), byRepo[repo][1:]
	}
	return paired
}

func readCopyStoredTree(t *testing.T, database *store.Store, artifact string, number int) *pmdoc.Node {
	t.Helper()
	tree, err := docs.ReadStoredVersion(mustReadContextVersion(t, database, artifact, number))
	if err != nil {
		t.Fatalf("read version %d of %s through the stored-version reader: %v", number, artifact, err)
	}
	return tree
}

func readCopyChecks(t *testing.T, database *store.Store, artifact string, number int) []checkapply.Check {
	t.Helper()
	var checks []checkapply.Check
	seen := map[string]bool{}
	pmdoc.Walk(readCopyStoredTree(t, database, artifact, number), func(node *pmdoc.Node) bool {
		if node.Type != "check" || seen[node.ID()] {
			return true
		}
		seen[node.ID()] = true
		block := docs.CheckBlockOf(node)
		checks = append(checks, checkapply.Check{ID: block.BlockID, When: block.When, CIRepo: block.CIRepo, Branches: block.Branches})
		return true
	})
	return checks
}

func readCopyPullRequests(t *testing.T, database *store.Store, artifact string, number int) []string {
	t.Helper()
	var pulls []string
	pmdoc.Walk(readCopyStoredTree(t, database, artifact, number), func(node *pmdoc.Node) bool {
		if node.Type == "plan_task" {
			pull, _ := node.Attrs.Block["pull_request"].(string)
			pulls = append(pulls, pull)
		}
		return true
	})
	return pulls
}

func copyApplicability(checks []checkapply.Check, heads []copyRefHead) string {
	doc := checkapply.DocOf(checks)
	place := make(map[string]int, len(checks))
	for index, check := range checks {
		place[check.ID] = index
	}
	applies := make([][]int, len(heads))
	for index, head := range heads {
		applies[index] = []int{}
		for _, id := range checkapply.ChecksForPR(doc, head.repo, head.branch) {
			applies[index] = append(applies[index], place[id])
		}
	}
	return fmt.Sprint(applies)
}

var copyReferenceAttributes = map[string]bool{pmdoc.BlockIDAttr: true, "ci_repo": true, "branches": true, "pull_request": true}

func compareCopyReferenceWidths(t *testing.T, name, source, copied string) {
	t.Helper()
	before, err := pmdoc.VersionSourceSpans(source)
	if err != nil {
		t.Fatalf("%s does not read: %v", name, err)
	}
	after, err := pmdoc.VersionSourceSpans(copied)
	if err != nil {
		t.Errorf("%s does not read once copied: %v", name, err)
		return
	}
	if len(after.Typed) != len(before.Typed) || len(after.Text) != len(before.Text) {
		t.Errorf("%s reads %d typed blocks and %d text spans once copied, where it read %d and %d", name, len(after.Typed), len(after.Text), len(before.Typed), len(before.Text))
		return
	}
	growth := 0
	for index, opener := range before.Typed {
		values := after.Typed[index].Values
		if len(values) != len(opener.Values) {
			t.Errorf("%s writes %d values in the opener of block %d once copied, where it wrote %d", name, len(values), index, len(opener.Values))
			return
		}
		for place, value := range opener.Values {
			got := values[place]
			change := (got.To - got.From) - (value.To - value.From)
			switch {
			case got.Name != value.Name:
				t.Errorf("%s writes %s in the opener of block %d once copied, where it wrote %s", name, got.Name, index, value.Name)
			case copyReferenceAttributes[value.Name]:
				growth += change
			case change != 0:
				t.Errorf("%s's %s of block %d is %d bytes once copied, where it was %d: only an identity or a reference changes its width", name, value.Name, index, got.To-got.From, value.To-value.From)
			}
		}
	}
	for index, span := range before.Text {
		if got := after.Text[index]; got.To-got.From != span.To-span.From {
			t.Errorf("%s's text line %d is %d bytes once copied, where it was %d", name, index, got.To-got.From, span.To-span.From)
		}
	}
	if len(copied)-len(source) != growth {
		t.Errorf("%s is %d bytes once copied, where it was %d and its identities and references add %d", name, len(copied), len(source), growth)
	}
}

const (
	copyRefPrivateChecks = ":::check{#whole surface=\"cli\" run=\"go test ./whole\"}\nWhole quokka check.\n:::\n\n" +
		":::check{#scoped surface=\"cli\" run=\"go test ./scoped\" ci_repo=\"Acme/QuokkaPriv.git\"}\nScoped quokka check.\n:::\n\n" +
		":::check{#parted surface=\"cli\" run=\"go test ./parted\" branches=\"legion/PREF-1-p1 Acme/QuokkaPriv:quokkacase/topic\"}\nParted quokka check.\n:::\n\n" +
		":::check{#lowered surface=\"cli\" run=\"go test ./lowered\" branches=\"quokkacase/topic PREF-1\"}\nLowered quokka check.\n:::\n\n" +
		":::check{#shared surface=\"cli\" run=\"go test ./shared\" ci_repo=\"shared-org/app\"}\nShared quokka check.\n:::\n\n" +
		":::check{#ghosted surface=\"cli\" run=\"go test ./ghosted\" ci_repo=\"Ghost-Org/QuokkaGhost\" branches=\"quokkaghost/only\"}\nGhosted quokka check.\n:::\n"
	copyRefInvalidChecks = "\n:::check{#broken surface=\"cli\" run=\"go test ./broken\" ci_repo=\"acme/..\"}\nBroken quokka scope.\n:::\n\n" +
		":::check{#locked surface=\"cli\" run=\"go test ./locked\" branches=\"quokkalock.lock\"}\nLocked quokka branch.\n:::\n\n" +
		":::check{#dotgit surface=\"cli\" run=\"go test ./dotgit\" branches=\"Acme/QuokkaPriv.git:quokkacase/topic\"}\nDotted quokka qualifier.\n:::\n"
	copyRefTasks = ":::plan_task{#taskheld pull_request=\"Acme/QuokkaPriv#1\"}\nShip the held quokka task.\n:::\n\n" +
		":::plan_task{#taskmissing pull_request=\"Ghost-Org/QuokkaGhost#3\"}\nShip the missing quokka task.\n:::\n\n" +
		":::plan_task{#taskprose pull_request=\"the quokka pull request\"}\nShip the prose quokka task.\n:::\n"
	copyRefPublicChecks = ":::check{#pubwhole surface=\"cli\" run=\"go test ./pubwhole\"}\nWhole public check.\n:::\n\n" +
		":::check{#pubpart surface=\"cli\" run=\"go test ./pubpart\" branches=\"legion/PUBR-1-p1 topic/public PUBR-1\"}\nParted public check.\n:::\n"
	copyRefRefused = ":::check{#quokkaretry}\nUnclosed quokka notes.\n"
)

// TestPrivateCheckReferencesKeepTheirApplicabilityInTheCopy writes, through the server, a private
// project's Verification document whose checks name repositories and branches in each way
// checkapply reads them: no scope; a ci_repo in another case with .git; unqualified and qualified
// branches, whose case alone a branches-only second version changes; an issue key as a branch; a
// repository a public issue also owns; and a repository only the private documents name. A ci_repo
// that names no repository, a branch Git refuses and a qualifier ending in .git are written into
// both stored versions, as an older build stored them. A private document of plan tasks names a
// pull request the store holds, one it does not, and prose; a public project's document names its
// heads' branches and its issue's key. The store holds the open heads of both issues, one a fork's
// by its claim, and the texts of three private heads. A person approved the private document's
// first version, so the server reads its checks there and not in the newest. Before the copy at
// multiple 2 and, after it and the head seed, on the copy's heads and its replica's, the test reads
// the checks checkapply.DocOf(...).ChecksForPR applies to each head, taking a head's branch as the
// before_merge readers do (pull_request_head_in_repo). Each copied version and replica applies at
// each corresponding head the checks its source applied there. The repository only the private
// documents name has one valid image in every version, replica and plan task, which no row holds,
// so its pull request stays missing, while the held one keeps its target; a value no consumer reads
// stays unreadable and present; each private text keeps its head's refs; no private repository,
// branch or word survives; and each copied version differs from its source by exactly what its
// identities and references add. It runs once, and resumed after a refused private version stopped
// the copy.
func TestPrivateCheckReferencesKeepTheirApplicabilityInTheCopy(t *testing.T) {
	t.Parallel()
	for _, resumed := range []bool{false, true} {
		name := "one run"
		if resumed {
			name = "resumed after a refused version"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkCopyReferenceApplicability(t, resumed)
		})
	}
}

func checkCopyReferenceApplicability(t *testing.T, resumed bool) {
	database := storetest.Open(t)
	ctx := context.Background()
	var verification, tasks, public, notes string
	t.Run("write", func(t *testing.T) {
		writeSmallCopySource(t, database, "PREF", 1)
		writeSmallCopySource(t, database, "PUBR", 1)
		handler := newCopyTestServer(t, database)
		verification = postCopyTestDocument(t, handler, "PREF-1", "verification.md", copyRefPrivateChecks)
		replaceCopyTestDocument(t, handler, "PREF-1", verification, "verification.md", func(markdown string) string {
			return strings.Replace(markdown, "Acme/QuokkaPriv:quokkacase/topic", "Acme/QuokkaPriv:Quokkacase/Topic", 1)
		})
		tasks = postCopyTestDocument(t, handler, "PREF-1", "tasks.md", "# Tasks\n\nShip it.\n")
		public = postCopyTestDocument(t, handler, "PUBR-1", "verification.md", copyRefPublicChecks)
		if resumed {
			notes = postCopyTestDocument(t, handler, "PREF-1", "notes.md", "Notes.\n")
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	for number := 1; number <= 2; number++ {
		setCopyTestVersion(t, ctx, database, verification, number, mustReadContextVersion(t, database, verification, number).Text+copyRefInvalidChecks)
	}
	setCopyTestVersion(t, ctx, database, tasks, 1, copyRefTasks)
	if resumed {
		setCopyTestVersion(t, ctx, database, notes, 1, copyRefRefused)
		if _, err := pmdoc.VersionSource(copyRefRefused); err == nil {
			t.Fatalf("the stored-version reader reads %q, so the copy has no version to refuse", copyRefRefused)
		}
	}
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, title, url)
			select h.repo, h.number, md5(h.repo || h.number::text) || 'abcdef01', h.ref, h.base, 'open', h.issue,
				h.issue || ': change ' || h.number::text, 'https://github.com/' || h.repo || '/pull/' || h.number::text
			from (values
				('acme/quokkapriv', 1, 'legion/PREF-1-p1', 'quokkabase/release', 'PREF-1'),
				('acme/quokkapriv', 2, 'Quokkacase/Topic', 'main', 'PREF-1'),
				('acme/quokkapriv', 3, 'quokkacase/topic', 'main', 'PREF-1'),
				('Acme/QuokkaPriv', 4, 'legion/PREF-1', 'main', 'PREF-1'),
				('shared-org/app', 5, 'legion/PREF-1-p1', 'main', 'PREF-1'),
				('acme/quokkapriv', 6, 'quokkaghost/only', 'main', 'PREF-1'),
				('acme/quokkapriv', 7, 'quokkacase/topic', 'main', 'PREF-1'),
				('shared-org/app', 8, 'quokkashared/plain', 'main', 'PREF-1'),
				('acme/quokkapriv', 9, 'PREF-1', 'main', 'PREF-1'),
				('shared-org/app', 10, 'legion/PUBR-1-p1', 'main', 'PUBR-1'),
				('shared-org/app', 11, 'topic/public', 'main', 'PUBR-1'),
				('shared-org/app', 12, 'legion/PUBR-1', 'main', 'PUBR-1'),
				('shared-org/app', 13, 'PUBR-1', 'main', 'PUBR-1')
			) as h (repo, number, ref, base, issue)`,
		`insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo)
			select repo, number, head_sha, '', false from pull_request_heads where repo = 'acme/quokkapriv' and number = 7`,
		`insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body)
			select repo, number, head_sha, head_ref, repo, base_ref, title, 'The quokka change.' from pull_request_heads
			where repo = 'acme/quokkapriv' and number in (1, 2, 3)`,
		`insert into artifact_reviews (artifact_id, version, state, kind, actor)
			values ('` + verification + `', 1, 'approved', 'person', '{"kind":"user","id":"alice"}')`,
		`update projects set visibility = 'private' where key = 'PREF'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	sourceText := map[int]string{}
	sourceChecks := map[int][]checkapply.Check{}
	for number := 1; number <= 2; number++ {
		sourceText[number] = mustReadContextVersion(t, database, verification, number).Text
		sourceChecks[number] = readCopyChecks(t, database, verification, number)
	}
	sourceTasks := mustReadContextVersion(t, database, tasks, 1).Text
	sourceHeads := readCopyRefHeads(t, ctx, database.Pool, "PREF-1")
	publicChecks := readCopyChecks(t, database, public, 1)
	publicHeads := readCopyRefHeads(t, ctx, database.Pool, "PUBR-1")
	for number, want := range map[int]string{
		1: "[[2 6] [0 1 6] [2 3 6] [0 1 6] [0 1 6] [0 1 6] [3 6] [2 6] [0 4 6]]",
		2: "[[2 6] [2 6] [3 6] [0 1 6] [0 1 6] [0 1 6] [3 6] [2 6] [0 4 6]]",
	} {
		if got := copyApplicability(sourceChecks[number], sourceHeads); got != want {
			t.Fatalf("version %d of the source applies %s at its heads %v, want %s, so the fixture is not the one the test reads", number, got, sourceHeads, want)
		}
	}
	if got, want := copyApplicability(publicChecks, publicHeads), "[[1] [1] [0] [1]]"; got != want {
		t.Fatalf("the public document applies %s at its heads %v, want %s, so the fixture is not the one the test reads", got, publicHeads, want)
	}
	if got, want := fmt.Sprint(readCopyPullRequests(t, database, tasks, 1)), "[Acme/QuokkaPriv#1 Ghost-Org/QuokkaGhost#3 the quokka pull request]"; got != want {
		t.Fatalf("the source's plan tasks name the pull requests %s, want %s", got, want)
	}

	opts := copyOptions{CopyID: "typed-references", Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	if resumed {
		if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "version 1 of document "+notes) {
			t.Fatalf("copy of a refused private version = %v, want a refusal naming version 1 of document %s", err, notes)
		}
		setCopyTestVersion(t, ctx, database, notes, 1, "Fixed notes.\n")
	}
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.PrivateProjects) != 1 || record.PrivateProjects[0] == "PREF" {
		t.Fatalf("the copy names the private projects %v, want PREF's new key", record.PrivateProjects)
	}
	key := record.PrivateProjects[0] + "-1"
	sample, err := githubfake.DefaultSample()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := seedPullRequestHeads(ctx, tx, record.projectSpans(), 2, sample); err != nil {
		t.Fatalf("seed the replicas' heads: %v", err)
	}

	for _, arm := range []struct {
		name, artifact, issue string
		source                map[int][]checkapply.Check
		heads                 []copyRefHead
	}{
		{"private", verification, key, sourceChecks, sourceHeads},
		{"public", public, "PUBR-1", map[int][]checkapply.Check{1: publicChecks}, publicHeads},
	} {
		byNumber := map[int]copyRefHead{}
		for _, head := range readCopyRefHeads(t, ctx, tx, arm.issue) {
			byNumber[head.number] = head
		}
		copied := make([]copyRefHead, 0, len(arm.heads))
		for _, head := range arm.heads {
			if held, ok := byNumber[head.number]; ok {
				copied = append(copied, held)
			}
		}
		replicas := pairCopyReplicaHeads(copied, readCopyRefHeads(t, ctx, tx, replicaKey(t, arm.issue, 1, 1)))
		for number, checks := range arm.source {
			want := copyApplicability(checks, arm.heads)
			for _, side := range []struct {
				name, artifact string
				heads          []copyRefHead
			}{
				{"the copy", arm.artifact, copied},
				{"its replica", replicaOf(t, ctx, database.Pool, arm.artifact), replicas},
			} {
				read := readCopyChecks(t, database, side.artifact, number)
				if len(read) != len(checks) || len(side.heads) != len(arm.heads) {
					t.Errorf("version %d of the %s document holds %d checks and %d heads in %s, want %d and %d", number, arm.name, len(read), len(side.heads), side.name, len(checks), len(arm.heads))
					continue
				}
				if got := copyApplicability(read, side.heads); got != want {
					t.Errorf("version %d of the %s document applies %s at the heads %v of %s, want %s, as its source does at %v", number, arm.name, got, side.heads, side.name, want, arm.heads)
				}
			}
		}
	}

	ghost := ""
	for _, artifact := range []string{verification, replicaOf(t, ctx, database.Pool, verification)} {
		for number := 1; number <= 2; number++ {
			checks := readCopyChecks(t, database, artifact, number)
			if len(checks) != len(sourceChecks[number]) {
				continue
			}
			scope, valid := checkapply.RepoScope(checks[5].CIRepo)
			if ghost == "" {
				ghost = scope
			}
			if !valid || scope == "" || scope != ghost {
				t.Errorf("version %d of %s scopes the check of the repository only private documents name to %q (valid %v), want one valid image, %q, in every version and replica", number, artifact, scope, valid, ghost)
			}
			if scope, valid := checkapply.RepoScope(checks[6].CIRepo); valid || scope == "" {
				t.Errorf("version %d of %s scopes the check whose ci_repo named no repository to %q (valid %v), want a value that still names none", number, artifact, scope, valid)
			}
			for _, place := range []int{7, 8} {
				if len(checks[place].Branches) == 0 || len(docs.CheckBranchScope(checks[place].Branches)) != 0 {
					t.Errorf("version %d of %s gives check %d the branches %q, want present entries that name no branch, as its source's did", number, artifact, place, checks[place].Branches)
				}
			}
		}
	}
	var holders int
	if err := tx.QueryRow(ctx, `select (select count(*) from pull_request_heads where lower(repo) = $1) + (select count(*) from issues where lower(repo) = $1)`, ghost).Scan(&holders); err != nil {
		t.Fatal(err)
	}
	if ghost == "" || ghost == "ghost-org/quokkaghost" || holders != 0 {
		t.Errorf("the repository only private documents name reads %q once copied, which %d rows hold: want a made-up repository no row holds", ghost, holders)
	}

	copiedTasks := readCopyPullRequests(t, database, tasks, 1)
	if replicaTasks := readCopyPullRequests(t, database, replicaOf(t, ctx, database.Pool, tasks), 1); fmt.Sprint(replicaTasks) != fmt.Sprint(copiedTasks) {
		t.Errorf("the replica's plan tasks name the pull requests %q, want the copy's %q", replicaTasks, copiedTasks)
	}
	if len(copiedTasks) != 3 {
		t.Fatalf("the copy's plan tasks name the pull requests %q, want three", copiedTasks)
	}
	var heldRepo string
	if err := tx.QueryRow(ctx, `select lower(repo) from pull_request_heads where issue_key = $1 and number = 1`, key).Scan(&heldRepo); err != nil {
		t.Fatal(err)
	}
	if repo, number, ok := refs.ParseExternalRef(copiedTasks[0]); !ok || repo != heldRepo || number != "1" {
		t.Errorf("the task whose pull request the store holds names %q once copied, want %s#1, the copied pull request", copiedTasks[0], heldRepo)
	}
	if repo, number, ok := refs.ParseExternalRef(copiedTasks[1]); !ok || repo != ghost || number != "3" {
		t.Errorf("the task whose pull request the store does not hold names %q once copied, want %s#3, still missing", copiedTasks[1], ghost)
	}
	if _, _, ok := refs.ParseExternalRef(copiedTasks[2]); ok {
		t.Errorf("the task whose pull_request was prose names the pull request %q once copied, want prose", copiedTasks[2])
	}

	rows, err := tx.Query(ctx, `select h.number, h.head_ref = x.head_ref and h.base_ref = x.base_ref
		from pull_request_heads h join pull_request_texts x on x.repo = h.repo and x.number = h.number
		where h.issue_key = $1 order by h.number`, key)
	if err != nil {
		t.Fatal(err)
	}
	joined := 0
	var number int
	var same bool
	if _, err := pgx.ForEachRow(rows, []any{&number, &same}, func() error {
		joined++
		if !same {
			t.Errorf("the text of copied pull request #%d names other refs than its head", number)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if joined != 3 {
		t.Errorf("%d copied private heads join their texts, want 3", joined)
	}

	for _, table := range []string{"artifact_versions", "artifact_version_forms", "document_block_texts", "pull_request_heads", "pull_request_texts", "merge_bot_pull_request_claims"} {
		var held int
		if err := tx.QueryRow(ctx, `select count(*) from `+quoteIdent(table)+` t
			where strpos(lower(row_to_json(t)::text), 'quokka') > 0 or strpos(row_to_json(t)::text, 'PREF-') > 0`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != 0 {
			t.Errorf("%d rows of %s keep a private repository, branch, word or key once copied", held, table)
		}
	}

	for number := 1; number <= 2; number++ {
		compareCopyReferenceWidths(t, fmt.Sprintf("version %d of the private verification", number), sourceText[number], mustReadContextVersion(t, database, verification, number).Text)
	}
	compareCopyReferenceWidths(t, "the private plan tasks", sourceTasks, mustReadContextVersion(t, database, tasks, 1).Text)
}

func TestUnreadableDeltaSearchClearsPrivateWordsAndCountsBothCauses(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const marker = "QuokkaUnreadableSearchSentinel"
	type source struct {
		artifact, project, cause, search string
		private                         bool
	}
	var sources []source
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for _, fixture := range []struct {
			project, cause string
			private        bool
		}{
			{"VDPC", "XX001", true},
			{"VDPE", "22021", true},
			{"VDUC", "XX001", false},
			{"VDUE", "22021", false},
			{"VDRD", "", true},
		} {
			artifact := writeEditedSpec(t, ctx, handler, database.Pool, fixture.project, "é Shared opening line.", marker)
			storeVersionAsDelta(t, ctx, database.Pool, artifact, 1)
			var search string
			if err := database.Pool.QueryRow(ctx, `select search::text from artifact_versions where artifact_id = $1::uuid and number = 1`, artifact).Scan(&search); err != nil {
				t.Fatal(err)
			}
			var planted bool
			if err := database.Pool.QueryRow(ctx, `select search @@ plainto_tsquery('english', $2) from artifact_versions where artifact_id = $1::uuid and number = 1`, artifact, marker).Scan(&planted); err != nil || !planted {
				t.Fatalf("artifact_versions.search for document %s has no planted word: %v", artifact, err)
			}
			if fixture.cause != "" {
				makeCopyDeltaUnreadable(t, database, artifact, fixture.cause)
			}
			if _, err := database.Pool.Exec(ctx, `insert into search_text_versions
				(kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
				select 'issue', i.key, i.key, i.project_key, 0, 1000001, now(), i.title, 'row', $1::uuid, 1,
					search_vector('', $2) from issues i where i.key = $3`,
				artifact, marker, fixture.project+"-1"); err != nil {
				t.Fatal(err)
			}
			if fixture.private {
				if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = $1`, fixture.project); err != nil {
					t.Fatal(err)
				}
			}
			sources = append(sources, source{artifact, fixture.project, fixture.cause, search, fixture.private})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	opts := copyOptions{CopyID: "unreadable-search", Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), OutDir: t.TempDir(), StopAfterSteps: 1}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("copy stopped after its scrub: %v", err)
	}
	check := func(replicated bool) {
		t.Helper()
		for _, source := range sources {
			artifacts := []string{source.artifact}
			if replicated {
				artifacts = append(artifacts, replicaOf(t, ctx, database.Pool, source.artifact))
			}
			for _, artifact := range artifacts {
				var search string
				if err := database.Pool.QueryRow(ctx, `select search::text from artifact_versions where artifact_id = $1::uuid and number = 1`, artifact).Scan(&search); err != nil {
					t.Fatal(err)
				}
				switch {
				case !source.private:
					if search != source.search {
						t.Errorf("artifact_versions.search changed for public unreadable document %s", artifact)
					}
				case source.cause != "":
					if search != "" {
						t.Errorf("artifact_versions.search retains words for private unreadable document %s", artifact)
					}
				default:
					var matches, oldWords bool
					if err := database.Pool.QueryRow(ctx, `select search = search_vector('', search_document_text(`+versions.TextOf("t")+`)),
						search @@ plainto_tsquery('english', $2) from artifact_versions t where artifact_id = $1::uuid and number = 1`,
						artifact, marker).Scan(&matches, &oldWords); err != nil {
						t.Fatal(err)
					}
					if !matches || oldWords || search == "" || search == source.search {
						t.Errorf("artifact_versions.search does not hold the new readable private words for document %s", artifact)
					}
				}
				var historical string
				if err := database.Pool.QueryRow(ctx, `select search::text from search_text_versions where spec_artifact_id = $1::uuid and spec_version = 1 and event_seq = 1000001`, artifact).Scan(&historical); err != nil {
					t.Fatal(err)
				}
				if source.cause != "" && (source.private || replicated) {
					var bodyOnly bool
					if err := database.Pool.QueryRow(ctx, `select search = issue_search_vector(id, body, null) from search_text_versions
						where spec_artifact_id = $1::uuid and spec_version = 1 and event_seq = 1000001`, artifact).Scan(&bodyOnly); err != nil || !bodyOnly {
						t.Errorf("search_text_versions.search does not hold only known body words for document %s: %v", artifact, err)
					}
				}
				if source.private && source.cause != "" {
					if _, err := versions.Text(ctx, database.Pool, artifact, 1); !store.ReadSQLState(err).Is("XX001") {
						t.Errorf("unreadable private version of document %s no longer fails with SQLSTATE XX001", artifact)
					}
				}
			}
		}
	}
	check(false)
	record, err := (copyProgress{pool: database.Pool, copyID: opts.CopyID}).savedRecord(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Unreadable map[string]map[string]int64 `json:"unreadable_delta_versions"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	for _, visibility := range []string{"private", "public"} {
		for _, cause := range []string{"data_corrupted", "character_not_in_repertoire"} {
			if saved.Unreadable[visibility][cause] != 1 {
				t.Errorf("copy record unreadable_delta_versions.%s.%s = %d, want 1", visibility, cause, saved.Unreadable[visibility][cause])
			}
		}
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	tables, _ := copyReplicatedTables(meta)
	last := max(slices.Index(tables, "artifact_versions"), slices.Index(tables, "search_text_versions"))
	if last < 0 {
		t.Fatal("the multiply has no version or historical search table")
	}
	opts.StopAfterSteps = last + 1
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("copy stopped after its search replicas: %v", err)
	}
	check(true)
	var distinct bool
	if err := database.Pool.QueryRow(ctx, `select count(distinct f.text_sha256) = count(*)
		from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		where v.artifact_id = any($1::uuid[]) and v.number = 1`, []string{sources[0].artifact, sources[1].artifact}).Scan(&distinct); err != nil || !distinct {
		t.Errorf("unreadable private version sentinels are not distinct: %v", err)
	}
	resumed, err := (copyProgress{pool: database.Pool, copyID: opts.CopyID}).savedRecord(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resumedRaw, err := json.Marshal(resumed)
	if err != nil {
		t.Fatal(err)
	}
	var afterResume struct {
		Unreadable map[string]map[string]int64 `json:"unreadable_delta_versions"`
	}
	if err := json.Unmarshal(resumedRaw, &afterResume); err != nil {
		t.Fatal(err)
	}
	for visibility, counts := range saved.Unreadable {
		if !maps.Equal(counts, afterResume.Unreadable[visibility]) {
			t.Errorf("copy record unreadable delta counts changed on resume for %s", visibility)
		}
	}
}

func makeCopyDeltaUnreadable(t *testing.T, database *store.Store, artifact, cause string) {
	t.Helper()
	ctx := t.Context()
	var err error
	switch cause {
	case "XX001":
		_, err = database.Pool.Exec(ctx, `update artifact_version_forms f
			set delta = jsonb_set(f.delta, '{0}', '[0, 100000]')
			from artifact_versions v where v.id = f.version_id and v.artifact_id = $1::uuid and v.number = 1`, artifact)
	case "22021":
		_, err = database.Pool.Exec(ctx, `update artifact_version_forms f
			set delta = jsonb_build_array(jsonb_build_array(position(convert_to('é', 'UTF8') in convert_to(b.markdown, 'UTF8')) - 1, 1)),
				text_sha256 = sha256(decode('c3', 'hex')), text_length = 1
			from artifact_versions v join artifact_versions b on b.artifact_id = v.artifact_id and b.number = 2
			where v.id = f.version_id and v.artifact_id = $1::uuid and v.number = 1`, artifact)
	default:
		t.Fatalf("unsupported unreadable delta cause %s", cause)
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := versions.Text(ctx, database.Pool, artifact, 1); !store.ReadSQLState(err).Is(cause) {
		t.Fatalf("artifact_versions id for document %s reads with SQLSTATE %v, want %s", artifact, store.ReadSQLState(err), cause)
	}
}

func TestPrivateUnreadableVersionClearsUnrecoverableDigests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const marker = "QuokkaUnreadableDigestSentinel"
	var artifact string
	t.Run("write", func(t *testing.T) {
		artifact = writeEditedSpec(t, ctx, newCopyTestServer(t, database), database.Pool, "VDIG",
			":::check{#proof surface=\"cli\" run=\"check\"}\n"+marker+"\n:::", marker)
	})
	if t.Failed() {
		t.FailNow()
	}
	original := storeVersionAsDelta(t, ctx, database.Pool, artifact, 1)
	form := readDeltaForm(t, ctx, database.Pool, artifact, 1)
	if _, err := database.Pool.Exec(ctx, `insert into artifact_reviews (artifact_id, version, state, kind, actor)
		values ($1::uuid, 1, 'approved', 'person', '{"kind":"user","id":"alice"}')`, artifact); err != nil {
		t.Fatal(err)
	}
	makeCopyDeltaUnreadable(t, database, artifact, "XX001")
	if _, err := database.Pool.Exec(ctx, `delete from document_block_texts where artifact_id = $1::uuid and version = 1`, artifact); err != nil {
		t.Fatal(err)
	}
	const missingDigest = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	for _, statement := range []string{
		`update document_blocks set text_sha256 = $2 where artifact_id = $1::uuid`,
		`insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by, kept_at)
			values ($1::uuid, 'proof', $2, 1, 'alice', now())`,
		`insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
			values ('VDIG-1', 'VDIG-1', $1::uuid, 'proof', 1, $2, 'tester',
				'0000000000000000000000000000000000000001', 'pass', '{"kind":"user","id":"alice"}', '', '')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, artifact, missingDigest); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	maps := copyVersionMaps{seed: 41}
	_, reviews, err := maps.rewriteDocument(ctx, database.Pool, tx, artifact, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeReviewSums(ctx, tx, reviews); err != nil {
		t.Fatal(err)
	}
	var retained, unreadable bool
	if err := tx.QueryRow(ctx, `select f.text_sha256 = $2, jsonb_typeof(f.delta) <> 'array'
		from artifact_version_forms f where f.version_id = $1::uuid`, form.versionID, form.sum).Scan(&retained, &unreadable); err != nil {
		t.Fatal(err)
	}
	if retained || !unreadable {
		t.Errorf("artifact_version_forms.text_sha256 retains private digest or delta can become readable: version id %s", form.versionID)
	}
	var reviewCleared bool
	if err := tx.QueryRow(ctx, `select content_sha256 <> $2 and content_sha256 is not null and content_sha256_source = 'insert'
		from artifact_reviews where artifact_id = $1::uuid and version = 1`, artifact, textSum(original)).Scan(&reviewCleared); err != nil || !reviewCleared {
		t.Errorf("artifact_reviews.content_sha256 for document %s was not replaced: %v", artifact, err)
	}
	for _, query := range []string{
		`select count(*) from document_blocks where artifact_id = $1::uuid and not starts_with(text_sha256, 'unreadable:document_blocks:')`,
		`select count(*) from decision_keeps where artifact_id = $1::uuid and not starts_with(text_sha256, 'unreadable:decision_keeps:')`,
		`select count(*) from check_results where check_artifact_id = $1::uuid and not starts_with(check_sha256, 'unreadable:check_results:')`,
	} {
		var held int
		if err := tx.QueryRow(ctx, query, artifact).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if held != 0 {
			t.Errorf("private document %s retains %d unverifiable block digests", artifact, held)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := versions.Text(ctx, database.Pool, artifact, 1); !store.ReadSQLState(err).Is("XX001") {
		t.Fatalf("private unreadable version %s became readable", form.versionID)
	}
	var matches bool
	if err := database.Pool.QueryRow(ctx, `select artifact_version_text_sha256($1::uuid, 1) = encode(sha256(convert_to($2, 'UTF8')), 'hex')`, artifact, original).Scan(&matches); err != nil || matches {
		t.Errorf("private unreadable version digest for document %s still matches old text: %v", artifact, err)
	}
	matched, _, err := versions.Match(ctx, database.Pool, artifact, original)
	if err != nil || matched != nil {
		t.Errorf("versions.Match accepted old private text for document %s: %v", artifact, err)
	}
	var enabled string
	if err := database.Pool.QueryRow(ctx, `select tgenabled::text from pg_trigger
		where tgrelid = 'artifact_reviews'::regclass and tgname = 'artifact_reviews_content_sha256_update'`).Scan(&enabled); err != nil || enabled != "O" {
		t.Errorf("artifact_reviews hash trigger was not restored: mode=%s, %v", enabled, err)
	}
	tx, err = database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var reviewID string
	if err := tx.QueryRow(ctx, `select id::text from artifact_reviews where artifact_id = $1::uuid and version = 1`, artifact).Scan(&reviewID); err != nil {
		t.Fatal(err)
	}
	if err := writeReviewSums(ctx, tx, []copyReviewSum{{id: reviewID, sum: "invalid-digest"}}); err == nil {
		t.Fatal("invalid artifact_reviews.content_sha256 was accepted")
	}
	if err := tx.QueryRow(ctx, `select tgenabled::text from pg_trigger
		where tgrelid = 'artifact_reviews'::regclass and tgname = 'artifact_reviews_content_sha256_update'`).Scan(&enabled); err != nil || enabled != "O" {
		t.Errorf("failed digest rewrite did not restore artifact_reviews hash trigger: mode=%s, %v", enabled, err)
	}
}

func TestDeltaSearchFailureCannotRetainPrivateWords(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	var private, public string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		private = writeEditedSpec(t, ctx, handler, database.Pool, "VRAW", "Shared opening.", "QuokkaOldSearchSentinel")
		public = writeEditedSpec(t, ctx, handler, database.Pool, "VKEEP", "Shared opening.", "QuokkaPublicSearchSentinel")
	})
	if t.Failed() {
		t.FailNow()
	}
	for _, artifact := range []string{private, public} {
		storeVersionAsDelta(t, ctx, database.Pool, artifact, 1)
		makeCopyDeltaUnreadable(t, database, artifact, "XX001")
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'VRAW'`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := database.Pool.QueryRow(ctx, `select row_to_json(v)::text from artifact_versions v where artifact_id = $1::uuid and number = 1`, public).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := rebuildPrivateDeltaSearch(ctx, database.Pool, []string{"VRAW"}); err != nil {
		t.Fatal(err)
	}
	var search, after string
	if err := database.Pool.QueryRow(ctx, `select search::text from artifact_versions where artifact_id = $1::uuid and number = 1`, private).Scan(&search); err != nil {
		t.Fatal(err)
	}
	if search != "" {
		t.Errorf("artifact_versions.search retains words for unreadable private document %s", private)
	}
	if err := database.Pool.QueryRow(ctx, `select row_to_json(v)::text from artifact_versions v where artifact_id = $1::uuid and number = 1`, public).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Errorf("artifact_versions row of public document %s changed during private search rebuilding", public)
	}
}

func TestPublicUnreadableSearchKeepsOnlyIndependentWords(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	var privateName, independent string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		privateName = writeEditedSpec(t, ctx, handler, database.Pool, "VPUBN", "Shared opening.", "HIDDEN-1")
		independent = writeEditedSpec(t, ctx, handler, database.Pool, "VPUBK", "Shared opening.", "IndependentPublicSentinel")
	})
	if t.Failed() {
		t.FailNow()
	}
	before := map[string]string{}
	for _, artifact := range []string{privateName, independent} {
		storeVersionAsDelta(t, ctx, database.Pool, artifact, 1)
		makeCopyDeltaUnreadable(t, database, artifact, "XX001")
		var row string
		if err := database.Pool.QueryRow(ctx, `select row_to_json(v)::text from artifact_versions v where artifact_id = $1::uuid and number = 1`, artifact).Scan(&row); err != nil {
			t.Fatal(err)
		}
		before[artifact] = row
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	mapping := copyVersionMaps{keys: []copyRename{{old: "HIDDEN", new: "MADEUP"}}}
	if _, err := mapping.rewrite(ctx, database.Pool, tx, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, artifact := range []string{privateName, independent} {
		var row, search string
		if err := tx.QueryRow(ctx, `select row_to_json(v)::text, search::text from artifact_versions v where artifact_id = $1::uuid and number = 1`, artifact).Scan(&row, &search); err != nil {
			t.Fatal(err)
		}
		if artifact == independent && row != before[artifact] {
			t.Errorf("independent public artifact_versions row changed for document %s", artifact)
		}
		if artifact == privateName && search != "" {
			t.Errorf("artifact_versions.search retains replaced identity words for public unreadable document %s", artifact)
		}
	}
}
