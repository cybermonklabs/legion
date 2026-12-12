package envoyload

// census_compare.go is H10B's census comparison (COUNTERS.md, "Committed census coverage
// (H10B)"): comparison.census, which keeps the harness's authoritative reads of the committed
// record, each program's observations of it, the completion of every stored identity through the
// fence, the segments with their committed totals and each process's local increments, the census
// reset counter by process generation, and C1's stored-row eligibility evidence; the rule of the
// classes census-committed and census-history; the harness values of the census rows; the readers
// of the clauses the census decides; and the ten reader copies of "The thirteen census and
// freshness copies".
//
// The writer of the comparison fills the evidence and calls Derive, which fills every field a
// reader judges again: each reader derives those fields once more from the evidence and fails a
// record that states otherwise, so a copy that changes a derived field fails its clause. Invalid,
// torn or missing evidence is incomplete, never clamped, dropped or read as zero.

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/listenertest"
)

// The starts of a census segment (comparison-v1's census.segments[].start): the segment a
// comparison begins in, and the three new baselines a reader case makes.
const (
	CensusStartInitial        = "initial"
	CensusStartRecordOnlyLoss = "record_only_loss"
	CensusStartFullErasure    = "full_erasure"
	CensusStartSameSequence   = "same_sequence_new_time"
)

// The states of a stored identity at the fence (comparison-v1's census.completion.identities[]).
const (
	CensusIdentityPending = "pending"
	CensusIdentityCounted = "counted"
	CensusIdentityRemoved = "removed"
)

// The sources of a stored identity: the case's or profile's script, or another producer the
// independent ordered stream consumer read.
const (
	CensusSourceScripted   = "scripted"
	CensusSourceBackground = "background"
)

// The answers of the harness's stream read of a sequence it removed. Each of the first three
// proves the removal by its kind (census_evidence.go's removal kinds); a timeout, a denial or any
// other failure proves nothing.
const (
	RemovalAnswerNoMessage   = "no_message"
	RemovalAnswerBelowFirst  = "below_first_sequence"
	RemovalAnswerNextGetPast = "next_get_past"
	RemovalAnswerTimeout     = "timeout"
	RemovalAnswerDenied      = "denied"
	RemovalAnswerError       = "error"
)

// removalProofKinds is the removal kind each proving answer proves.
var removalProofKinds = map[string]string{
	RemovalAnswerNoMessage:   RemovalNoMessage,
	RemovalAnswerBelowFirst:  RemovalFirstSequence,
	RemovalAnswerNextGetPast: RemovalNextGet,
}

// The causes of a repeated batch: a holder that counted a batch and did not commit it, which the
// next holder counts again (docs/architecture.md, "So a change of holder counts each message
// once, with one bound").
const (
	RepeatKill                   = "kill"
	RepeatHoldExpiringPause      = "hold_expiring_pause"
	RepeatLeaderMoveBeforeCommit = "leader_move_before_commit"
)

var repeatCauses = []string{RepeatKill, RepeatHoldExpiringPause, RepeatLeaderMoveBeforeCommit}

// censusStoredSeries is the census's count of stored messages by family, whose increments the
// segments keep by process generation.
const censusStoredSeries = "envoy_stream_messages_stored_total"

// CensusComparison is comparison.census (comparison-v1's $defs.census).
type CensusComparison struct {
	BuildKind     CensusBuildKind     `json:"build_kind"`
	Authoritative []CensusCommitted   `json:"authoritative"`
	Observations  []CensusObservation `json:"observations"`
	Completion    CensusCompletion    `json:"completion"`
	Segments      []CensusSegment     `json:"segments"`
	Resets        []CensusResets      `json:"resets"`
	Eligibility   *CensusEligibility  `json:"eligibility"`
	Verdict       RowVerdict          `json:"verdict"`
}

// CensusCompletion is every stored identity through the fence, from the independent ordered stream
// consumer, scripted and background alike, with the harness's read of the stream at the fence, and
// whether each is counted or removed by the committed record.
type CensusCompletion struct {
	FenceSequence uint64           `json:"fence_sequence"`
	Stream        *StreamBounds    `json:"stream"`
	Identities    []CensusIdentity `json:"identities"`
	Complete      bool             `json:"complete"`
}

// CensusIdentity is one stored identity: its stream and sequence, its subject's family, its
// source, and, derived, its state against the latest committed record, the revision that covers
// it and whether it left the awaited list. A removal the harness made carries the read that
// proves it and the commit that classified it; a removal whose read failed carries that read.
type CensusIdentity struct {
	Stream            string              `json:"stream"`
	Seq               uint64              `json:"stream_seq"`
	Family            string              `json:"family"`
	Source            string              `json:"source"`
	State             string              `json:"state"`
	CoveredByRevision *uint64             `json:"covered_by_revision"`
	LeftAwaited       bool                `json:"left_awaited"`
	RemovalProof      *CensusRemovalProof `json:"removal_proof"`
	FailedRead        *CensusFailedRead   `json:"failed_read"`
}

// CensusRemovalProof is the stream read that proves a removal, its kind and answer and the raw
// read the writer stored, and the commit, by revision and nonce, that classified it.
type CensusRemovalProof struct {
	Kind           string    `json:"kind"`
	Answer         string    `json:"answer"`
	Object         ObjectRef `json:"object"`
	CommitRevision uint64    `json:"commit_revision"`
	Nonce          string    `json:"nonce"`
}

// CensusFailedRead is a stream read of a removed sequence that proved nothing: a timeout, a denial
// or another failure.
type CensusFailedRead struct {
	Answer string    `json:"answer"`
	ReadAt time.Time `json:"read_at"`
}

// CensusSegment is one census segment: one stream, bucket incarnation, baseline sequence and writer
// time (derived from the authoritative records), how it started and the evidence its start needs,
// and, derived, its committed U, U's increase within it and the retained identities it counted
// again. HistogramIncrements are each process generation's increments within it from its window's
// start, read while the record's frontier was WindowFrontier; RepeatedBatch is the one
// counted-but-uncommitted batch a holder change may count again, with its proof.
type CensusSegment struct {
	Index                uint64                     `json:"index"`
	StreamIdentity       string                     `json:"stream_identity"`
	BucketIncarnation    time.Time                  `json:"bucket_incarnation"`
	BaselineSequence     uint64                     `json:"baseline_sequence"`
	BaselineWrittenAt    time.Time                  `json:"baseline_written_at"`
	Start                string                     `json:"start"`
	UnknownHistoryBefore bool                       `json:"unknown_history_before"`
	UncountedStart       *uint64                    `json:"uncounted_start"`
	UncountedMax         *uint64                    `json:"uncounted_max"`
	UncountedIncrease    *int64                     `json:"uncounted_increase"`
	RepeatedBatch        *CensusRepeatedBatch       `json:"repeated_batch"`
	RecountedRetained    *uint64                    `json:"recounted_retained"`
	HistogramIncrements  []CensusHistogramIncrement `json:"histogram_increments"`
	JoinedToPrevious     bool                       `json:"joined_to_previous"`
	WindowFrontier       *uint64                    `json:"window_frontier"`
	SavedFloor           *uint64                    `json:"saved_floor"`
	FirstSequence        *uint64                    `json:"first_sequence"`
	Restart              *HostBracket               `json:"restart"`
	StreamCreatedAt      *time.Time                 `json:"stream_created_at"`
}

// CensusRepeatedBatch is a batch a holder counted and did not commit, which the next holder counts
// again: the pin id of the holder that counted it, its stored sequences and how many identities
// they are, and the cause.
type CensusRepeatedBatch struct {
	PinID      string `json:"pin_id"`
	Identities int    `json:"identities"`
	Cause      string `json:"cause"`
	FirstSeq   uint64 `json:"first_seq"`
	LastSeq    uint64 `json:"last_seq"`
}

// CensusHistogramIncrement is one process generation's increment of a census series within a
// segment, to its last observation: a stopped process's last scrape, a killed one's at the kill
// fence.
type CensusHistogramIncrement struct {
	InstanceID        string    `json:"instance_id"`
	Series            string    `json:"series"`
	Family            string    `json:"family"`
	Kind              *string   `json:"kind"`
	Increment         uint64    `json:"increment"`
	LastObservationAt time.Time `json:"last_observation_at"`
}

// CensusResets is one process generation's census reset counter within a segment: its value at
// its first and its last read, and, derived, the increment. A generation started after the
// baseline scrape starts at 0.
type CensusResets struct {
	InstanceID string   `json:"instance_id"`
	Segment    uint64   `json:"segment"`
	StartValue *float64 `json:"start_value"`
	EndValue   *float64 `json:"end_value"`
	Increment  *float64 `json:"increment"`
}

// CensusEligibility is C1's evidence: the case's record (census_cases.go), with its first metric
// read and each published message's session recipients as the census observed them, and the
// tagged listeners it read.
type CensusEligibility struct {
	Evidence  EligibilityEvidence `json:"evidence"`
	Listeners []string            `json:"listeners"`
}

// EligibilityMessage is one of C1's published messages and the census's observation of it: the
// increase of envoy_stream_message_recipients' count and sum of kind session in its family, summed
// over the listeners, from the declaration to its committed count.
type EligibilityMessage struct {
	Subject    string   `json:"subject"`
	StreamSeq  uint64   `json:"stream_seq"`
	Family     string   `json:"family"`
	CountDelta *float64 `json:"count_delta"`
	SumDelta   *float64 `json:"sum_delta"`
}

// ParseCensusComparison reads comparison.census, nil where the record makes no census comparison.
func ParseCensusComparison(raw json.RawMessage) (*CensusComparison, error) {
	if !presentJSON(raw) {
		return nil, nil
	}
	var c CensusComparison
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("comparison.census: %w", err)
	}
	return &c, nil
}

// Write stores c as rec's census comparison.
func (c CensusComparison) Write(rec *ComparisonRecord) error {
	data, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("comparison.census: %w", err)
	}
	rec.Census = data
	return nil
}

