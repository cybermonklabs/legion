package envoyload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
)

// contractDir is the committed contract capture the census readers' tests read.
const contractDir = "contract-2999a369/"

// contractTimes is when the contract capture wrote each file, by its path in the capture: the
// start and the end of the read or call that made it (shapes-manifest.json).
func contractTimes(t *testing.T) map[string][2]time.Time {
	t.Helper()
	var m struct {
		Files []struct {
			Path      string    `json:"path"`
			StartedAt time.Time `json:"started_at"`
			EndedAt   time.Time `json:"ended_at"`
		} `json:"files"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+"shapes-manifest.json"), &m); err != nil {
		t.Fatal(err)
	}
	out := map[string][2]time.Time{}
	for _, f := range m.Files {
		out[f.Path] = [2]time.Time{f.StartedAt, f.EndedAt}
	}
	return out
}

// capturedRef is the object ref of the captured file rel, as the writer of the comparison stores
// a raw object.
func capturedRef(t *testing.T, rel string) ObjectRef {
	t.Helper()
	data := capturedFixture(t, contractDir+rel)
	sum := sha256.Sum256(data)
	return ObjectRef{Object: contractDir + rel, Bytes: uint64(len(data)), SHA256: hex.EncodeToString(sum[:]), ObjectGeneration: "1"}
}

// capturedStream is the notification stream's info the capture read under dir: its identity
// (bus.StreamIDMetadataKey), its creation and its bounds at the read's end.
func capturedStream(t *testing.T, times map[string][2]time.Time, dir string) (string, time.Time, StreamBounds) {
	t.Helper()
	var info struct {
		Config struct {
			Metadata map[string]string `json:"metadata"`
		} `json:"config"`
		Created time.Time `json:"created"`
		State   struct {
			FirstSeq uint64 `json:"first_seq"`
			LastSeq  uint64 `json:"last_seq"`
		} `json:"state"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+dir+"/stream-info.json"), &info); err != nil {
		t.Fatal(err)
	}
	return info.Config.Metadata[bus.StreamIDMetadataKey], info.Created,
		StreamBounds{ReadAt: times[dir+"/stream-info.json"][1], FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, Created: info.Created}
}

// capturedCommitted is the committed record the capture read under dir with the harness's own
// user, read at the read's end, of the bucket incarnation incarnation; change, where not nil, is
// the exact transformation of the stored bytes a derived row makes.
func capturedCommitted(t *testing.T, times map[string][2]time.Time, dir string, incarnation time.Time, change func(string) string) CensusCommitted {
	t.Helper()
	var entry struct {
		Revision uint64 `json:"revision"`
		Value    string `json:"value"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+dir+"/bucket-frontier.json"), &entry); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		entry.Value = change(entry.Value)
	}
	identity, _, _ := capturedStream(t, times, dir)
	c, err := ParseCensusFrontier([]byte(entry.Value), entry.Revision, times[dir+"/bucket-frontier.json"][1], incarnation, identity)
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	c.Record = new(capturedRef(t, dir+"/bucket-frontier.json"))
	return c
}

// capturedControl is the tagged listener's census read (GET /test/census) the capture kept at rel.
func capturedControl(t *testing.T, rel string) CensusControlRead {
	t.Helper()
	var call struct {
		Body      string    `json:"body"`
		StartedAt time.Time `json:"started_at"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+rel), &call); err != nil {
		t.Fatal(err)
	}
	var record listenertest.CensusRecord
	if err := json.Unmarshal([]byte(call.Body), &record); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
	return ControlReadOf(record, call.StartedAt)
}

// capturedScrape is instance's census scrape the capture kept at prefix (.prom and .cut.json), its
// start and end the cut's host brackets.
func capturedScrape(t *testing.T, prefix, instance string) CensusScrape {
	t.Helper()
	var cut struct {
		HostBefore time.Time `json:"host_before"`
		HostAfter  time.Time `json:"host_after"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+prefix+".cut.json"), &cut); err != nil {
		t.Fatal(err)
	}
	s, err := ObserveCensusScrape(instance, capturedFixture(t, contractDir+prefix+".prom"), cut.HostBefore, cut.HostAfter)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// capturedObservation is instance's observation of the scrape at prefix by a build of kind: a
// tagged one carries the control read the capture kept at control.
func capturedObservation(t *testing.T, kind CensusBuildKind, prefix, control, instance string) CensusObservation {
	t.Helper()
	o := capturedScrape(t, prefix, instance).Observation
	o.Kind = kind
	if kind == CensusTagged {
		o.Control = new(capturedControl(t, control))
	}
	return o
}

// capturedSequences is the sequences the capture stored, from a store file under rel.
func capturedSequences(t *testing.T, rel string) []uint64 {
	t.Helper()
	var stored struct {
		Sequences []uint64 `json:"sequences"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+rel), &stored); err != nil {
		t.Fatal(err)
	}
	return stored.Sequences
}

// scriptedIdentities are seqs of the capture's census subject as scripted identities.
func scriptedIdentities(stream string, seqs ...uint64) []CensusIdentity {
	var out []CensusIdentity
	for _, s := range seqs {
		out = append(out, CensusIdentity{Stream: stream, Seq: s, Family: bus.SubjectFamily("notifications.team.contract-census"), Source: CensusSourceScripted})
	}
	return out
}

// censusComparisonRecord is a complete h-v-recipients record whose comparison holds c.
func censusComparisonRecord(t *testing.T, c CensusComparison) *EndRecord {
	t.Helper()
	rec := NewComparisonRecord([]string{"h-v-recipients"}, []string{"core", "counters"}, false)
	if err := c.Write(rec); err != nil {
		t.Fatal(err)
	}
	return countersRecord(t, "h-v-recipients", rec, nil)
}

// censusClauses are the clauses the census decides.
var censusClauses = []string{"recipients.completion", "recipients.committed-uncounted", "recipients.record-loss", "recipients.full-erasure",
	"recipients.baseline-clock", "recipients.eligibility", "recipients.families", "recipients.scripted"}

// readerVerdict is the verdict of clause that the reader its section's file registered gives of
// rec, read back as the judge reads it: the part of the clause's verdict the section decides
// beside its series rows, which a record with no row leaves incomplete.
func readerVerdict(t *testing.T, clause string, rec *ComparisonRecord) ClauseVerdict {
	t.Helper()
	ext, err := rec.Extension()
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseComparison(ext)
	if err != nil {
		t.Fatal(err)
	}
	read, ok := countersReader(clause)
	if !ok {
		return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: "no reader of it is registered"}
	}
	return read(parsed)
}

// censusStatuses is each census clause's verdict from the census readers of a record whose
// comparison holds c.
func censusStatuses(t *testing.T, c CensusComparison) map[string]ClauseVerdict {
	t.Helper()
	rec := NewComparisonRecord([]string{"h-v-recipients"}, []string{"core", "counters"}, false)
	if err := c.Write(rec); err != nil {
		t.Fatal(err)
	}
	verdicts := map[string]ClauseVerdict{}
	for _, clause := range censusClauses {
		verdicts[clause] = readerVerdict(t, clause, rec)
	}
	return verdicts
}

