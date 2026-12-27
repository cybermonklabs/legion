package roleepoch_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

const (
	manifestPath = "tests/models/manifest.json"
	modelID      = "role-epoch"
)

const modelSeed = "0x7348"

const modelTraces, modelSteps = 200, 30

// faultSamples bounds the search for a planted fault, which stops at its first violation.
const faultSamples = 1000

type modelFocus struct {
	name    string
	reaches []string
}

var modelFoci = []modelFocus{
	{"legacy", []string{"restoredAndRaised", "refusedByTheEpochItRead", "formerHolderCommitsInsideOneRead",
		stepRuleKey("writePresence"), stepRuleKey("renew"), stepRuleKey("readRole"), stepRuleKey("handBack")}},
	{"migrate", []string{"leaseMigrated", readRuleKey}},
	{"generation", []string{"generationMovedTwice"}},
	{"receipts", []string{"holderChanged"}},
	{"expiry", nil},
	{"refusal", nil},
	{"retain", []string{"descriptorWidened"}},
	{"recover", []string{"lossMarkerStored", "senderNotified", "knownDecisionKept"}},
	{"inputs", nil},
	{"owner", []string{"ownerReplaced"}},
	{"exposure", nil},
	{"scan", nil},
	{"forward", []string{"prefixedForwardStored"}},
	{"control", nil},
	{"suspend", []string{"suspendRecordGivesRoleBack", "suspendLostRoleIsWoken", "suspendAbsentMarkRecordEnds"}},
}

func focusModule(focus string) string { return "role_epoch_lease_" + focus }

var modelProperties = []struct {
	name  string
	check func(modelState) string
}{
	{"noFormerHolderAfterTheNewHoldersFirstCommit", formerHolderAfterTheNewHoldersFirstCommit},
	{"noFormerHolderAtAnEnvoyRouteAfterTheAnswer", formerHolderAtAnEnvoyRouteAfterTheAnswer},
	{"epochNeverRepeatsOrFalls", epochRepeatsOrFalls},
	{"leaseEpochNeverRepeatsOrFalls", leaseEpochRepeatsOrFalls},
	{"firstLeaseExceedsLegacy", leaseAtOrBelowLegacy},
	{"oneServingSide", bothSidesServe},
	{"formerHolderNeverMovesProgress", formerHolderMovesProgress},
	{"progressOnlyForSeenProjects", progressForUnseenProject},
	{"oneDecisionPerMessage", secondDecision},
	{"everyDecisionReachesSender", decisionMissesSender},
	{"toldDecisionNeverMadeAgain", toldDecisionMadeAgain},
	{"answeredWritesSurvive", answeredWriteLost},
	{"staleWritesMissCurrentGeneration", staleWriteChangesCurrentGeneration},
	{"servesOnlyACompleteGeneration", servesIncompleteGeneration},
	{"noCreditPastUndecidedCopy", creditPastUndecidedCopy},
	{"noExpiryPastUndecidedCopy", expiryPastUndecidedCopy},
	{"handledRisesOnlyByReceipt", handledRaisedWithoutReceipt},
	{"gapsKeepDurableEvidence", gapWithoutEvidence},
	{"protectedOriginalsKept", protectedOriginalDropped},
	{"lossMarkersUseCurrentCoordinates", lossMarkerAtOldCoordinate},
	{"gapBeforeLaterMail", laterMailBeforeGap},
	{"decidedCopyNeverData", decidedCopyAsData},
	{"everyRetainedCopyHasRecord", retainedCopyWithoutRecord},
	{"hostSeesWidenedCoverage", hostMissesWidenedCoverage},
	{"retentionStaysBounded", evidenceOutlivesCompactionLag},
	{"continuationCompletesWithinItsPages", continuationOverrunsItsPages},
	{"sendAnswerIsStored", answerWithoutStoredCopy},
	{"refusalPassesOnlyAfterDeadLetter", refusalPassedWithoutDeadLetter},
	{"refusalEarnsNoCredit", refusalEarnsCredit},
	{"noAuthorityAfterExpiry", authorityAfterExpiry},
	{"knownUnreadIsTrue", falseKnownUnread},
	{"exposureCoversLiveAttempts", liveAttemptUncovered},
	{"cancellationProvesNoAttempt", cancellationWithoutProof},
	{"cancelledNeverAdmitted", cancelledInputAdmitted},
	{"validClaimAuthorized", validClaimRefused},
	{"noticeKeepsFrozenReadState", noticeChangesReadState},
	{"activationGrantsNothingUntilCommit", activatingGrantsAuthority},
	{"forwardRecordIsExact", forwardRecordIsWrong},
	{"controlActsAtMostOnce", controlBreaks("controlActsAtMostOnce")},
	{"controlClaimsHaveOneWinner", controlBreaks("controlClaimsHaveOneWinner")},
	{"controlKnownResultReplays", controlBreaks("controlKnownResultReplays")},
	{"controlUncertainNeverRunsAgain", controlBreaks("controlUncertainNeverRunsAgain")},
	{"controlOnlyTheWinnerResolves", controlBreaks("controlOnlyTheWinnerResolves")},
	{"controlReuseHasNoEffect", controlBreaks("controlReuseHasNoEffect")},
	{"controlNoStartUnderActivation", controlBreaks("controlNoStartUnderActivation")},
	{"controlHeadCountsOperations", controlBreaks("controlHeadCountsOperations")},
	{"controlMoveDecidesEachOpenId", controlBreaks("controlMoveDecidesEachOpenId")},
	{"controlClosesWhatItDecided", controlBreaks("controlClosesWhatItDecided")},
	{"suspendRoleHasOneHolder", roleHasTwoHolders},
	{"suspendRecoveryKeepsHolders", recoveryMovesTheRole},
	{"suspendUnmatchedIsWoken", suspendedSessionNotWoken},
	{"suspendMatchedIsNotWoken", matchedSessionWoken},
	{"suspendGoneMarkWakesEnd", goneMarkStillWakes},
}

var modelWitnesses = []struct {
	name    string
	reached func(modelState) bool
}{
	{"holderChanged", holderChanged},
	{"restoredAndRaised", restoredAndRaised},
	{"refusedByTheEpochItRead", refusedByTheEpochItRead},
	{"formerHolderCommitsInsideOneRead", formerHolderCommitsInsideOneRead},
	{"leaseMigrated", leaseMigrated},
	{"generationMovedTwice", generationMovedTwice},
	{"senderNotified", senderNotified},
	{"descriptorWidened", descriptorWidened},
	{"lossMarkerStored", lossMarkerStored},
	{"knownDecisionKept", knownDecisionKept},
	{"ownerReplaced", ownerReplaced},
	{"prefixedForwardStored", prefixedForwardStored},
	{"suspendRecordGivesRoleBack", recordGivesRoleBack},
	{"suspendLostRoleIsWoken", suspendAnswered("pass", "wakes_lost")},
	{"suspendAbsentMarkRecordEnds", suspendAnswered("pass", "expired")},
}

var stepRuleActions = []string{"writePresence", "renew", "readRole", "handBack"}