// censusCaseStarts is the start of the new segment each reader case opens; C0 and C1 open none.
var censusCaseStarts = map[string]string{
	CensusCaseRecordOnlyLoss:      CensusStartRecordOnlyLoss,
	CensusCaseFullErasure:         CensusStartFullErasure,
	CensusCaseSameSequenceNewTime: CensusStartSameSequence,
}

// censusCaseVerdicts is the comparison verdict of each case verdict.
var censusCaseVerdicts = map[string]RowVerdict{VerdictPass: RowPass, VerdictFail: RowFail, VerdictIncomplete: RowIncomplete}

// CensusComparisonOf builds comparison.census from rec, a reader case's record, and stored, the
// independent ordered stream consumer's read of the messages the stream stored. The record is the
// source of the build, the authoritative records and observations, the fence, the removals with
// their raw reads and the reads that proved nothing, the scripted identities, each process
// generation's reset counter from where the case began following it to its last read, C0's stored
// window and C1's eligibility evidence; stored is the source of every identity through the fence
// and of its family. Each segment's start is the case's: the first is the initial segment, and the
// one new segment a case opens starts as the case names, with its restart's evidence
// (CensusCaseRestart: the surviving census durable's saved floor or the stream's first sequence,
// read just before the start), the host bracket and the stream's creation. A generation running at
// the case's start keeps its resets in the first segment, one the case started in the new one. The
// derived fields are Derive's. Evidence it cannot divide is an error, never a comparison with that
// part left out: no fence, a segment list the case does not open, a new segment with no restart
// evidence, a scripted identity the consumer did not read, a removal with no stored read, a stored
// window that falls or lacks a family.
func CensusComparisonOf(rec *CensusCaseRecord, stored []StoredMessage) (CensusComparison, error) {
	if rec.Fence == nil {
		return CensusComparison{}, fmt.Errorf("the %s record keeps no read of the stream at its fence", rec.Case)
	}
	groups, err := censusRecordGroups(rec.Committed)
	if err != nil {
		return CensusComparison{}, err
	}
	start, opens := censusCaseStarts[rec.Case]
	switch {
	case !opens && len(groups) != 1:
		return CensusComparison{}, fmt.Errorf("%s opens no segment and its records hold %d", rec.Case, len(groups))
	case opens && len(groups) != 2:
		return CensusComparison{}, fmt.Errorf("%s opens one segment and its records hold %d", rec.Case, len(groups))
	}
	verdict, ok := censusCaseVerdicts[rec.Verdict]
	if !ok {
		return CensusComparison{}, fmt.Errorf("the %s record's verdict %q is no case verdict", rec.Case, rec.Verdict)
	}
	c := CensusComparison{BuildKind: rec.Build, Authoritative: slices.Clone(rec.Committed), Observations: nonNilSlice(slices.Clone(rec.Observations)),
		Segments: make([]CensusSegment, len(groups)), Resets: []CensusResets{}, Verdict: verdict}
	for i := range groups {
		s := &c.Segments[i]
		s.Start, s.HistogramIncrements, s.StreamCreatedAt = CensusStartInitial, []CensusHistogramIncrement{}, new(rec.Fence.Created)
		if i == 0 {
			continue
		}
		if rec.Restart == nil {
			return CensusComparison{}, fmt.Errorf("the %s record keeps no evidence of the restart that opens its new segment", rec.Case)
		}
		s.Start, s.UnknownHistoryBefore, s.Restart = start, censusErasure(start), rec.HostBracket
		if start == CensusStartRecordOnlyLoss {
			s.SavedFloor = rec.Restart.SavedFloor
		} else {
			s.FirstSequence = new(rec.Restart.FirstSeq)
		}
	}
	if err := censusStoredWindow(rec.StoredReads, c.Segments); err != nil {
		return CensusComparison{}, err
	}
	for _, r := range rec.ResetStarts {
		// A generation running at the case's start counts in the first segment, and one the case
		// started in the segment its restart opened, the last.
		entry := CensusResets{InstanceID: r.InstanceID}
		if r.Started {
			entry.Segment = uint64(len(groups) - 1)
		}
		if r.Value.Present {
			entry.StartValue = new(*r.Value.Value)
		}
		for _, read := range rec.Resets {
			if read.InstanceID == r.InstanceID {
				entry.EndValue = nil
				if read.Value.Present {
					entry.EndValue = new(*read.Value.Value)
				}
			}
		}
		c.Resets = append(c.Resets, entry)
	}
	if c.Completion, err = censusCompletionOf(rec, stored, groups); err != nil {
		return CensusComparison{}, err
	}
	if e := rec.Eligibility; e != nil {
		eligibility := &CensusEligibility{Evidence: *e, Listeners: []string{}}
		for _, r := range e.Readiness {
			if !slices.Contains(eligibility.Listeners, r.Instance) {
				eligibility.Listeners = append(eligibility.Listeners, r.Instance)
			}
		}
		c.Eligibility = eligibility
	}
	if err := c.Derive(); err != nil {
		return CensusComparison{}, err
	}
	return c, nil
}

// censusStoredWindow fills the segment's histogram increments from C0's stored window: each
// process generation's envoy_stream_messages_stored_total by family from its first read to its
// last, with the frontier its window starts from. A window in a case that opens a segment, whose
// generations start from different frontiers, whose total falls or is no whole number, or that
// lacks a family at one end, is evidence it cannot divide.
func censusStoredWindow(reads []CensusStoredRead, segments []CensusSegment) error {
	if len(reads) == 0 {
		return nil
	}
	if len(segments) != 1 {
		return fmt.Errorf("a stored window in a case of %d segments: only C0's one segment keeps one", len(segments))
	}
	type window struct{ first, last *CensusStoredRead }
	windows := map[string]*window{}
	var order []string
	for i := range reads {
		r := &reads[i]
		w, ok := windows[r.InstanceID]
		if !ok {
			w = &window{first: r}
			windows[r.InstanceID] = w
			order = append(order, r.InstanceID)
		}
		w.last = r
	}
	s := &segments[0]
	for _, instance := range order {
		w := windows[instance]
		if w.first == w.last {
			return fmt.Errorf("%s's stored window has one read, no end", instance)
		}
		switch {
		case s.WindowFrontier == nil:
			s.WindowFrontier = new(w.first.Frontier)
		case *s.WindowFrontier != w.first.Frontier:
			return fmt.Errorf("%s's stored window starts from frontier %d, another generation's from %d", instance, w.first.Frontier, *s.WindowFrontier)
		}
		if len(w.first.Stored) != len(w.last.Stored) {
			return fmt.Errorf("%s serves %d families of %s at its window's start and %d at its end", instance, len(w.first.Stored), censusStoredSeries, len(w.last.Stored))
		}
		for _, family := range slices.Sorted(maps.Keys(w.last.Stored)) {
			from, ok := w.first.Stored[family]
			to := w.last.Stored[family]
			if !ok || to < from || to != float64(uint64(to)) || from != float64(uint64(from)) {
				return fmt.Errorf("%s's %s of %s goes from %v (served %t) to %v: a total that falls, is absent or is no whole number is no increment", instance, censusStoredSeries, family, from, ok, to)
			}
			s.HistogramIncrements = append(s.HistogramIncrements, CensusHistogramIncrement{InstanceID: instance, Series: censusStoredSeries, Family: family,
				Increment: uint64(to - from), LastObservationAt: w.last.At})
		}
	}
	return nil
}

// censusCompletionOf is the completion of rec's fence: every message stored through it, from the
// independent stream consumer's read, with its family; scripted where the case's record names it,
// background otherwise; with the stored read that proves the removal the harness made and the
// first commit read since that classified it, or the case's last read of it that proved nothing.
func censusCompletionOf(rec *CensusCaseRecord, stored []StoredMessage, groups []censusSegmentRecords) (CensusCompletion, error) {
	fence := *rec.Fence
	stream := groups[len(groups)-1].final().StreamIdentity
	scripted := map[uint64]bool{}
	for _, seqs := range rec.Identities {
		for _, s := range seqs {
			scripted[s] = true
		}
	}
	if rec.Eligibility != nil {
		for _, p := range rec.Eligibility.Published {
			scripted[p.StreamSeq] = true
		}
	}
	c := CensusCompletion{FenceSequence: fence.LastSeq, Stream: &fence, Identities: []CensusIdentity{}}
	read := map[uint64]bool{}
	for _, m := range stored {
		if m.StreamSeq == 0 || m.StreamSeq > fence.LastSeq {
			continue
		}
		if read[m.StreamSeq] {
			return CensusCompletion{}, fmt.Errorf("the stream consumer read %d twice", m.StreamSeq)
		}
		read[m.StreamSeq] = true
		if m.Family == "" {
			return CensusCompletion{}, fmt.Errorf("the stream consumer's read of %d names no family", m.StreamSeq)
		}
		id := CensusIdentity{Stream: stream, Seq: m.StreamSeq, Family: m.Family, Source: CensusSourceBackground}
		if scripted[m.StreamSeq] {
			id.Source = CensusSourceScripted
		}
		if i := slices.IndexFunc(rec.Removals, func(r CensusRemoval) bool { return r.Seq == m.StreamSeq }); i >= 0 {
			r := rec.Removals[i]
			if r.Object == nil {
				return CensusCompletion{}, fmt.Errorf("the removal of %d keeps no stored read", r.Seq)
			}
			proof := &CensusRemovalProof{Kind: r.Kind, Answer: r.Answer, Object: *r.Object}
			for _, g := range groups {
				for _, committed := range g {
					if proof.Nonce == "" && !committed.ReadAt.Before(r.ProvedAt) && committed.Frontier >= r.Seq && !slices.Contains(committed.Awaited, r.Seq) {
						proof.CommitRevision, proof.Nonce = committed.CommitRevision, committed.Nonce
					}
				}
			}
			id.RemovalProof = proof
		} else {
			for _, f := range rec.FailedReads {
				if f.Seq == m.StreamSeq {
					id.FailedRead = &CensusFailedRead{Answer: f.Answer, ReadAt: f.ReadAt}
				}
			}
		}
		c.Identities = append(c.Identities, id)
	}
	for _, s := range slices.Sorted(maps.Keys(scripted)) {
		if s <= fence.LastSeq && !read[s] {
			return CensusCompletion{}, fmt.Errorf("the stream consumer read no message at %d, which the case stored", s)
		}
	}
	slices.SortFunc(c.Identities, func(a, b CensusIdentity) int { return cmpUint(a.Seq, b.Seq) })
	return c, nil
}

