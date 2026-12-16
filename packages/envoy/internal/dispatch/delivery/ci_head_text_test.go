package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
)

// TestAU0000InARevisionIsStoredAsTheReplacementCharacter: The contract admits U+0000 in a run's
// or a status's free text, which any holder of checks or status write on a covered repository
// writes, and PostgreSQL's text refuses it. In each row such text is in revisions 1 and 2 of a
// head, as every later revision carries the head's whole record. The reader applies and
// acknowledges both, so the head's copy does not stop at the revision before the text, and the
// copy holds the text with U+FFFD in place of each U+0000, every other field as the revision
// holds it.
func TestAU0000InARevisionIsStoredAsTheReplacementCharacter(t *testing.T) {
	t.Parallel()
	for index, row := range []struct {
		name string
		// run and status write nul into the free text of the row's run and status.
		run    func(run *cievidence.CheckRun, nul string)
		status func(status *cievidence.Status, nul string)
	}{
		{"a run's output title and summary", func(run *cievidence.CheckRun, nul string) {
			run.Output = cievidence.Output{Title: "go-checks" + nul + "failed", Summary: "before" + nul + "after" + nul}
		}, nil},
		{"a status's context and description", nil, func(status *cievidence.Status, nul string) {
			status.Context, status.Description = status.Context+nul, nul+status.Description
		}},
		{"a run's App slug, name, conclusion, URL and workflow event", func(run *cievidence.CheckRun, nul string) {
			run.AppSlug, run.Name, run.URL, run.WorkflowEvent = "github"+nul+"actions", run.Name+nul, run.URL+nul, nul+run.WorkflowEvent
			run.Conclusion += cievidence.Conclusion(nul)
		}, nil},
		{"a status's target URL and creator login", nil, func(status *cievidence.Status, nul string) {
			status.TargetURL, status.CreatorLogin = status.TargetURL+nul, "deploy"+nul+"bot"
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRevisionsRig(t)
			reader := rig.startCIReader(t, rig.pool, nil)
			head := ciTestHead(1500 + index)
			written := func(nul string) (cievidence.CheckRun, cievidence.Status) {
				run := ciTestRun(int64(151+index), cievidence.RunCompleted, cievidence.ConclusionFailure, 1)
				status := ciTestStatus(int64(151+index), cievidence.StateFailure, ciTestStart)
				if row.run != nil {
					row.run(&run, nul)
				}
				if row.status != nil {
					row.status(&status, nul)
				}
				return run, status
			}
			run, status := written("\x00")
			for _, number := range []uint64{1, 2} {
				rig.publish(t, ciTestRevision(head, number, []cievidence.CheckRun{run}, status))
				if handled := reader.took(t, fmt.Sprintf("revision %d", number)); handled.outcome != ciRevisionApplied {
					t.Fatalf("revision %d: the reader's outcome is %s, want applied; it logged %s",
						number, ciRevisionOutcomeNames[handled.outcome], reader.logs.Lines(ciRevisionFailedLine))
				}
			}
			rig.awaitDurableSettled(t, cievidence.DispatchDurable)

			wantRun, wantStatus := written("\uFFFD")
			wantHeadAt(t, rig.copied(t, head), 2, true, true)
			checks := rig.copiedChecks(t, head)
			if len(checks) != 1 {
				t.Fatalf("the copy holds %d checks of %s, want 1: %+v", len(checks), head, checks)
			}
			wantCopiedRun(t, checks[0], wantRun, false, 1)
			statuses := rig.copiedStatuses(t, head)
			if len(statuses) != 1 {
				t.Fatalf("the copy holds %d statuses of %s, want 1: %+v", len(statuses), head, statuses)
			}
			wantCopiedStatus(t, statuses[wantStatus.Context], wantStatus, 1)
		})
	}
}

// TestTwoContextsThatDifferOnlyByU0000KeepTheNewerStatus: A revision holds two statuses whose
// contexts differ only where one holds U+0000 and the other U+FFFD, so the copy keys both under
// one context. A write of one key twice fails its statement, as U+0000 itself did, so the reader
// keeps the newer of the two by the contract's order (cievidence.CompareStatus), whichever the
// revision lists first.
func TestTwoContextsThatDifferOnlyByU0000KeepTheNewerStatus(t *testing.T) {
	t.Parallel()
	for index, row := range []struct {
		name       string
		newerFirst bool
	}{
		{"the newer listed first", true},
		{"the newer listed second", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIRevisionsRig(t)
			reader := rig.startCIReader(t, rig.pool, nil)
			head := ciTestHead(1510 + index)
			older := ciTestStatus(161, cievidence.StateFailure, ciTestStart)
			older.Context = "deploy/preview\x00"
			newer := ciTestStatus(162, cievidence.StateSuccess, ciTestStart.Add(time.Minute))
			newer.Context = "deploy/preview\uFFFD"
			statuses := []cievidence.Status{older, newer}
			if row.newerFirst {
				statuses = []cievidence.Status{newer, older}
			}
			rig.publish(t, ciTestRevision(head, 1, nil, statuses...))
			if handled := reader.took(t, "the revision"); handled.outcome != ciRevisionApplied {
				t.Fatalf("the reader's outcome is %s, want applied; it logged %s",
					ciRevisionOutcomeNames[handled.outcome], reader.logs.Lines(ciRevisionFailedLine))
			}
			rig.awaitDurableSettled(t, cievidence.DispatchDurable)

			copied := rig.copiedStatuses(t, head)
			if len(copied) != 1 {
				t.Fatalf("the copy holds %d statuses of %s, want the newer alone: %+v", len(copied), head, copied)
			}
			wantCopiedStatus(t, copied[newer.Context], newer, 1)
		})
	}
}

// copiedChecks is every check the copy holds of head, whatever its name, as the consumer reads
// them back (storedCIChecksStatement).
func (rig *ciRevisionsRig) copiedChecks(t *testing.T, head cievidence.Head) []CopiedCheck {
	t.Helper()
	key := ciKeyOf(head)
	rows, err := rig.pool.Query(rig.ctx, storedCIChecksStatement, key.Repo, key.HeadSHA)
	if err != nil {
		t.Fatalf("read the checks of %s: %v", head, err)
	}
	var (
		row    ciCheckRow
		checks []CopiedCheck
	)
	if _, err := pgx.ForEachRow(rows, row.targets(), func() error {
		checks = append(checks, row.copied())
		return nil
	}); err != nil {
		t.Fatalf("read the checks of %s: %v", head, err)
	}
	return checks
}
