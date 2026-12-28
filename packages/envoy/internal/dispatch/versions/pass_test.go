package versions_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func noProcessLacks(context.Context, versions.Querier) ([]string, error) { return nil, nil }

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Helper()
	w.t.Log(strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

func passLogger(t *testing.T) *slog.Logger {
	return slog.New(slog.NewTextHandler(testWriter{t}, nil))
}

func passOnce(t *testing.T, db *store.Store, limits versions.PassLimits) versions.PassReport {
	t.Helper()
	report, err := versions.Pass(context.Background(), db.Pool, noProcessLacks, limits, passLogger(t))
	if err != nil {
		t.Fatalf("versions.Pass: %v", err)
	}
	return report
}

func passOwes(t *testing.T, db *store.Store) bool {
	t.Helper()
	var owes bool
	if err := db.Pool.QueryRow(context.Background(), `
		select exists (select from artifact_version_pass_owed)
		    or exists (select from artifact_version_pass_sweep where finished_at is null)`).Scan(&owes); err != nil {
		t.Fatalf("read what the pass owes: %v", err)
	}
	return owes
}

func passToTheEnd(t *testing.T, db *store.Store, limits versions.PassLimits) []versions.PassReport {
	t.Helper()
	var reports []versions.PassReport
	for passOwes(t, db) {
		if len(reports) == 10_000 {
			t.Fatalf("the pass still owes something after %d calls; the last reported %+v", len(reports), reports[len(reports)-1])
		}
		report := passOnce(t, db, limits)
		if report.Failed > 0 {
			t.Fatalf("a call failed %v", report.FailedArtifacts)
		}
		reports = append(reports, report)
	}
	return reports
}

type storedForm struct {
	form string
	base int
}

func storedForms(t *testing.T, q versions.Querier, artifactID string) map[int]storedForm {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select v.number,
		       case when v.markdown is not null then 'whole' when f.text_form = 2 then 'delta' else 'file' end,
		       coalesce(f.delta_base, 0)
		  from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		 where v.artifact_id = $1::uuid`, artifactID)
	if err != nil {
		t.Fatalf("read the stored forms: %v", err)
	}
	forms := map[int]storedForm{}
	for rows.Next() {
		var number int
		var form storedForm
		if err := rows.Scan(&number, &form.form, &form.base); err != nil {
			t.Fatalf("read the stored forms: %v", err)
		}
		forms[number] = form
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored forms: %v", err)
	}
	return forms
}

const fileVersion = "\x00file"

func requireTheRule(t *testing.T, q versions.Querier, artifactID string, texts []string) {
	t.Helper()
	forms := storedForms(t, q, artifactID)
	document := func(number int) bool { return number >= 1 && number <= len(texts) && texts[number-1] != fileVersion }
	member := func(number int) bool {
		return document(number) && document(number+1) && texts[number-1] == texts[number]
	}
	steps := make([]int, len(texts)+2)
	top := 0
	for number := len(texts); number >= 1; number-- {
		if !member(number) {
			top = number
		}
		form := forms[number]
		if !document(number) {
			if form.form != "file" {
				t.Errorf("file version %d is %+v", number, form)
			}
			continue
		}
		if member(number) && form.form != "delta" {
			t.Errorf("member %d is %+v, holding a body", number, form)
		}
		if form.form != "delta" {
			continue
		}
		want := number + 1
		if member(number) {
			want = top
		}
		if form.base != want {
			t.Errorf("version %d is a delta on %d, want %d", number, form.base, want)
			continue
		}
		steps[number] = 1 + steps[form.base]
		if steps[number] > 15 {
			t.Errorf("a read of version %d walks %d steps", number, steps[number])
		}
	}
	for number := len(texts); number >= 1; number-- {
		if document(number) {
			if forms[number].form != "whole" {
				t.Errorf("the newest document version %d is %+v", number, forms[number])
			}
			break
		}
	}
}

func requireTexts(t *testing.T, q versions.Querier, artifactID string, texts []string) {
	t.Helper()
	for i, want := range texts {
		got, err := versions.Text(context.Background(), q, artifactID, i+1)
		if err != nil {
			t.Fatalf("read version %d: %v", i+1, err)
		}
		if want == fileVersion {
			if !got.File {
				t.Errorf("version %d reads as a document, want a file", i+1)
			}
			continue
		}
		if got.File || got.Text != want {
			t.Errorf("version %d reads %q (file %t), want %q", i+1, got.Text, got.File, want)
		}
	}
}

func insertFileVersion(t *testing.T, db *store.Store, artifactID string, number int) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256)
		values ($1::uuid, $2, '\x0102'::bytea, 'application/octet-stream', 2, 'abcd')`, artifactID, number); err != nil {
		t.Fatalf("insert file version %d: %v", number, err)
	}
}

func writeVersions(t *testing.T, db *store.Store, artifactID string, texts []string) {
	t.Helper()
	for i, text := range texts {
		if text == fileVersion {
			insertFileVersion(t, db, artifactID, i+1)
			continue
		}
		insertWholeVersion(t, db, artifactID, i+1, text, 1)
	}
}

func distinctTexts(name string, n int) []string {
	texts := make([]string, n)
	for i := range texts {
		texts[i] = fmt.Sprintf("# %s\n\nVersion %d of %s.\nA line that stays.\n", name, i+1, name)
	}
	return texts
}

type versionFacts struct {
	size, sha, search, schema, summary, acceptedFrom, renamedByDelete, taskRunStarts *string
}

