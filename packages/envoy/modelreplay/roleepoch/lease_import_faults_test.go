package roleepoch_test

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func importScheduleRejectsFault(t *testing.T, fault, schedule string) {
	t.Helper()
	root := repositoryRoot(t)
	entry := readModelEntry(t, root)
	copied := copyModel(t, root, entry)
	patch := filepath.Join("tests/models/role-epoch/faults", fault+".patch")
	apply := exec.CommandContext(t.Context(), "git", "apply", "--recount", "-p1", patch)
	apply.Dir = copied
	if out, err := apply.CombinedOutput(); err != nil {
		t.Fatalf("apply %s: %v\n%s", fault, err, out)
	}
	cmd := exec.CommandContext(t.Context(), "quint", "test", filepath.Join(copied, imSchedules),
		"--main=lease_import_schedules", "--backend=rust", "--seed="+modelSeed, "--match=^"+schedule+"$", "--verbosity=3")
	cmd.Dir = filepath.Join(copied, entry.Dir)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), schedule+" failed") || !strings.Contains(string(out), "1 failed") {
		t.Fatalf("%s did not break %s: %v\n%s", fault, schedule, err, out)
	}
	t.Logf("%s breaks %s:\n%s", fault, schedule, out)
}

func TestImportFaultHighestCopy(t *testing.T) {
	importScheduleRejectsFault(t, "import-lowest-copy", "highestUncommittedCopyWinsTest")
}
func TestImportFaultOwnUnrecordedCopy(t *testing.T) {
	importScheduleRejectsFault(t, "import-refuses-own-unrecorded-copy", "ownUnrecordedCopySurvivesCrashTest")
}
func TestImportFaultUnfinishedRecovery(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-last-cause-only", "recoveryAfterUnfinishedRecoveryRemainsLossyTest")
}
func TestImportFaultFreshRecoveryID(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-keeps-id-after-second-loss", "secondLossAfterADeletedCopyTest")
}
func TestImportFaultEveryRoleUnderOnePin(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-repins-keeps-ready", "everyRoleMustBeReadyUnderOnePinTest")
}
func TestImportFaultEndedOriginal(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-imports-ended-copy", "importLeavesOutAnEndedCopyTest")
}
func TestImportFaultCanonicalJoin(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-appends-without-join", "sameGenerationStagedCopyCanBeReusedTest")
}
func TestImportFaultWholeReplan(t *testing.T) {
	importScheduleRejectsFault(t, "import-replaces-only-predecessor", "latePredecessorRequiresACompleteReplanTest")
}
func TestImportFaultActivationCopyID(t *testing.T) {
	importScheduleRejectsFault(t, "import-bare-copy-id", "anotherActivationStoresAfterADeletedCopyTest")
}
func TestImportFaultOwnFenceIsNotDecision(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-own-fence-means-no-lease", "secondBucketLossKeepsTheMovingRecoveryTest")
}
func TestImportFaultSettledPosition(t *testing.T) {
	importScheduleRejectsFault(t, "import-ignores-settled-position", "passedCopyIsNeverReusedTest")
}
func TestImportFaultUncertainDebt(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-drops-uncertain-debt", "uncertainStageIsOwedBeforeNoLeaseTest")
}
func TestImportFaultGuardOutlivesDecision(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-releases-guard-at-decision", "noLeaseDecisionKeepsGuardTest")
}
func TestImportFaultCompleteAfterReady(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-completes-before-ready", "everyRoleMustBeReadyUnderOnePinTest")
}
func TestImportFaultForeignImport(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-foreign-import-completes-it", "restoredLeaseImportsTheIntervalsMailTest")
}
func TestImportFaultForeignCompletion(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-any-completion-skips-scan", "anotherRecoverysCompletionSkipsNoScanTest")
}
func TestImportFaultRestoredBucket(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-trusts-restored-bucket", "restoredBucketCanHaveLostTest")
}
func TestImportFaultMissingEvidence(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-trusts-missing-evidence", "lateCopyAfterSweepMayRepeatAfterPossibleLossTest")
}
func TestImportFaultPreservingRecovery(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-counts-every-loss", "lateCopyAfterSweepIsIgnoredByOrdinaryRecoveryTest")
}
func TestImportFaultCanonicalSuppression(t *testing.T) {
	importScheduleRejectsFault(t, "import-adopts-beside-canonical", "canonicalCopySuppressesAbandonedImportTest")
}
func TestImportFaultReadBehind(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-ignores-read-behind", "staleMailboxReadStoresNoLossTest")
}
func TestImportFaultRetiresAfterMark(t *testing.T) {
	importScheduleRejectsFault(t, "import-retires-before-mark", "importRetiresOnlyAfterTheMarkTest")
}
func TestImportFaultMarkAfterTurn(t *testing.T) {
	importScheduleRejectsFault(t, "import-mark-after-newer-turn", "pendingMarkStopsAtATurnTest")
}
func TestImportFaultRecoveryGuard(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-without-guard", "guardRefusesALateTurnTest")
}
func TestImportFaultRecoveryFence(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-without-fence", "fenceRefusesAnEarlierTurnsWriteTest")
}
func TestImportFaultLeaseProof(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-lease-from-staged-copy", "recoveryKeepsNoLeaseAfterAnAbortTest")
}
func TestImportFaultUnnamedOriginal(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-skips-unnamed-original", "recoveryImportsMailAfterTheLossTest")
}
func TestImportFaultActiveLeaseLanes(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-skips-lanes-of-active-lease", "restoredLeaseImportsTheIntervalsMailTest")
}
func TestImportFaultDebtKeptUntilCommit(t *testing.T) {
	importScheduleRejectsFault(t, "import-clears-debt-before-commit", "abortKeepsAnUncertainStageTest")
}
func TestImportFaultDebtOutlivesDisposal(t *testing.T) {
	importScheduleRejectsFault(t, "import-disposes-uncertain-debt", "debtOutlivesDisposalTest")
}
func TestImportFaultEndedStageDisposed(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-keeps-ended-stage", "provedRecoveryRemovesAnEndedStageTest")
}
func TestImportFaultCommittedCopyKept(t *testing.T) {
	importScheduleRejectsFault(t, "recovery-deletes-committed-copy", "provedRecoveryKeepsACommittedCopyTest")
}