// censusSegmentRecords is one segment's authoritative records, by commit revision.
type censusSegmentRecords []CensusCommitted

func (g censusSegmentRecords) first() CensusCommitted { return g[0] }
func (g censusSegmentRecords) final() CensusCommitted { return g[len(g)-1] }

// holds is whether r is one of the segment's records: its stream, incarnation and baseline.
func (g censusSegmentRecords) holds(r CensusCommitted) bool { return g[0].sameSegment(r) }

// censusRecordGroups divides the authoritative records into segments, in the order the harness
// read them: a change of the stream, the bucket incarnation, the baseline sequence or its writer
// time starts one. Within a segment the records go by revision, and U and the frontier never fall
// as the revision grows. A record of an earlier segment read after a later segment's, or a record
// whose U or frontier falls within its segment, is contradictory evidence.
func censusRecordGroups(records []CensusCommitted) ([]censusSegmentRecords, error) {
	if len(records) == 0 {
		return nil, errors.New("the comparison holds no authoritative read of the committed record")
	}
	ordered := slices.Clone(records)
	slices.SortStableFunc(ordered, func(a, b CensusCommitted) int { return a.ReadAt.Compare(b.ReadAt) })
	var groups []censusSegmentRecords
	for _, r := range ordered {
		i := slices.IndexFunc(groups, func(g censusSegmentRecords) bool { return g.holds(r) })
		switch {
		case i < 0:
			groups = append(groups, censusSegmentRecords{r})
		case i != len(groups)-1:
			return nil, fmt.Errorf("the record at revision %d of the segment of baseline %d at %s was read after a later segment's", r.CommitRevision, r.BaselineSequence, r.BaselineWrittenAt.Format(time.RFC3339Nano))
		default:
			groups[i] = append(groups[i], r)
		}
	}
	for _, g := range groups {
		slices.SortStableFunc(g, func(a, b CensusCommitted) int { return cmpUint(a.CommitRevision, b.CommitRevision) })
		for i := 1; i < len(g); i++ {
			if g[i].CommittedUncounted < g[i-1].CommittedUncounted || g[i].Frontier < g[i-1].Frontier {
				return nil, fmt.Errorf("within the segment of baseline %d the record at revision %d holds U %d and frontier %d, below revision %d's %d and %d",
					g[i].BaselineSequence, g[i].CommitRevision, g[i].CommittedUncounted, g[i].Frontier, g[i-1].CommitRevision, g[i-1].CommittedUncounted, g[i-1].Frontier)
			}
		}
	}
	return groups, nil
}

func cmpUint(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// censusEvidenceProblems is each way c's evidence cannot be judged: no authoritative record; a
// record no commit writes (a nonce of another form, no stream, incarnation or writer time, a
// baseline past the frontier plus one, more awaited sequences than censusstate.MaxAwaited, or
// awaited sequences not each in [1, frontier], ascending, once); two records of one incarnation
// that share a revision or a nonce and differ, an uncertain or repeated commit; and an
// observation of another kind than the build's, or a normal build's observation with an
// incarnation and a nonce it cannot serve.
func censusEvidenceProblems(c CensusComparison) []string {
	var issues issueList
	if c.BuildKind != CensusNormal && c.BuildKind != CensusTagged {
		issues.addf("the build kind %q is neither normal nor tagged", c.BuildKind)
	}
	if len(c.Authoritative) == 0 {
		issues.addf("the comparison holds no authoritative read of the committed record")
	}
	for _, r := range c.Authoritative {
		at := fmt.Sprintf("the record at revision %d", r.CommitRevision)
		switch {
		case !censusNonce.MatchString(r.Nonce):
			issues.addf("%s carries the nonce %q, which no commit makes", at, r.Nonce)
		case r.StreamIdentity == "" || r.BucketIncarnation.IsZero() || r.BaselineWrittenAt.IsZero() || r.ReadAt.IsZero():
			issues.addf("%s names no stream, bucket incarnation, writer time or read time", at)
		case r.BaselineSequence > r.Frontier+1:
			issues.addf("%s has the baseline %d past its frontier %d plus one", at, r.BaselineSequence, r.Frontier)
		case len(r.Awaited) > censusstate.MaxAwaited:
			issues.addf("%s awaits %d sequences, more than %d: an over-bound list is never a record", at, len(r.Awaited), censusstate.MaxAwaited)
		}
		for i, seq := range r.Awaited {
			if seq == 0 || seq > r.Frontier || (i > 0 && seq <= r.Awaited[i-1]) {
				issues.addf("%s awaits %v, not each in [1, %d], ascending, once: a truncated or torn list", at, r.Awaited, r.Frontier)
				break
			}
		}
	}
	for i, a := range c.Authoritative {
		for _, b := range c.Authoritative[i+1:] {
			if !a.BucketIncarnation.Equal(b.BucketIncarnation) || (a.CommitRevision != b.CommitRevision && a.Nonce != b.Nonce) {
				continue
			}
			if a.CommitRevision != b.CommitRevision || a.Nonce != b.Nonce || a.Frontier != b.Frontier || a.CommittedUncounted != b.CommittedUncounted ||
				a.BaselineSequence != b.BaselineSequence || !a.BaselineWrittenAt.Equal(b.BaselineWrittenAt) || !slices.Equal(a.Awaited, b.Awaited) {
				issues.addf("the records at revisions %d and %d share a revision or the nonce %s and differ: an uncertain or repeated commit", a.CommitRevision, b.CommitRevision, a.Nonce)
			}
		}
	}
	for _, o := range c.Observations {
		switch {
		case o.Kind != c.BuildKind:
			issues.addf("%s's observation is of a %s build, the comparison's is %s", o.InstanceID, o.Kind, c.BuildKind)
		case o.Kind == CensusNormal && o.Control != nil:
			issues.addf("%s's observation of a normal build carries a control read, an incarnation and a nonce such a build cannot serve", o.InstanceID)
		}
	}
	return issues
}

// Derive fills each field of c a reader judges again from its evidence: each segment's identity
// from its authoritative records; its committed U as the largest current observation within it;
// the U it starts from, its first record's for the comparison's first segment and 0 for a new
// baseline, and U's increase within it from there; for a segment a full erasure starts, the
// retained identities it counted again; each identity's state against the latest committed
// record that keeps its coverage (censusCoveringRecord); whether every identity through the fence
// is complete; and each process generation's reset increment. It refuses evidence it cannot
// divide: a segment list of another length than the records give.
func (c *CensusComparison) Derive() error {
	groups, err := censusRecordGroups(c.Authoritative)
	if err != nil {
		return err
	}
	if len(groups) != len(c.Segments) {
		return fmt.Errorf("the authoritative records hold %d segments and the comparison lists %d: a changed baseline time alone opens a segment", len(groups), len(c.Segments))
	}
	for i := range c.Completion.Identities {
		id := &c.Completion.Identities[i]
		id.State, id.CoveredByRevision, id.LeftAwaited = censusIdentityState(censusCoveringRecord(groups, c.Segments, id.Seq), *id)
	}
	c.Completion.Complete = censusComplete(c.Completion)
	for i := range c.Segments {
		s, g := &c.Segments[i], groups[i]
		r := g.final()
		s.Index, s.StreamIdentity, s.BucketIncarnation, s.BaselineSequence, s.BaselineWrittenAt = uint64(i), r.StreamIdentity, r.BucketIncarnation, r.BaselineSequence, r.BaselineWrittenAt
		s.JoinedToPrevious = false
		s.HistogramIncrements = nonNilSlice(s.HistogramIncrements)
		s.UncountedMax = censusObservedMaximum(c.Observations, g)
		start := g.first().CommittedUncounted
		if i > 0 && s.Start != CensusStartInitial {
			start = 0
		}
		s.UncountedStart = new(start)
		s.UncountedIncrease = new(int64(r.CommittedUncounted) - int64(start))
		s.RecountedRetained = nil
		if i > 0 && censusErasure(s.Start) {
			s.RecountedRetained = new(censusRecounted(c.Completion.Identities, r, groups[i-1].final()))
		}
	}
	for i := range c.Resets {
		r := &c.Resets[i]
		r.Increment = nil
		if r.StartValue != nil && r.EndValue != nil {
			r.Increment = new(*r.EndValue - *r.StartValue)
		}
	}
	return nil
}

// censusCoveringRecord is the latest committed record that keeps seq's coverage: the current
// segment's, unless seq lies below its baseline and a record-only loss opened it, which keeps the
// coverage below the census durable's floor, so the segment before it judges seq. A full erasure
// keeps no earlier coverage, so its own record judges seq, and leaves it pending unless a stream
// read proves its removal.
func censusCoveringRecord(groups []censusSegmentRecords, segments []CensusSegment, seq uint64) CensusCommitted {
	i := len(groups) - 1
	for i > 0 && seq < groups[i].final().BaselineSequence && segments[i].Start == CensusStartRecordOnlyLoss {
		i--
	}
	return groups[i].final()
}

// censusErasure is whether start is a full erasure, its unchanged-sequence repeat among them.
func censusErasure(start string) bool {
	return start == CensusStartFullErasure || start == CensusStartSameSequence
}

// censusIdentityState is id's state against final, the latest committed record: removed where a
// stream read proves the removal the harness made; pending where its removal read proved nothing,
// or where final does not cover it (below the baseline, past the frontier, or still awaited however
// far the frontier passed it); counted otherwise, covered by final's revision.
func censusIdentityState(final CensusCommitted, id CensusIdentity) (string, *uint64, bool) {
	left := !slices.Contains(final.Awaited, id.Seq)
	switch {
	case id.RemovalProof != nil && removalProofKinds[id.RemovalProof.Answer] == id.RemovalProof.Kind:
		return CensusIdentityRemoved, nil, left
	case id.RemovalProof != nil || id.FailedRead != nil || !final.Covers(id.Seq):
		return CensusIdentityPending, nil, left
	}
	return CensusIdentityCounted, new(final.CommitRevision), true
}

// censusComplete is whether every identity through the fence is counted or removed.
func censusComplete(c CensusCompletion) bool {
	if len(c.Identities) == 0 {
		return false
	}
	return !slices.ContainsFunc(c.Identities, func(id CensusIdentity) bool {
		return id.Seq <= c.FenceSequence && id.State != CensusIdentityCounted && id.State != CensusIdentityRemoved
	})
}

// censusObservedMaximum is the largest U an observation served that matches a record of g, nil
// where none matches: the maximum of the current copies within one segment, never their sum and
// never a sample of another segment.
func censusObservedMaximum(observations []CensusObservation, g censusSegmentRecords) *uint64 {
	var largest *uint64
	for _, o := range observations {
		if !censusMatchesSegment(o, g) {
			continue
		}
		u := uint64(*o.Uncounted.Value)
		if largest == nil || u > *largest {
			largest = new(u)
		}
	}
	return largest
}

// censusMatchesSegment is whether o is a current observation of one of g's records.
func censusMatchesSegment(o CensusObservation, g censusSegmentRecords) bool {
	return slices.ContainsFunc(g, func(r CensusCommitted) bool {
		ok, _ := o.Judge(r)
		return ok
	})
}

// censusRecounted is how many identities final, a full erasure's record, counted that previous,
// the segment before it, had already counted: those at or below previous's frontier.
func censusRecounted(identities []CensusIdentity, final, previous CensusCommitted) uint64 {
	var n uint64
	for _, id := range identities {
		if id.RemovalProof == nil && id.FailedRead == nil && final.Covers(id.Seq) && previous.Covers(id.Seq) {
			n++
		}
	}
	return n
}

// censusExpectedResets is the resets a segment's start adds: one for the winner of a record-only
// loss, none for any other start.
func censusExpectedResets(start string) float64 {
	if start == CensusStartRecordOnlyLoss {
		return 1
	}
	return 0
}

// censusDerived is rec's census comparison as written and as Derive makes it again from its
// evidence, or the incomplete verdict of clause where the record has none or its evidence cannot be
// judged.
func censusDerived(rec *ComparisonRecord, clause string) (written, derived CensusComparison, groups []censusSegmentRecords, missing *ClauseVerdict) {
	incomplete := func(format string, args ...any) *ClauseVerdict {
		return &ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: fmt.Sprintf(format, args...)}
	}
	if !presentJSON(rec.Census) {
		return written, derived, nil, incomplete("the record holds no census comparison: census_compare.go fills comparison.census")
	}
	if err := json.Unmarshal(rec.Census, &written); err != nil {
		return written, derived, nil, incomplete("comparison.census does not read: %v", err)
	}
	if issues := censusEvidenceProblems(written); len(issues) > 0 {
		return written, derived, nil, incomplete("comparison.census cannot be judged: %s", joinIssues(issues))
	}
	if err := json.Unmarshal(rec.Census, &derived); err != nil {
		return written, derived, nil, incomplete("comparison.census does not read: %v", err)
	}
	if err := derived.Derive(); err != nil {
		return written, derived, nil, incomplete("comparison.census cannot be judged: %v", err)
	}
	groups, _ = censusRecordGroups(written.Authoritative)
	return written, derived, groups, nil
}