func readFacts(t *testing.T, q versions.Querier, artifactID string) map[int]versionFacts {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select v.number, (`+versions.DocumentSizeOf("v")+`)::text, artifact_version_text_sha256(v.artifact_id, v.number),
		       md5((`+versions.SearchOf("v")+`)::text), (`+versions.SchemaVersionOf("v")+`)::text,
		       v.summary, v.accepted_from::text, v.renamed_by_delete::text, f.task_run_starts::text
		  from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
		 where v.artifact_id = $1::uuid`, artifactID)
	if err != nil {
		t.Fatalf("read the facts of each version: %v", err)
	}
	facts := map[int]versionFacts{}
	for rows.Next() {
		var number int
		var f versionFacts
		if err := rows.Scan(&number, &f.size, &f.sha, &f.search, &f.schema, &f.summary, &f.acceptedFrom, &f.renamedByDelete, &f.taskRunStarts); err != nil {
			t.Fatalf("read the facts of each version: %v", err)
		}
		facts[number] = f
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the facts of each version: %v", err)
	}
	return facts
}

func recordTaskRuns(t *testing.T, db *store.Store, artifactID string) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `
		update artifact_version_forms f set task_run_starts = jsonb_build_object('review', 1, 'verify', v.number)
		  from artifact_versions v where v.id = f.version_id and v.artifact_id = $1::uuid`, artifactID); err != nil {
		t.Fatalf("record task run starts: %v", err)
	}
}

func requireFacts(t *testing.T, q versions.Querier, artifactID string, before map[int]versionFacts) {
	t.Helper()
	after := readFacts(t, q, artifactID)
	if len(after) != len(before) {
		t.Errorf("%d versions after, %d before", len(after), len(before))
	}
	for number, was := range before {
		if now := after[number]; fmt.Sprint(derefAll(now)) != fmt.Sprint(derefAll(was)) {
			t.Errorf("version %d reads %v after, %v before", number, derefAll(now), derefAll(was))
		}
	}
}

func deref(p *string) string {
	if p == nil {
		return "null"
	}
	return *p
}

// TestThePassTurnsEachOlderVersionIntoADeltaAndKeepsEveryRead: once the pass has run to its end,
// every version of each document stores the form the rule gives it, and reads back as before
// through Text, Texts and TextOf, with the same size, approval hash, search vector, schema
// version, summary, accepted_from, renamed_by_delete and task run starts, and no version is
// deleted. Left counts what is left before the pass and nothing after it, also with two
// consecutive file versions in one document, whose rows read no text_form.
func TestThePassTurnsEachOlderVersionIntoADeltaAndKeepsEveryRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)

	equalRun := distinctTexts("equal run", 33)
	for number := 16; number <= 21; number++ {
		equalRun[number-1] = equalRun[15]
	}
	withFile := distinctTexts("former file", 20)
	withFile[9] = fileVersion
	empty := distinctTexts("empty", 6)
	empty[1], empty[2], empty[4] = "", "", ""
	twoFiles := distinctTexts("two files", 20)
	twoFiles[8], twoFiles[9] = fileVersion, fileVersion
	multibyte := make([]string, 18)
	for i := range multibyte {
		multibyte[i] = fmt.Sprintf("日本語のテキスト %d 🚀\nCafé résumé — «%d»\ne\u0301 combining %d\n", i, i*3, i%4)
	}
	type document struct {
		name   string
		slug   string
		texts  []string
		wholes []int
		id     string
	}
	renamed := &document{name: "renamed and accepted versions", slug: "metadata", texts: distinctTexts("metadata", 20)}
	documents := []*document{
		{name: "33 distinct versions", slug: "distinct", texts: distinctTexts("distinct", 33), wholes: []int{16, 32, 33}},
		{name: "33 versions whose 16 to 21 hold one text", slug: "equal-run", texts: equalRun, wholes: []int{15, 33}},
		{name: "a former file version at 10", slug: "former-file", texts: withFile},
		{name: "former file versions at 9 and 10", slug: "two-files", texts: twoFiles},
		{name: "empty texts", slug: "empty", texts: empty},
		{name: "multibyte texts", slug: "multibyte", texts: multibyte},
		renamed,
	}
	for _, d := range documents {
		d.id = seedDocument(t, db, "PAS", "PAS-1", 1, d.slug)
		writeVersions(t, db, d.id, d.texts)
	}
	second := &document{name: "a second artifact with the same numbers", slug: "second", texts: distinctTexts("second", 33), wholes: []int{16, 32, 33}}
	second.id = seedDocument(t, db, "PAS", "PAS-2", 2, second.slug)
	writeVersions(t, db, second.id, second.texts)
	documents = append(documents, second)

	metadata := renamed.id
	if _, err := db.Pool.Exec(ctx, `
		update artifact_versions set renamed_by_delete = gen_random_uuid(), summary = 'renamed by a deleted comment'
		 where artifact_id = $1::uuid and number = 7`, metadata); err != nil {
		t.Fatalf("mark version 7 renamed by a deleted comment: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `
		update artifact_versions set accepted_from = gen_random_uuid(), summary = 'accepted from a suggestion'
		 where artifact_id = $1::uuid and number = 8`, metadata); err != nil {
		t.Fatalf("mark version 8 accepted from a suggestion: %v", err)
	}
	recordTaskRuns(t, db, metadata)

	before := map[string]map[int]versionFacts{}
	for _, d := range documents {
		before[d.id] = readFacts(t, db.Pool, d.id)
	}
	if got := deref(before[metadata][7].taskRunStarts); got != `{"review": 1, "verify": 7}` {
		t.Fatalf("version 7 task run starts = %s, want a nonempty metadata fixture", got)
	}
	if left, err := versions.Left(ctx, db.Pool); err != nil || left == 0 {
		t.Fatalf("versions.Left before the pass = %d, %v; want rows left", left, err)
	}
	passToTheEnd(t, db, versions.DefaultPassLimits)
	if left, err := versions.Left(ctx, db.Pool); err != nil || left != 0 {
		t.Fatalf("versions.Left after the pass = %d, %v; want none", left, err)
	}

	for _, d := range documents {
		t.Run(d.name, func(t *testing.T) {
			requireTheRule(t, db.Pool, d.id, d.texts)
			if d.wholes != nil {
				var wholes []int
				for number, form := range storedForms(t, db.Pool, d.id) {
					if form.form == "whole" {
						wholes = append(wholes, number)
					}
				}
				slices.Sort(wholes)
				if !slices.Equal(wholes, d.wholes) {
					t.Errorf("whole versions %v, want %v", wholes, d.wholes)
				}
			}
			requireTexts(t, db.Pool, d.id, d.texts)
			numbers := make([]int, len(d.texts))
			for i := range numbers {
				numbers[i] = i + 1
			}
			read, err := versions.Texts(ctx, db.Pool, d.id, numbers)
			if err != nil {
				t.Fatalf("versions.Texts: %v", err)
			}
			for i, want := range d.texts {
				if want != fileVersion && read[i+1].Text != want {
					t.Errorf("versions.Texts reads version %d as %q, want %q", i+1, read[i+1].Text, want)
				}
			}
			rows, err := db.Pool.Query(ctx, `select v.number, `+versions.TextOf("v")+` from artifact_versions v where v.artifact_id = $1::uuid`, d.id)
			if err != nil {
				t.Fatalf("read TextOf: %v", err)
			}
			for rows.Next() {
				var number int
				var text *string
				if err := rows.Scan(&number, &text); err != nil {
					t.Fatalf("read TextOf: %v", err)
				}
				if want := d.texts[number-1]; want != fileVersion && (text == nil || *text != want) {
					t.Errorf("TextOf reads version %d as %q, want %q", number, deref(text), want)
				}
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read TextOf: %v", err)
			}
			requireFacts(t, db.Pool, d.id, before[d.id])
		})
	}
}

func derefAll(f versionFacts) []string {
	return []string{deref(f.size), deref(f.sha), deref(f.search), deref(f.schema), deref(f.summary), deref(f.acceptedFrom), deref(f.renamedByDelete), deref(f.taskRunStarts)}
}

func breakMembersBetween(t *testing.T, tx pgx.Tx, artifactID string, from, top int) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		update artifact_version_forms f set delta = '"x"'::jsonb
		  from artifact_versions v
		 where v.id = f.version_id and v.artifact_id = $1::uuid and v.number > $2 and v.number < $3`, artifactID, from, top); err != nil {
		t.Fatalf("break the members between %d and %d: %v", from, top, err)
	}
}