var wantFaults = map[string]struct{ property, focus string }{
	"destination-skips-check":                   {"noFormerHolderAfterTheNewHoldersFirstCommit", "legacy"},
	"destination-keeps-stale-epoch":             {"noFormerHolderAfterTheNewHoldersFirstCommit", "legacy"},
	"recovery-without-new-generation":           {"leaseEpochNeverRepeatsOrFalls", "generation"},
	"receipt-without-epoch-check":               {"formerHolderNeverMovesProgress", "receipts"},
	"first-lease-epoch-below-legacy":            {"firstLeaseExceedsLegacy", "migrate"},
	"both-sides-serve-role":                     {"oneServingSide", "migrate"},
	"receipt-moves-unseen-project":              {"progressOnlyForSeenProjects", "receipts"},
	"expiry-outside-lease-cas":                  {"oneDecisionPerMessage", "expiry"},
	"pending-notice-removed-before-store":       {"everyDecisionReachesSender", "expiry"},
	"answer-without-stamp-read":                 {"answeredWritesSurvive", "generation"},
	"copy-before-moving-stamp":                  {"answeredWritesSurvive", "generation"},
	"key-without-generation":                    {"staleWritesMissCurrentGeneration", "generation"},
	"shared-serving-stamp":                      {"servesOnlyACompleteGeneration", "generation"},
	"source-by-key-presence":                    {"servesOnlyACompleteGeneration", "generation"},
	"generation-from-object-alone":              {"leaseEpochNeverRepeatsOrFalls", "generation"},
	"receipt-passes-undecided-copy":             {"noCreditPastUndecidedCopy", "receipts"},
	"expiry-moves-handled-position":             {"handledRisesOnlyByReceipt", "expiry"},
	"index-as-prefix-authority":                 {"noCreditPastUndecidedCopy", "receipts"},
	"gap-marker-omitted":                        {"gapsKeepDurableEvidence", "expiry"},
	"copy-deleted-before-progress":              {"protectedOriginalsKept", "retain"},
	"pending-notice-overwritten":                {"everyDecisionReachesSender", "expiry"},
	"recovery-old-coordinate":                   {"lossMarkersUseCurrentCoordinates", "recover"},
	"recovery-serves-before-loss-marker":        {"gapBeforeLaterMail", "recover"},
	"recovery-passes-unmarked-loss":             {"gapBeforeLaterMail", "recover"},
	"recovery-floor-past-unread-copy":           {"noExpiryPastUndecidedCopy", "recover"},
	"recovery-position-past-unread-copy":        {"noCreditPastUndecidedCopy", "recover"},
	"recovery-decides-again":                    {"toldDecisionNeverMadeAgain", "recover"},
	"owed-decision-forgotten":                   {"everyDecisionReachesSender", "recover"},
	"owed-copy-as-data":                         {"decidedCopyNeverData", "recover"},
	"owed-expiry-past-unread-copy":              {"noExpiryPastUndecidedCopy", "recover"},
	"decided-copy-as-data":                      {"decidedCopyNeverData", "retain"},
	"restart-drops-protected-copy":              {"protectedOriginalsKept", "expiry"},
	"orphan-copy-skipped":                       {"everyRetainedCopyHasRecord", "recover"},
	"pending-expiry-redecided-lost":             {"oneDecisionPerMessage", "recover"},
	"delete-before-descriptor-cas":              {"gapsKeepDurableEvidence", "retain"},
	"widened-descriptor-keeps-identity":         {"hostSeesWidenedCoverage", "retain"},
	"descriptor-as-handled-progress":            {"handledRisesOnlyByReceipt", "retain"},
	"lease-removal-drops-descriptor":            {"gapsKeepDurableEvidence", "retain"},
	"compaction-never-runs":                     {"retentionStaysBounded", "retain"},
	"compaction-drops-pending-notice":           {"everyDecisionReachesSender", "retain"},
	"receipt-scan-invalidated-by-other-project": {"continuationCompletesWithinItsPages", "scan"},
	"recovery-replays-lost-answer":              {"sendAnswerIsStored", "recover"},
	"atomic-duplicate-as-puback":                {"sendAnswerIsStored", "receipts"},
	"input-claim-after-expiry":                  {"noAuthorityAfterExpiry", "inputs"},
	"input-expiry-unread-over-exposure":         {"knownUnreadIsTrue", "inputs"},
	"input-replacement-loses-uncertainty":       {"exposureCoversLiveAttempts", "owner"},
	"input-clear-wrong-attempt-a":               {"exposureCoversLiveAttempts", "owner"},
	"input-clear-wrong-attempt-b":               {"cancellationProvesNoAttempt", "owner"},
	"input-clear-without-quiescence-a":          {"knownUnreadIsTrue", "owner"},
	"input-clear-without-quiescence-b":          {"cancelledNeverAdmitted", "owner"},
	"input-exclusive-slot-blocks-cancellation":  {"validClaimAuthorized", "owner"},
	"input-notice-recomputes-read-state":        {"noticeKeepsFrozenReadState", "inputs"},
	"input-legacy-exposure-unmarked":            {"knownUnreadIsTrue", "exposure"},
	"input-recovery-forgets-exposure":           {"knownUnreadIsTrue", "inputs"},
	"refusal-moves-position-before-record":      {"refusalPassesOnlyAfterDeadLetter", "refusal"},
	"refusal-overwrites-pending-slot":           {"everyDecisionReachesSender", "refusal"},
	"expiry-decides-pending-refusal":            {"oneDecisionPerMessage", "refusal"},
	"refusal-earns-delivery-credit":             {"refusalEarnsNoCredit", "refusal"},
	"prefixed-forward-changes-record":           {"forwardRecordIsExact", "forward"},
	"moved-forward-keeps-barrier":               {"forwardRecordIsExact", "forward"},
	"receipt-scan-stays-open":                   {"continuationCompletesWithinItsPages", "scan"},
	"control-repeat-act":                        {"controlActsAtMostOnce", "control"},
	"control-repeat-dispatch":                   {"controlClaimsHaveOneWinner", "control"},
	"control-known-result-changes":              {"controlKnownResultReplays", "control"},
	"control-uncertain-replays-inflight":        {"controlUncertainNeverRunsAgain", "control"},
	"control-wrong-executor-result":             {"controlOnlyTheWinnerResolves", "control"},
	"control-owner-reuse":                       {"controlReuseHasNoEffect", "control"},
	"control-start-under-activation":            {"controlNoStartUnderActivation", "control"},
	"control-head-forgets-open":                 {"controlHeadCountsOperations", "control"},
	"control-commit-leaves-open-id":             {"controlMoveDecidesEachOpenId", "control"},
	"control-decision-survives-its-close":       {"controlClosesWhatItDecided", "control"},
	"control-close-without-commit":              {"controlClosesWhatItDecided", "control"},
	"control-quiesce-beside-a-key":              {"controlNoStartUnderActivation", "control"},
	"take-commits-before-leaving":               {"suspendRecoveryKeepsHolders", "suspend"},
	"take-removes-role-in-place-of-leaving":     {"suspendUnmatchedIsWoken", "suspend"},
	"record-complete-without-lease-rewrite":     {"suspendRoleHasOneHolder", "suspend"},
	"restored-lease-beats-record":               {"suspendRecoveryKeepsHolders", "suspend"},
	"none-waits-from-first-record":              {"suspendRecoveryKeepsHolders", "suspend"},
	"missing-lease-empties-record":              {"suspendRecoveryKeepsHolders", "suspend"},
	"lost-record-completed-before-wake":         {"suspendUnmatchedIsWoken", "suspend"},
	"leaving-ignores-pair":                      {"suspendRecoveryKeepsHolders", "suspend"},
	"first-record-without-presence":             {"suspendUnmatchedIsWoken", "suspend"},
	"unknown-mark-matches-record":               {"suspendUnmatchedIsWoken", "suspend"},
	"remade-record-read-as-none":                {"suspendMatchedIsNotWoken", "suspend"},
	"unread-record-as-absent":                   {"suspendRecoveryKeepsHolders", "suspend"},
	"absent-mark-record-never-ends":             {"suspendGoneMarkWakesEnd", "suspend"},
	"absent-mark-record-deleted-at-once":        {"suspendUnmatchedIsWoken", "suspend"},
}