// censusVerdicts gathers one clause's parts.
type censusVerdicts struct {
	clause string
	parts  []ClauseVerdict
}

func (v *censusVerdicts) add(status ClauseStatus, format string, args ...any) {
	v.parts = append(v.parts, ClauseVerdict{ID: v.clause, Status: status, Detail: fmt.Sprintf(format, args...)})
}

func (v *censusVerdicts) verdict(empty string) ClauseVerdict {
	if len(v.parts) == 0 {
		return ClauseVerdict{ID: v.clause, Status: ClauseIncomplete, Detail: empty}
	}
	return worstVerdict(v.clause, v.parts)
}

func ptrEqual[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func ptrString[T any](p *T) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprint(*p)
}

// censusCompletionVerdict is recipients.completion: each identity through the fence, from the
// independent ordered stream consumer, holds the state the latest committed record gives it, never
// counted by the frontier alone while awaited, never removed on a read that proved nothing; each
// proved removal names a commit the harness read that classified it, and the record's U holds the
// proved removals at or above its baseline; a pending identity is missing coverage, which fails
// the comparison, and one whose removal read failed is a failed reconciliation, which leaves it
// incomplete. An empty identity list while the stream holds retained messages is incomplete.
func censusCompletionVerdict(c, d CensusComparison, groups []censusSegmentRecords) ClauseVerdict {
	v := censusVerdicts{clause: "recipients.completion"}
	final := groups[len(groups)-1].final()
	if len(c.Completion.Identities) == 0 {
		b := c.Completion.Stream
		switch {
		case b == nil:
			v.add(ClauseIncomplete, "no identity and no read of the stream at the fence")
		case b.LastSeq > 0 && b.LastSeq >= b.FirstSeq:
			v.add(ClauseIncomplete, "no identity while the stream holds %d to %d: an empty consumer with retained data proves no completion", b.FirstSeq, b.LastSeq)
		default:
			v.add(ClauseIncomplete, "the stream holds nothing to complete")
		}
		return v.verdict("")
	}
	seen := map[uint64]bool{}
	removedAtOrAbove := uint64(0)
	for i, id := range c.Completion.Identities {
		name := fmt.Sprintf("%s %d", id.Stream, id.Seq)
		switch {
		case seen[id.Seq]:
			v.add(ClauseIncomplete, "%s is listed twice", name)
			continue
		case id.Stream != final.StreamIdentity:
			v.add(ClauseIncomplete, "%s is of another stream than the committed record's %s", name, final.StreamIdentity)
			continue
		case id.Source != CensusSourceScripted && id.Source != CensusSourceBackground:
			v.add(ClauseIncomplete, "%s has the source %q, neither scripted nor background", name, id.Source)
			continue
		}
		seen[id.Seq] = true
		if id.Seq > c.Completion.FenceSequence {
			continue
		}
		want := d.Completion.Identities[i]
		if id.State != want.State || !ptrEqual(id.CoveredByRevision, want.CoveredByRevision) || id.LeftAwaited != want.LeftAwaited {
			v.add(ClauseFail, "%s is %s by revision %s (left awaited %t); the committed record at revision %d makes it %s by %s (left awaited %t)",
				name, id.State, ptrString(id.CoveredByRevision), id.LeftAwaited, final.CommitRevision, want.State, ptrString(want.CoveredByRevision), want.LeftAwaited)
			continue
		}
		switch want.State {
		case CensusIdentityRemoved:
			p := id.RemovalProof
			at := slices.IndexFunc(c.Authoritative, func(r CensusCommitted) bool { return r.CommitRevision == p.CommitRevision && r.Nonce == p.Nonce })
			if at < 0 || c.Authoritative[at].Frontier < id.Seq || slices.Contains(c.Authoritative[at].Awaited, id.Seq) {
				v.add(ClauseIncomplete, "%s's removal names the commit at revision %d (%s), which the harness read no record of that classified it", name, p.CommitRevision, p.Nonce)
				continue
			}
			if id.Seq >= final.BaselineSequence {
				removedAtOrAbove++
			}
			v.add(ClausePass, "%s is removed, proved by %s and classified by revision %d", name, p.Kind, p.CommitRevision)
		case CensusIdentityPending:
			if id.FailedRead != nil || id.RemovalProof != nil {
				v.add(ClauseIncomplete, "%s's removal read proved nothing: a failed reconciliation leaves it pending", name)
				continue
			}
			v.add(ClauseFail, "%s is not covered by the committed record at revision %d (baseline %d, frontier %d, awaited %v): missing final coverage", name, final.CommitRevision, final.BaselineSequence, final.Frontier, final.Awaited)
		default:
			v.add(ClausePass, "%s is counted by revision %d", name, final.CommitRevision)
		}
	}
	if removedAtOrAbove > final.CommittedUncounted {
		v.add(ClauseFail, "%d proved removals lie at or above the baseline %d and the committed U is %d: each enters U once", removedAtOrAbove, final.BaselineSequence, final.CommittedUncounted)
	}
	if c.Completion.Complete != d.Completion.Complete {
		v.add(ClauseFail, "the record says complete %t, its identities make it %t", c.Completion.Complete, d.Completion.Complete)
	}
	return v.verdict("no identity lies through the fence")
}

// censusSegmentsMatch is the parts that fail where the written segments do not name the segments
// the authoritative records divide into, or one is joined to the one before it.
func censusSegmentsMatch(v *censusVerdicts, c, d CensusComparison) bool {
	ok := true
	for i, s := range c.Segments {
		ds := d.Segments[i]
		if s.StreamIdentity != ds.StreamIdentity || !s.BucketIncarnation.Equal(ds.BucketIncarnation) || s.BaselineSequence != ds.BaselineSequence || !s.BaselineWrittenAt.Equal(ds.BaselineWrittenAt) {
			v.add(ClauseFail, "segment %d names baseline %d at %s, its records baseline %d at %s", i, s.BaselineSequence, s.BaselineWrittenAt.Format(time.RFC3339Nano), ds.BaselineSequence, ds.BaselineWrittenAt.Format(time.RFC3339Nano))
			ok = false
		}
		if s.JoinedToPrevious {
			v.add(ClauseFail, "segment %d is joined to the one before it: a new baseline is a segment boundary", i)
			ok = false
		}
	}
	return ok
}