// TestThePassStoresNoSecondBodyForAnUnchangedSave saves each history one version at a time and
// runs the pass to its end after each save: no member holds a body, each member names its run's
// top, every version reads back, and no delta row is whole again. The middle member of a run of
// 300 reads back with every member between it and the top unreadable. Each history runs on a
// database of its own beside the others, so the test takes about as long as its longest history.
func TestThePassStoresNoSecondBodyForAnUnchangedSave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := func(texts []string, from, to int) []string {
		for number := from; number <= to; number++ {
			texts[number-1] = texts[from-1]
		}
		return texts
	}
	sixteen := distinctTexts("sixteen", 16)
	histories := []struct {
		name  string
		texts []string
	}{
		{"16 distinct versions, then 17 and 18 equal to 16", slices.Concat(sixteen, []string{sixteen[15], sixteen[15]})},
		{"15 distinct, 16 to 140 equal, then 141 and 142 distinct", run(distinctTexts("long run", 142), 16, 140)},
		{"one version, 300 equal versions and one more", run(distinctTexts("three hundred", 302), 2, 301)},
	}
	for i, history := range histories {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			artifactID := seedDocument(t, db, "UNC", "UNC-1", 1, fmt.Sprintf("history-%d", i))
			wasDelta := map[int]bool{}
			for k, text := range history.texts {
				insertWholeVersion(t, db, artifactID, k+1, text, 1)
				passToTheEnd(t, db, versions.DefaultPassLimits)
				saved := history.texts[:k+1]
				requireTheRule(t, db.Pool, artifactID, saved)
				for number, form := range storedForms(t, db.Pool, artifactID) {
					if wasDelta[number] && form.form != "delta" {
						t.Fatalf("after save %d, version %d is %+v, a delta before", k+1, number, form)
					}
					wasDelta[number] = form.form == "delta"
				}
				if t.Failed() {
					t.Fatalf("after save %d", k+1)
				}
			}
			requireTexts(t, db.Pool, artifactID, history.texts)
			if len(history.texts) != 302 {
				return
			}
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			breakMembersBetween(t, tx, artifactID, 150, 301)
			got, err := versions.Text(ctx, tx, artifactID, 150)
			if err != nil || got.Text != history.texts[149] {
				t.Fatalf("the middle member reads %q, %v; want %q", got.Text, err, history.texts[149])
			}
		})
	}
}