// requireCensus checks the statuses want of c's census clauses, each with its detail.
func requireCensus(t *testing.T, name string, c CensusComparison, want map[string]ClauseStatus) map[string]ClauseVerdict {
	t.Helper()
	verdicts := censusStatuses(t, c)
	for clause, status := range want {
		if v := verdicts[clause]; v.Status != status {
			t.Errorf("%s: %s reads %s (%s), want %s", name, clause, v.Status, v.Detail, status)
		}
	}
	return verdicts
}

// derived is c with Derive's fields filled, as the comparison's writer fills them.
func derived(t *testing.T, c CensusComparison) CensusComparison {
	t.Helper()
	if err := c.Derive(); err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return c
}

// startAndCountCensus is C2's evidence from the capture's census start and count barriers: the
// holder census-a counted the batch 8 to 10 and was killed before its commit; census-b's start
// commit (revision 9) awaits 8 to 12 though its frontier passed them, and its count commit
// (revision 10) completes them. The independent consumer read 5 to 12, 6 and 8 to 12 the case's.
func startAndCountCensus(t *testing.T, records ...string) CensusComparison {
	t.Helper()
	times := contractTimes(t)
	const d = "census-start-and-count"
	incarnation := *capturedControl(t, d+"/5-after-the-count/census-b-census.json").Bucket
	identity, _, bounds := capturedStream(t, times, d+"/5-after-the-count")
	var authoritative []CensusCommitted
	for _, r := range records {
		authoritative = append(authoritative, capturedCommitted(t, times, d+"/"+r, incarnation, nil))
	}
	ids := scriptedIdentities(identity, slices.Concat(capturedSequences(t, d+"/0-first-message.json"), capturedSequences(t, d+"/3-batch.json"), capturedSequences(t, d+"/4-rest.json"))...)
	// 5 and 7 are the two legion messages census-a counted beside 6 (its 1-both-running scrape).
	for _, s := range []uint64{5, 7} {
		ids = append(ids, CensusIdentity{Stream: identity, Seq: s, Family: "legion", Source: CensusSourceBackground})
	}
	slices.SortFunc(ids, func(a, b CensusIdentity) int { return cmpUint(a.Seq, b.Seq) })
	return CensusComparison{BuildKind: CensusNormal, Authoritative: authoritative, Observations: []CensusObservation{},
		Completion: CensusCompletion{FenceSequence: bounds.LastSeq, Stream: &bounds, Identities: ids},
		Segments:   []CensusSegment{{Start: CensusStartInitial}}, Resets: []CensusResets{}, Verdict: RowPass}
}

// recordLossCensus is C3's evidence from the capture's record-only loss: the segment before the
// loss (revision 10) and the new record (revision 2) the restarted census-a2 and census-b2 serve,
// from the census durable's saved floor 12, with 22 removed above it, by a build of kind. oldU,
// where it is not nil, is a derived row's exact change of the old record's U, as C3's first batch
// leaves it above 0.
func recordLossCensus(t *testing.T, kind CensusBuildKind, oldU string) CensusComparison {
	t.Helper()
	times := contractTimes(t)
	const d = "census-record-loss"
	oldIncarnation := *capturedControl(t, "census-segments/0-counted/census-a5-census.json").Bucket
	newIncarnation := *capturedControl(t, d+"/3-after-the-restart/census-a2-census.json").Bucket
	var change func(string) string
	if oldU != "" {
		change = func(v string) string { return strings.Replace(v, `"uncounted":0`, `"uncounted":`+oldU, 1) }
	}
	old := capturedCommitted(t, times, d+"/0-before-the-delete", oldIncarnation, change)
	fresh := capturedCommitted(t, times, d+"/3-after-the-restart", newIncarnation, nil)
	identity, created, bounds := capturedStream(t, times, d+"/3-after-the-restart")
	var floor struct {
		AckFloor struct {
			StreamSeq uint64 `json:"stream_seq"`
		} `json:"ack_floor"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+d+"/0-before-the-delete/census-consumer-info.json"), &floor); err != nil {
		t.Fatal(err)
	}
	var host struct {
		BeforeRestart      time.Time `json:"before_restart"`
		AfterBothBaselines time.Time `json:"after_both_baselines"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+d+"/3-host-clock.json"), &host); err != nil {
		t.Fatal(err)
	}
	var observations []CensusObservation
	for _, l := range []string{"a2", "b2"} {
		observations = append(observations, capturedObservation(t, kind, d+"/3-after-the-restart/census-"+l+"-metrics", d+"/3-after-the-restart/census-"+l+"-census.json", "census-"+l))
	}
	removed := capturedSequences(t, d+"/0-removed.json")[0]
	ids := scriptedIdentities(identity, slices.Concat(capturedSequences(t, d+"/0-retained.json"), []uint64{removed}, capturedSequences(t, d+"/3-fresh-marker.json"))...)
	for i := range ids {
		if ids[i].Seq == removed {
			ids[i].RemovalProof = &CensusRemovalProof{Kind: RemovalNoMessage, Answer: RemovalAnswerNoMessage, Object: capturedRef(t, d+"/0-delete-message.json"),
				CommitRevision: fresh.CommitRevision, Nonce: fresh.Nonce}
		}
	}
	first := capturedScrape(t, d+"/2-new-incarnation-before-its-first-fetch", "census-a2").Resets
	end := func(l string) *float64 {
		return capturedScrape(t, d+"/3-after-the-restart/census-"+l+"-metrics", "census-"+l).Resets.Value
	}
	return CensusComparison{BuildKind: kind, Authoritative: []CensusCommitted{old, fresh}, Observations: observations,
		Completion: CensusCompletion{FenceSequence: bounds.LastSeq, Stream: &bounds, Identities: ids},
		Segments: []CensusSegment{
			{Start: CensusStartInitial},
			{Start: CensusStartRecordOnlyLoss, SavedFloor: new(floor.AckFloor.StreamSeq), Restart: &HostBracket{T1: host.BeforeRestart, T2: host.AfterBothBaselines}, StreamCreatedAt: &created},
		},
		// census-a2 served 0 resets before its first fetch; census-b2 started after it and begins at 0.
		Resets:  []CensusResets{{InstanceID: "census-a2", Segment: 1, StartValue: first.Value, EndValue: end("a2")}, {InstanceID: "census-b2", Segment: 1, StartValue: new(0.0), EndValue: end("b2")}},
		Verdict: RowPass}
}