// censusCommittedVerdict is recipients.committed-uncounted: each segment's U is the largest of the
// current observations within it, which equals its committed record's, never the sum of the
// listeners' copies and never a sample of another segment; the current segment needs at least one
// observation that matches its committed record.
func censusCommittedVerdict(c, d CensusComparison, groups []censusSegmentRecords) ClauseVerdict {
	v := censusVerdicts{clause: "recipients.committed-uncounted"}
	for i, s := range c.Segments {
		ds, r := d.Segments[i], groups[i].final()
		switch {
		case !ptrEqual(s.UncountedMax, ds.UncountedMax):
			v.add(ClauseFail, "segment %d's U is %s, the largest current observation within it %s and its committed record's %d: never a sum, never another segment's",
				i, ptrString(s.UncountedMax), ptrString(ds.UncountedMax), r.CommittedUncounted)
		case ds.UncountedMax == nil && i == len(c.Segments)-1:
			v.add(ClauseIncomplete, "no observation of the current segment matches its committed record at revision %d", r.CommitRevision)
		case ds.UncountedMax != nil:
			v.add(ClausePass, "segment %d's U %d is the largest current observation and its committed record's", i, *ds.UncountedMax)
		}
	}
	return v.verdict("the comparison holds no segment")
}

// censusResetsOf is the reset entries of segment i, and the parts that fail or are incomplete
// where an entry lacks a value, decreases within its process generation, or states another
// increment than its values give.
func censusResetsOf(v *censusVerdicts, c, d CensusComparison, i int) (float64, bool) {
	var sum float64
	ok := true
	for j, r := range c.Resets {
		if r.Segment != uint64(i) {
			continue
		}
		want := d.Resets[j].Increment
		switch {
		case want == nil:
			v.add(ClauseIncomplete, "%s's census resets in segment %d lack a start or an end value", r.InstanceID, i)
			ok = false
		case *want < 0:
			v.add(ClauseIncomplete, "%s's census resets fall from %v to %v within one process generation: a counter that falls is no evidence", r.InstanceID, *r.StartValue, *r.EndValue)
			ok = false
		case !ptrEqual(r.Increment, want):
			v.add(ClauseFail, "%s's census resets increment is %s, its values give %v: a reset is a segment boundary, never a negative rate", r.InstanceID, ptrString(r.Increment), *want)
			ok = false
		default:
			sum += *want
		}
	}
	return sum, ok
}

// censusRecordLossVerdict is recipients.record-loss: each segment a record-only loss starts, with
// the census durable surviving, has a new bucket incarnation of the same stream; its baseline is the
// durable's saved acknowledgement floor and its writer time is after the restart; it keeps its
// coverage below the floor; it starts from U 0, never the earlier segment's U, and U's increase
// is within it, never a negative rate across the boundary; and its process
// generations' resets sum to the one winner's 1.
func censusRecordLossVerdict(c, d CensusComparison, groups []censusSegmentRecords) ClauseVerdict {
	v := censusVerdicts{clause: "recipients.record-loss"}
	found := false
	for i, s := range c.Segments {
		if s.Start != CensusStartRecordOnlyLoss {
			continue
		}
		found = true
		ds := d.Segments[i]
		if i == 0 {
			v.add(ClauseIncomplete, "the record-only loss is the comparison's first segment: no segment before it shows the loss")
			continue
		}
		prev := groups[i-1].final()
		switch {
		case ds.StreamIdentity != prev.StreamIdentity:
			v.add(ClauseIncomplete, "segment %d is of the stream %s, the segment before it of %s", i, ds.StreamIdentity, prev.StreamIdentity)
			continue
		case ds.BucketIncarnation.Equal(prev.BucketIncarnation):
			v.add(ClauseIncomplete, "segment %d keeps the bucket incarnation of the segment before it: no record was lost", i)
			continue
		case s.SavedFloor == nil:
			v.add(ClauseIncomplete, "segment %d has no saved floor of the surviving census durable: its baseline evidence is missing", i)
			continue
		}
		if ds.BaselineSequence != *s.SavedFloor {
			v.add(ClauseFail, "segment %d's baseline is %d, the surviving census durable's saved floor %d", i, ds.BaselineSequence, *s.SavedFloor)
		}
		if s.Restart != nil && ds.BaselineWrittenAt.Before(s.Restart.T1) {
			v.add(ClauseFail, "segment %d's writer time %s is before the restart at %s", i, ds.BaselineWrittenAt.Format(time.RFC3339Nano), s.Restart.T1.Format(time.RFC3339Nano))
		}
		if s.UnknownHistoryBefore {
			v.add(ClauseFail, "segment %d marks unknown earlier coverage: a record-only loss keeps the coverage below the durable's floor", i)
		}
		if !ptrEqual(s.UncountedStart, ds.UncountedStart) {
			v.add(ClauseFail, "segment %d starts from U %s, and a new record starts from %s: a pre-reset U never supplies the new segment's", i, ptrString(s.UncountedStart), ptrString(ds.UncountedStart))
		}
		if !ptrEqual(s.UncountedIncrease, ds.UncountedIncrease) {
			v.add(ClauseFail, "segment %d reports U's change as %s, its own records %s: a reset is a segment boundary, never a negative rate", i, ptrString(s.UncountedIncrease), ptrString(ds.UncountedIncrease))
		}
		if s.JoinedToPrevious {
			v.add(ClauseFail, "segment %d is joined to the one before it", i)
		}
		sum, ok := censusResetsOf(&v, c, d, i)
		switch {
		case !ok:
		case !slices.ContainsFunc(c.Resets, func(r CensusResets) bool { return r.Segment == uint64(i) }):
			v.add(ClauseIncomplete, "segment %d keeps no census reset counter of its process generations", i)
		case sum != 1:
			v.add(ClauseFail, "segment %d's process generations add %v resets, and the one winner of a record-only loss adds 1", i, sum)
		default:
			v.add(ClausePass, "segment %d starts at the saved floor %d from U 0 with one reset, and its own U grows by %s", i, *s.SavedFloor, ptrString(ds.UncountedIncrease))
		}
	}
	if !found {
		v.add(ClauseIncomplete, "the comparison holds no record-only loss segment: runs/h-v-recipients-record-loss.yaml makes it")
	}
	return v.verdict("")
}

// censusFullErasureVerdict is recipients.full-erasure: each segment a full erasure starts, the
// unchanged-sequence repeat among them, has a new bucket incarnation; it starts at the stream's
// first sequence read before the restart, with unknown earlier coverage and no reset; it starts
// from U 0, never a joined history; it counts again exactly the retained identities the segment
// before it counted, past 256 too, never capped; and it holds increments of its own process
// generations alone, no history the erasure cannot recover.
func censusFullErasureVerdict(c, d CensusComparison, groups []censusSegmentRecords) ClauseVerdict {
	v := censusVerdicts{clause: "recipients.full-erasure"}
	found := false
	for i, s := range c.Segments {
		if !censusErasure(s.Start) {
			continue
		}
		found = true
		ds := d.Segments[i]
		if i == 0 {
			v.add(ClauseIncomplete, "the full erasure is the comparison's first segment: no segment before it shows the erasure")
			continue
		}
		prev := groups[i-1].final()
		switch {
		case ds.BucketIncarnation.Equal(prev.BucketIncarnation):
			v.add(ClauseIncomplete, "segment %d keeps the bucket incarnation of the segment before it: nothing was erased", i)
			continue
		case s.FirstSequence == nil:
			v.add(ClauseIncomplete, "segment %d has no read of the stream's first sequence before the restart: its baseline evidence is missing", i)
			continue
		}
		if !s.UnknownHistoryBefore {
			v.add(ClauseFail, "segment %d claims known coverage before its baseline: a full erasure recovers no history", i)
		}
		if ds.BaselineSequence != *s.FirstSequence {
			v.add(ClauseFail, "segment %d's baseline is %d, the stream's first sequence %d", i, ds.BaselineSequence, *s.FirstSequence)
		}
		if !ptrEqual(s.UncountedStart, ds.UncountedStart) {
			v.add(ClauseFail, "segment %d starts from U %s, and a new baseline starts from %s: erased segments are never one exact history", i, ptrString(s.UncountedStart), ptrString(ds.UncountedStart))
		}
		if !ptrEqual(s.UncountedIncrease, ds.UncountedIncrease) {
			v.add(ClauseFail, "segment %d reports U's change as %s, its own records %s", i, ptrString(s.UncountedIncrease), ptrString(ds.UncountedIncrease))
		}
		if !ptrEqual(s.RecountedRetained, ds.RecountedRetained) {
			v.add(ClauseFail, "segment %d counts %s retained identities again, the identities give %s: an exact count, never capped at %d",
				i, ptrString(s.RecountedRetained), ptrString(ds.RecountedRetained), censusstate.MaxAwaited)
		}
		for _, inc := range s.HistogramIncrements {
			if !slices.ContainsFunc(c.Resets, func(r CensusResets) bool { return r.Segment == uint64(i) && r.InstanceID == inc.InstanceID }) {
				v.add(ClauseFail, "segment %d holds an increment of %s, no process generation of the segment: history the erasure cannot recover", i, inc.InstanceID)
			}
		}
		if s.JoinedToPrevious {
			v.add(ClauseFail, "segment %d is joined to the one before it", i)
		}
		sum, ok := censusResetsOf(&v, c, d, i)
		switch {
		case !ok:
		case !slices.ContainsFunc(c.Resets, func(r CensusResets) bool { return r.Segment == uint64(i) }):
			v.add(ClauseIncomplete, "segment %d keeps no census reset counter of its process generations", i)
		case sum != 0:
			v.add(ClauseFail, "segment %d's process generations add %v resets: a full erasure adds none", i, sum)
		default:
			v.add(ClausePass, "segment %d starts at the first sequence %d with unknown earlier coverage, no reset and %s retained identities counted again", i, *s.FirstSequence, ptrString(ds.RecountedRetained))
		}
	}
	if !found {
		v.add(ClauseIncomplete, "the comparison holds no full erasure segment: runs/h-v-recipients-full-erasure.yaml and runs/h-v-recipients-same-sequence.yaml make it")
	}
	return v.verdict("")
}