// TestACallCutShortInsideAGrowingRunKeepsEveryRead: when an unchanged save grows the run 15 to 17
// to 18, calls of one change each repoint 15 and 16 onto 18 before they demote 17, so version 1
// reads back and every version keeps its nonempty task run starts after every call.
func TestACallCutShortInsideAGrowingRunKeepsEveryRead(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	artifactID := seedDocument(t, db, "CUT", "CUT-1", 1, "growing")
	texts := distinctTexts("growing", 15)
	texts = append(texts, texts[14], texts[14])
	writeVersions(t, db, artifactID, texts)
	passToTheEnd(t, db, versions.DefaultPassLimits)
	forms := storedForms(t, db.Pool, artifactID)
	if forms[15] != (storedForm{"delta", 17}) || forms[16] != (storedForm{"delta", 17}) || forms[17].form != "whole" {
		t.Fatalf("before save 18, versions 15 to 17 have forms %v, %v, %v; want two deltas on whole version 17", forms[15], forms[16], forms[17])
	}
	insertWholeVersion(t, db, artifactID, 18, texts[14], 1)
	texts = append(texts, texts[14])
	recordTaskRuns(t, db, artifactID)
	before := readFacts(t, db.Pool, artifactID)
	for _, number := range []int{15, 16, 17, 18} {
		if got, want := deref(before[number].taskRunStarts), fmt.Sprintf(`{"review": 1, "verify": %d}`, number); got != want {
			t.Fatalf("version %d task run starts = %s, want %s", number, got, want)
		}
	}
	repointed := 0
	calls := 0
	for passOwes(t, db) {
		calls++
		if calls > 100 {
			t.Fatal("the pass owes something after 100 calls")
		}
		report := passOnce(t, db, versions.PassLimits{Documents: 1, Rows: 1, TextBytes: versions.DefaultPassLimits.TextBytes})
		if report.Failed > 0 {
			t.Fatalf("call %d failed: %+v", calls, report)
		}
		repointed += report.Repointed
		requireFacts(t, db.Pool, artifactID, before)
		got, err := versions.Text(context.Background(), db.Pool, artifactID, 1)
		if err != nil || got.Text != texts[0] {
			t.Fatalf("after call %d, version 1 reads %q, %v; want %q", calls, got.Text, err, texts[0])
		}
	}
	if repointed != 2 {
		t.Errorf("the growing run repointed %d members, want versions 15 and 16", repointed)
	}
	requireTheRule(t, db.Pool, artifactID, texts)
	requireTexts(t, db.Pool, artifactID, texts)
}

func oldFormCount(t *testing.T, db *store.Store) int {
	t.Helper()
	var count int
	if err := db.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions v
		 where v.markdown is not null and v.number % 16 <> 0
		   and v.number < (select max(n.number) from artifact_versions n where n.artifact_id = v.artifact_id)`).Scan(&count); err != nil {
		t.Fatalf("count the old-form rows: %v", err)
	}
	return count
}

func versionCount(t *testing.T, db *store.Store) int {
	t.Helper()
	var count int
	if err := db.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions`).Scan(&count); err != nil {
		t.Fatalf("count the versions: %v", err)
	}
	return count
}

func markOf(t *testing.T, db *store.Store, artifactID string) (owed, claimed bool) {
	t.Helper()
	err := db.Pool.QueryRow(context.Background(), `
		select true, claimed_until is not null from artifact_version_pass_owed where artifact_id = $1::uuid`, artifactID).Scan(&owed, &claimed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false
	}
	if err != nil {
		t.Fatalf("read the mark of %s: %v", artifactID, err)
	}
	return owed, claimed
}