// erasureCensus is C4's or C5's evidence from the capture's full erasure (dir census-full-erasure)
// or its unchanged-sequence repeat (census-same-sequence): the record before the deletes and the
// new record census-<a>/census-<b> serve, from the stream's first sequence, with unknown earlier
// coverage and the scripted identities ids; change, where not nil, is a derived row's exact
// transformation of both records' bytes.
func erasureCensus(t *testing.T, dir, start, a, b, previous string, ids []uint64, change func(string) string) CensusComparison {
	t.Helper()
	times := contractTimes(t)
	old := capturedCommitted(t, times, dir+"/0-before-the-delete", *capturedControl(t, previous).Bucket, change)
	fresh := capturedCommitted(t, times, dir+"/3-after-the-restart", *capturedControl(t, dir+"/3-after-the-restart/census-"+a+"-census.json").Bucket, change)
	identity, created, bounds := capturedStream(t, times, dir+"/3-after-the-restart")
	_, _, before := capturedStream(t, times, dir+"/0-before-the-delete")
	var host struct {
		BeforeRestart      time.Time `json:"before_restart"`
		AfterBothBaselines time.Time `json:"after_both_baselines"`
	}
	if err := json.Unmarshal(capturedFixture(t, contractDir+dir+"/3-host-clock.json"), &host); err != nil {
		t.Fatal(err)
	}
	var observations []CensusObservation
	var resets []CensusResets
	for _, l := range []string{a, b} {
		prefix := dir + "/3-after-the-restart/census-" + l
		observations = append(observations, capturedObservation(t, CensusTagged, prefix+"-metrics", prefix+"-census.json", "census-"+l))
		resets = append(resets, CensusResets{InstanceID: "census-" + l, Segment: 1, StartValue: new(0.0), EndValue: capturedScrape(t, prefix+"-metrics", "census-"+l).Resets.Value})
	}
	fence := bounds.LastSeq
	if last := ids[len(ids)-1]; last > fence {
		fence = last
	}
	return CensusComparison{BuildKind: CensusTagged, Authoritative: []CensusCommitted{old, fresh}, Observations: observations,
		Completion: CensusCompletion{FenceSequence: fence, Stream: &bounds, Identities: scriptedIdentities(identity, ids...)},
		Segments: []CensusSegment{
			{Start: CensusStartInitial},
			{Start: start, UnknownHistoryBefore: true, FirstSequence: new(before.FirstSeq), Restart: &HostBracket{T1: host.BeforeRestart, T2: host.AfterBothBaselines}, StreamCreatedAt: &created},
		},
		Resets: resets, Verdict: RowPass}
}

// applyCensusCopy is the copy id of record, made by its registered copy kind.
func applyCensusCopy(t *testing.T, id string, c CensusComparison) (CensusComparison, error) {
	t.Helper()
	transform, ok := LookupCopyKind(id)
	if !ok {
		t.Fatalf("the reader copy %s is not registered", id)
	}
	copied, err := transform(censusComparisonRecord(t, c))
	if err != nil {
		return CensusComparison{}, err
	}
	if !slices.Equal(copied.Run.ExpectFail, []string{copiedClause(t, id)}) || copied.Run.MustPass {
		t.Errorf("copy %s expects %v, must_pass %v", id, copied.Run.ExpectFail, copied.Run.MustPass)
	}
	comparison, err := ParseComparison(copied.Comparison)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseCensusComparison(comparison.Census)
	if err != nil || got == nil {
		t.Fatalf("copy %s: %v", id, err)
	}
	return *got, nil
}

// copiedClause is the clause the committed reader copy id expects to fail.
func copiedClause(t *testing.T, id string) string {
	t.Helper()
	copies, err := readCensusReaderCopies()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range copies {
		if c.ID == id {
			return c.ExpectedClause
		}
	}
	t.Fatalf("no committed reader copy %s", id)
	return ""
}

// requireCopyFails checks that the copy id of c, whose clause passes, fails that clause alone: every
// other census clause reads as it does on c.
func requireCopyFails(t *testing.T, id string, c CensusComparison) {
	t.Helper()
	clause := copiedClause(t, id)
	original := censusStatuses(t, c)
	if original[clause].Status != ClausePass {
		t.Fatalf("copy %s: the original's %s reads %s (%s), not pass", id, clause, original[clause].Status, original[clause].Detail)
	}
	copied, err := applyCensusCopy(t, id, c)
	if err != nil {
		t.Fatalf("copy %s: %v", id, err)
	}
	got := censusStatuses(t, copied)
	if got[clause].Status != ClauseFail {
		t.Errorf("copy %s: %s reads %s (%s), want fail", id, clause, got[clause].Status, got[clause].Detail)
	}
	for _, other := range censusClauses {
		if other != clause && got[other].Status != original[other].Status {
			t.Errorf("copy %s: %s reads %s (%s), and the original %s", id, other, got[other].Status, got[other].Detail, original[other].Status)
		}
	}
}