// censusBaselineClockVerdict is recipients.baseline-clock: each segment's baseline time is its
// records' own writer time, never the stream's creation time, inside the host bracket of the
// restart that opened it; a segment the same sequence opens at a new time has the sequence of the
// segment before it and a later time, and the time alone opens it; and an observation of the
// current segment serves its baseline time.
func censusBaselineClockVerdict(c, d CensusComparison, groups []censusSegmentRecords) ClauseVerdict {
	v := censusVerdicts{clause: "recipients.baseline-clock"}
	censusSegmentsMatch(&v, c, d)
	for i, s := range c.Segments {
		ds := d.Segments[i]
		at := s.BaselineWrittenAt.Format(time.RFC3339Nano)
		if s.StreamCreatedAt != nil && s.BaselineWrittenAt.Equal(*s.StreamCreatedAt) {
			v.add(ClauseFail, "segment %d's baseline time %s is the stream's creation time, never the record's writer time", i, at)
		}
		if s.Restart != nil && (ds.BaselineWrittenAt.Before(s.Restart.T1) || ds.BaselineWrittenAt.After(s.Restart.T2)) {
			v.add(ClauseFail, "segment %d's writer time %s lies outside the host bracket [%s, %s]", i, ds.BaselineWrittenAt.Format(time.RFC3339Nano), s.Restart.T1.Format(time.RFC3339Nano), s.Restart.T2.Format(time.RFC3339Nano))
		}
		if s.Start == CensusStartSameSequence {
			switch {
			case i == 0:
				v.add(ClauseIncomplete, "the same sequence at a new time is the comparison's first segment")
			case s.Restart == nil:
				v.add(ClauseIncomplete, "segment %d has no host bracket of its restart", i)
			case ds.BaselineSequence != groups[i-1].final().BaselineSequence:
				v.add(ClauseFail, "segment %d's baseline %d is not the sequence %d of the segment before it", i, ds.BaselineSequence, groups[i-1].final().BaselineSequence)
			case !ds.BaselineWrittenAt.After(groups[i-1].final().BaselineWrittenAt):
				v.add(ClauseFail, "segment %d's writer time %s is not after the one before it", i, ds.BaselineWrittenAt.Format(time.RFC3339Nano))
			}
		}
	}
	current := groups[len(groups)-1]
	if !slices.ContainsFunc(c.Observations, func(o CensusObservation) bool { return censusMatchesSegment(o, current) }) {
		v.add(ClauseIncomplete, "no observation serves the current segment's baseline sequence and time")
	} else if len(v.parts) == 0 {
		v.add(ClausePass, "each of the %d segments' baseline times is its records' writer time, served by the current observations", len(c.Segments))
	}
	return v.verdict("")
}

// censusIncrementsVerdict is the local counts of recipients.families and recipients.scripted:
// within each segment that keeps its process generations' increments, the stored messages they
// counted, by family, equal the identities the committed record counted past the window's
// frontier, plus the one repeated batch a holder change counted again, whose holder's pin id,
// cause and stored sequences the record keeps; an unproved repeat is incomplete, never an
// allowance, and a batch that names more than the repeat, a blanket allowance among them, fails.
// A reset in the comparison's first segment is an unproved reset, and incomplete.
func censusIncrementsVerdict(clause string) func(c, d CensusComparison, groups []censusSegmentRecords) ClauseVerdict {
	return func(c, d CensusComparison, groups []censusSegmentRecords) ClauseVerdict {
		v := censusVerdicts{clause: clause}
		for i, s := range c.Segments {
			if s.Start != CensusStartInitial {
				continue
			}
			if sum, ok := censusResetsOf(&v, c, d, i); ok && sum > 0 {
				v.add(ClauseIncomplete, "segment %d's process generations add %v resets no case made: an unproved reset", i, sum)
			}
		}
		for i, s := range c.Segments {
			if len(s.HistogramIncrements) == 0 {
				continue
			}
			if s.WindowFrontier == nil {
				v.add(ClauseIncomplete, "segment %d keeps increments and no frontier their window starts from", i)
				continue
			}
			final := groups[i].final()
			from := *s.WindowFrontier
			counted, batched := map[string]uint64{}, map[string]uint64{}
			for _, id := range d.Completion.Identities {
				if id.State != CensusIdentityCounted || id.Seq <= from || id.Seq > final.Frontier {
					continue
				}
				counted[id.Family]++
				if b := s.RepeatedBatch; b != nil && id.Seq >= b.FirstSeq && id.Seq <= b.LastSeq {
					batched[id.Family]++
				}
			}
			increments := map[string]uint64{}
			for _, inc := range s.HistogramIncrements {
				if inc.Series == censusStoredSeries {
					increments[inc.Family] += inc.Increment
				}
			}
			families := slices.Sorted(maps.Keys(increments))
			for f := range counted {
				if !slices.Contains(families, f) {
					families = append(families, f)
				}
			}
			var unproved, mismatched []string
			var excessTotal, batchedTotal uint64
			for _, f := range families {
				inc, n, b := increments[f], counted[f], batched[f]
				batchedTotal += b
				switch {
				case inc < n:
					v.add(ClauseFail, "segment %d's processes counted %d stored messages of %s and the committed record counted %d past frontier %d", i, inc, f, n, from)
				case inc-n == b:
					excessTotal += inc - n
				case s.RepeatedBatch == nil:
					unproved = append(unproved, fmt.Sprintf("%s counted %d, %d more than the %d identities", f, inc, inc-n, n))
				default:
					mismatched = append(mismatched, fmt.Sprintf("%s repeated %d, and the batch holds %d", f, inc-n, b))
				}
			}
			b := s.RepeatedBatch
			switch {
			case len(unproved) > 0:
				v.add(ClauseIncomplete, "segment %d: %s, with no proved repeated batch: an unexplained repeat is never an allowance", i, strings.Join(unproved, "; "))
			case b != nil && (b.PinID == "" || !slices.Contains(repeatCauses, b.Cause)):
				v.add(ClauseIncomplete, "segment %d's repeated batch names no holder's pin id or no known cause (%q)", i, b.Cause)
			case len(mismatched) > 0:
				v.add(ClauseFail, "segment %d: %s", i, strings.Join(mismatched, "; "))
			case b != nil && (uint64(b.Identities) != batchedTotal || uint64(b.Identities) != excessTotal || b.Identities > censusstate.MaxAwaited):
				v.add(ClauseFail, "segment %d's repeated batch names %d identities, the counted identities in [%d, %d] are %d and the repeat %d: no blanket allowance",
					i, b.Identities, b.FirstSeq, b.LastSeq, batchedTotal, excessTotal)
			case b != nil && excessTotal == 0:
				v.add(ClauseFail, "segment %d names a repeated batch that no increment shows", i)
			default:
				v.add(ClausePass, "segment %d's increments equal the counted identities past frontier %d and a proved repeat of %d", i, from, excessTotal)
			}
		}
		return v.verdict("the comparison keeps no process generation's increments within a segment")
	}
}