// TestThePassResumesAtAnyBatchAndCountsWhatIsLeft: the pass, called with small limits, goes on
// from the stored state after every call; after each call Left equals the test's own count and no
// version is deleted; a document cut short keeps its mark for the next call; a version written
// behind the sweep is demoted by a later call; and a call's unreached claims are cleared.
func TestThePassResumesAtAnyBatchAndCountsWhatIsLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("three documents behind a sweep, one change at a time", func(t *testing.T) {
		t.Parallel()
		db := storetest.Open(t)
		var ids []string
		for i := range 3 {
			id := seedDocument(t, db, "RES", "RES-1", 1, fmt.Sprintf("old-%d", i))
			writeVersions(t, db, id, distinctTexts(fmt.Sprintf("old %d", i), 40))
			ids = append(ids, id)
		}
		if _, err := db.Pool.Exec(ctx, `
			delete from artifact_version_pass_owed;
			update artifact_version_pass_sweep set after_artifact = null, marked = 0, finished_at = null`); err != nil {
			t.Fatalf("reset the marks and the sweep: %v", err)
		}
		total := versionCount(t, db)
		limits := versions.PassLimits{Documents: 1, Rows: 3, TextBytes: versions.DefaultPassLimits.TextBytes}
		inserted := false
		for calls := 1; passOwes(t, db); calls++ {
			if calls > 200 {
				t.Fatal("the pass owes something after 200 calls")
			}
			report := passOnce(t, db, limits)
			if report.Failed > 0 {
				t.Fatalf("call %d failed: %+v", calls, report)
			}
			left, err := versions.Left(ctx, db.Pool)
			if err != nil {
				t.Fatalf("versions.Left: %v", err)
			}
			if want := oldFormCount(t, db); left != want {
				t.Fatalf("after call %d, Left is %d, the test counts %d", calls, left, want)
			}
			if got := versionCount(t, db); got != total {
				t.Fatalf("after call %d, %d versions, %d before", calls, got, total)
			}
			if report.Changed == 3 {
				if owed, claimed := markOf(t, db, ids[0]); calls == 1 && (!owed || claimed) {
					t.Fatalf("after a call cut short, the document's mark is owed %t, claimed %t; want owed and unclaimed", owed, claimed)
				}
			}
			if report.FinishedSweep != nil && !inserted {
				insertWholeVersion(t, db, ids[0], 41, distinctTexts("behind", 1)[0], 1)
				total++
				inserted = true
			}
		}
		if !inserted {
			t.Fatal("no call reported the sweep finished")
		}
		if left, err := versions.Left(ctx, db.Pool); err != nil || left != 0 {
			t.Fatalf("Left is %d, %v at the end; want 0", left, err)
		}
		if form := storedForms(t, db.Pool, ids[0])[40]; form.form != "delta" || form.base != 41 {
			t.Errorf("version 40, written over by a version behind the sweep, is %+v; want a delta on 41", form)
		}
		if report := passOnce(t, db, limits); report.Changed != 0 {
			t.Errorf("one more call changed %d rows", report.Changed)
		}
	})

	t.Run("a document of 70 old-form versions over two calls", func(t *testing.T) {
		t.Parallel()
		db := storetest.Open(t)
		if _, err := db.Pool.Exec(ctx, `update artifact_version_pass_sweep set finished_at = now()`); err != nil {
			t.Fatalf("finish the sweep: %v", err)
		}
		id := seedDocument(t, db, "RES", "RES-2", 2, "seventy")
		texts := distinctTexts("seventy", 70)
		writeVersions(t, db, id, texts)
		limits := versions.PassLimits{Documents: 16, Rows: 64, TextBytes: versions.DefaultPassLimits.TextBytes}
		first := passOnce(t, db, limits)
		if owed, _ := markOf(t, db, id); first.Changed != 64 || !owed {
			t.Fatalf("the first call changed %d rows and left the mark %t; want 64 and the mark", first.Changed, owed)
		}
		second := passOnce(t, db, limits)
		if owed, _ := markOf(t, db, id); second.Changed != 1 || owed {
			t.Fatalf("the second call changed %d rows and left the mark %t; want 1 and no mark", second.Changed, owed)
		}
		requireTheRule(t, db.Pool, id, texts)
		requireTexts(t, db.Pool, id, texts)
	})

	t.Run("a call's unreached claims are cleared", func(t *testing.T) {
		t.Parallel()
		db := storetest.Open(t)
		if _, err := db.Pool.Exec(ctx, `update artifact_version_pass_sweep set finished_at = now()`); err != nil {
			t.Fatalf("finish the sweep: %v", err)
		}
		var ids []string
		for i, n := range []int{3, 6, 6} {
			id := seedDocument(t, db, "RES", "RES-3", 3, fmt.Sprintf("claims-%d", i))
			writeVersions(t, db, id, distinctTexts(fmt.Sprintf("claims %d", i), n))
			ids = append(ids, id)
		}
		limits := versions.PassLimits{Documents: 16, Rows: 2, TextBytes: versions.DefaultPassLimits.TextBytes}
		first := passOnce(t, db, limits)
		if first.Changed != 2 {
			t.Fatalf("the first call changed %d rows, want 2", first.Changed)
		}
		if owed, _ := markOf(t, db, ids[0]); owed {
			t.Errorf("the oldest document's mark is left after its 2 changes")
		}
		for _, id := range ids[1:] {
			if owed, claimed := markOf(t, db, id); !owed || claimed {
				t.Errorf("an unreached document's mark is owed %t, claimed %t; want owed and unclaimed", owed, claimed)
			}
		}
		second := passOnce(t, db, limits)
		changed := 0
		for _, id := range ids[1:] {
			for _, form := range storedForms(t, db.Pool, id) {
				if form.form == "delta" {
					changed++
				}
			}
		}
		if second.Changed != 2 || changed != 2 {
			t.Errorf("the second call changed %d rows, %d of the other two documents; want 2", second.Changed, changed)
		}
	})
}