// Completion is per stored identity through the fence, judged on the contract capture's census
// start and count barriers and record-only loss: an identity at or below the frontier that the
// record still awaits is pending, never complete; the redelivered batch completes once, by the
// count commit; a removal whose read failed leaves its identity pending and the comparison
// incomplete; a proved removal counts once, by a commit the harness read, within the committed U;
// an uncertain or repeated nonce, an empty consumer while the stream holds retained data, and an
// over-bound or truncated awaited list are incomplete; and the two C2 reader copies fail it.
func TestCensusCompletionRequiresCommittedIdentities(t *testing.T) {
	t.Parallel()
	const clause = "recipients.completion"
	states := func(c CensusComparison) map[uint64]string {
		out := map[uint64]string{}
		for _, id := range c.Completion.Identities {
			out[id.Seq] = id.State
		}
		return out
	}

	t.Run("F ahead but awaited is pending", func(t *testing.T) {
		t.Parallel()
		c := derived(t, startAndCountCensus(t, "1-both-running", "4-start-commit-awaiting"))
		final := c.Authoritative[len(c.Authoritative)-1]
		if final.Frontier < 12 || !slices.Equal(final.Awaited, []uint64{8, 9, 10, 11, 12}) {
			t.Fatalf("the start commit is frontier %d awaiting %v, not the captured awaited list", final.Frontier, final.Awaited)
		}
		got := states(c)
		for _, s := range []uint64{8, 9, 10, 11, 12} {
			if got[s] != CensusIdentityPending {
				t.Errorf("%d is %s under a frontier past it while awaited, want pending", s, got[s])
			}
		}
		if got[6] != CensusIdentityCounted || c.Completion.Complete {
			t.Errorf("6 is %s and complete %t, want counted and incomplete", got[6], c.Completion.Complete)
		}
		requireCensus(t, "the start commit", c, map[string]ClauseStatus{clause: ClauseFail})
	})

	t.Run("the redelivered batch completes once, by the count commit", func(t *testing.T) {
		t.Parallel()
		c := derived(t, startAndCountCensus(t, "1-both-running", "4-start-commit-awaiting", "5-after-the-count"))
		for _, id := range c.Completion.Identities {
			if id.State != CensusIdentityCounted || id.CoveredByRevision == nil || *id.CoveredByRevision != 10 || !id.LeftAwaited {
				t.Errorf("%d is %s by %s (left awaited %t), want counted by revision 10", id.Seq, id.State, ptrString(id.CoveredByRevision), id.LeftAwaited)
			}
		}
		if err := comparisonSchemaError(t, "#/$defs/census", c); err != nil {
			t.Errorf("the comparison violates comparison-v1: %v", err)
		}
		requireCensus(t, "the count commit", c, map[string]ClauseStatus{clause: ClausePass})
		requireCopyFails(t, "recipients-ignore-awaiting", c)
	})

	t.Run("a removal whose read failed is a failed reconciliation", func(t *testing.T) {
		t.Parallel()
		c := startAndCountCensus(t, "1-both-running", "4-start-commit-awaiting", "5-after-the-count")
		c.Completion.Identities[len(c.Completion.Identities)-1].FailedRead = &CensusFailedRead{Answer: RemovalAnswerTimeout, ReadAt: c.Authoritative[2].ReadAt}
		c = derived(t, c)
		if got := states(c)[12]; got != CensusIdentityPending {
			t.Errorf("12 with a timed-out removal read is %s, want pending", got)
		}
		requireCensus(t, "a timed-out removal read", c, map[string]ClauseStatus{clause: ClauseIncomplete})
	})

	t.Run("a proved removal counts once, within the committed U", func(t *testing.T) {
		t.Parallel()
		c := derived(t, recordLossCensus(t, CensusTagged, ""))
		if got := states(c)[22]; got != CensusIdentityRemoved {
			t.Fatalf("22 is %s, want removed", got)
		}
		requireCensus(t, "the record-only loss", c, map[string]ClauseStatus{clause: ClausePass})
		requireCopyFails(t, "recipients-failed-read-removal", c)

		twice := recordLossCensus(t, CensusTagged, "")
		twice.Completion.Identities = append(twice.Completion.Identities, twice.Completion.Identities[3])
		requireCensus(t, "the removal listed twice", derived(t, twice), map[string]ClauseStatus{clause: ClauseIncomplete})

		beyondU := recordLossCensus(t, CensusTagged, "")
		proof := *beyondU.Completion.Identities[3].RemovalProof
		beyondU.Completion.Identities[0].RemovalProof = &proof
		requireCensus(t, "two proved removals and a U of 1", derived(t, beyondU), map[string]ClauseStatus{clause: ClauseFail})

		unread := recordLossCensus(t, CensusTagged, "")
		unread.Completion.Identities[3].RemovalProof.CommitRevision = 9
		requireCensus(t, "a removal classified by a commit the harness did not read", derived(t, unread), map[string]ClauseStatus{clause: ClauseIncomplete})
	})

	t.Run("an uncertain or repeated nonce is incomplete", func(t *testing.T) {
		t.Parallel()
		c := startAndCountCensus(t, "1-both-running", "4-start-commit-awaiting", "5-after-the-count")
		repeated := c.Authoritative[2]
		repeated.Nonce = c.Authoritative[1].Nonce
		c.Authoritative[2] = repeated
		requireCensus(t, "revision 10 with revision 9's nonce", c, map[string]ClauseStatus{clause: ClauseIncomplete, "recipients.committed-uncounted": ClauseIncomplete})
	})

	t.Run("an empty consumer with retained data is incomplete", func(t *testing.T) {
		t.Parallel()
		c := startAndCountCensus(t, "1-both-running", "4-start-commit-awaiting", "5-after-the-count")
		c.Completion.Identities = []CensusIdentity{}
		v := requireCensus(t, "no identity", derived(t, c), map[string]ClauseStatus{clause: ClauseIncomplete})
		if !strings.Contains(v[clause].Detail, "empty consumer") {
			t.Errorf("the verdict %q does not name the empty consumer", v[clause].Detail)
		}
	})

	t.Run("an over-bound or truncated awaited list is incomplete", func(t *testing.T) {
		t.Parallel()
		for name, change := range map[string]func(*CensusCommitted){
			"257 awaited": func(r *CensusCommitted) {
				r.Frontier = 400
				r.Awaited = nil
				for s := uint64(8); s < 8+257; s++ {
					r.Awaited = append(r.Awaited, s)
				}
			},
			"an awaited sequence past the frontier": func(r *CensusCommitted) { r.Awaited = append(slices.Clone(r.Awaited), r.Frontier+1) },
			"an awaited list out of order":          func(r *CensusCommitted) { r.Awaited = []uint64{9, 8, 10, 11, 12} },
		} {
			c := startAndCountCensus(t, "1-both-running", "4-start-commit-awaiting", "5-after-the-count")
			change(&c.Authoritative[1])
			requireCensus(t, name, c, map[string]ClauseStatus{clause: ClauseIncomplete})
		}
	})
}