// censusEligibilityVerdict is recipients.eligibility: C1's fixtures declare each excluded row's
// count 0 and each literal positive control's 1 before any metric is read; each fixture's premise
// holds on every tagged listener's recipient-row-observed report before the declaration; the
// private stream takes the exception subject with its retention and storage kept; and the census
// observed each published message once, with exactly the declared session recipients: a topic
// match alone is never the expected count.
func censusEligibilityVerdict(c, _ CensusComparison, _ []censusSegmentRecords) ClauseVerdict {
	v := censusVerdicts{clause: "recipients.eligibility"}
	e := c.Eligibility
	if e == nil {
		v.add(ClauseIncomplete, "the comparison holds no stored-row eligibility evidence: runs/h-v-recipients-eligibility.yaml makes it")
		return v.verdict("")
	}
	ev := e.Evidence
	switch {
	case len(ev.Fixtures) == 0:
		v.add(ClauseIncomplete, "the eligibility evidence declares no fixture")
		return v.verdict("")
	case ev.DeclaredAt.IsZero() || ev.FirstMetricReadAt == nil:
		v.add(ClauseIncomplete, "the eligibility evidence keeps no declaration time or no first metric read")
		return v.verdict("")
	case len(e.Listeners) < 2:
		v.add(ClauseIncomplete, "the eligibility evidence reads %d tagged listeners, and the row reads both", len(e.Listeners))
		return v.verdict("")
	}
	for _, f := range ev.Fixtures {
		excluded := len(f.RowTopics) > 0
		if excluded && f.Expected != 0 || !excluded && f.Expected != 1 {
			v.add(ClauseFail, "%s declares %d recipients on %s: an excluded row counts 0 and a literal positive control 1", f.SessionID, f.Expected, f.Subject)
		}
	}
	if !slices.EqualFunc(ev.Declared, ev.Fixtures, func(a, b EligibilityFixture) bool {
		return a.SessionID == b.SessionID && a.Subject == b.Subject && a.Expected == b.Expected
	}) {
		v.add(ClauseFail, "the declared counts are not the fixtures' own")
	}
	if ev.DeclaredAt.After(*ev.FirstMetricReadAt) {
		v.add(ClauseFail, "the counts were declared at %s, after the first metric read at %s: a metric is never fixture readiness", ev.DeclaredAt.Format(time.RFC3339Nano), ev.FirstMetricReadAt.Format(time.RFC3339Nano))
	}
	if !slices.Contains(ev.PrivateAfter.Subjects, eligibilityExceptionSubject) || ev.PrivateAfter.Retention != ev.PrivateBefore.Retention || ev.PrivateAfter.Storage != ev.PrivateBefore.Storage {
		v.add(ClauseFail, "the private test stream after the subject's add is %+v, before %+v", ev.PrivateAfter, ev.PrivateBefore)
	}
	for _, l := range e.Listeners {
		for _, f := range ev.Fixtures {
			i := slices.IndexFunc(ev.Readiness, func(r EligibilityReadiness) bool { return r.Instance == l && r.Report.SessionID == f.SessionID })
			switch {
			case i < 0:
				v.add(ClauseIncomplete, "%s holds no recipient-row-observed report of %s", l, f.SessionID)
			case ev.Readiness[i].At.After(ev.DeclaredAt):
				v.add(ClauseFail, "%s's report of %s came after the declaration", l, f.SessionID)
			default:
				if why := eligibilityPremise(f, ev.Readiness[i].Report, ev.SeededSHA256[f.SessionID]); why != "" {
					v.add(ClauseFail, "%s's report of %s: %s", l, f.SessionID, why)
				}
			}
		}
	}
	var subjects []string
	for _, f := range ev.Fixtures {
		if !slices.Contains(subjects, f.Subject) {
			subjects = append(subjects, f.Subject)
		}
	}
	for _, subject := range subjects {
		want := 0
		for _, f := range ev.Fixtures {
			if f.Subject == subject {
				want += f.Expected
			}
		}
		p := slices.IndexFunc(ev.Published, func(p EligibilityPublish) bool { return p.Subject == subject })
		if p < 0 {
			v.add(ClauseIncomplete, "no message was published on %s", subject)
			continue
		}
		if ev.Published[p].At.Before(ev.DeclaredAt) {
			v.add(ClauseFail, "the message on %s was published before the counts were declared", subject)
		}
		m := slices.IndexFunc(ev.Messages, func(m EligibilityMessage) bool {
			return m.Subject == subject && m.StreamSeq == ev.Published[p].StreamSeq
		})
		switch {
		case m < 0 || ev.Messages[m].CountDelta == nil || ev.Messages[m].SumDelta == nil:
			v.add(ClauseIncomplete, "no census observation of the message on %s at %d", subject, ev.Published[p].StreamSeq)
		case *ev.Messages[m].CountDelta == 0:
			v.add(ClauseIncomplete, "the census has not counted the message on %s yet", subject)
		case *ev.Messages[m].CountDelta != 1:
			v.add(ClauseFail, "the census observed the message on %s %v times", subject, *ev.Messages[m].CountDelta)
		case *ev.Messages[m].SumDelta != float64(want):
			v.add(ClauseFail, "the census counted %v session recipients of the message on %s, and %d are declared eligible: a topic match alone is not the expected count", *ev.Messages[m].SumDelta, subject, want)
		default:
			v.add(ClausePass, "the census counted the declared %d session recipients of the message on %s", want, subject)
		}
	}
	return v.verdict("")
}

// censusReader reads clause from rec's census comparison with judge.
func censusReader(clause string, judge func(c, d CensusComparison, groups []censusSegmentRecords) ClauseVerdict) CountersClauseReader {
	return func(rec *ComparisonRecord) ClauseVerdict {
		c, d, groups, missing := censusDerived(rec, clause)
		if missing != nil {
			return *missing
		}
		got := judge(c, d, groups)
		got.ID = clause
		return got
	}
}

// CensusRowEvidence is what the rule of a census row reads beside its values: for U and the
// baseline gauges the committed record of the current segment and the observations the row
// compares, and for the reset counter each process generation's values and whether a reset falls in
// a segment no case started.
type CensusRowEvidence struct {
	Committed    *CensusCommitted
	Observations []CensusObservation
	Resets       []CensusResets
	Unproved     bool
}

// censusRowRule is the rule of census-committed and census-history. A census-committed row holds
// the largest listener sample, never their sum, to its committed record's value exactly, once an
// observation matches that record. A census-history row holds the resets summed by process
// generation to those the segments' starts add exactly; a counter that falls within its process
// generation is no evidence, and a reset in a segment no case started is an unproved reset. Either
// is incomplete where its evidence is missing.
func censusRowRule(ev SeriesEvidence) Judgement {
	j := Judgement{Tolerance: classTolerance(ev.Class), ProgramValue: ev.Program}
	verdict := func(v RowVerdict, format string, args ...any) Judgement {
		j.Verdict, j.Reason = v, fmt.Sprintf(format, args...)
		return j
	}
	row, ok := ev.Extension.(CensusRowEvidence)
	if !ok {
		return verdict(RowIncomplete, "census_compare.go reads the row's census evidence, which its harness value lacks")
	}
	if ev.Harness == nil {
		return verdict(RowIncomplete, "the harness has no value from the committed record")
	}
	h := *ev.Harness
	if ev.Class == ClassCensusHistory {
		var sum float64
		for _, r := range row.Resets {
			if r.StartValue == nil || r.EndValue == nil {
				return verdict(RowIncomplete, "%s's census resets lack a start or an end value", r.InstanceID)
			}
			if *r.EndValue < *r.StartValue {
				return verdict(RowIncomplete, "%s's census resets fall from %v to %v within one process generation: a counter that falls is no evidence, never a negative rate", r.InstanceID, *r.StartValue, *r.EndValue)
			}
			sum += *r.EndValue - *r.StartValue
		}
		j.ProgramValue = new(sum)
		switch {
		case sum != h && row.Unproved:
			return verdict(RowIncomplete, "the process generations add %v resets, %v of them in a segment no case started: an unproved reset", sum, sum-h)
		case sum != h:
			return verdict(RowFail, "the process generations add %v resets, and the segments' starts %v", sum, h)
		}
		return verdict(RowPass, "the process generations add the %v resets the segments' starts make", sum)
	}
	if row.Committed == nil {
		return verdict(RowIncomplete, "the row names no committed record")
	}
	if !slices.ContainsFunc(row.Observations, func(o CensusObservation) bool { ok, _ := o.Judge(*row.Committed); return ok }) {
		return verdict(RowIncomplete, "no observation matches the committed record at revision %d", row.Committed.CommitRevision)
	}
	if ev.Program == nil {
		return verdict(RowIncomplete, "the program served no sample")
	}
	if p := *ev.Program; p != h {
		return verdict(RowFail, "the program serves %v and the committed record holds %v: the largest listener sample, never their sum", p, h)
	}
	return verdict(RowPass, "the program serves the committed record's %v", h)
}

// CensusHarnessValues is the harness's values of the census rows from c, whose fields Derive
// filled: U of the current segment's committed record, against the largest listener sample; each
// current observation's baseline sequence and time, by the listener's generation, against the
// record's; and the resets the segments' starts add, against the increments summed by process
// generation.
func CensusHarnessValues(c CensusComparison) ([]HarnessValue, error) {
	groups, err := censusRecordGroups(c.Authoritative)
	if err != nil {
		return nil, err
	}
	if len(groups) != len(c.Segments) {
		return nil, fmt.Errorf("the authoritative records hold %d segments and the comparison lists %d", len(groups), len(c.Segments))
	}
	current := groups[len(groups)-1]
	final := current.final()
	var matched []CensusObservation
	for _, o := range c.Observations {
		if ok, _ := o.Judge(final); ok {
			matched = append(matched, o)
		}
	}
	out := []HarnessValue{{Program: cmdListener, Series: censusstate.UncountedSeries, Value: new(float64(final.CommittedUncounted)),
		Extension: CensusRowEvidence{Committed: &final, Observations: matched}}}
	var instances []string
	for _, o := range matched {
		if !slices.Contains(instances, o.InstanceID) {
			instances = append(instances, o.InstanceID)
		}
	}
	for _, instance := range instances {
		own := slices.DeleteFunc(slices.Clone(matched), func(o CensusObservation) bool { return o.InstanceID != instance })
		ev := CensusRowEvidence{Committed: &final, Observations: own}
		out = append(out,
			HarnessValue{Program: cmdListener, InstanceID: instance, Series: censusstate.BaselineSequenceSeries, Value: new(float64(final.BaselineSequence)), Extension: ev},
			HarnessValue{Program: cmdListener, InstanceID: instance, Series: censusstate.BaselineTimestampSeries, Value: new(final.BaselineTimestampSeconds()), Extension: ev})
	}
	var expected float64
	unproved := false
	for i, s := range c.Segments {
		expected += censusExpectedResets(s.Start)
		if s.Start == CensusStartInitial && slices.ContainsFunc(c.Resets, func(r CensusResets) bool {
			return r.Segment == uint64(i) && r.StartValue != nil && r.EndValue != nil && *r.EndValue > *r.StartValue
		}) {
			unproved = true
		}
	}
	out = append(out, HarnessValue{Program: cmdListener, Series: listenertest.CensusResetsSeries, Value: new(expected),
		Extension: CensusRowEvidence{Resets: slices.Clone(c.Resets), Unproved: unproved}})
	return out, nil
}

// censusReaderCopyFiles are the ten census reader copies' committed files (COUNTERS.md, "The
// thirteen census and freshness copies").
//
//go:embed controls/recipients-*.json
var censusReaderCopyFiles embed.FS