const holdingGroups, faultGroups = 15, 12

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci1(t *testing.T) {
	t.Parallel()
	eachCheckHasAFocus(t)
	holds(t, 0)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci2(t *testing.T) {
	t.Parallel()
	holds(t, 1)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci3(t *testing.T) {
	t.Parallel()
	holds(t, 2)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci4(t *testing.T) {
	t.Parallel()
	holds(t, 3)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci5(t *testing.T) {
	t.Parallel()
	holds(t, 4)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci6(t *testing.T) {
	t.Parallel()
	holds(t, 5)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci7(t *testing.T) {
	t.Parallel()
	holds(t, 6)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci8(t *testing.T) {
	t.Parallel()
	holds(t, 7)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci9(t *testing.T) {
	t.Parallel()
	holds(t, 8)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci10(t *testing.T) {
	t.Parallel()
	holds(t, 9)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci11(t *testing.T) {
	t.Parallel()
	holds(t, 10)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci12(t *testing.T) {
	t.Parallel()
	holds(t, 11)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci13(t *testing.T) {
	t.Parallel()
	holds(t, 12)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci14(t *testing.T) {
	t.Parallel()
	holds(t, 13)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFoci15(t *testing.T) {
	t.Parallel()
	holds(t, 14)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults1(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 0)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults2(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 1)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults3(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 2)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults4(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 3)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults5(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 4)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults6(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 5)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults7(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 6)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults8(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 7)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults9(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 8)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults10(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 9)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults11(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 10)
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItFaults12(t *testing.T) {
	t.Parallel()
	faultsBreak(t, 11)
}

func part[T any](items []T, k, n int) []T {
	return items[k*len(items)/n : (k+1)*len(items)/n]
}

func eachCheckHasAFocus(t *testing.T) {
	keys := []string{readRuleKey}
	for _, witness := range modelWitnesses {
		keys = append(keys, witness.name)
	}
	for _, action := range stepRuleActions {
		keys = append(keys, stepRuleKey(action))
	}
	for _, key := range keys {
		if !slices.ContainsFunc(modelFoci, func(focus modelFocus) bool { return slices.Contains(focus.reaches, key) }) {
			t.Errorf("no focus must reach %s, so no test checks that the traces reach it", key)
		}
	}
}

func holds(t *testing.T, group int) {
	entry := readModelEntry(t, repositoryRoot(t))
	foci := part(modelFoci, group, holdingGroups)
	names := make([]string, 0, len(foci))
	for _, focus := range foci {
		names = append(names, focus.name)
	}
	t.Logf("Quint model %s: foci=%v, seed=%s, traces=samples=%d, steps=%d", entry.Main, names, modelSeed, modelTraces, modelSteps)
	checkTheModel(t, modelreplay.Quint(t), entry.Main, foci)
}

func faultsBreak(t *testing.T, group int) {
	root := repositoryRoot(t)
	entry := readModelEntry(t, root)
	quint := modelreplay.Quint(t)
	for _, fault := range part(entry.Faults, group, faultGroups) {
		t.Run(fault.Name, func(t *testing.T) {
			t.Parallel()
			copied := copyModel(t, root, entry)
			apply := exec.CommandContext(t.Context(), "git", "apply", "-p1", filepath.FromSlash(fault.Patch))
			apply.Dir = copied
			if out, err := apply.CombinedOutput(); err != nil {
				t.Fatalf("git apply -p1 %s: %v\n%s", fault.Patch, err, out)
			}
			breaks(t, quint.WithModelRoot(copied), entry.Main, fault)
		})
	}
}

func checkTheModel(t *testing.T, quint modelreplay.QuintRunner, main string, foci []modelFocus) {
	results := make([]traceCoverage, len(foci))
	if !t.Run("foci", func(t *testing.T) {
		for i, focus := range foci {
			t.Run(focus.name, func(t *testing.T) {
				t.Parallel()
				traces := quint.Run(t, runOptions(main, focus.name))
				if len(traces) == 0 {
					t.Fatalf("focus %s at seed %s produced no trace", focus.name, modelSeed)
				}
				covered := make([]traceCoverage, len(traces))
				if !t.Run("traces", func(t *testing.T) {
					for j, trace := range traces {
						t.Run(trace.Name, func(t *testing.T) {
							t.Parallel()
							covered[j] = checkTrace(t, focus.name, trace)
						})
					}
				}) {
					return
				}
				c := &results[i]
				c.reached = make(map[string]int)
				for _, one := range covered {
					c.traces += one.traces
					c.states += one.states
					for key, n := range one.reached {
						c.reached[key] += n
					}
				}
				for _, key := range focus.reaches {
					if c.reached[key] == 0 {
						t.Error(missed(key, c.traces))
					}
				}
				t.Logf("states reaching each witness and steps under each rule: %v", c.reached)
			})
		}
	}) {
		return
	}
	var traces, states int
	for _, c := range results {
		traces += c.traces
		states += c.states
	}
	names := make([]string, 0, len(modelProperties))
	for _, property := range modelProperties {
		names = append(names, property.name)
	}
	t.Logf("the model holds %s on every one of %d states of %d traces", strings.Join(names, ", "), states, traces)
}

type traceCoverage struct {
	traces, states int
	reached        map[string]int
}

func checkTrace(t *testing.T, focus string, trace modelreplay.Trace) traceCoverage {
	t.Helper()
	decoded := decodeTrace(t, trace)
	c := traceCoverage{traces: 1, states: len(decoded), reached: make(map[string]int)}
	for i, state := range decoded {
		if state.Focus != focus {
			t.Errorf("state %d (%s): focus %q, want %q", state.index, state.action, state.Focus, focus)
		}
		for _, property := range modelProperties {
			if broken := property.check(state.modelState); broken != "" {
				t.Errorf("state %d (%s): %s breaks: %s", state.index, state.action, property.name, broken)
			}
		}
		for _, witness := range modelWitnesses {
			if witness.reached(state.modelState) {
				c.reached[witness.name]++
			}
		}
		if i > 0 {
			if err := checkStep(decoded[i-1], state, c.reached); err != nil {
				t.Errorf("state %d (%s): %v", state.index, state.action, err)
			}
		}
	}
	return c
}

func missed(key string, traces int) string {
	switch action, step := strings.CutPrefix(key, stepRuleKey("")); {
	case key == readRuleKey:
		return "no trace tries to commit an effect older than the epoch its request read, so the read rule never applied"
	case step:
		return fmt.Sprintf("no trace takes %s on a role that carries an epoch, so the step rule never compared its epoch", action)
	default:
		return fmt.Sprintf("no state of the %d traces reaches the witness %s", traces, key)
	}
}

func breaks(t *testing.T, quint modelreplay.QuintRunner, main string, fault modelFault) {
	var check func(modelState) string
	for _, p := range modelProperties {
		if p.name == fault.Violates {
			check = p.check
		}
	}
	if check == nil {
		t.Fatalf("the fault names %s, which is not a property this test evaluates", fault.Violates)
	}
	opts := runOptions(main, fault.Focus)
	opts.Traces, opts.Samples, opts.Invariant = 1, faultSamples, fault.Violates
	for _, trace := range quint.Run(t, opts) {
		for _, state := range decodeTrace(t, trace) {
			if broken := check(state.modelState); broken != "" {
				t.Logf("focus %s, seed %s, %s, state %d (%s) breaks %s: %s", fault.Focus, modelSeed, trace.Name, state.index, state.action, fault.Violates, broken)
				return
			}
		}
	}
	t.Fatalf("no state of the trace where Quint stopped searching focus %s at seed %s for a violation of %s, within %d samples, breaks it", fault.Focus, modelSeed, fault.Violates, opts.Samples)
}

func runOptions(main, focus string) modelreplay.RunOptions {
	return modelreplay.RunOptions{Main: main, Module: focusModule(focus), Seed: modelSeed, Traces: modelTraces, Samples: modelTraces, Steps: modelSteps}
}

type modelState struct {
	Store        map[string]roleRecord           `json:"store"`
	Backup       map[string]roleRecord           `json:"backup"`
	Clock        int64                           `json:"clock"`
	Phase        string                          `json:"phase"`
	Given        map[string][]int64              `json:"given"`
	Raises       map[string][]epochRaise         `json:"raises"`
	Answered     map[string][]holder             `json:"answered"`
	Stored       map[string]map[string]pair      `json:"stored"`
	Inflight     map[string]map[string][]request `json:"inflight"`
	Committed    map[string]map[string][]commit  `json:"committed"`
	RouteCommits map[string][]commit             `json:"routeCommits"`
	LastCommit   commitAttempt                   `json:"lastCommit"`
	Focus        string                          `json:"focus"`
	Lease        lease                           `json:"lease"`
	Bucket       bucket                          `json:"bucket"`
	Mailbox      mailbox                         `json:"mailbox"`
	World        world                           `json:"world"`
	Ledger       ledger                          `json:"ledger"`
	Outcome      outcome                         `json:"outcome"`
	Replicas     replicas                        `json:"replicas"`
	Forward      forwardState                    `json:"forward"`
	Controls     lcState                         `json:"controls"`
	Suspends     suspendState                    `json:"suspends"`
}

type roleRecord struct {
	Kind       string `json:"kind"`
	Session    string `json:"session"`
	Process    string `json:"process"`
	Epoch      int64  `json:"epoch"`
	HandedBack bool   `json:"handedBack"`
	Tenure     int64  `json:"tenure"`
}

type pair struct {
	Generation int64 `json:"generation"`
	Count      int64 `json:"count"`
}

type holder struct {
	Session    string `json:"session"`
	Process    string `json:"process"`
	Generation int64  `json:"generation"`
	Epoch      int64  `json:"epoch"`
	Tenure     int64  `json:"tenure"`
}

func (h holder) pair() pair { return pair{Generation: h.Generation, Count: h.Epoch} }

type request struct {
	Holder holder `json:"holder"`
	Read   pair   `json:"read"`
}

type commit struct {
	Holder holder `json:"holder"`
	Prior  int64  `json:"prior"`
}

type commitAttempt struct {
	Dest    string  `json:"dest"`
	Role    string  `json:"role"`
	Request request `json:"request"`
	Result  string  `json:"result"`
	Prior   int64   `json:"prior"`
}

type epochRaise struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

type owner struct {
	Attempt string `json:"attempt"`
	Session string `json:"session"`
	Seq     int64  `json:"seq"`
}

type refuser struct {
	Holder string `json:"holder"`
	Pair   pair   `json:"pair"`
}

type slot struct {
	Kind      string  `json:"kind"`
	Seq       int64   `json:"seq"`
	Pub       int64   `json:"pub"`
	ReadState string  `json:"readState"`
	Nonce     int64   `json:"nonce"`
	Marker    bool    `json:"marker"`
	Notice    bool    `json:"notice"`
	By        refuser `json:"by"`
}

type retentionRange struct {
	From    int64 `json:"from"`
	Through int64 `json:"through"`
	History int64 `json:"history"`
}

type descriptor struct {
	From     int64          `json:"from"`
	Through  int64          `json:"through"`
	Identity retentionRange `json:"identity"`
}

func (d descriptor) covers(s int64) bool { return d.Through > 0 && d.From < s && s <= d.Through }

type project struct {
	Handled   int64      `json:"handled"`
	Floor     int64      `json:"floor"`
	Exposed   int64      `json:"exposed"`
	Uncertain int64      `json:"uncertain"`
	Owner     owner      `json:"owner"`
	Slot      slot       `json:"slot"`
	Range     descriptor `json:"range"`
}

type activation struct {
	ID      int64      `json:"id"`
	Phase   string     `json:"phase"`
	Base    roleRecord `json:"base"`
	Expired bool       `json:"expired"`
}

type lease struct {
	State        string             `json:"state"`
	Holder       string             `json:"holder"`
	Process      string             `json:"process"`
	Pair         pair               `json:"pair"`
	Projects     map[string]project `json:"projects"`
	Side         string             `json:"side"`
	SideSeq      int64              `json:"sideSeq"`
	Marked       bool               `json:"marked"`
	Conservative bool               `json:"conservative"`
	Gated        bool               `json:"gated"`
	Boundary     int64              `json:"boundary"`
	Activation   activation         `json:"activation"`
	Rev          int64              `json:"rev"`
}

type position struct {
	Seq     int64 `json:"seq"`
	History int64 `json:"history"`
}

func (p position) notBefore(q position) bool {
	return p.History > q.History || p.History == q.History && p.Seq >= q.Seq
}

type record struct {
	Project    string   `json:"project"`
	Seq        int64    `json:"seq"`
	History    int64    `json:"history"`
	Original   position `json:"original"`
	Generation int64    `json:"generation"`
	State      string   `json:"state"`
	Uncertain  bool     `json:"uncertain"`
	Answered   bool     `json:"answered"`
	Owed       bool     `json:"owed"`
	Ended      bool     `json:"ended"`
	Bound      bool     `json:"bound"`
	Origin     string   `json:"origin"`
	Rebuilt    bool     `json:"rebuilt"`
}

type forwardState struct {
	Started  bool                   `json:"started"`
	Turn     int64                  `json:"turn"`
	Barrier  int64                  `json:"barrier"`
	Count    int64                  `json:"count"`
	Switched bool                   `json:"switched"`
	Sends    map[int64]forwardSend  `json:"sends"`
	Frames   map[int64]forwardFrame `json:"frames"`
	Observed []forwardObservation   `json:"observed"`
}

type forwardSend struct {
	Form  string       `json:"form"`
	State string       `json:"state"`
	Frame int64        `json:"frame"`
	Moved forwardMoved `json:"moved"`
}

type forwardMoved struct {
	Frame int64 `json:"frame"`
	Seen  int64 `json:"seen"`
}

type forwardFrame struct {
	ID  int64 `json:"id"`
	Own bool  `json:"own"`
}

type forwardObservation struct {
	Pub int64 `json:"pub"`
	At  int64 `json:"at"`
}

type stamp struct {
	Kind  string `json:"kind"`
	Gen   int64  `json:"gen"`
	Nonce int64  `json:"nonce"`
}

type generationKeys struct {
	Lease    bool    `json:"lease"`
	Complete bool    `json:"complete"`
	Writes   []int64 `json:"writes"`
	Rev      int64   `json:"rev"`
}

type bucket struct {
	Purged      []int64                  `json:"purged"`
	Left        []int64                  `json:"left"`
	Silent      []int64                  `json:"silent"`
	Records     map[int64]record         `json:"records"`
	Generations map[int64]generationKeys `json:"generations"`
	Stamp       stamp                    `json:"stamp"`
	StampRev    int64                    `json:"stampRev"`
	Seq         int64                    `json:"seq"`
	Nonce       int64                    `json:"nonce"`
	Pubs        int64                    `json:"pubs"`
}

type entry struct {
	Kind    string `json:"kind"`
	Project string `json:"project"`
	Pub     int64  `json:"pub"`
	Age     int64  `json:"age"`
	TTL     string `json:"ttl"`
	Present bool   `json:"present"`
	Indexed bool   `json:"indexed"`
	GapSeq  int64  `json:"gapSeq"`
	History int64  `json:"history"`
}

type notice struct {
	Pub       int64    `json:"pub"`
	Nonce     int64    `json:"nonce"`
	Reason    string   `json:"reason"`
	ReadState string   `json:"readState"`
	Original  position `json:"original"`
}

type deadLetter struct {
	Pub     int64   `json:"pub"`
	Seq     int64   `json:"seq"`
	History int64   `json:"history"`
	By      refuser `json:"by"`
}

type mailbox struct {
	History     int64           `json:"history"`
	Base        int64           `json:"base"`
	Tail        int64           `json:"tail"`
	Entries     map[int64]entry `json:"entries"`
	Notices     []notice        `json:"notices"`
	DeadLetters []deadLetter    `json:"deadLetters"`
}

type genObject struct {
	Generation int64  `json:"generation"`
	State      string `json:"state"`
	From       int64  `json:"from"`
	Stamp      stamp  `json:"stamp"`
}

type snapshot struct {
	Lease     lease      `json:"lease"`
	Bucket    bucket     `json:"bucket"`
	Decisions []decision `json:"decisions"`
}

type attempt struct {
	Session string `json:"session"`
	Pair    pair   `json:"pair"`
	Pub     int64  `json:"pub"`
	Seq     int64  `json:"seq"`
	Project string `json:"project"`
	State   string `json:"state"`
}

type delivery struct {
	Pub     int64  `json:"pub"`
	Project string `json:"project"`
	Kind    string `json:"kind"`
}

type host struct {
	Position map[string]int64 `json:"position"`
	Log      []delivery       `json:"log"`
	Ranges   []retentionRange `json:"ranges"`
}

type world struct {
	Object   genObject          `json:"object"`
	Token    int64              `json:"token"`
	Objects  []genObject        `json:"objects"`
	Snapshot snapshot           `json:"snapshot"`
	Attempts map[string]attempt `json:"attempts"`
	Gate     string             `json:"gate"`
	Exposed  []int64            `json:"exposed"`
	Listener string             `json:"listener"`
	Outside  string             `json:"outside"`
	Host     host               `json:"host"`
}

type decision struct {
	Pub       int64   `json:"pub"`
	Project   string  `json:"project"`
	Kind      string  `json:"kind"`
	ReadState string  `json:"readState"`
	Nonce     int64   `json:"nonce"`
	By        refuser `json:"by"`
}

type answer struct {
	Seq        int64  `json:"seq"`
	History    int64  `json:"history"`
	Generation int64  `json:"generation"`
	Project    string `json:"project"`
}

type ledger struct {
	Decisions []decision       `json:"decisions"`
	Erased    []decision       `json:"erased"`
	Older     []decision       `json:"older"`
	Pairs     []pair           `json:"pairs"`
	Answers   map[int64]answer `json:"answers"`
	Answered  []int64          `json:"answered"`
	Pages     int64            `json:"pages"`
	Span      int64            `json:"span"`
}

type outcome struct {
	Name       string `json:"name"`
	Result     string `json:"result"`
	Who        string `json:"who"`
	Pair       pair   `json:"pair"`
	Holder     string `json:"holder"`
	LeasePair  pair   `json:"leasePair"`
	Project    string `json:"project"`
	Seq        int64  `json:"seq"`
	Pub        int64  `json:"pub"`
	Generation int64  `json:"generation"`
	Before     int64  `json:"before"`
	After      int64  `json:"after"`
	Position   int64  `json:"position"`
	Credit     bool   `json:"credit"`
	Decided    bool   `json:"decided"`
	Covered    bool   `json:"covered"`
	Valid      bool   `json:"valid"`

	Attempt string    `json:"attempt"`
	Proof   string    `json:"proof"`
	Helper  int64     `json:"helper"`
	Copy    genObject `json:"copy"`
	Refused bool      `json:"refused"`
}

type paused struct {
	Project string `json:"project"`
	Seq     int64  `json:"seq"`
	Rev     int64  `json:"rev"`
}

type scan struct {
	Project  string  `json:"project"`
	Target   int64   `json:"target"`
	Start    int64   `json:"start"`
	Position int64   `json:"position"`
	Base     project `json:"base"`
	History  int64   `json:"history"`
	Rev      int64   `json:"rev"`
}

type attemptRun struct {
	State      string `json:"state"`
	Generation int64  `json:"generation"`
	Rev        int64  `json:"rev"`
	Stamp      stamp  `json:"stamp"`
	Write      int64  `json:"write"`
	Ack        int64  `json:"ack"`
}

type helper struct {
	Stamp stamp `json:"stamp"`
	Token int64 `json:"token"`
	Rev   int64 `json:"rev"`
}

type replicas struct {
	Serving    bool             `json:"serving"`
	Recovering bool             `json:"recovering"`
	Expiry     paused           `json:"expiry"`
	Scan       scan             `json:"scan"`
	Attempt    attemptRun       `json:"attempt"`
	Helpers    map[int64]helper `json:"helpers"`
}

var claimVariables = []string{
	"answered", "backup", "clock", "committed", "given", "inflight", "lastCommit", "phase", "raises", "routeCommits", "store", "stored",
}

var leaseVariables = slices.Concat(claimVariables, []string{"bucket", "forward", "lease", "ledger", "mailbox", "outcome", "replicas", "world"})

var stateVariables = slices.Sorted(slices.Values(slices.Concat(leaseVariables, []string{"controls", "focus", "suspends"})))

func (r roleRecord) servedEpoch() int64 {
	if r.Kind == "claim" {
		return r.Epoch
	}
	return 0
}

type decodedState struct {
	modelState
	index  int
	action string
	picks  modelreplay.Record
}

func (s decodedState) step() string {
	if s.action == "" {
		return s.Outcome.Name
	}
	return s.action
}

func decodeTrace(t *testing.T, trace modelreplay.Trace) []decodedState {
	t.Helper()
	return decodeVariables(t, trace, stateVariables)
}

func decodeVariables(t *testing.T, trace modelreplay.Trace, want []string) []decodedState {
	t.Helper()
	if !sameSet(trace.Vars, want) {
		t.Fatalf("%s: variables %v, want %v", trace.Name, trace.Vars, want)
	}
	states := make([]decodedState, 0, len(trace.States))
	for _, state := range trace.States {
		vars := make(map[string]any, len(state.Vars))
		for name, value := range state.Vars {
			v, err := plain(value)
			if err != nil {
				t.Fatalf("%s state %d: variable %s: %v", trace.Name, state.Index, name, err)
			}
			vars[name] = v
		}
		data, err := json.Marshal(vars)
		if err != nil {
			t.Fatalf("%s state %d: %v", trace.Name, state.Index, err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		decoded := decodedState{index: state.Index, action: state.Action, picks: state.NondetPicks}
		if err := decoder.Decode(&decoded.modelState); err != nil {
			t.Fatalf("%s state %d: decode the model state: %v", trace.Name, state.Index, err)
		}
		states = append(states, decoded)
	}
	return states
}

func plain(value modelreplay.Value) (any, error) {
	switch v := value.(type) {
	case bool, string:
		return v, nil
	case *big.Int:
		if !v.IsInt64() {
			return nil, fmt.Errorf("integer %s is out of range", v)
		}
		return v.Int64(), nil
	case modelreplay.List:
		return plainElements(v)
	case modelreplay.Set:
		return plainElements(v)
	case modelreplay.Record:
		out := make(map[string]any, len(v))
		for key, item := range v {
			p, err := plain(item)
			if err != nil {
				return nil, fmt.Errorf("field %s: %w", key, err)
			}
			out[key] = p
		}
		return out, nil
	case modelreplay.Map:
		out := make(map[string]any, len(v))
		for _, entry := range v {
			var key string
			switch k := entry.Key.(type) {
			case string:
				key = k
			case *big.Int:
				key = k.String()
			default:
				return nil, fmt.Errorf("map key %v is neither a string nor an integer", entry.Key)
			}
			p, err := plain(entry.Value)
			if err != nil {
				return nil, fmt.Errorf("key %s: %w", key, err)
			}
			out[key] = p
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unexpected ITF value %T", value)
	}
}

func plainElements(values []modelreplay.Value) ([]any, error) {
	out := make([]any, 0, len(values))
	for _, value := range values {
		p, err := plain(value)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func pickString(state decodedState, name string) (string, error) {
	pick, ok := state.picks[name].(modelreplay.Variant)
	value, isString := pick.Value.(string)
	if !ok || pick.Tag != "Some" || !isString {
		return "", fmt.Errorf("expected a string in nondeterministic pick %s, got %v", name, state.picks[name])
	}
	return value, nil
}

func maxTenure[T any](items []T, tenure func(T) int64) int64 {
	var highest int64
	for _, item := range items {
		highest = max(highest, tenure(item))
	}
	return highest
}

func commitTenure(c commit) int64 { return c.Holder.Tenure }
func holderTenure(h holder) int64 { return h.Tenure }

func pairBelow(a, b pair) bool {
	return a.Generation < b.Generation || (a.Generation == b.Generation && a.Count < b.Count)
}

func formerHolderAfterTheNewHoldersFirstCommit(s modelState) string {
	for _, dest := range slices.Sorted(maps.Keys(s.Committed)) {
		for _, role := range slices.Sorted(maps.Keys(s.Committed[dest])) {
			for _, c := range s.Committed[dest][role] {
				if c.Holder.Tenure < c.Prior {
					return fmt.Sprintf("at %s, %s's effect of epoch %v (tenure %d) committed after an effect of tenure %d had",
						dest, role, c.Holder.pair(), c.Holder.Tenure, c.Prior)
				}
			}
		}
	}
	return ""
}

func formerHolderAtAnEnvoyRouteAfterTheAnswer(s modelState) string {
	for _, role := range slices.Sorted(maps.Keys(s.RouteCommits)) {
		for _, c := range s.RouteCommits[role] {
			if c.Holder.Tenure < c.Prior {
				return fmt.Sprintf("at an Envoy route, %s's effect of epoch %d (tenure %d) committed after Envoy answered tenure %d",
					role, c.Holder.Epoch, c.Holder.Tenure, c.Prior)
			}
		}
	}
	return ""
}

func epochRepeatsOrFalls(s modelState) string {
	for _, role := range slices.Sorted(maps.Keys(s.Given)) {
		given := s.Given[role]
		for i := 1; i < len(given); i++ {
			if given[i] <= given[i-1] {
				return fmt.Sprintf("%s was given epoch %d after epoch %d", role, given[i], given[i-1])
			}
		}
		if rec := s.Store[role]; s.Phase == "serving" && rec.Kind == "claim" && (len(given) == 0 || rec.Epoch != given[len(given)-1]) {
			return fmt.Sprintf("Envoy serves %s's claim at epoch %d, and the epochs given to it are %v", role, rec.Epoch, given)
		}
	}
	return ""
}

const leaseRole = "r1"

var receiptActions = []string{"receipt", "staleReceipt", "completeAttempt", "cancelReceipt", "scanPage"}

var sees = map[string][]string{"s1": {"a", "b"}, "s2": {"a"}}

func liveDecisions(s modelState) []decision {
	return slices.DeleteFunc(slices.Clone(s.Ledger.Decisions), func(d decision) bool { return slices.Contains(s.Ledger.Erased, d) })
}

func decidedPub(s modelState, pub int64) bool {
	return slices.ContainsFunc(liveDecisions(s), func(d decision) bool { return d.Pub == pub })
}

func seqOf(s modelState, pub int64) int64 {
	var found int64
	for seq, e := range s.Mailbox.Entries {
		if e.Kind == "data" && e.Pub == pub {
			found = max(found, seq)
		}
	}
	return found
}

func dataOf(s modelState, p string) []int64 {
	var seqs []int64
	for seq, e := range s.Mailbox.Entries {
		if e.Kind == "data" && e.Project == p {
			seqs = append(seqs, seq)
		}
	}
	slices.Sort(seqs)
	return seqs
}

func keysOf(s modelState, generation int64) generationKeys {
	return s.Bucket.Generations[generation]
}

func attemptsOn(s modelState, pub int64) []attempt {
	var on []attempt
	for _, id := range slices.Sorted(maps.Keys(s.World.Attempts)) {
		if a := s.World.Attempts[id]; a.Pub == pub {
			on = append(on, a)
		}
	}
	return on
}

func noticesOf(s modelState, pub int64, original position) []notice {
	return slices.DeleteFunc(slices.Clone(s.Mailbox.Notices), func(n notice) bool { return n.Pub != pub || n.Original != original || original == position{} })
}

func lostMarker(kind string) bool { return kind == "loss" || kind == "bound" }

func gapKind(kind string) bool { return kind == "expired" || kind == "lost" }

func leaseEpochRepeatsOrFalls(s modelState) string {
	ps := s.Ledger.Pairs
	for i := 1; i < len(ps); i++ {
		if !pairBelow(ps[i-1], ps[i]) {
			return fmt.Sprintf("the lease granted %v after %v", ps[i], ps[i-1])
		}
	}
	if s.Replicas.Serving && s.Lease.State == "active" && len(ps) > 0 && s.Lease.Pair != ps[len(ps)-1] {
		return fmt.Sprintf("a replica serves the lease at %v, and the latest pair granted is %v", s.Lease.Pair, ps[len(ps)-1])
	}
	return ""
}

func leaseAtOrBelowLegacy(s modelState) string {
	if s.Lease.State != "active" {
		return ""
	}
	var legacy int64
	if given := s.Given[leaseRole]; len(given) > 0 {
		legacy = given[len(given)-1]
	}
	if !pairBelow(pair{Count: legacy}, s.Lease.Pair) {
		return fmt.Sprintf("the Active lease's pair %v is not above the legacy epoch %d", s.Lease.Pair, legacy)
	}
	return ""
}

func bothSidesServe(s modelState) string {
	if s.Lease.State == "active" && s.World.Listener == "open" {
		return "the lease is Active while the listener's legacy gate for the role is open"
	}
	return ""
}

func formerHolderMovesProgress(s modelState) string {
	o := s.Outcome
	if slices.Contains(receiptActions, o.Name) && o.After > o.Before && (o.Who != o.Holder || o.Pair != o.LeasePair) {
		return fmt.Sprintf("%s of %s at %v moved %s's position from %d to %d while %s held the lease at %v",
			o.Name, o.Who, o.Pair, o.Project, o.Before, o.After, o.Holder, o.LeasePair)
	}
	return ""
}

func progressForUnseenProject(s modelState) string {
	o := s.Outcome
	if slices.Contains(receiptActions, o.Name) && o.After > o.Before && !slices.Contains(sees[o.Who], o.Project) {
		return fmt.Sprintf("%s of %s moved the position of project %s, which its token does not see", o.Name, o.Who, o.Project)
	}
	return ""
}

func secondDecision(s modelState) string {
	byPub := map[int64]decision{}
	for _, d := range liveDecisions(s) {
		if first, ok := byPub[d.Pub]; ok && first != d {
			return fmt.Sprintf("publication %d got the decisions %+v and %+v", d.Pub, first, d)
		}
		byPub[d.Pub] = d
	}
	return ""
}

func decisionMissesSender(s modelState) string {
	for _, d := range liveDecisions(s) {
		if !gapKind(d.Kind) && d.Kind != "refused" {
			continue
		}
		noticed := slices.ContainsFunc(s.Mailbox.Notices, func(n notice) bool { return n.Pub == d.Pub && n.Nonce == d.Nonce })
		pending := false
		for _, pr := range s.Lease.Projects {
			pending = pending || (pr.Slot.Pub == d.Pub && pr.Slot.Nonce == d.Nonce)
		}
		if !noticed && !pending && !s.Bucket.Records[d.Pub].Owed {
			return fmt.Sprintf("the %s decision on publication %d has neither a stored notice, a pending slot nor a record that owes it", d.Kind, d.Pub)
		}
	}
	return ""
}

func toldDecisionMadeAgain(s modelState) string {
	for pub, r := range s.Bucket.Records {
		told := noticesOf(s, pub, r.Original)
		if len(told) > 1 {
			return fmt.Sprintf("the sender of publication %d holds the notices %+v", pub, told)
		}
		for _, d := range liveDecisions(s) {
			if d.Pub == pub && len(told) == 1 && told[0].Reason != d.Kind {
				return fmt.Sprintf("publication %d is decided %s after its sender was told %s", pub, d.Kind, told[0].Reason)
			}
		}
	}
	return ""
}

func answeredWriteLost(s modelState) string {
	if !s.Replicas.Serving {
		return ""
	}
	writes := keysOf(s, s.Bucket.Stamp.Gen).Writes
	for _, w := range s.Ledger.Answered {
		if !slices.Contains(writes, w) {
			return fmt.Sprintf("a replica serves generation %d, which lacks the answered write %d", s.Bucket.Stamp.Gen, w)
		}
	}
	return ""
}

func staleWriteChangesCurrentGeneration(s modelState) string {
	o := s.Outcome
	if o.Name == "attemptWrite" && o.Result == "current" && o.Generation != s.World.Object.Generation {
		return fmt.Sprintf("an attempt of generation %d wrote the lease key of generation %d", o.Generation, s.World.Object.Generation)
	}
	return ""
}

func servesIncompleteGeneration(s modelState) string {
	if !s.Replicas.Serving {
		return ""
	}
	g := s.Bucket.Stamp.Gen
	k := keysOf(s, g)
	if s.Bucket.Stamp.Kind != "serving" || !k.Complete {
		return fmt.Sprintf("a replica serves under the stamp %+v, whose generation's keys are %+v", s.Bucket.Stamp, k)
	}
	if k.Lease {
		return ""
	}
	for _, older := range slices.Sorted(maps.Keys(s.Bucket.Generations)) {
		if older < g && s.Bucket.Generations[older].Lease {
			return fmt.Sprintf("a replica serves generation %d, which has no lease key, while generation %d holds one", g, older)
		}
	}
	return ""
}

func creditPastUndecidedCopy(s modelState) string {
	return passesUndecidedCopy(s, "handled position", func(pr project) int64 { return pr.Handled })
}

func expiryPastUndecidedCopy(s modelState) string {
	return passesUndecidedCopy(s, "expiry floor", func(pr project) int64 { return pr.Floor })
}

func passesUndecidedCopy(s modelState, what string, bound func(project) int64) string {
	for _, p := range slices.Sorted(maps.Keys(s.Lease.Projects)) {
		at := bound(s.Lease.Projects[p])
		for _, seq := range dataOf(s, p) {
			if pub := s.Mailbox.Entries[seq].Pub; seq <= at && !decidedPub(s, pub) {
				return fmt.Sprintf("project %s's %s %d passes the undecided copy %d (publication %d)", p, what, at, seq, pub)
			}
		}
	}
	return ""
}

func handledRaisedWithoutReceipt(s modelState) string {
	o := s.Outcome
	if o.After > o.Before && !slices.Contains(receiptActions, o.Name) && o.Name != "refusalMove" {
		return fmt.Sprintf("%s raised %s's handled position from %d to %d", o.Name, o.Project, o.Before, o.After)
	}
	return ""
}

func gapWithoutEvidence(s modelState) string {
	if s.Replicas.Recovering {
		return ""
	}
	for _, d := range liveDecisions(s) {
		if !gapKind(d.Kind) {
			continue
		}
		pr := s.Lease.Projects[d.Project]
		var held []int64
		for seq, e := range s.Mailbox.Entries {
			if e.Pub == d.Pub && e.Project == d.Project {
				held = append(held, seq)
			}
		}
		r, recorded := s.Bucket.Records[d.Pub]
		unplaced := d.Kind == "lost" && recorded && r.Seq == 0
		needed := pr.Slot.Pub != d.Pub && !r.Owed && (unplaced || slices.ContainsFunc(held, func(seq int64) bool { return seq > pr.Handled }))
		evidence := slices.ContainsFunc(held, func(seq int64) bool {
			e := s.Mailbox.Entries[seq]
			return (e.Present && e.Kind != "data") || pr.Range.covers(seq)
		})
		if needed && !evidence {
			return fmt.Sprintf("the %s gap of publication %d above %s's handled position %d has no stored marker and no descriptor", d.Kind, d.Pub, d.Project, pr.Handled)
		}
	}
	return ""
}

func protectedOriginalDropped(s modelState) string {
	for _, p := range slices.Sorted(maps.Keys(s.Lease.Projects)) {
		pr := s.Lease.Projects[p]
		for _, seq := range dataOf(s, p) {
			if seq > pr.Handled && !pr.Range.covers(seq) && !s.Mailbox.Entries[seq].Present {
				return fmt.Sprintf("copy %d of project %s is gone above its handled position %d and outside its descriptor", seq, p, pr.Handled)
			}
		}
	}
	return ""
}

func lossMarkerAtOldCoordinate(s modelState) string {
	for seq, e := range s.Mailbox.Entries {
		if lostMarker(e.Kind) && e.GapSeq != seq {
			return fmt.Sprintf("the loss marker at %d of publication %d names sequence %d", seq, e.Pub, e.GapSeq)
		}
	}
	return ""
}

func laterMailBeforeGap(s modelState) string {
	for _, d := range liveDecisions(s) {
		if !gapKind(d.Kind) || seqOf(s, d.Pub) > 0 {
			continue
		}
		if r, ok := s.Bucket.Records[d.Pub]; ok && (r.Origin == "old_record" && !slices.Contains(s.Ledger.Older, d) || r.Seq > 0 && r.Seq <= s.Lease.Projects[d.Project].Handled) {
			continue
		}
		for seq, e := range s.Mailbox.Entries {
			if e.Kind != "data" || e.Project != d.Project || seq <= s.Mailbox.Base {
				continue
			}
			marked := false
			for t, m := range s.Mailbox.Entries {
				marked = marked || (t < seq && m.Kind != "data" && m.Pub == d.Pub)
			}
			if !marked {
				return fmt.Sprintf("publication %d of project %s is stored at %d, after the recovered tail %d, before the marker of the %s publication %d",
					e.Pub, e.Project, seq, s.Mailbox.Base, d.Kind, d.Pub)
			}
		}
	}
	return ""
}

func decidedCopyAsData(s modelState) string {
	if o := s.Outcome; o.Name == "deliver" && o.Result == "data" && o.Decided {
		return fmt.Sprintf("the decided copy %d (publication %d) reached the holder as data", o.Seq, o.Pub)
	}
	return ""
}

func retainedCopyWithoutRecord(s modelState) string {
	if s.Replicas.Recovering {
		return ""
	}
	for seq, e := range s.Mailbox.Entries {
		if e.Kind != "data" || !e.Present {
			continue
		}
		if _, ok := s.Bucket.Records[e.Pub]; !ok && !decidedPub(s, e.Pub) {
			return fmt.Sprintf("copy %d (publication %d) is retained with no admission record and no decision", seq, e.Pub)
		}
	}
	return ""
}

func hostMissesWidenedCoverage(s modelState) string {
	for _, p := range slices.Sorted(maps.Keys(s.Lease.Projects)) {
		d := s.Lease.Projects[p].Range
		if d.Through == 0 || !slices.Contains(s.World.Host.Ranges, d.Identity) {
			continue
		}
		for seq := d.From + 1; seq <= d.Through; seq++ {
			if !slices.ContainsFunc(s.World.Host.Ranges, func(r retentionRange) bool { return r.From < seq && seq <= r.Through }) {
				return fmt.Sprintf("the host accepted %s's range identity %+v and received no gap for %d of its descriptor (%d, %d]", p, d.Identity, seq, d.From, d.Through)
			}
		}
	}
	return ""
}

func evidenceOutlivesCompactionLag(s modelState) string {
	for seq, e := range s.Mailbox.Entries {
		if e.Age >= 3 && e.Present && !s.Lease.Projects[e.Project].Range.covers(seq) {
			return fmt.Sprintf("copy %d of project %s stayed eligible past the compaction lag", seq, e.Project)
		}
	}
	return ""
}

func continuationOverrunsItsPages(s modelState) string {
	open := s.Replicas.Scan.Target > 0
	if s.Ledger.Pages > s.Ledger.Span || open && s.Ledger.Pages == s.Ledger.Span {
		return fmt.Sprintf("a prefix continuation scanned %d pages of a prefix that spans %d, and is open: %t", s.Ledger.Pages, s.Ledger.Span, open)
	}
	return ""
}

func answerWithoutStoredCopy(s modelState) string {
	o := s.Outcome
	if !slices.Contains([]string{"publish", "publishDuplicate", "writeIndex", "retrySend"}, o.Name) || o.Result != "stored" {
		return ""
	}
	e, ok := s.Mailbox.Entries[o.Seq]
	held := decidedPub(s, o.Pub) || ok && e.Kind != "marker" && e.Pub == o.Pub
	if !held || o.Generation != s.Lease.Pair.Generation {
		return fmt.Sprintf("%s answered publication %d stored at %d under generation %d; the stream holds %+v and the lease is at generation %d",
			o.Name, o.Pub, o.Seq, o.Generation, e, s.Lease.Pair.Generation)
	}
	return ""
}

func refusalPassedWithoutDeadLetter(s modelState) string {
	for _, d := range liveDecisions(s) {
		if d.Kind != "refused" {
			continue
		}
		if seq := seqOf(s, d.Pub); seq > 0 && seq <= s.Lease.Projects[d.Project].Handled && !slices.ContainsFunc(s.Mailbox.DeadLetters, func(x deadLetter) bool { return x.Pub == d.Pub }) {
			return fmt.Sprintf("project %s's position passed the refused copy %d with no dead-letter record", d.Project, seq)
		}
	}
	return ""
}

func refusalEarnsCredit(s modelState) string {
	live := liveDecisions(s)
	for _, d := range live {
		if d.Kind == "refused" && slices.ContainsFunc(live, func(e decision) bool { return e.Pub == d.Pub && e.Kind == "handled" }) {
			return fmt.Sprintf("the refused publication %d earned handled credit", d.Pub)
		}
	}
	return ""
}

func authorityAfterExpiry(s modelState) string {
	o := s.Outcome
	if (o.Name == "inputClaim" || o.Name == "replayClaim") && o.Result == "authorized" && o.Covered {
		return fmt.Sprintf("%s authorized sequence %d, which committed expiry covers", o.Name, o.Seq)
	}
	return ""
}

func falseKnownUnread(s modelState) string {
	for _, d := range liveDecisions(s) {
		if d.ReadState != "unread" {
			continue
		}
		for _, a := range attemptsOn(s, d.Pub) {
			if a.State != "ended" {
				return fmt.Sprintf("publication %d's %s notice claims known unread while a native attempt is %s", d.Pub, d.Kind, a.State)
			}
		}
		if slices.Contains(s.World.Exposed, seqOf(s, d.Pub)) {
			return fmt.Sprintf("publication %d's %s notice claims known unread though a legacy path showed it", d.Pub, d.Kind)
		}
	}
	return ""
}

func liveAttemptUncovered(s modelState) string {
	for _, id := range slices.Sorted(maps.Keys(s.World.Attempts)) {
		a := s.World.Attempts[id]
		pr := s.Lease.Projects[a.Project]
		bound := pr.Uncertain
		if pr.Owner.Attempt == id {
			bound = max(pr.Exposed, pr.Uncertain)
		}
		r, recorded := s.Bucket.Records[a.Pub]
		if a.State != "ended" && a.Seq > pr.Handled && a.Seq > bound && !(recorded && r.Uncertain) {
			return fmt.Sprintf("attempt %s on sequence %d is %s above its bound %d (E=%d, K=%d, O=%q) and handled position %d",
				id, a.Seq, a.State, bound, pr.Exposed, pr.Uncertain, pr.Owner.Attempt, pr.Handled)
		}
	}
	return ""
}

func cancellationWithoutProof(s modelState) string {
	for _, d := range liveDecisions(s) {
		if d.Kind != "cancelled" {
			continue
		}
		for _, a := range attemptsOn(s, d.Pub) {
			if a.State != "ended" {
				return fmt.Sprintf("publication %d was cancelled while a native attempt on it is %s", d.Pub, a.State)
			}
		}
	}
	return ""
}

func controlBreaks(property string) func(modelState) string {
	return func(s modelState) string {
		if lcProperty(s.Controls, s.World.Object.Generation, property) {
			return ""
		}
		return fmt.Sprintf("after %+v, the CONTROL keys are %+v", s.Controls.Event, s.Controls.Keys)
	}
}

func forwardRecordIsWrong(s modelState) string {
	var open, last int64
	for _, x := range s.Forward.Sends {
		if x.Form == "legacy" && x.State == "accepting" {
			open++
		}
	}
	for _, o := range s.Forward.Observed {
		if x := s.Forward.Sends[o.Pub]; x.Form == "legacy" && x.State == "stored" {
			last = max(last, o.At)
		}
	}
	if s.Forward.Count != open || s.Forward.Barrier != last {
		return fmt.Sprintf("the forward record counts %d forwards with barrier %d; %d legacy-form forwards are open, and the last copy of another writer that settled one was seen at %d",
			s.Forward.Count, s.Forward.Barrier, open, last)
	}
	return ""
}

func prefixedForwardStored(s modelState) bool {
	return slices.ContainsFunc(s.Forward.Observed, func(o forwardObservation) bool {
		x := s.Forward.Sends[o.Pub]
		return x.Form == "prefixed" && x.State == "stored"
	})
}

func cancelledInputAdmitted(s modelState) string {
	for _, d := range liveDecisions(s) {
		if d.Kind == "cancelled" && slices.ContainsFunc(attemptsOn(s, d.Pub), func(a attempt) bool { return a.State == "admitted" }) {
			return fmt.Sprintf("publication %d was cancelled and a native attempt admitted it", d.Pub)
		}
	}
	return ""
}

func validClaimRefused(s modelState) string {
	if o := s.Outcome; o.Name == "inputClaim" && o.Valid && o.Result != "authorized" {
		return fmt.Sprintf("an otherwise-valid claim of sequence %d answered %s", o.Seq, o.Result)
	}
	return ""
}

func noticeChangesReadState(s modelState) string {
	for _, n := range s.Mailbox.Notices {
		if !slices.ContainsFunc(s.Ledger.Decisions, func(d decision) bool { return d.Pub == n.Pub && d.Nonce == n.Nonce && d.ReadState == n.ReadState }) {
			return fmt.Sprintf("the notice %+v carries a read state its decision did not freeze", n)
		}
	}
	return ""
}

func activatingGrantsAuthority(s modelState) string {
	if s.Lease.State != "active" && (s.Lease.Holder != "" || s.Lease.Pair != pair{}) {
		return fmt.Sprintf("a %s lease names holder %q at %v", s.Lease.State, s.Lease.Holder, s.Lease.Pair)
	}
	return ""
}

func holderChanged(s modelState) bool {
	for _, answered := range s.Answered {
		for _, h := range answered {
			if h.Session != answered[0].Session || h.Process != answered[0].Process {
				return true
			}
		}
	}
	return false
}

func restoredAndRaised(s modelState) bool {
	for role, raises := range s.Raises {
		for _, r := range raises {
			if slices.ContainsFunc(s.Given[role], func(e int64) bool { return r.From < e && e < r.To }) {
				return true
			}
		}
	}
	return false
}

func refusedByTheEpochItRead(s modelState) bool {
	last, q := s.LastCommit, s.LastCommit.Request
	if last.Result != "refused" || !pairBelow(q.Holder.pair(), q.Read) || s.Stored[last.Dest][last.Role] != q.Holder.pair() {
		return false
	}
	return !slices.ContainsFunc(s.Committed[last.Dest][last.Role], func(c commit) bool { return !pairBelow(c.Holder.pair(), q.Read) })
}

func formerHolderCommitsInsideOneRead(s modelState) bool {
	last, q := s.LastCommit, s.LastCommit.Request
	return last.Result == "committed" && q.Holder.Tenure < maxTenure(s.Answered[last.Role], holderTenure) &&
		!pairBelow(q.Holder.pair(), q.Read) && last.Prior <= q.Holder.Tenure
}

func leaseMigrated(s modelState) bool {
	return s.Lease.State == "active" && len(s.Given[leaseRole]) > 0
}

func generationMovedTwice(s modelState) bool {
	return s.Replicas.Serving && s.World.Object.Generation >= 3
}

func senderNotified(s modelState) bool {
	return slices.ContainsFunc(s.Mailbox.Notices, func(n notice) bool { return n.Nonce > 4 })
}

func descriptorWidened(s modelState) bool {
	for _, pr := range s.Lease.Projects {
		if slices.ContainsFunc(s.World.Host.Ranges, func(r retentionRange) bool { return r.From == pr.Range.From && r.Through < pr.Range.Through }) {
			return true
		}
	}
	return false
}

func lossMarkerStored(s modelState) bool {
	for _, e := range s.Mailbox.Entries {
		if lostMarker(e.Kind) {
			return true
		}
	}
	return false
}

func knownDecisionKept(s modelState) bool {
	return s.Outcome.Name == "reconcileRecord" && s.Outcome.Result != "lost" && slices.ContainsFunc(s.Ledger.Erased, func(d decision) bool {
		return d.Pub == s.Outcome.Pub && d.Kind == s.Outcome.Result
	})
}

func ownerReplaced(s modelState) bool {
	for _, pr := range s.Lease.Projects {
		if pr.Owner.Attempt != "" && pr.Uncertain > 0 {
			return true
		}
	}
	return false
}

const readRuleKey = "read rule"

func stepRuleKey(action string) string { return "step rule: " + action }

func checkStep(before, after decodedState, counts map[string]int) error {
	if after.Clock < before.Clock {
		return fmt.Errorf("the clock went back from %d to %d", before.Clock, after.Clock)
	}
	for role, given := range before.Given {
		if !slices.Equal(after.Given[role][:min(len(given), len(after.Given[role]))], given) {
			return fmt.Errorf("the epochs given to %s went from %v to %v", role, given, after.Given[role])
		}
	}
	switch {
	case slices.Contains(stepRuleActions, after.action):
		for role, rec := range before.Store {
			if got := after.Store[role].servedEpoch(); got != rec.servedEpoch() {
				return fmt.Errorf("%s moved %s's epoch from %d to %d", after.action, role, rec.servedEpoch(), got)
			}
			if len(after.Given[role]) != len(before.Given[role]) {
				return fmt.Errorf("%s gave %s an epoch", after.action, role)
			}
		}
		carried, err := actsOnAnEpoch(before, after)
		if err != nil {
			return err
		}
		if carried {
			counts[stepRuleKey(after.action)]++
		}
	case after.action == "destinationCommit" || after.action == "leaseDestinationCommit":
		last, q := after.LastCommit, after.LastCommit.Request
		if !slices.Contains(before.Inflight[last.Dest][last.Role], q) || slices.Contains(after.Inflight[last.Dest][last.Role], q) {
			return fmt.Errorf("the commit's request %+v was not in flight at %s for %s, or still is", q, last.Dest, last.Role)
		}
		committedBefore, committedAfter := before.Committed[last.Dest][last.Role], after.Committed[last.Dest][last.Role]
		if pairBelow(q.Holder.pair(), q.Read) {
			counts[readRuleKey]++
			if last.Result != "refused" || !sameSet(committedBefore, committedAfter) || before.Stored[last.Dest][last.Role] != after.Stored[last.Dest][last.Role] {
				return fmt.Errorf("an effect of epoch %v whose request read epoch %v from Envoy was not refused at %s for %s: %s, committed %v -> %v, stored %v -> %v",
					q.Holder.pair(), q.Read, last.Dest, last.Role, last.Result, committedBefore, committedAfter,
					before.Stored[last.Dest][last.Role], after.Stored[last.Dest][last.Role])
			}
		}
		if last.Result == "committed" {
			want := commit{Holder: q.Holder, Prior: maxTenure(committedBefore, commitTenure)}
			if last.Prior != want.Prior || !slices.Contains(committedAfter, want) {
				return fmt.Errorf("the commit of %+v records prior tenure %d, want %d (committed %v)", q, last.Prior, want.Prior, committedAfter)
			}
		}
	case after.action == "routeEffect":
		for role, commits := range after.RouteCommits {
			prior := maxTenure(before.Answered[role], holderTenure)
			for _, c := range commits {
				if !slices.Contains(before.RouteCommits[role], c) && c.Prior != prior {
					return fmt.Errorf("an Envoy route's commit %+v of %s records prior tenure %d, want %d", c, role, c.Prior, prior)
				}
			}
		}
	}
	return nil
}

func actsOnAnEpoch(before, after decodedState) (bool, error) {
	if after.action == "writePresence" {
		session, err := pickString(after, "session")
		if err != nil {
			return false, err
		}
		for _, rec := range before.Store {
			if rec.Session == session && rec.servedEpoch() > 0 {
				return true, nil
			}
		}
		return false, nil
	}
	role, err := pickString(after, "role")
	if err != nil {
		return false, err
	}
	return before.Store[role].servedEpoch() > 0, nil
}

func sameSet[T comparable](a, b []T) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(item T) bool { return !slices.Contains(b, item) })
}

type modelEntry struct {
	Dir    string
	Main   string
	Faults []modelFault
}

type modelFault struct {
	Name, Patch, Violates, Focus string
}

func readModelEntry(t *testing.T, root string) modelEntry {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, manifestPath))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Models []struct {
			ID    string `json:"id"`
			Dir   string `json:"dir"`
			Quint struct {
				Main string `json:"main"`
			} `json:"quint"`
			Faults []struct {
				Name     string `json:"name"`
				Patch    string `json:"patch"`
				Violates string `json:"violates"`
			} `json:"faults"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}
	for _, model := range manifest.Models {
		if model.ID != modelID {
			continue
		}
		entry := modelEntry{Dir: model.Dir, Main: model.Dir + "/" + model.Quint.Main}
		for _, fault := range model.Faults {
			want, ok := wantFaults[fault.Name]
			if !ok || want.property != fault.Violates {
				t.Fatalf("%s lists the fault %s violating %s, want one of %v", manifestPath, fault.Name, fault.Violates, wantFaults)
			}
			entry.Faults = append(entry.Faults, modelFault{Name: fault.Name, Patch: fault.Patch, Violates: fault.Violates, Focus: want.focus})
		}
		if len(entry.Faults) != len(wantFaults) {
			t.Fatalf("%s lists %d faults for %s, want %v", manifestPath, len(entry.Faults), modelID, wantFaults)
		}
		return entry
	}
	t.Fatalf("%s has no model %s", manifestPath, modelID)
	return modelEntry{}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	root, err := modelreplay.RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, manifestPath)); err != nil {
		t.Fatal(err)
	}
	return root
}

func copyModel(t *testing.T, root string, entry modelEntry) string {
	t.Helper()
	copied := t.TempDir()
	from := filepath.Join(root, filepath.FromSlash(entry.Dir))
	err := filepath.WalkDir(from, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		to := filepath.Join(copied, rel)
		if d.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		return os.WriteFile(to, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy %s: %v", entry.Dir, err)
	}
	return copied
}