// The segments keep each process's local increments and the committed totals: on the census start
// and count capture the killed holder's last observation is kept and its counted, uncommitted
// batch repeats once, with its pin id; an unproved repeat is incomplete and a blanket 256
// allowance fails. On the record-only loss, both the normal build's served-U and baseline equality
// and the tagged build's incarnation, revision and nonce prove each observation current, with no
// field a normal build cannot serve; U is the largest copy, never their sum; the new record starts
// at the saved floor with one reset; the full erasure starts at the first sequence with unknown
// history and no reset, counting retained identities again exactly; the unchanged sequence opens a
// segment by its time alone; and each of the eight C3 to C5 reader copies fails its clause alone.
func TestCensusSegmentsKeepLocalIncrementsAndCommittedTotals(t *testing.T) {
	t.Parallel()

	t.Run("the killed holder's last observation and its one repeated batch", func(t *testing.T) {
		t.Parallel()
		const d = "census-start-and-count"
		increment := func(prefix, instance, from string) CensusHistogramIncrement {
			stored := func(rel string) float64 {
				exp, err := parseExposition(capturedFixture(t, contractDir+d+"/"+rel+".prom"))
				if err != nil {
					t.Fatal(err)
				}
				for _, x := range exp.samples {
					if x.name == censusStoredSeries && x.labels["family"] == "team" {
						return x.value
					}
				}
				return 0
			}
			return CensusHistogramIncrement{InstanceID: instance, Series: censusStoredSeries, Family: "team", Increment: uint64(stored(prefix) - stored(from)),
				LastObservationAt: capturedScrape(t, d+"/"+prefix, instance).Observation.ScrapeStartedAt}
		}
		var held struct {
			Census struct {
				FirstSeq uint64 `json:"first_seq"`
				LastSeq  uint64 `json:"last_seq"`
			} `json:"census"`
		}
		if err := json.Unmarshal(capturedFixture(t, contractDir+d+"/3-held-batch.json"), &held); err != nil {
			t.Fatal(err)
		}
		var pin struct {
			PriorityGroups []struct {
				PinnedClientID string `json:"pinned_client_id"`
			} `json:"priority_groups"`
		}
		if err := json.Unmarshal(capturedFixture(t, contractDir+d+"/3-before-the-kill/census-consumer-info.json"), &pin); err != nil {
			t.Fatal(err)
		}
		base := func() CensusComparison {
			c := startAndCountCensus(t, "1-both-running", "4-start-commit-awaiting", "5-after-the-count")
			c.Observations = []CensusObservation{capturedScrape(t, d+"/5-after-the-count/census-b-metrics", "census-b").Observation}
			c.Segments[0].WindowFrontier = new(c.Authoritative[0].Frontier)
			c.Segments[0].HistogramIncrements = []CensusHistogramIncrement{
				increment("3-before-the-kill/census-a-metrics", "census-a", "1-both-running/census-a-metrics"),
				increment("5-after-the-count/census-b-metrics", "census-b", "1-both-running/census-b-metrics"),
			}
			c.Segments[0].RepeatedBatch = &CensusRepeatedBatch{PinID: pin.PriorityGroups[0].PinnedClientID, Identities: int(held.Census.LastSeq - held.Census.FirstSeq + 1),
				Cause: RepeatKill, FirstSeq: held.Census.FirstSeq, LastSeq: held.Census.LastSeq}
			c.Resets = []CensusResets{{InstanceID: "census-a", StartValue: new(0.0), EndValue: new(0.0)}, {InstanceID: "census-b", StartValue: new(0.0), EndValue: new(0.0)}}
			return c
		}
		c := derived(t, base())
		if got := c.Segments[0].HistogramIncrements; got[0].Increment != 3 || got[1].Increment != 5 {
			t.Fatalf("the captured increments are %d and %d, not the killed holder's batch and the next holder's count", got[0].Increment, got[1].Increment)
		}
		if err := comparisonSchemaError(t, "#/$defs/census", c); err != nil {
			t.Errorf("the comparison violates comparison-v1: %v", err)
		}
		pass := map[string]ClauseStatus{"recipients.families": ClausePass, "recipients.scripted": ClausePass, "recipients.committed-uncounted": ClausePass}
		requireCensus(t, "the repeated batch", c, pass)

		unproved := base()
		unproved.Segments[0].RepeatedBatch = nil
		requireCensus(t, "the repeat with no batch", derived(t, unproved), map[string]ClauseStatus{"recipients.families": ClauseIncomplete, "recipients.scripted": ClauseIncomplete})

		blanket := base()
		blanket.Segments[0].RepeatedBatch.Identities = 256
		requireCensus(t, "a blanket 256 allowance", derived(t, blanket), map[string]ClauseStatus{"recipients.families": ClauseFail, "recipients.scripted": ClauseFail})

		dropped := base()
		dropped.Segments[0].HistogramIncrements = dropped.Segments[0].HistogramIncrements[1:]
		requireCensus(t, "the killed holder's last observation dropped", derived(t, dropped), map[string]ClauseStatus{"recipients.families": ClauseFail})

		reset := base()
		reset.Resets[1].EndValue = new(1.0)
		requireCensus(t, "a reset no case made", derived(t, reset), map[string]ClauseStatus{"recipients.families": ClauseIncomplete})
	})

	t.Run("the normal build's served U and baseline prove each observation current", func(t *testing.T) {
		t.Parallel()
		c := derived(t, recordLossCensus(t, CensusNormal, ""))
		for _, o := range c.Observations {
			if o.Control != nil {
				t.Errorf("%s's normal observation carries a control read", o.InstanceID)
			}
		}
		if err := comparisonSchemaError(t, "#/$defs/census", c); err != nil {
			t.Errorf("the comparison violates comparison-v1: %v", err)
		}
		requireCensus(t, "the normal build", c, map[string]ClauseStatus{"recipients.committed-uncounted": ClausePass, "recipients.record-loss": ClausePass, "recipients.baseline-clock": ClausePass})

		invented := recordLossCensus(t, CensusNormal, "")
		invented.Observations[0].Control = new(capturedControl(t, "census-record-loss/3-after-the-restart/census-a2-census.json"))
		requireCensus(t, "a normal observation with an incarnation and a nonce", invented, map[string]ClauseStatus{"recipients.committed-uncounted": ClauseIncomplete})

		early := recordLossCensus(t, CensusNormal, "")
		early.Authoritative[1].ReadAt = early.Observations[1].ScrapeStartedAt.Add(time.Millisecond)
		requireCensus(t, "scrapes that started before the committed read", derived(t, early), map[string]ClauseStatus{"recipients.committed-uncounted": ClauseIncomplete})

		// census-new-incarnation-absent.prom is the record-only loss's new incarnation scraped
		// before its first fetch, at its scrape's host bracket.
		bracket := capturedScrape(t, "census-record-loss/2-new-incarnation-before-its-first-fetch", "census-a2").Observation
		absent, err := ObserveCensusScrape("census-a2", capturedFixture(t, contractDir+"census-new-incarnation-absent.prom"), bracket.ScrapeStartedAt, *bracket.ScrapeCompletedAt)
		if err != nil {
			t.Fatal(err)
		}
		if absent.Observation.Uncounted.Present || absent.Observation.BaselineSequence.Present || absent.Observation.BaselineTimestamp.Present {
			t.Fatalf("the new incarnation before its record serves %s, %s, %s: want no sample, never 0", absent.Observation.Uncounted, absent.Observation.BaselineSequence, absent.Observation.BaselineTimestamp)
		}
		stale := recordLossCensus(t, CensusNormal, "")
		stale.Observations = []CensusObservation{absent.Observation}
		stale.Observations[0].Kind = CensusNormal
		requireCensus(t, "only the absent sample", derived(t, stale), map[string]ClauseStatus{"recipients.committed-uncounted": ClauseIncomplete, "recipients.baseline-clock": ClauseIncomplete})
	})

	t.Run("the tagged build's incarnation, revision and nonce prove each observation current", func(t *testing.T) {
		t.Parallel()
		c := derived(t, recordLossCensus(t, CensusTagged, ""))
		if err := comparisonSchemaError(t, "#/$defs/census", c); err != nil {
			t.Errorf("the comparison violates comparison-v1: %v", err)
		}
		requireCensus(t, "the tagged build", c, map[string]ClauseStatus{"recipients.committed-uncounted": ClausePass, "recipients.record-loss": ClausePass,
			"recipients.baseline-clock": ClausePass, "recipients.completion": ClausePass})

		other := recordLossCensus(t, CensusTagged, "")
		for i := range other.Observations {
			other.Observations[i].Control.Nonce = new(other.Authoritative[0].Nonce)
		}
		requireCensus(t, "controls serving another nonce", derived(t, other), map[string]ClauseStatus{"recipients.committed-uncounted": ClauseIncomplete})
	})

	t.Run("U is the largest copy within its segment, and the census rows hold it so", func(t *testing.T) {
		t.Parallel()
		c := derived(t, recordLossCensus(t, CensusTagged, ""))
		values, err := CensusHarnessValues(c)
		if err != nil {
			t.Fatal(err)
		}
		var served []ServedSample
		for _, l := range []string{"a2", "b2"} {
			s := capturedScrape(t, "census-record-loss/3-after-the-restart/census-"+l+"-metrics", "census-"+l)
			for name, sample := range map[string]MetricSample{"envoy_stream_messages_uncounted_total": s.Observation.Uncounted, "envoy_stream_census_baseline_sequence": s.Observation.BaselineSequence,
				"envoy_stream_census_baseline_timestamp_seconds": s.Observation.BaselineTimestamp, "envoy_stream_census_resets_total": s.Resets} {
				typ := "gauge"
				if strings.HasSuffix(name, "_total") {
					typ = "counter"
				}
				served = append(served, ServedSample{Program: cmdListener, InstanceID: "census-" + l, Series: name, Type: typ, Value: *sample.Value, Baseline: new(0.0)})
			}
		}
		rows, err := CompareSeries(served, nil, values)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 6 {
			t.Errorf("%d census rows, want U, the resets and each listener's two baseline gauges", len(rows))
		}
		for _, r := range rows {
			if r.Verdict != RowPass {
				t.Errorf("%s reads %s (%s)", r.name(), r.Verdict, deref(r.Reason))
			}
		}
		u := values[0]
		if j := JudgeSeries(SeriesEvidence{Class: ClassCensusCommitted, Program: new(2.0), Harness: u.Value, Extension: u.Extension}); j.Verdict != RowFail {
			t.Errorf("the two listeners' U summed reads %s (%s), want fail", j.Verdict, j.Reason)
		}
		if j := JudgeSeries(SeriesEvidence{Class: ClassCensusCommitted, Program: new(1.0), Harness: u.Value}); j.Verdict != RowIncomplete {
			t.Errorf("a U row with no census evidence reads %s, want incomplete", j.Verdict)
		}
		negative := c
		negative.Resets = slices.Clone(c.Resets)
		negative.Resets[0].StartValue, negative.Resets[0].EndValue = new(1.0), new(0.0)
		values, _ = CensusHarnessValues(negative)
		resets := values[len(values)-1]
		if j := JudgeSeries(SeriesEvidence{Class: ClassCensusHistory, Program: new(1.0), Harness: resets.Value, Extension: resets.Extension}); j.Verdict != RowIncomplete {
			t.Errorf("a reset counter that falls within its process generation reads %s (%s), want incomplete", j.Verdict, j.Reason)
		}

		derivedRow := derived(t, recordLossCensus(t, CensusTagged, "3"))
		requireCopyFails(t, "recipients-sum-uncounted", derivedRow)
	})

	t.Run("the record-only loss starts at the saved floor with one reset", func(t *testing.T) {
		t.Parallel()
		c := derived(t, recordLossCensus(t, CensusTagged, "3"))
		if s := c.Segments[1]; s.BaselineSequence != *s.SavedFloor || *s.UncountedStart != 0 {
			t.Fatalf("the new segment is baseline %d from U %d, the saved floor %d", s.BaselineSequence, *s.UncountedStart, *s.SavedFloor)
		}
		requireCensus(t, "the record-only loss", c, map[string]ClauseStatus{"recipients.record-loss": ClausePass})
		requireCopyFails(t, "recipients-stale-reset", c)
		requireCopyFails(t, "recipients-negative-reset-rate", c)

		noReset := recordLossCensus(t, CensusTagged, "3")
		noReset.Resets[0].EndValue = new(0.0)
		requireCensus(t, "no reset", derived(t, noReset), map[string]ClauseStatus{"recipients.record-loss": ClauseFail})
		plusOne := recordLossCensus(t, CensusTagged, "3")
		plusOne.Segments[1].SavedFloor = new(*plusOne.Segments[1].SavedFloor + 1)
		requireCensus(t, "a baseline past the saved floor", derived(t, plusOne), map[string]ClauseStatus{"recipients.record-loss": ClauseFail})
		noFloor := recordLossCensus(t, CensusTagged, "3")
		noFloor.Segments[1].SavedFloor = nil
		requireCensus(t, "a new incarnation with no saved floor", derived(t, noFloor), map[string]ClauseStatus{"recipients.record-loss": ClauseIncomplete})
		if _, err := applyCensusCopy(t, "recipients-stale-reset", derived(t, recordLossCensus(t, CensusTagged, ""))); err == nil {
			t.Error("the stale-reset copy changed a record whose old U is 0")
		}
	})

	t.Run("the full erasure starts at the first sequence with unknown history and no reset", func(t *testing.T) {
		t.Parallel()
		ids := slices.Concat(capturedSequences(t, "census-record-loss/0-retained.json"), capturedSequences(t, "census-record-loss/3-fresh-marker.json"),
			capturedSequences(t, "census-full-erasure/0-retained.json"), capturedSequences(t, "census-full-erasure/3-fresh-marker.json"))
		c := derived(t, erasureCensus(t, "census-full-erasure", CensusStartFullErasure, "a3", "b3", "census-record-loss/3-after-the-restart/census-a2-census.json", ids, nil))
		if got := c.Segments[1].RecountedRetained; got == nil || *got != 4 {
			t.Errorf("the erasure counts %s retained identities again, want 19, 20, 21 and 25", ptrString(got))
		}
		if err := comparisonSchemaError(t, "#/$defs/census", c); err != nil {
			t.Errorf("the comparison violates comparison-v1: %v", err)
		}
		requireCensus(t, "the full erasure", c, map[string]ClauseStatus{"recipients.full-erasure": ClausePass, "recipients.committed-uncounted": ClausePass, "recipients.completion": ClausePass})
		for _, id := range []string{"recipients-join-erasure", "recipients-recover-history", "recipients-erasure-reset"} {
			requireCopyFails(t, id, c)
		}
		if _, err := applyCensusCopy(t, "recipients-cap-recount", c); err == nil {
			t.Error("the cap-recount copy changed a recount of 4")
		}

		// A derived C4 row: the capture's two records with their frontiers raised by 300, an exact
		// change of the stored bytes, and 300 retained identities both count, as C4's 258 and more.
		raise := func(v string) string {
			for _, f := range []string{"25", "32"} {
				v = strings.Replace(v, `"frontier":`+f+`,`, `"frontier":3`+f+`,`, 1)
			}
			return v
		}
		var retained []uint64
		for s := uint64(13); s < 313; s++ {
			retained = append(retained, s)
		}
		wide := derived(t, erasureCensus(t, "census-full-erasure", CensusStartFullErasure, "a3", "b3", "census-record-loss/3-after-the-restart/census-a2-census.json", retained, raise))
		if got := wide.Segments[1].RecountedRetained; got == nil || *got != 300 {
			t.Fatalf("the derived erasure counts %s retained identities again, want 300", ptrString(got))
		}
		requireCopyFails(t, "recipients-cap-recount", wide)

		noFirst := erasureCensus(t, "census-full-erasure", CensusStartFullErasure, "a3", "b3", "census-record-loss/3-after-the-restart/census-a2-census.json", ids, nil)
		noFirst.Segments[1].FirstSequence = nil
		requireCensus(t, "no first sequence", derived(t, noFirst), map[string]ClauseStatus{"recipients.full-erasure": ClauseIncomplete})
	})

	t.Run("the unchanged sequence opens a segment by its writer time alone", func(t *testing.T) {
		t.Parallel()
		ids := slices.Concat(capturedSequences(t, "census-full-erasure/3-fresh-marker.json"), capturedSequences(t, "census-same-sequence/3-fresh-marker.json"))
		c := derived(t, erasureCensus(t, "census-same-sequence", CensusStartSameSequence, "a4", "b4", "census-full-erasure/3-after-the-restart/census-a3-census.json", ids, nil))
		if c.Segments[0].BaselineSequence != c.Segments[1].BaselineSequence || !c.Segments[1].BaselineWrittenAt.After(c.Segments[0].BaselineWrittenAt) {
			t.Fatalf("the segments are baseline %d at %s and %d at %s", c.Segments[0].BaselineSequence, c.Segments[0].BaselineWrittenAt, c.Segments[1].BaselineSequence, c.Segments[1].BaselineWrittenAt)
		}
		requireCensus(t, "the same sequence at a new time", c, map[string]ClauseStatus{"recipients.baseline-clock": ClausePass, "recipients.full-erasure": ClausePass})
		requireCopyFails(t, "recipients-stream-created-time", c)

		joined := erasureCensus(t, "census-same-sequence", CensusStartSameSequence, "a4", "b4", "census-full-erasure/3-after-the-restart/census-a3-census.json", ids, nil)
		joined.Segments = joined.Segments[:1]
		requireCensus(t, "one segment for both writer times", joined, map[string]ClauseStatus{"recipients.baseline-clock": ClauseIncomplete})
	})
}