// TestAVersionWrittenWhileThePassHoldsItsDocumentKeepsItsMark: a version committed after the pass
// read a document's rows and before it writes them leaves the call's write of that document
// skipped, its mark stamped again, and the next call's plan made with the new version.
//
//nolint:paralleltest // it sets the package's hook (SetBeforeWriteForTest), which every pass reads.
func TestAVersionWrittenWhileThePassHoldsItsDocumentKeepsItsMark(t *testing.T) {
	ctx := context.Background()

	t.Run("a version committed after the claim", func(t *testing.T) {
		db := storetest.Open(t)
		id := seedDocument(t, db, "HLD", "HLD-1", 1, "claimed")
		texts := distinctTexts("claimed", 5)
		writeVersions(t, db, id, texts)
		if _, err := db.Pool.Exec(ctx, `update artifact_version_pass_sweep set finished_at = now()`); err != nil {
			t.Fatalf("finish the sweep: %v", err)
		}
		var stampedBefore time.Time
		if err := db.Pool.QueryRow(ctx, `select owed_at from artifact_version_pass_owed where artifact_id = $1::uuid`, id).Scan(&stampedBefore); err != nil {
			t.Fatalf("read the mark: %v", err)
		}
		var once sync.Once
		versions.SetBeforeWriteForTest(t, func(artifactID string) {
			if artifactID == id {
				once.Do(func() { insertWholeVersion(t, db, id, 6, "# a sixth text\n", 1) })
			}
		})
		texts = append(texts, "# a sixth text\n")
		report := passOnce(t, db, versions.DefaultPassLimits)
		if report.Skipped != 1 || report.Changed != 0 {
			t.Fatalf("the call reported %+v; want the document skipped and no row changed", report)
		}
		for number, form := range storedForms(t, db.Pool, id) {
			if form.form != "whole" {
				t.Errorf("version %d is %+v after the skipped call", number, form)
			}
		}
		var stamped time.Time
		if err := db.Pool.QueryRow(ctx, `select owed_at from artifact_version_pass_owed where artifact_id = $1::uuid`, id).Scan(&stamped); err != nil {
			t.Fatalf("read the mark after the call: %v", err)
		}
		if !stamped.After(stampedBefore) {
			t.Errorf("the mark's stamp is %s, not after %s", stamped, stampedBefore)
		}
		passToTheEnd(t, db, versions.DefaultPassLimits)
		if form := storedForms(t, db.Pool, id)[5]; form.form != "delta" || form.base != 6 {
			t.Errorf("version 5 is %+v; want a delta on the new version 6", form)
		}
		requireTexts(t, db.Pool, id, texts)
	})

	t.Run("an unchanged save while the first call waits to write its plan made at 17", func(t *testing.T) {
		db := storetest.Open(t)
		id := seedDocument(t, db, "HLD", "HLD-2", 2, "growing")
		texts := distinctTexts("growing", 14)
		texts = append(texts, texts[13]+"run\n", texts[13]+"run\n", texts[13]+"run\n")
		writeVersions(t, db, id, texts)
		if _, err := db.Pool.Exec(ctx, `update artifact_version_pass_sweep set finished_at = now()`); err != nil {
			t.Fatalf("finish the sweep: %v", err)
		}
		reached, resume := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })
		t.Cleanup(release)
		var stopped atomic.Bool
		versions.SetBeforeWriteForTest(t, func(artifactID string) {
			if artifactID != id || !stopped.CompareAndSwap(false, true) {
				return
			}
			close(reached)
			<-resume
		})
		type result struct {
			report versions.PassReport
			err    error
		}
		firstDone := make(chan result, 1)
		go func() {
			report, err := versions.Pass(ctx, db.Pool, noProcessLacks, versions.DefaultPassLimits, passLogger(t))
			firstDone <- result{report, err}
		}()
		select {
		case <-reached:
		case <-time.After(time.Minute):
			t.Fatal("the first call did not reach its write")
		}
		insertWholeVersion(t, db, id, 18, texts[16], 1)
		texts = append(texts, texts[16])
		second := passOnce(t, db, versions.PassLimits{Documents: 1, Rows: 1, TextBytes: versions.DefaultPassLimits.TextBytes})
		if second.Changed != 1 {
			t.Fatalf("the second call reported %+v; want one row changed", second)
		}
		if form := storedForms(t, db.Pool, id)[17]; form.form != "delta" || form.base != 18 {
			t.Fatalf("version 17 is %+v; want a delta on 18", form)
		}
		formsBefore := storedForms(t, db.Pool, id)
		release()
		var first result
		select {
		case first = <-firstDone:
		case <-time.After(time.Minute):
			t.Fatal("the first call did not end")
		}
		if first.err != nil || first.report.Skipped != 1 || first.report.Failed != 0 {
			t.Fatalf("the first call reported %+v, %v; want the document skipped and nothing failed", first.report, first.err)
		}
		if after := storedForms(t, db.Pool, id); fmt.Sprint(after) != fmt.Sprint(formsBefore) {
			t.Errorf("the first call changed the document's rows: %v, before %v", after, formsBefore)
		}
		if got, err := versions.Text(ctx, db.Pool, id, 1); err != nil || got.Text != texts[0] {
			t.Fatalf("version 1 reads %q, %v; want %q", got.Text, err, texts[0])
		}
		passToTheEnd(t, db, versions.DefaultPassLimits)
		requireTheRule(t, db.Pool, id, texts)
		requireTexts(t, db.Pool, id, texts)
	})
}

// TestThePassWritesNoDeltaWhileALiveProcessLacksTheVersionForms: while the gate names a process,
// a call writes nothing and names it.
func TestThePassWritesNoDeltaWhileALiveProcessLacksTheVersionForms(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	id := seedDocument(t, db, "GAT", "GAT-1", 1, "gated")
	writeVersions(t, db, id, distinctTexts("gated", 5))
	lacking := func(context.Context, versions.Querier) ([]string, error) {
		return []string{"commit before instance 1"}, nil
	}
	report, err := versions.Pass(ctx, db.Pool, lacking, versions.DefaultPassLimits, passLogger(t))
	if err != nil {
		t.Fatalf("versions.Pass: %v", err)
	}
	if report.Changed != 0 || !slices.Equal(report.Waiting, []string{"commit before instance 1"}) {
		t.Errorf("the call reported %+v; want no change and the process waited on", report)
	}
	var deltas int
	if err := db.Pool.QueryRow(ctx, `select count(*) from artifact_version_forms where text_form = 2`).Scan(&deltas); err != nil {
		t.Fatalf("count the delta rows: %v", err)
	}
	if deltas != 0 {
		t.Errorf("%d delta rows after a gated call", deltas)
	}
}

