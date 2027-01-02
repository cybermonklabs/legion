package mergewindow

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// ConflictKey names one conflict question at one base: does landing Head, on top of Below landed
// on Base ("" for nothing below), add a conflict to Protected.
type ConflictKey struct{ Base, Below, Head, Protected string }

// Answers holds the conflict worker's answers by their question.
type Answers map[ConflictKey]conflicts.Answer

func answered(a conflicts.Answer) bool {
	return a.Verdict == conflicts.VerdictConflict || a.Verdict == conflicts.VerdictClean || a.Verdict == conflicts.VerdictChangeConflictsBase
}

// VerdictKind is what the window says of one pull request.
type VerdictKind int

const (
	// Free: no ready pull request of higher delivery rank, and no merge-queue entry confirmed at its
	// head on the default branch outside its stack, conflicts with it. A conflict with another pull
	// request of higher rank is information only (PullRequestVerdict.Information).
	Free VerdictKind = iota
	// Queued: it is in the merge queue, and queued work lands.
	Queued
	// ConflictsWithBase: its change conflicts with the default branch, so GitHub holds it until
	// the branch is merged in, and the window cannot judge it until then.
	ConflictsWithBase
	// MergeGroup: a merge group's commit, whose queued pull requests land.
	MergeGroup
	// Held: its merge would add a conflict to a ready pull request of higher rank or to a member of
	// a group that the merge bot tests or merges (inFlight).
	Held
	// NotJudged: a fact the verdict needs was not read.
	NotJudged
	// GivesWay: the repository's observation has expired (Snapshot.GiveWay).
	GivesWay
	// WaitsForCap: every other rule frees it, and the merge queue has no place for it at its
	// rank under the repository's queue cap.
	WaitsForCap
	// WaitsForLayer: every other rule frees it, and under the repository's queue cap it waits for
	// a layer below it in its stack that is neither in the merge queue nor freed, since GitHub's
	// merge queue takes a stack bottom layer first: it waits for that layer, not for the cap.
	WaitsForLayer
)

// Holder is a ready pull request of higher effective rank on the default branch, or a member of a
// group that the merge bot tests or merges, that a pull request's merge would add a
// conflict to: Number is the holder, Layer the layer of the landing run whose change conflicts
// (the pull request itself outside a stack), Files the files git names, and FileCount how many
// files conflict, which can be more than Files holds (conflicts.Answer.FileCount).
type Holder struct {
	Number, Layer int
	Files         []string
	FileCount     int
}

// InformationConflict is a conflict that a pull request's merge would add to a pull request of
// higher rank outside its stack that holds nothing in this window (window.informs): R12 shows it
// as information only, and it holds nobody, so it is no Holder. Number is the other pull request,
// Layer the layer of the landing run whose change conflicts (the pull request itself outside a
// stack), Files the files git names, and FileCount how many files conflict, which can be more
// than Files holds (conflicts.Answer.FileCount). Number and Layer are pull request numbers.
type InformationConflict struct {
	Number, Layer int
	Files         []string
	FileCount     int
}

// PullRequestVerdict is the window's verdict of one pull request, and its line in its head's
// summary. Wait is what a pull request that waits for the queue cap (WaitsForCap) waits on.
// Asked names, by a fact of Unread, a pull request that some outcome of that fact makes a holder
// of this one, so the title and the line can say that the window cannot tell whether it holds
// this one.
// Information lists the conflicts with higher-ranked pull requests outside this run's stack
// that cannot hold it (window.informs), with the conflicting layers and the files git names.
// Line is the verdict's own line, and it names no such conflict: the head's summary adds them
// after Line, as information only (R12), as far as the summary has room, so information changes
// neither Line nor Named, which the merge bot keeps as the evidence of its groups.
// Named is each other pull request that Line may name: empty where it names none, and nil where
// that is not known, since Line copies text that others choose or the answer of a failed read.
type PullRequestVerdict struct {
	Number              int
	Kind                VerdictKind
	Holders             []Holder
	Information         []InformationConflict
	Unread              []string
	Causes              map[string]string
	Asked               map[string]int
	PeerReadUntil       time.Time
	peerReadOnly        bool
	ConflictReadPending bool
	Wait                CapWait
	LowerLayer          int
	Line                string
	Named               []int
	confirmed           []Holder
	pulls               map[string]int
	information         string
	informationBrief    string
	// judgedNotJudged is whether the window judged this pull request Not judged and publishes it
	// as a conflict with the default branch (render), so the decision journal can record the
	// judgement rather than the published verdict (decisionsOf).
	judgedNotJudged bool
	judgedUnread    []string
}