// eligibilityCensus is C1's evidence over the contract capture's recipient-row-observed reports of
// its registered session contract-row: the positive control of notifications.team.contract, whose
// row keeps it, counts 1; an excluded fixture, derived from the report of notifications.team.other
// with its session renamed contract-row-old, an exact change, whose older row topic *.team.>
// matches that subject while neither its row nor its known-session record keeps it, counts 0. Both
// listeners' reports are the captured one's; each published message's census observation is
// stated by the row.
func eligibilityCensus(t *testing.T, teamSum, otherSum float64) CensusComparison {
	t.Helper()
	report := func(rel, session string) (listenertest.RecipientRow, time.Time) {
		var call struct {
			Body      string    `json:"body"`
			StartedAt time.Time `json:"started_at"`
		}
		if err := json.Unmarshal(capturedFixture(t, contractDir+rel), &call); err != nil {
			t.Fatal(err)
		}
		var r listenertest.RecipientRow
		if err := json.Unmarshal([]byte(call.Body), &r); err != nil {
			t.Fatal(err)
		}
		r.SessionID = session
		return r, call.StartedAt
	}
	positive, at := report("recipient-row-observed/team-subject.json", "contract-row")
	excluded, _ := report("recipient-row-observed/other-team-subject.json", "contract-row-old")
	fixtures := []EligibilityFixture{
		{SessionID: "contract-row-old", RegisterTopic: "notifications.c1.unmatched.team", RowTopics: []string{"*.team.>"}, Subject: excluded.Subject},
		{SessionID: "contract-row", RegisterTopic: positive.Subject, Subject: positive.Subject, Expected: 1},
	}
	listeners := []string{capturedGaugeInstance, capturedGaugeInstance + "-other"}
	var readiness []EligibilityReadiness
	for _, l := range listeners {
		readiness = append(readiness, EligibilityReadiness{Instance: l, At: at, Report: excluded}, EligibilityReadiness{Instance: l, At: at, Report: positive})
	}
	private := PrivateStreamConfig{Name: "ENVOY_PRIVATE_TEST", Subjects: []string{"notifications.team.>"}, Retention: "limits", Storage: "file"}
	after := private
	after.Subjects = append(slices.Clone(private.Subjects), eligibilityExceptionSubject)
	declared := at.Add(time.Second)
	published := []EligibilityPublish{{Subject: excluded.Subject, StreamSeq: 40, At: declared.Add(time.Second)}, {Subject: positive.Subject, StreamSeq: 41, At: declared.Add(time.Second)}}
	c := derived(t, recordLossCensus(t, CensusTagged, ""))
	c.Eligibility = &CensusEligibility{
		Evidence: EligibilityEvidence{Fixtures: fixtures, SeededSHA256: map[string]string{"contract-row-old": excluded.RowSHA256}, PrivateBefore: private, PrivateAfter: after,
			Readiness: readiness, Declared: slices.Clone(fixtures), DeclaredAt: declared, Published: published, FirstMetricReadAt: new(declared.Add(time.Millisecond)),
			Messages: []EligibilityMessage{
				{Subject: excluded.Subject, StreamSeq: 40, Family: "team", CountDelta: new(1.0), SumDelta: new(otherSum)},
				{Subject: positive.Subject, StreamSeq: 41, Family: "team", CountDelta: new(1.0), SumDelta: new(teamSum)},
			}},
		Listeners: listeners,
	}
	return c
}

