//go:build testhooks

package versions_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

func oldFormCount(t *testing.T, db *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := db.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions v
		 where v.artifact_id = $1::uuid and v.markdown is not null and v.number % 16 <> 0
		   and v.number < (select max(n.number) from artifact_versions n where n.artifact_id = v.artifact_id)`, artifactID).Scan(&count); err != nil {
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
			if swept, err := versions.SweepFinished(ctx, db.Pool); err != nil || swept != (calls > 1) {
				t.Fatalf("after call %d, SweepFinished = (%t, %v), want (%t, nil)", calls, swept, err, calls > 1)
			}
			left, err := versions.Left(ctx, db.Pool)
			if err != nil {
				t.Fatalf("versions.Left: %v", err)
			}
			want := 0
			for i, id := range ids {
				old := oldFormCount(t, db, id)
				want += old
				if owed, claimed := markOf(t, db, id); owed != (old > 0) || claimed {
					t.Fatalf("after call %d, document %d holds %d old-form versions and its mark is owed %t, claimed %t; want owed %t, unclaimed", calls, i, old, owed, claimed, old > 0)
				}
			}
			if left != want {
				t.Fatalf("after call %d, Left is %d, the test counts %d", calls, left, want)
			}
			if got := versionCount(t, db); got != total {
				t.Fatalf("after call %d, %d versions, %d before", calls, got, total)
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
		report := passOnce(t, db, limits)
		if owes := passOwes(t, db); report.Changed != 0 || owes {
			t.Errorf("one more call changed %d rows and left something owed %t; want 0 and nothing owed", report.Changed, owes)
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
		if owed, claimed := markOf(t, db, id); first.Changed != 64 || !owed || claimed {
			t.Fatalf("the first call changed %d rows and left the mark owed %t, claimed %t; want 64, owed and unclaimed", first.Changed, owed, claimed)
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
		requireMarks := func(call string) {
			t.Helper()
			for i, id := range ids {
				if owed, claimed := markOf(t, db, id); owed != (i > 0) || claimed {
					t.Errorf("after the %s call, the mark of document %d is owed %t, claimed %t; want owed %t, unclaimed", call, i, owed, claimed, i > 0)
				}
			}
		}
		first := passOnce(t, db, limits)
		if first.Changed != 2 {
			t.Fatalf("the first call changed %d rows, want 2", first.Changed)
		}
		requireMarks("first")
		second := passOnce(t, db, limits)
		requireMarks("second")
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

//nolint:paralleltest // it sets the package's hook (SetBeforeWriteForTest), which every pass reads.
func TestAVersionWrittenWhileThePassHoldsItsDocumentKeepsItsMark(t *testing.T) {
	ctx := context.Background()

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
			report, err := versions.Pass(ctx, db.Pool, noProcessLacks, store.ExecLockWait, docs.TryLockDocumentRoom, versions.DefaultPassLimits, passLogger(t))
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

//nolint:paralleltest // it sets the package's hook (SetBeforeWriteForTest), which every pass reads.
func TestThePassLeavesADocumentSavedAfterItsPlan(t *testing.T) {
	s := holdSave(t)
	var once sync.Once
	versions.SetBeforeWriteForTest(t, func(artifactID string) {
		if artifactID == s.held {
			once.Do(func() { s.commit(t) })
		}
	})
	s.requireLeft(t, passOnce(t, s.db, versions.DefaultPassLimits), 1)
	if owed, claimed := markOf(t, s.db, s.single); owed || claimed {
		t.Errorf("the one-version document's mark is owed %t, claimed %t; want no mark", owed, claimed)
	}
	s.requireRepackedAfterCommit(t)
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