// TestThePassLeavesADocumentWhoseRoomIsHeld: a document whose room lock another transaction holds
// keeps its rows and an unclaimed mark, the other document is repacked, and the next call after
// the lock's release repacks the first. A held document the pass has nothing to change in keeps
// its mark too, since a version written under its room can commit after the pass read its rows,
// and the call after the release ends that mark.
func TestThePassLeavesADocumentWhoseRoomIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	held := seedDocument(t, db, "ROM", "ROM-1", 1, "held")
	free := seedDocument(t, db, "ROM", "ROM-1", 1, "free")
	texts := distinctTexts("room", 5)
	writeVersions(t, db, held, texts)
	writeVersions(t, db, free, texts)
	single := seedDocument(t, db, "ROM", "ROM-1", 1, "single")
	writeVersions(t, db, single, distinctTexts("single", 1))
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, document := range []string{held, single} {
		if err := docs.LockDocumentRoom(ctx, tx, document); err != nil {
			t.Fatalf("hold the room: %v", err)
		}
	}
	report := passOnce(t, db, versions.DefaultPassLimits)
	if report.Skipped != 2 {
		t.Errorf("the call skipped %d documents, want 2", report.Skipped)
	}
	for number, form := range storedForms(t, db.Pool, held) {
		if form.form != "whole" {
			t.Errorf("version %d of the held document is %+v", number, form)
		}
	}
	if owed, claimed := markOf(t, db, held); !owed || claimed {
		t.Errorf("the held document's mark is owed %t, claimed %t; want owed and unclaimed", owed, claimed)
	}
	if owed, claimed := markOf(t, db, single); !owed || claimed {
		t.Errorf("the held one-version document's mark is owed %t, claimed %t; want owed and unclaimed", owed, claimed)
	}
	requireTheRule(t, db.Pool, free, texts)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("release the room: %v", err)
	}
	passToTheEnd(t, db, versions.DefaultPassLimits)
	requireTheRule(t, db.Pool, held, texts)
	requireTexts(t, db.Pool, held, texts)
	if owed, _ := markOf(t, db, single); owed {
		t.Errorf("the one-version document is still owed once its room is free")
	}
}

// While another transaction holds the slot of a document's issue, the pass waits for it with the
// document's room lock free, so a write that holds the slot and then takes the room cannot stand
// in a cycle with the pass. The pass finishes the document once the slot is free.
func TestThePassWaitsForTheIssuesSlotWithTheRoomFree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	document := seedDocument(t, db, "SLT", "SLT-1", 1, "spec")
	texts := distinctTexts("slot", 5)
	writeVersions(t, db, document, texts)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select public.search_upkeep_touch_issues(array['SLT-1'])`); err != nil {
		t.Fatalf("hold the issue's slot: %v", err)
	}
	type outcome struct {
		report versions.PassReport
		err    error
	}
	passed := make(chan outcome, 1)
	logger := passLogger(t)
	go func() {
		report, err := versions.Pass(ctx, db.Pool, noProcessLacks, versions.DefaultPassLimits, logger)
		passed <- outcome{report, err}
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	var free bool
	if err := db.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext($1))`, document).Scan(&free); err != nil {
		t.Fatalf("try the document's room: %v", err)
	}
	if !free {
		t.Errorf("the pass holds the document's room while it waits for its issue's slot")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the slot: %v", err)
	}
	got := testwait.Receive(t, "the pass to finish once the slot is free", passed)
	if got.err != nil || got.report.Failed > 0 {
		t.Fatalf("the pass that waited for the slot: %v, failed %v", got.err, got.report.FailedArtifacts)
	}
	passToTheEnd(t, db, versions.DefaultPassLimits)
	requireTheRule(t, db.Pool, document, texts)
	requireTexts(t, db.Pool, document, texts)
}