// The census judges stored-row eligibility from C1's declared counts: each excluded row counts 0
// and each positive control 1, declared before any metric is read, each fixture's premise holding
// on both tagged listeners' recipient-row-observed reports; a census that counts the excluded
// topic-matching row fails, as does a declaration after a metric read or a report whose known
// record keeps the excluded fixture; a missing report or observation is incomplete.
func TestTheCensusJudgesEligibilityFromTheDeclaredCounts(t *testing.T) {
	t.Parallel()
	const clause = "recipients.eligibility"
	c := eligibilityCensus(t, 1, 0)
	if err := comparisonSchemaError(t, "#/$defs/census", c); err != nil {
		t.Errorf("the comparison violates comparison-v1: %v", err)
	}
	requireCensus(t, "the declared counts", c, map[string]ClauseStatus{clause: ClausePass})
	requireCensus(t, "the excluded row counted on a topic match", eligibilityCensus(t, 1, 1), map[string]ClauseStatus{clause: ClauseFail})

	late := eligibilityCensus(t, 1, 0)
	late.Eligibility.Evidence.FirstMetricReadAt = new(late.Eligibility.Evidence.DeclaredAt.Add(-time.Millisecond))
	requireCensus(t, "the counts declared after a metric read", late, map[string]ClauseStatus{clause: ClauseFail})

	readmitted := eligibilityCensus(t, 1, 0)
	readmitted.Eligibility.Evidence.Readiness[0].Report.KnownKeeps = new(true)
	requireCensus(t, "a known record that keeps the excluded fixture", readmitted, map[string]ClauseStatus{clause: ClauseFail})

	oneListener := eligibilityCensus(t, 1, 0)
	oneListener.Eligibility.Evidence.Readiness = oneListener.Eligibility.Evidence.Readiness[:2]
	requireCensus(t, "the other listener's reports missing", oneListener, map[string]ClauseStatus{clause: ClauseIncomplete})

	unobserved := eligibilityCensus(t, 1, 0)
	unobserved.Eligibility.Evidence.Messages = unobserved.Eligibility.Evidence.Messages[:1]
	requireCensus(t, "no observation of the positive control's message", unobserved, map[string]ClauseStatus{clause: ClauseIncomplete})

	none := eligibilityCensus(t, 1, 0)
	none.Eligibility = nil
	requireCensus(t, "no eligibility evidence", none, map[string]ClauseStatus{clause: ClauseIncomplete})
}

// caseRecordOf runs the reader case name on the census world and answers its record and the
// independent stream consumer's read of every message the world stored, each with its family:
// the consumer read each message as it was stored, so a later removal leaves it in the read.
func caseRecordOf(t *testing.T, name string, knobs func(*censusWorld, *CensusCaseRun)) (*CensusCaseRecord, []StoredMessage) {
	t.Helper()
	world := newCensusWorld(t, &eventTestClock{at: time.Date(2026, 12, 12, 3, 0, 0, 0, time.UTC)}, "l0", "l1")
	r := censusCaseRun(world, name)
	if knobs != nil {
		knobs(world, r)
	}
	rec := r.Run(context.Background())
	if rec.Verdict != VerdictPass {
		t.Fatalf("%s: verdict %s, problems %v", name, rec.Verdict, rec.Problems)
	}
	var stored []StoredMessage
	for s := uint64(1); s <= world.last; s++ {
		stored = append(stored, StoredMessage{StreamSeq: s, Subject: world.subjects[s], Family: bus.SubjectFamily(world.subjects[s])})
	}
	return &rec, stored
}