// censusCopyOps is each transformation a census reader copy makes of a successful record's
// comparison.census, answering false where the record holds nothing the transformation changes.
// Each changes the fields the readers judge again and leaves the evidence the writer recorded, so
// the real reader fails the copy.
var censusCopyOps = map[string]func(c *CensusComparison, groups []censusSegmentRecords) bool{
	// sum_uncounted states the current segment's U as the sum of the current observations' served
	// U, each copy of a nonzero committed U added.
	"sum_uncounted": func(c *CensusComparison, groups []censusSegmentRecords) bool {
		last := len(c.Segments) - 1
		var sum float64
		n := 0
		for _, o := range c.Observations {
			if censusMatchesSegment(o, groups[last]) && *o.Uncounted.Value > 0 {
				sum += *o.Uncounted.Value
				n++
			}
		}
		if n < 2 {
			return false
		}
		c.Segments[last].UncountedMax = new(uint64(sum))
		return true
	},
	// stale_reset states the first record-only loss segment's starting U as the segment before it's
	// final committed U.
	"stale_reset": func(c *CensusComparison, groups []censusSegmentRecords) bool {
		i := censusFirstSegment(*c, CensusStartRecordOnlyLoss)
		if i < 1 || groups[i-1].final().CommittedUncounted == 0 {
			return false
		}
		c.Segments[i].UncountedStart = new(groups[i-1].final().CommittedUncounted)
		return true
	},
	// negative_reset_rate reports the first record-only loss segment's change of U as its final U
	// less the segment before it's, the fall across the reset read as a rate.
	"negative_reset_rate": func(c *CensusComparison, groups []censusSegmentRecords) bool {
		i := censusFirstSegment(*c, CensusStartRecordOnlyLoss)
		if i < 1 {
			return false
		}
		rate := int64(groups[i].final().CommittedUncounted) - int64(groups[i-1].final().CommittedUncounted)
		if ptrEqual(c.Segments[i].UncountedIncrease, &rate) {
			return false
		}
		c.Segments[i].UncountedIncrease = new(rate)
		return true
	},
	// join_erasure starts the first full erasure segment's U from the segment before it's final
	// committed U, one exact history across the erasure.
	"join_erasure": func(c *CensusComparison, groups []censusSegmentRecords) bool {
		i := censusFirstSegment(*c, CensusStartFullErasure)
		if i < 1 || groups[i-1].final().CommittedUncounted == 0 {
			return false
		}
		c.Segments[i].UncountedStart = new(groups[i-1].final().CommittedUncounted)
		return true
	},
	// cap_recount caps the first full erasure segment's retained identities counted again at 256.
	"cap_recount": func(c *CensusComparison, _ []censusSegmentRecords) bool {
		i := censusFirstSegment(*c, CensusStartFullErasure)
		if i < 1 || c.Segments[i].RecountedRetained == nil || *c.Segments[i].RecountedRetained <= censusstate.MaxAwaited {
			return false
		}
		c.Segments[i].RecountedRetained = new(uint64(censusstate.MaxAwaited))
		return true
	},
	// recover_history claims known coverage before the first full erasure segment and gives it the
	// segment before it's increments.
	"recover_history": func(c *CensusComparison, _ []censusSegmentRecords) bool {
		i := censusFirstSegment(*c, CensusStartFullErasure)
		if i < 1 || !c.Segments[i].UnknownHistoryBefore {
			return false
		}
		c.Segments[i].UnknownHistoryBefore = false
		c.Segments[i].HistogramIncrements = append(slices.Clone(c.Segments[i].HistogramIncrements), c.Segments[i-1].HistogramIncrements...)
		return true
	},
	// erasure_reset adds one reset to the first process generation of the first full erasure
	// segment.
	"erasure_reset": func(c *CensusComparison, _ []censusSegmentRecords) bool {
		i := censusFirstSegment(*c, CensusStartFullErasure)
		if i < 1 {
			return false
		}
		j := slices.IndexFunc(c.Resets, func(r CensusResets) bool { return r.Segment == uint64(i) && r.EndValue != nil && r.Increment != nil })
		if j < 0 {
			return false
		}
		c.Resets[j].EndValue, c.Resets[j].Increment = new(*c.Resets[j].EndValue+1), new(*c.Resets[j].Increment+1)
		return true
	},
	// stream_created_time states the first same-sequence segment's baseline time as the stream's
	// creation time.
	"stream_created_time": func(c *CensusComparison, _ []censusSegmentRecords) bool {
		i := censusFirstSegment(*c, CensusStartSameSequence)
		if i < 0 || c.Segments[i].StreamCreatedAt == nil || c.Segments[i].StreamCreatedAt.Equal(c.Segments[i].BaselineWrittenAt) {
			return false
		}
		c.Segments[i].BaselineWrittenAt = *c.Segments[i].StreamCreatedAt
		return true
	},
	// ignore_awaiting marks each counted identity an authoritative record still awaited, its
	// frontier past it, as counted by that record: completion by the frontier alone.
	"ignore_awaiting": func(c *CensusComparison, _ []censusSegmentRecords) bool {
		changed := false
		for i, id := range c.Completion.Identities {
			if id.State != CensusIdentityCounted {
				continue
			}
			for _, r := range c.Authoritative {
				if r.StreamIdentity == id.Stream && r.Frontier >= id.Seq && slices.Contains(r.Awaited, id.Seq) {
					c.Completion.Identities[i].CoveredByRevision = new(r.CommitRevision)
					changed = true
					break
				}
			}
		}
		return changed
	},
	// failed_read_removal answers the first proved removal's stream read with a timeout and keeps
	// it classified as a proved removal.
	"failed_read_removal": func(c *CensusComparison, _ []censusSegmentRecords) bool {
		i := slices.IndexFunc(c.Completion.Identities, func(id CensusIdentity) bool {
			return id.State == CensusIdentityRemoved && id.RemovalProof != nil
		})
		if i < 0 {
			return false
		}
		p := *c.Completion.Identities[i].RemovalProof
		p.Answer = RemovalAnswerTimeout
		c.Completion.Identities[i].RemovalProof = &p
		return true
	},
}

// censusFirstSegment is the index of c's first segment of start, -1 for none; the first full
// erasure is the first segment either kind of erasure starts.
func censusFirstSegment(c CensusComparison, start string) int {
	return slices.IndexFunc(c.Segments, func(s CensusSegment) bool {
		return s.Start == start || start == CensusStartFullErasure && censusErasure(s.Start)
	})
}

// censusReaderCopyKind is the copy kind of copy: it changes the saved fields of comparison.census
// as copy's transformation says and expects exactly copy's clause to fail.
func censusReaderCopyKind(copy apiReaderCopy) CopyTransformFunc {
	return func(rec *EndRecord) (*EndRecord, error) {
		comparison, err := ParseComparison(rec.Comparison)
		if err != nil {
			return nil, fmt.Errorf("copy %s: %w", copy.ID, err)
		}
		c, err := ParseCensusComparison(comparison.Census)
		if err != nil || c == nil {
			return nil, fmt.Errorf("copy %s: the record holds no census comparison to change (%v)", copy.ID, err)
		}
		groups, err := censusRecordGroups(c.Authoritative)
		if err != nil || len(groups) != len(c.Segments) {
			return nil, fmt.Errorf("copy %s: the census comparison's segments cannot be divided (%v)", copy.ID, err)
		}
		if !censusCopyOps[copy.Transformation.Op](c, groups) {
			return nil, fmt.Errorf("copy %s: the census comparison takes no %s, so the copy would change nothing", copy.ID, copy.Transformation.Op)
		}
		if err := c.Write(comparison); err != nil {
			return nil, err
		}
		if rec.Comparison, err = comparison.Extension(); err != nil {
			return nil, err
		}
		rec.Run.ExpectFail, rec.Run.MustPass = []string{copy.ExpectedClause}, false
		return rec, nil
	}
}

// readCensusReaderCopies reads the committed census reader copies, refusing one that names an
// unknown op, another check, or a clause of no check.
func readCensusReaderCopies() ([]apiReaderCopy, error) {
	entries, err := censusReaderCopyFiles.ReadDir("controls")
	if err != nil {
		return nil, err
	}
	m, _ := CheckClauseManifest("h-v-recipients")
	var out []apiReaderCopy
	var errs []error
	for _, e := range entries {
		data, err := censusReaderCopyFiles.ReadFile(path.Join("controls", e.Name()))
		if err != nil {
			return nil, err
		}
		var c apiReaderCopy
		if err := json.Unmarshal(data, &c); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
			continue
		}
		_, clause := m.Clause(c.ExpectedClause)
		switch {
		case c.ID != strings.TrimSuffix(e.Name(), ".json") || c.Check != "h-v-recipients" || c.Kind != "reader_copy":
			errs = append(errs, fmt.Errorf("%s names the copy %s of %s (%s)", e.Name(), c.ID, c.Check, c.Kind))
		case censusCopyOps[c.Transformation.Op] == nil:
			errs = append(errs, fmt.Errorf("%s: no transformation %q", e.Name(), c.Transformation.Op))
		case !clause:
			errs = append(errs, fmt.Errorf("%s expects %s, no clause of h-v-recipients", e.Name(), c.ExpectedClause))
		default:
			out = append(out, c)
		}
	}
	return out, errors.Join(errs...)
}

func init() {
	RegisterEvidenceClassRule(ClassCensusCommitted, censusRowRule)
	RegisterEvidenceClassRule(ClassCensusHistory, censusRowRule)
	for clause, judge := range map[string]func(c, d CensusComparison, groups []censusSegmentRecords) ClauseVerdict{
		"recipients.completion":          censusCompletionVerdict,
		"recipients.committed-uncounted": censusCommittedVerdict,
		"recipients.record-loss":         censusRecordLossVerdict,
		"recipients.full-erasure":        censusFullErasureVerdict,
		"recipients.baseline-clock":      censusBaselineClockVerdict,
		"recipients.eligibility":         censusEligibilityVerdict,
		"recipients.families":            censusIncrementsVerdict("recipients.families"),
		"recipients.scripted":            censusIncrementsVerdict("recipients.scripted"),
	} {
		RegisterCountersClauseReader(clause, censusReader(clause, judge))
	}
	copies, err := readCensusReaderCopies()
	if err != nil {
		panic(fmt.Sprintf("the census reader copies under controls/: %v", err))
	}
	for _, c := range copies {
		RegisterCopyKind(c.ID, censusReaderCopyKind(c))
	}
}