func orphanForms(t *testing.T, db *store.Store) int {
	t.Helper()
	var count int
	if err := db.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_version_forms f
		 where not exists (select from artifact_versions v where v.id = f.version_id)`).Scan(&count); err != nil {
		t.Fatalf("count the form rows of missing versions: %v", err)
	}
	return count
}

func removeDocument(t *testing.T, db *store.Store, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := docs.LockDocumentRoom(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock the room: %v", err)
	}
	if _, err := tx.Exec(ctx, versions.DeleteVersionsOf, artifactID); err != nil {
		t.Fatalf("delete the versions: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}
}

// TestARemovedDocumentLeavesThePassNoFormRow: a document removed before the pass claims it, and
// one removed while the pass computes its deltas, leave no form row of a missing version and no
// mark.
//
//nolint:paralleltest // it sets the package's hook (SetBeforeWriteForTest), which every pass reads.
func TestARemovedDocumentLeavesThePassNoFormRow(t *testing.T) {
	db := storetest.Open(t)
	before := seedDocument(t, db, "REM", "REM-1", 1, "before")
	during := seedDocument(t, db, "REM", "REM-1", 1, "during")
	writeVersions(t, db, before, distinctTexts("before", 5))
	writeVersions(t, db, during, distinctTexts("during", 5))
	removeDocument(t, db, before)
	var once sync.Once
	versions.SetBeforeWriteForTest(t, func(artifactID string) {
		if artifactID == during {
			once.Do(func() { removeDocument(t, db, during) })
		}
	})
	passToTheEnd(t, db, versions.DefaultPassLimits)
	if n := orphanForms(t, db); n != 0 {
		t.Errorf("%d form rows of missing versions", n)
	}
	for _, id := range []string{before, during} {
		if owed, _ := markOf(t, db, id); owed {
			t.Errorf("document %s keeps a mark", id)
		}
	}
}

// TestADocumentWithACorruptChainStopsOnlyItself: a stored delta that the pass's read of a base
// walks, changed by one byte, rolls that document's work back and names it, and the other document
// is repacked.
func TestADocumentWithACorruptChainStopsOnlyItself(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	corrupt := seedDocument(t, db, "COR", "COR-1", 1, "corrupt")
	sound := seedDocument(t, db, "COR", "COR-1", 1, "sound")
	texts := distinctTexts("chain", 5)
	writeVersions(t, db, corrupt, texts)
	writeVersions(t, db, sound, texts)
	delta := strings.Replace(string(versions.Encode(texts[4], texts[3])), "4", "5", 1)
	sum := sha256.Sum256([]byte(texts[3]))
	plantDelta(t, db, corrupt, 4, 5, delta, sum[:], len(texts[3]))

	report := passOnce(t, db, versions.DefaultPassLimits)
	if report.Failed != 1 || !slices.Equal(report.FailedArtifacts, []string{corrupt}) {
		t.Fatalf("the call reported %+v; want the corrupt document failed and named", report)
	}
	forms := storedForms(t, db.Pool, corrupt)
	for number := 1; number <= 3; number++ {
		if forms[number].form != "whole" {
			t.Errorf("version %d of the corrupt document is %+v after its work rolled back", number, forms[number])
		}
	}
	requireTheRule(t, db.Pool, sound, texts)
	requireTexts(t, db.Pool, sound, texts)
	var stored string
	if err := db.Pool.QueryRow(ctx, `select encode(text_sha256, 'hex') from artifact_version_forms f join artifact_versions v on v.id = f.version_id
		where v.artifact_id = $1::uuid and v.number = 4`, corrupt).Scan(&stored); err != nil || stored != hex.EncodeToString(sum[:]) {
		t.Fatalf("version 4's form row: %s, %v", stored, err)
	}
}

type countedQuery struct {
	sql  string
	args []any
}

type queryArgsTracer struct {
	mu      sync.Mutex
	queries []countedQuery
}

func (r *queryArgsTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queries = append(r.queries, countedQuery{sql: data.SQL, args: slices.Clone(data.Args)})
	return ctx
}

func (r *queryArgsTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (q countedQuery) names(id string) bool {
	return slices.ContainsFunc(q.args, func(arg any) bool {
		ids, list := arg.([]string)
		return arg == id || list && slices.Contains(ids, id)
	})
}

func TestCountLeftReadsOnlyOwedDocumentsOnceSweepFinished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	repacked := seedDocument(t, db, "CNT", "CNT-1", 1, "repacked")
	writeVersions(t, db, repacked, distinctTexts("repacked", 40))
	passToTheEnd(t, db, versions.DefaultPassLimits)
	if owed, _ := markOf(t, db, repacked); owed {
		t.Fatal("repacked document still holds an owed mark")
	}

	owedDoc := seedDocument(t, db, "CNT", "CNT-1", 1, "owed")
	writeVersions(t, db, owedDoc, distinctTexts("owed", 5))

	if _, err := db.Pool.Exec(ctx, `delete from artifact_version_pass_owed where artifact_id = $1`, owedDoc); err != nil {
		t.Fatalf("remove owed mark before finish: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `update artifact_version_pass_sweep set finished_at = null, left_at = null`); err != nil {
		t.Fatalf("reset sweep before finish: %v", err)
	}
	left, counted, err := versions.CountLeft(ctx, db.Pool)
	if err != nil || !counted || left != 4 {
		t.Fatalf("CountLeft before sweep finished = (%d, %t, %v), want (4, true, nil)", left, counted, err)
	}

	if _, err := db.Pool.Exec(ctx, `insert into artifact_version_pass_owed (artifact_id, owed_at) values ($1, now()) on conflict do nothing`, owedDoc); err != nil {
		t.Fatalf("restore owed mark: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `update artifact_version_pass_sweep set finished_at = now(), left_at = null`); err != nil {
		t.Fatalf("mark sweep finished: %v", err)
	}
	tracer := &queryArgsTracer{}
	traced := storetest.Traced(t, db.Pool, tracer, nil)
	left, counted, err = versions.CountLeft(ctx, traced)
	if err != nil || !counted || left != 4 {
		t.Fatalf("CountLeft after sweep finished = (%d, %t, %v), want (4, true, nil)", left, counted, err)
	}
	for _, q := range tracer.queries {
		if q.names(repacked) {
			t.Errorf("CountLeft after sweep finished read non-owed repacked document %s: %s", repacked, q.sql)
		}
		if strings.Contains(q.sql, "select distinct v.artifact_id::text from artifact_versions") {
			t.Errorf("CountLeft after sweep finished scanned all artifact_versions: %s", q.sql)
		}
	}

	if _, err := db.Pool.Exec(ctx, `delete from artifact_version_pass_owed where artifact_id = $1`, owedDoc); err != nil {
		t.Fatalf("clear owed mark: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `update artifact_version_pass_sweep set left_at = null`); err != nil {
		t.Fatalf("clear left_at: %v", err)
	}
	left, counted, err = versions.CountLeft(ctx, db.Pool)
	if err != nil || !counted || left != 0 {
		t.Fatalf("CountLeft with no owed marks after sweep finished = (%d, %t, %v), want (0, true, nil)", left, counted, err)
	}
	fullLeft, err := versions.Left(ctx, db.Pool)
	if err != nil || fullLeft != 4 {
		t.Fatalf("Left = (%d, %v), want (4, nil) unchanged over every document", fullLeft, err)
	}
}