func (v PullRequestVerdict) hasConfirmedHold() bool {
	return v.Kind == Held || len(v.confirmed) > 0
}

// CapWait is what a pull request that waits for the queue cap (WaitsForCap) waits on when judged.
// Length is the queue's length and Cap is its cap. Length may reach or pass Cap.
//
// Taken lists the numbers of the pull requests that take a place first.
// Given counts the places given to heads above it in this pass.
// Needed counts the places its own head needs.
// Taken is complete before any wait is made and shared by the pass's waits.
//
// Above counts pull requests, ready or not,
// that wait above it: each that waits for the cap before it, and each layer that waits for layers
// below it that each wait for the cap or are so counted, since that layer takes a place right after
// them. A layer that waits for a layer below it that cannot be freed in the pass, or that is Not
// judged, takes no next place and is not counted.
//
// counted is the numbers of the pull requests in Length, Given, Needed and Above, some of them
// twice, and 0 for a queue entry that GitHub gave no pull request.
type CapWait struct {
	Length, Cap, Above int
	Taken              []int
	Given, Needed      int
	counted            []int
}

// HeadVerdict is the check run one head gets: GitHub keeps one verdict for a commit, so the pull
// requests that share a head share it. Rank is the delivery rank its post is ordered by
// (installationOrder): the highest effective rank of a pull request at the head that was read, by
// postOrder, and a rank not read where none was read or the head is a merge group's. Kept is
// whether the run published at the head stays as it is, nothing posted there, whatever the rest
// says: under a queue cap, a pull request at it that the recorded queue names has a queue move that
// waits for a read, a run is published there, and the head's own verdict is one the cap alone
// decides (kept).
type HeadVerdict struct {
	Head, Conclusion, Title, Summary string
	Kept                             bool
	waitsFor                         []string
	waitedBound                      bool
	PullRequests                     []PullRequestVerdict
	Rank                             DeliveryRank
}

// Evaluation is Evaluate's answer: the verdict of each head, and the admission list, the pull
// requests every rule of the window but the queue cap frees. The pass's log carries the list
// (admissionLog), and it is what a later enqueuer or a page of the repository's queue would read.
// While places are short, the list is in the order the cap gives them places (admit); else it is
// in the order of the heads. Unadmitted is, once the merge bot reads the window (Snapshot.Bot),
// a row for each open pull request at its head that the list does not hold, at the head "" where
// its head is not read, and for each member of a group in flight, at the head the group holds,
// whose head moved or is not read (unadmitted). Nothing admits from Unadmitted; the merge bot
// names its Reason when a staged member leaves for want of an admission, and waits for a later
// pass only where the row is not Refused.
type Evaluation struct {
	Judgement        int64
	PassAt           time.Time
	InputFingerprint string
	Heads            []HeadVerdict
	Admissions       []Admission
	Unadmitted       []Unadmitted
}

// Unadmitted is a row of Evaluation.Unadmitted: pull request Number at Head, which the pass's
// admission list leaves out. Kind is its verdict there (Not judged at a head that is not read or
// that it left), and Reason says why the list leaves it out, in the words of the rule that left it
// out where one did, else its verdict's line. Refused is whether Reason is a refusal at that head:
// a draft, a place in the merge queue, another trunk, a readiness GitHub's facts refuse, a verdict
// other than Free or Not judged, or a head it left. Otherwise the pass lacked a fact (a head, a
// queue place or a fact of its run not read, a Not judged verdict) or named no rule, and a later
// pass may admit it.
type Unadmitted struct {
	Number  int
	Head    string
	Kind    VerdictKind
	Reason  string
	Refused bool
}

// Admission is one pull request of the admission list, at its head: Free where its head gets a
// success, WaitsForCap where it waits for a place, WaitsForLayer where it waits for a layer below
// it in its stack, NotJudged where the cap could not judge it or its head's check is Not judged,
// and Held where its head's check is held by another pull request at it; a pull request at a head
// kept as published (HeadVerdict.Kept) has none. Reason says why, in the words of its line. Rank
// is its effective rank, each rank it counts at with its board rank, naming an issue of a private
// project too, so only operators read it (admissionRank); Readiness is its readiness as its line
// says it; Since is when it became ready (zero where no time is recorded). The pass's log carries
// all of it (admissionLog).
type Admission struct {
	Number          int
	Head            string
	Kind            VerdictKind
	Reason          string
	Rank, Readiness string
	Since           time.Time
}