// TestTheCensusComparisonIsBuiltFromACaseRecord builds comparison.census from each reader case's
// record and the stream consumer's read (CensusComparisonOf), as the comparison's writer does: the
// comparison fits comparison-v1, and the readers pass each clause the case's evidence decides; a
// record with no fence, a removal with no stored read, a scripted identity the consumer did not
// read, and a stored window that falls are refused, never a comparison with that part left out.
func TestTheCensusComparisonIsBuiltFromACaseRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		pass []string
	}{
		{CensusCaseStableProfile, []string{"recipients.completion", "recipients.committed-uncounted", "recipients.baseline-clock", "recipients.families", "recipients.scripted"}},
		{CensusCaseStoredRowEligibility, []string{"recipients.completion", "recipients.eligibility"}},
		{CensusCaseRecordOnlyLoss, []string{"recipients.completion", "recipients.committed-uncounted", "recipients.record-loss", "recipients.baseline-clock"}},
		{CensusCaseFullErasure, []string{"recipients.completion", "recipients.committed-uncounted", "recipients.full-erasure", "recipients.baseline-clock"}},
		{CensusCaseSameSequenceNewTime, []string{"recipients.completion", "recipients.committed-uncounted", "recipients.full-erasure", "recipients.baseline-clock"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rec, stored := caseRecordOf(t, row.name, nil)
			c, err := CensusComparisonOf(rec, stored)
			if err != nil {
				t.Fatalf("CensusComparisonOf: %v", err)
			}
			if err := comparisonSchemaError(t, "#/$defs/census", c); err != nil {
				t.Errorf("the comparison violates comparison-v1: %v", err)
			}
			verdicts := censusStatuses(t, c)
			for _, clause := range row.pass {
				if v := verdicts[clause]; v.Status != ClausePass {
					t.Errorf("%s reads %s (%s), want pass", clause, v.Status, v.Detail)
				}
			}
		})
	}

	t.Run("the record-only loss's resets, removals and segments come from its record", func(t *testing.T) {
		t.Parallel()
		rec, stored := caseRecordOf(t, CensusCaseRecordOnlyLoss, nil)
		c, err := CensusComparisonOf(rec, stored)
		if err != nil {
			t.Fatal(err)
		}
		want := []CensusResets{{InstanceID: "l0", Segment: 0}, {InstanceID: "l1", Segment: 0}, {InstanceID: "l0.g1", Segment: 1}, {InstanceID: "l1.g1", Segment: 1}}
		if len(c.Resets) != len(want) {
			t.Fatalf("resets %+v, want l0 and l1 in segment 0 and l0.g1 and l1.g1 in segment 1", c.Resets)
		}
		var sum float64
		for i, r := range c.Resets {
			if r.InstanceID != want[i].InstanceID || r.Segment != want[i].Segment || r.StartValue == nil || r.EndValue == nil || r.Increment == nil {
				t.Fatalf("reset %d is %+v (start %s, end %s), want %s in segment %d with both values", i, r, ptrString(r.StartValue), ptrString(r.EndValue), want[i].InstanceID, want[i].Segment)
			}
			if r.Segment == 1 {
				sum += *r.Increment
			}
		}
		if sum != 1 {
			t.Errorf("segment 1's generations add %v resets, want the one winner's 1", sum)
		}
		s := c.Segments[1]
		if s.Start != CensusStartRecordOnlyLoss || s.SavedFloor == nil || *s.SavedFloor != s.BaselineSequence || s.UnknownHistoryBefore {
			t.Errorf("segment 1 is %+v (saved floor %s), want a record-only loss from the saved floor", s, ptrString(s.SavedFloor))
		}
		for _, seq := range []uint64{rec.Identities["first_batch"][1], rec.Identities["second_batch"][1]} {
			i := slices.IndexFunc(c.Completion.Identities, func(id CensusIdentity) bool { return id.Seq == seq })
			if i < 0 || c.Completion.Identities[i].State != CensusIdentityRemoved || c.Completion.Identities[i].RemovalProof.Nonce == "" || c.Completion.Identities[i].Source != CensusSourceScripted {
				t.Errorf("the removed identity %d is %+v, want removed and scripted, classified by a commit", seq, c.Completion.Identities)
			}
		}
	})

	t.Run("a failed removal read rides on its identity until a read proves the removal", func(t *testing.T) {
		t.Parallel()
		rec, stored := caseRecordOf(t, CensusCaseRecordOnlyLoss, func(w *censusWorld, _ *CensusCaseRun) { w.failReads = []error{context.DeadlineExceeded} })
		rec.Removals = slices.DeleteFunc(rec.Removals, func(r CensusRemoval) bool { return r.Seq == rec.FailedReads[0].Seq })
		c, err := CensusComparisonOf(rec, stored)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(c.Completion.Identities, func(id CensusIdentity) bool { return id.Seq == rec.FailedReads[0].Seq })
		if i < 0 || c.Completion.Identities[i].FailedRead == nil || c.Completion.Identities[i].FailedRead.Answer != RemovalAnswerTimeout {
			t.Fatalf("identities %+v, want %d with its failed read", c.Completion.Identities, rec.FailedReads[0].Seq)
		}
		requireCensus(t, "a removal whose only read failed", c, map[string]ClauseStatus{"recipients.completion": ClauseIncomplete})
	})

	for _, row := range []struct {
		name   string
		of     string
		change func(*CensusCaseRecord, *[]StoredMessage)
		want   string
	}{
		{"no fence", CensusCaseRecordOnlyLoss, func(r *CensusCaseRecord, _ *[]StoredMessage) { r.Fence = nil }, "fence"},
		{"no evidence of its restart", CensusCaseRecordOnlyLoss, func(r *CensusCaseRecord, _ *[]StoredMessage) { r.Restart = nil }, "restart"},
		{"a removal with no stored read", CensusCaseRecordOnlyLoss, func(r *CensusCaseRecord, _ *[]StoredMessage) { r.Removals[0].Object = nil }, "stored read"},
		{"a scripted identity the consumer did not read", CensusCaseRecordOnlyLoss, func(r *CensusCaseRecord, s *[]StoredMessage) {
			*s = slices.DeleteFunc(*s, func(m StoredMessage) bool { return m.StreamSeq == r.Identities["second_batch"][0] })
		}, "read no message"},
		{"a stored window that falls", CensusCaseStableProfile, func(r *CensusCaseRecord, _ *[]StoredMessage) {
			// l1's window starts above where it ends.
			r.StoredReads[1].Stored["other"] = r.StoredReads[len(r.StoredReads)-1].Stored["other"] + 1
		}, "falls"},
	} {
		t.Run("a record with "+row.name+" is refused", func(t *testing.T) {
			t.Parallel()
			rec, stored := caseRecordOf(t, row.of, nil)
			row.change(rec, &stored)
			if _, err := CensusComparisonOf(rec, stored); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("CensusComparisonOf: %v, want an error naming %s", err, row.want)
			}
		})
	}
}
