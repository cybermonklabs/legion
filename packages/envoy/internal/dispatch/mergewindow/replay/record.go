// Package replay replays one past window of a repository's GitHub history through the merge
// window's own code. A Record holds that history; Run feeds it in time order through Dispatch's
// intake, its window reconcile and the merge window's evaluator, on a fake clock, against a fake
// GitHub and a fake conflict worker that answer from the record alone, and answers every check run
// the evaluator posted. Judge checks each posted verdict against the window's rules with the facts
// of its moment as the record holds them, Merges lists the merges that broke ready work of higher
// rank, and Report says what a replay proved. This file holds the record and its time-state
// helpers; github.go and worker.go hold the two fakes, replay.go the run, judge.go the judge,
// merges.go the merge list, report.go the report, and faults.go the planted faults the judge must
// find.
package replay

import (
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// RecordVersion is the version of the record this package reads and writes.
const RecordVersion = 1

// noAnswer is the error the fake worker answers a question the record holds no answer for.
const noAnswer = "the record holds no answer for this question"

// The kinds of fact an Unread names.
const (
	UnreadReviews     = "reviews"
	UnreadChecks      = "checks"
	UnreadState       = "state"
	UnreadQueue       = "queue"
	UnreadStack       = "stack"
	UnreadIssue       = "issue"
	UnreadAttribution = "attribution"
)

// Record is one past window [From, To) of one repository: its pull requests as GitHub held them
// over time, the Dispatch issues their attribution names with each issue's fields over time, the
// conflict worker's answers at the recorded heads with the AnswerSets naming each folded set's
// build commit and conflict method, and the facts the recorder could not read. Every slice of
// timed values is sorted by time. Commits and Paths are the tables the answers and answer sets
// index.
type Record struct {
	Version        int
	Repo           string    // owner/name, GitHub's spelling
	From, To       time.Time // the window [From, To)
	ReadAt         time.Time // when the recorder read GitHub and Dispatch
	DefaultBranch  string
	RequiredChecks []string // the default branch's required check names, as read at ReadAt
	Main           []MainAt // the default branch's head: the first entry is its head at From
	Pulls          []Pull   // every pull request open at some time in [From, To), by number
	Issues         []Issue  // every Dispatch issue a pull request's attribution can name, and each ancestor
	Projects       []Project
	Commits        []string       // the commit table the answers index (full 40-hex SHAs)
	Paths          []string       // the path table the answers' files index
	Answers        []BaseAnswers  // conflict answers, one entry per base, in the order the replay meets the bases
	ForwardMerges  []ForwardMerge // the worker's forward-merge answers
	AnswerSets     []AnswerSet    // one entry per answers file folded in, in fold order
	Unread         []Unread       // facts the recorder could not read
	// Notes are what the recorder found and holds as no fact (RecordWindow): a pull request one
	// population walk found and another missed, Dispatch's event log overriding a resolve, a value
	// read only at ReadAt. The replay reads none of them.
	Notes []string

	// index is the answers decoded once (AnswerAt, ForwardMergeAt); issueIndex indexes Issues by
	// key once (Issue).
	indexOnce      sync.Once
	index          *answerIndex
	issueIndexOnce sync.Once
	issueIndex     map[string]int
}

// MainAt is the default branch's head from At on.
type MainAt struct {
	At  time.Time
	SHA string
}

// Pull is one pull request over time. Each slice of timed values holds the value from its time on,
// its first entry the value at Opened.
type Pull struct {
	Number   int
	HeadRef  string // the head branch name
	HeadRepo string // owner/name of the head repository ("" when GitHub no longer names it)
	URL      string
	Opened   time.Time // createdAt
	States   []StateAt // open, closed, merged, with times (opened, closed, reopened, merged)
	Heads    []HeadAt  // the head commit over time, from its first head; each with the push time
	Bases    []BaseAt  // the base branch over time
	Drafts   []DraftAt // draft flag over time
	Titles   []TextAt  // title over time
	Bodies   []TextAt  // body over time (the recorder may hold only the body as read at ReadAt: then one entry at Opened)
	Reviews  []Review  // by SubmittedAt
	Queue    []QueueStay
	Checks   []CheckRun // the required checks' runs at each head, by StartedAt
	Stacks   []StackAt  // native stack membership over time (nil Number for none)
	// Attribution is the Dispatch issue Dispatch attributed the pull request to, over time, from
	// the issue.pull_request_attribution_changed events of Dispatch's event log; the first entry
	// holds the attribution at Opened ("" Issue: Dispatch read it and found no issue).
	Attribution []AttributionAt
	MergeCommit string // the merge commit, for a merged pull request
}

// StateAt is a pull request's state from At on: "open", "closed" or "merged".
type StateAt struct {
	At    time.Time
	State string
}

// HeadAt is a pull request's head commit from At on, the push time.
type HeadAt struct {
	At  time.Time
	SHA string
}

// BaseAt is a pull request's base branch from At on.
type BaseAt struct {
	At  time.Time
	Ref string
}

// DraftAt is a pull request's draft flag from At on.
type DraftAt struct {
	At    time.Time
	Draft bool
}

// TextAt is a pull request's title or body from At on.
type TextAt struct {
	At   time.Time
	Text string
}

// Review is one review GitHub holds: its author's opinion (APPROVED, CHANGES_REQUESTED or
// COMMENTED) at Commit, submitted at SubmittedAt and dismissed at DismissedAt where it was.
// WriteAccess is whether the author could write to Repo, as read at ReadAt.
type Review struct {
	ID          int64
	Author      string
	State       string
	Commit      string
	SubmittedAt time.Time
	DismissedAt *time.Time
	WriteAccess bool
}

// QueueStay is one stay in the merge queue: Left is nil while the pull request is still queued at
// To, and Reason is GitHub's RemovedFromMergeQueueEvent reason, "merged" for a merge.
type QueueStay struct {
	Entered time.Time
	Left    *time.Time
	Reason  string
}

// CheckRun is one run of a required check at Head: started at StartedAt, and completed with
// Conclusion at CompletedAt where it completed.
type CheckRun struct {
	Head, Name         string
	ID                 int64
	Status, Conclusion string
	StartedAt          time.Time
	CompletedAt        *time.Time
}

// StackAt is a pull request's GitHub stack from At on: its number and trunk, nil Number for none.
type StackAt struct {
	At     time.Time
	Number *int
	Trunk  string
}

// AttributionAt is the issue Dispatch attributed a pull request to from At on, "" for none.
type AttributionAt struct {
	At    time.Time
	Issue string
}

// Issue is one Dispatch issue and its own fields over time, from its event log.
type Issue struct {
	Key, Project string
	Number       int
	States       []IssueAt
}

// IssueAt is an issue's own fields from At on.
type IssueAt struct {
	At            time.Time
	Priority      *int   // the issue's own priority (nil: none)
	Rank          string // board rank
	Parent        string // parent key ("" for none)
	Repo          string // the issue's own repository ("" for none)
	Status        string
	ExternalLinks []string
}

// Project is a Dispatch project an issue of the record is in.
type Project struct{ Key, DefaultRepo string }

// BaseAnswers is the conflict worker's answers at one base. The set of questions the recorder
// answered at this base is the previous entry's set (empty for the first entry), plus Added, minus
// Removed. A question is [3]int{below+1 (0 for none), head, protected}, each an index into Commits
// (below as index+1). Every question of the set is clean unless Other lists it.
type BaseAnswers struct {
	Base           int // index into Commits
	Added, Removed [][3]int
	Other          []Answer
}

// Answer is a question's answer other than clean: Verdict is conflict, change_conflicts_base or
// error, Files indexes Paths.
type Answer struct {
	Question  [3]int
	Verdict   conflicts.Verdict
	Files     []int
	FileCount int
	Error     string
}

// ForwardMerge is the worker's answer whether To only merges Base into From.
type ForwardMerge struct {
	Base, From, To string
	Only           bool
	Error          string
}

// AnswerSet names the build commit and conflict method that gave one folded set of answers, its
// shard, and the bases it answered.
type AnswerSet struct {
	Commit string // the commit whose conflict method gave the set
	Method int    // conflicts.MethodVersion of that method
	Shard  string // the shard the set answered ("" for all), as Shard.String() prints it
	Bases  []int  // indexes into Commits of each base the set gave an answer or a pair at, ascending
}

// Unread is a fact the recorder could not read, in the span [From, To). Fact names it in the
// words a verdict names it ("the reviews of #12"); Kind is one of the Unread* kinds; Pull, Issue
// and Head say whose it is, zero where it is no pull request's, issue's or head's. A rule of R3
// whose facts at a verdict's moment hold one is not checked for that verdict: the unchecked item
// names it (Unchecked.Unread, BrokenMerge.Unread for R4's pair).
type Unread struct {
	Fact     string
	Pull     int
	Issue    string
	Head     string
	Kind     string
	From, To time.Time
}

// ReadRecord reads the record at path, gunzipping it where the name ends in .gz, and validates it.
func ReadRecord(path string) (*Record, error) { return readDocument[Record](path, "the record") }

// DecodeRecord decodes one record from r and validates it.
func DecodeRecord(r io.Reader) (*Record, error) { return decodeDocument[Record](r) }

// WriteRecord writes rec to path as JSON, gzipped where the name ends in .gz.
func WriteRecord(path string, rec *Record) error { return writeDocument(path, rec) }

// EncodeRecord encodes rec to w as JSON.
func EncodeRecord(w io.Writer, rec *Record) error { return json.NewEncoder(w).Encode(rec) }

// document is a file of this package's that validates itself: a Record, a Needed or an Answers.
type document[T any] interface {
	*T
	Validate() error
}

// readDocument reads the document at path, gunzipping it where the name ends in .gz, and validates
// it. An error after the file opens names the document by noun ("the record", "needed",
// "answers") and path.
func readDocument[T any, P document[T]](path, noun string) (*T, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var reader io.Reader = file
	if strings.HasSuffix(path, ".gz") {
		unzipped, err := gzip.NewReader(file)
		if err != nil {
			return nil, fmt.Errorf("read %s %s: %w", noun, path, err)
		}
		defer unzipped.Close()
		reader = unzipped
	}
	v, err := decodeDocument[T, P](reader)
	if err != nil {
		return nil, fmt.Errorf("read %s %s: %w", noun, path, err)
	}
	return v, nil
}

// decodeDocument decodes one document from r, refusing a field it does not know, and validates it.
func decodeDocument[T any, P document[T]](r io.Reader) (*T, error) {
	v := new(T)
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return nil, err
	}
	if err := P(v).Validate(); err != nil {
		return nil, err
	}
	return v, nil
}

// writeDocument writes v to path as JSON, gzipped where the name ends in .gz.
func writeDocument(path string, v any) (err error) {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if !strings.HasSuffix(path, ".gz") {
		return json.NewEncoder(file).Encode(v)
	}
	zipped := gzip.NewWriter(file)
	if err := json.NewEncoder(zipped).Encode(v); err != nil {
		return err
	}
	return zipped.Close()
}

var (
	shaPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	projectPattern = regexp.MustCompile(contracts.ProjectKeyPattern)
	unreadKinds    = []string{UnreadReviews, UnreadChecks, UnreadState, UnreadQueue, UnreadStack, UnreadIssue, UnreadAttribution}
)

// Validate refuses a malformed record with a sentence naming the field at fault.
func (r *Record) Validate() error {
	if r.Version != RecordVersion {
		return fmt.Errorf("the record's Version is %d; this replay reads version %d", r.Version, RecordVersion)
	}
	if owner, name, ok := strings.Cut(r.Repo, "/"); !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return fmt.Errorf("the record's Repo %q is not owner/name", r.Repo)
	}
	if !r.From.Before(r.To) {
		return fmt.Errorf("the record's From (%s) is not before its To (%s)", stamp(r.From), stamp(r.To))
	}
	if r.DefaultBranch == "" {
		return errors.New("the record's DefaultBranch is empty")
	}
	if len(r.Main) == 0 {
		return errors.New("the record's Main holds no head: its first entry is the default branch's head at From")
	}
	if r.Main[0].At.After(r.From) {
		return fmt.Errorf("the record's Main[0] is at %s, after From: the first entry is the default branch's head at From", stamp(r.Main[0].At))
	}
	if err := sorted("Main", r.Main, func(m MainAt) time.Time { return m.At }); err != nil {
		return err
	}
	for i, m := range r.Main {
		if err := sha("the record's", fmt.Sprintf("Main[%d].SHA", i), m.SHA); err != nil {
			return err
		}
	}
	issues := map[string]*Issue{}
	for i := range r.Issues {
		issue := &r.Issues[i]
		field := fmt.Sprintf("Issues[%d]", i)
		switch {
		case issue.Key == "":
			return fmt.Errorf("the record's %s has no Key", field)
		case issues[issue.Key] != nil:
			return fmt.Errorf("the record's %s repeats the issue %s", field, issue.Key)
		case !projectPattern.MatchString(issue.Project):
			return fmt.Errorf("the record's %s.Project %q is no Dispatch project key", field, issue.Project)
		case issue.Number <= 0:
			return fmt.Errorf("the record's %s.Number is %d, not a positive number", field, issue.Number)
		case len(issue.States) == 0:
			return fmt.Errorf("the record's %s.States is empty", field)
		}
		issues[issue.Key] = issue
		if err := sorted(field+".States", issue.States, func(s IssueAt) time.Time { return s.At }); err != nil {
			return err
		}
		for k, s := range issue.States {
			if s.Priority != nil && (*s.Priority < 0 || *s.Priority > 3) {
				return fmt.Errorf("the record's %s.States[%d].Priority is %d, outside 0 to 3", field, k, *s.Priority)
			}
		}
	}
	for i, issue := range r.Issues {
		for k, s := range issue.States {
			if s.Parent != "" && issues[s.Parent] == nil {
				return fmt.Errorf("the record's Issues[%d].States[%d].Parent %s is no issue of the record", i, k, s.Parent)
			}
		}
	}
	for i := range r.Pulls {
		if err := r.validatePull(i, issues); err != nil {
			return err
		}
	}
	for i, c := range r.Commits {
		if err := sha("the record's", fmt.Sprintf("Commits[%d]", i), c); err != nil {
			return err
		}
	}
	if err := r.validateAnswers(); err != nil {
		return err
	}
	for i, u := range r.Unread {
		field := fmt.Sprintf("Unread[%d]", i)
		switch {
		case !slices.Contains(unreadKinds, u.Kind):
			return fmt.Errorf("the record's %s.Kind %q is none of %s", field, u.Kind, strings.Join(unreadKinds, ", "))
		case u.To.Before(u.From):
			return fmt.Errorf("the record's %s.To (%s) is before its From (%s)", field, stamp(u.To), stamp(u.From))
		case u.Kind == UnreadIssue && issues[u.Issue] == nil:
			return fmt.Errorf("the record's %s.Issue %q is no issue of the record", field, u.Issue)
		}
	}
	return nil
}

// validatePull validates r.Pulls[i].
func (r *Record) validatePull(i int, issues map[string]*Issue) error {
	p := &r.Pulls[i]
	field := fmt.Sprintf("Pulls[%d]", i)
	switch {
	case p.Number <= 0:
		return fmt.Errorf("the record's %s.Number is %d, not a positive number", field, p.Number)
	case i > 0 && r.Pulls[i-1].Number >= p.Number:
		return fmt.Errorf("the record's Pulls are not sorted by number: %s is #%d, after #%d", field, p.Number, r.Pulls[i-1].Number)
	case p.HeadRef == "":
		return fmt.Errorf("the record's %s.HeadRef is empty", field)
	case len(p.States) == 0, len(p.Heads) == 0, len(p.Bases) == 0:
		return fmt.Errorf("the record's %s needs a first entry in each of States, Heads and Bases", field)
	}
	checks := []error{
		sorted(field+".States", p.States, func(s StateAt) time.Time { return s.At }),
		sorted(field+".Heads", p.Heads, func(h HeadAt) time.Time { return h.At }),
		sorted(field+".Bases", p.Bases, func(b BaseAt) time.Time { return b.At }),
		sorted(field+".Drafts", p.Drafts, func(d DraftAt) time.Time { return d.At }),
		sorted(field+".Titles", p.Titles, func(t TextAt) time.Time { return t.At }),
		sorted(field+".Bodies", p.Bodies, func(t TextAt) time.Time { return t.At }),
		sorted(field+".Reviews", p.Reviews, func(v Review) time.Time { return v.SubmittedAt }),
		sorted(field+".Queue", p.Queue, func(q QueueStay) time.Time { return q.Entered }),
		sorted(field+".Checks", p.Checks, func(c CheckRun) time.Time { return c.StartedAt }),
		sorted(field+".Stacks", p.Stacks, func(s StackAt) time.Time { return s.At }),
		sorted(field+".Attribution", p.Attribution, func(a AttributionAt) time.Time { return a.At }),
	}
	if err := errors.Join(checks...); err != nil {
		return err
	}
	for k, s := range p.States {
		if s.State != "open" && s.State != "closed" && s.State != "merged" {
			return fmt.Errorf("the record's %s.States[%d].State %q is none of open, closed and merged", field, k, s.State)
		}
		if s.State == "merged" {
			if err := sha("the record's", field+".MergeCommit", p.MergeCommit); err != nil {
				return err
			}
		}
	}
	for k, h := range p.Heads {
		if err := sha("the record's", fmt.Sprintf("%s.Heads[%d].SHA", field, k), h.SHA); err != nil {
			return err
		}
	}
	for k, v := range p.Reviews {
		switch {
		case v.ID <= 0 || v.Author == "":
			return fmt.Errorf("the record's %s.Reviews[%d] has no ID or no Author", field, k)
		case v.State != "APPROVED" && v.State != "CHANGES_REQUESTED" && v.State != "COMMENTED":
			return fmt.Errorf("the record's %s.Reviews[%d].State %q is none of APPROVED, CHANGES_REQUESTED and COMMENTED", field, k, v.State)
		case v.DismissedAt != nil && v.DismissedAt.Before(v.SubmittedAt):
			return fmt.Errorf("the record's %s.Reviews[%d].DismissedAt is before its SubmittedAt", field, k)
		}
		if err := sha("the record's", fmt.Sprintf("%s.Reviews[%d].Commit", field, k), v.Commit); err != nil {
			return err
		}
	}
	for k, q := range p.Queue {
		if q.Left != nil && q.Left.Before(q.Entered) {
			return fmt.Errorf("the record's %s.Queue[%d].Left is before its Entered", field, k)
		}
		if k > 0 && (p.Queue[k-1].Left == nil || q.Entered.Before(*p.Queue[k-1].Left)) {
			return fmt.Errorf("the record's %s.Queue[%d] enters the queue before Queue[%d] left it", field, k, k-1)
		}
	}
	for k, c := range p.Checks {
		switch {
		case c.Name == "" || c.ID <= 0:
			return fmt.Errorf("the record's %s.Checks[%d] has no Name or no ID", field, k)
		case c.CompletedAt != nil && c.CompletedAt.Before(c.StartedAt):
			return fmt.Errorf("the record's %s.Checks[%d].CompletedAt is before its StartedAt", field, k)
		}
		if err := sha("the record's", fmt.Sprintf("%s.Checks[%d].Head", field, k), c.Head); err != nil {
			return err
		}
	}
	for k, a := range p.Attribution {
		switch {
		case a.Issue == "":
		case issues[a.Issue] == nil:
			return fmt.Errorf("the record's %s.Attribution[%d].Issue %s is no issue of the record", field, k, a.Issue)
		case a.At.Before(issues[a.Issue].States[0].At):
			return fmt.Errorf("the record's %s.Attribution[%d] names %s at %s, before the issue's first state", field, k, a.Issue, stamp(a.At))
		}
	}
	return nil
}

// validateAnswers validates the answers' indexes into Commits and Paths, each base's set, the
// forward-merge SHAs, and AnswerSets (including that every base in Answers and ForwardMerges is
// listed by at least one AnswerSet).
func (r *Record) validateAnswers() error {
	commit := func(field string, k int) error {
		if k < 0 || k >= len(r.Commits) {
			return fmt.Errorf("the record's %s is %d, an index outside Commits (%d entries)", field, k, len(r.Commits))
		}
		return nil
	}
	question := func(field string, q [3]int) error {
		if q[0] < 0 || q[0] > len(r.Commits) {
			return fmt.Errorf("the record's %s below is %d, outside 0 (none) to %d (Commits' last index plus one)", field, q[0], len(r.Commits))
		}
		return errors.Join(commit(field+" head", q[1]), commit(field+" protected", q[2]))
	}
	set := map[[3]int]bool{}
	bases := map[int]int{}
	for i, b := range r.Answers {
		field := fmt.Sprintf("Answers[%d]", i)
		if err := commit(field+".Base", b.Base); err != nil {
			return err
		}
		if earlier, seen := bases[b.Base]; seen {
			return fmt.Errorf("the record's %s.Base repeats the base of Answers[%d]", field, earlier)
		}
		bases[b.Base] = i
		for k, q := range b.Added {
			if err := question(fmt.Sprintf("%s.Added[%d]", field, k), q); err != nil {
				return err
			}
			set[q] = true
		}
		for k, q := range b.Removed {
			if err := question(fmt.Sprintf("%s.Removed[%d]", field, k), q); err != nil {
				return err
			}
			delete(set, q)
		}
		for k, a := range b.Other {
			other := fmt.Sprintf("%s.Other[%d]", field, k)
			if err := question(other+".Question", a.Question); err != nil {
				return err
			}
			if !set[a.Question] {
				return fmt.Errorf("the record's %s.Question is no question of its base's set", other)
			}
			switch a.Verdict {
			case conflicts.VerdictConflict, conflicts.VerdictChangeConflictsBase, conflicts.VerdictError:
			default:
				return fmt.Errorf("the record's %s.Verdict %q is none of conflict, change_conflicts_base and error", other, a.Verdict)
			}
			for f, path := range a.Files {
				if path < 0 || path >= len(r.Paths) {
					return fmt.Errorf("the record's %s.Files[%d] is %d, an index outside Paths (%d entries)", other, f, path, len(r.Paths))
				}
			}
		}
	}
	for i, f := range r.ForwardMerges {
		for _, part := range []struct{ name, value string }{{"Base", f.Base}, {"From", f.From}, {"To", f.To}} {
			if err := sha("the record's", fmt.Sprintf("ForwardMerges[%d].%s", i, part.name), part.value); err != nil {
				return err
			}
		}
	}
	coveredIdx := map[int]bool{}
	coveredSHA := map[string]bool{}
	for i, s := range r.AnswerSets {
		field := fmt.Sprintf("AnswerSets[%d]", i)
		if err := sha("the record's", field+".Commit", s.Commit); err != nil {
			return err
		}
		if s.Method <= 0 {
			return fmt.Errorf("the record's %s.Method is %d, not a positive number", field, s.Method)
		}
		if _, err := ParseShard(s.Shard); err != nil {
			return fmt.Errorf("the record's %s.Shard %q: %w", field, s.Shard, err)
		}
		for k, baseIdx := range s.Bases {
			if err := commit(fmt.Sprintf("%s.Bases[%d]", field, k), baseIdx); err != nil {
				return err
			}
			if k > 0 && baseIdx <= s.Bases[k-1] {
				return fmt.Errorf("the record's %s.Bases is not strictly ascending: entry %d (%d) follows entry %d (%d)",
					field, k, baseIdx, k-1, s.Bases[k-1])
			}
			coveredIdx[baseIdx] = true
			coveredSHA[r.Commits[baseIdx]] = true
		}
	}
	for i, b := range r.Answers {
		if !coveredIdx[b.Base] {
			return fmt.Errorf("the record's Answers[%d].Base (%d, %s) is listed by no AnswerSet", i, b.Base, r.Commits[b.Base])
		}
	}
	for i, f := range r.ForwardMerges {
		if !coveredSHA[f.Base] {
			return fmt.Errorf("the record's ForwardMerges[%d].Base (%s) is listed by no AnswerSet", i, f.Base)
		}
	}
	return nil
}

// sorted refuses items whose times are not in order.
func sorted[T any](field string, items []T, at func(T) time.Time) error {
	for i := 1; i < len(items); i++ {
		if at(items[i]).Before(at(items[i-1])) {
			return fmt.Errorf("the record's %s is not sorted by time: entry %d (%s) comes before entry %d (%s)",
				field, i, stamp(at(items[i])), i-1, stamp(at(items[i-1])))
		}
	}
	return nil
}

// sha refuses a value that is no full commit SHA, naming the field and the document it is in:
// doc is "the record's", "needed", "answers" or "answer options".
func sha(doc, field, value string) error {
	if !shaPattern.MatchString(value) {
		return fmt.Errorf("%s %s %q is not a full commit SHA (40 lowercase hex digits)", doc, field, value)
	}
	return nil
}

// checkQuestion refuses a conflict question of doc (sha) whose commits are no full SHAs; Below
// may be empty.
func checkQuestion(doc, field string, q conflicts.Question) error {
	if q.Below != "" {
		if err := sha(doc, field+".Below", q.Below); err != nil {
			return err
		}
	}
	if err := sha(doc, field+".Head", q.Head); err != nil {
		return err
	}
	return sha(doc, field+".Protected", q.Protected)
}

// checkPair refuses a forward-merge pair of doc (sha) whose commits are no full SHAs.
func checkPair(doc, field string, p conflicts.ForwardMergePair) error {
	if err := sha(doc, field+".From", p.From); err != nil {
		return err
	}
	return sha(doc, field+".To", p.To)
}

// stamp is t as the record writes it.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// last is the last of items whose time is at or before t.
func last[T any](items []T, at func(T) time.Time, t time.Time) (T, bool) {
	k := sort.Search(len(items), func(i int) bool { return at(items[i]).After(t) })
	if k == 0 {
		var zero T
		return zero, false
	}
	return items[k-1], true
}

// Pull is the record's pull request n.
func (r *Record) Pull(n int) (*Pull, bool) {
	k, found := slices.BinarySearchFunc(r.Pulls, n, func(p Pull, n int) int { return cmp.Compare(p.Number, n) })
	if !found {
		return nil, false
	}
	return &r.Pulls[k], true
}

// Issue is the record's issue key.
func (r *Record) Issue(key string) (*Issue, bool) {
	r.issueIndexOnce.Do(func() {
		index := make(map[string]int, len(r.Issues))
		for i := range r.Issues {
			if _, seen := index[r.Issues[i].Key]; !seen {
				index[r.Issues[i].Key] = i
			}
		}
		r.issueIndex = index
	})
	k, ok := r.issueIndex[key]
	if !ok {
		return nil, false
	}
	return &r.Issues[k], true
}

// PullState is a pull request as GitHub held it at one moment (Record.PullAt).
type PullState struct {
	Number int
	// State is open, closed or merged; Head, Base, Title, Body and Draft are the values in force.
	State, Head, Base, Title, Body string
	Draft, Queued                  bool
	// Reviews is each author's latest opinion submitted by then, APPROVED or CHANGES_REQUESTED,
	// with its State DISMISSED where it was dismissed by then, in author order: the reviews GitHub
	// answers as latestOpinionatedReviews.
	Reviews []Review
	// Stack is the stack entry in force, nil where Stacks holds none by then; its Number is nil
	// for no stack.
	Stack *StackAt
	// MergedAt is when the pull request merged, for a merged one.
	MergedAt time.Time
	// UpdatedAt is the time of its last change by then, GitHub's updatedAt.
	UpdatedAt time.Time
}

// PullAt is pull request n at t, and false where the record holds no pull request n or it was not
// opened by t.
func (r *Record) PullAt(n int, t time.Time) (PullState, bool) {
	p, ok := r.Pull(n)
	if !ok || t.Before(p.Opened) {
		return PullState{}, false
	}
	s := PullState{Number: n, UpdatedAt: p.Opened}
	seen := func(at time.Time) {
		if at.After(s.UpdatedAt) {
			s.UpdatedAt = at
		}
	}
	state, ok := p.stateAt(t)
	s.State = state.State
	if ok {
		seen(state.At)
		if state.State == "merged" {
			s.MergedAt = state.At
		}
	}
	if v, ok := last(p.Heads, func(v HeadAt) time.Time { return v.At }, t); ok {
		s.Head = v.SHA
		seen(v.At)
	} else {
		s.Head = p.Heads[0].SHA
	}
	base, ok := p.baseAt(t)
	s.Base = base.Ref
	if ok {
		seen(base.At)
	}
	if v, ok := last(p.Drafts, func(v DraftAt) time.Time { return v.At }, t); ok {
		s.Draft = v.Draft
		seen(v.At)
	}
	if v, ok := last(p.Titles, func(v TextAt) time.Time { return v.At }, t); ok {
		s.Title = v.Text
		seen(v.At)
	}
	if v, ok := last(p.Bodies, func(v TextAt) time.Time { return v.At }, t); ok {
		s.Body = v.Text
		seen(v.At)
	}
	if v, ok := last(p.Stacks, func(v StackAt) time.Time { return v.At }, t); ok {
		s.Stack = &v
		seen(v.At)
	}
	for _, q := range p.Queue {
		if !q.Entered.After(t) && (q.Left == nil || t.Before(*q.Left)) {
			s.Queued = true
		}
	}
	latest := map[string]Review{}
	for _, v := range p.Reviews {
		if v.SubmittedAt.After(t) {
			break
		}
		seen(v.SubmittedAt)
		if v.State == "COMMENTED" {
			continue
		}
		if v.DismissedAt != nil && !v.DismissedAt.After(t) {
			v.State = "DISMISSED"
			seen(*v.DismissedAt)
		}
		latest[v.Author] = v
	}
	for _, author := range slices.Sorted(maps.Keys(latest)) {
		s.Reviews = append(s.Reviews, latest[author])
	}
	return s, true
}

// stateAt is p's state at t: the States entry in force, true; or, where none is by t, the open
// state with no time, false.
func (p *Pull) stateAt(t time.Time) (StateAt, bool) {
	if v, ok := last(p.States, func(v StateAt) time.Time { return v.At }, t); ok {
		return v, true
	}
	return StateAt{State: "open"}, false
}

// baseAt is p's base at t: the Bases entry in force, true; or, where none is by t, the first
// entry, false.
func (p *Pull) baseAt(t time.Time) (BaseAt, bool) {
	if v, ok := last(p.Bases, func(v BaseAt) time.Time { return v.At }, t); ok {
		return v, true
	}
	return p.Bases[0], false
}

// AttributionAt is the issue Dispatch attributed pull request n to at t ("" for none), and false
// where Dispatch had attributed it to nothing yet.
func (r *Record) AttributionAt(n int, t time.Time) (string, bool) {
	p, ok := r.Pull(n)
	if !ok {
		return "", false
	}
	a, ok := last(p.Attribution, func(a AttributionAt) time.Time { return a.At }, t)
	return a.Issue, ok
}

// IssueAt is issue key's own fields at t, and false where the record holds no such issue or it did
// not exist yet.
func (r *Record) IssueAt(key string, t time.Time) (IssueAt, bool) {
	issue, ok := r.Issue(key)
	if !ok {
		return IssueAt{}, false
	}
	return last(issue.States, func(s IssueAt) time.Time { return s.At }, t)
}

// ResolvedPriority is issue key's priority at t as Dispatch resolves it (refs.IssuePriorityTerms):
// its own, else that of the nearest issue above it on its parent chain that has one, climbing at
// most refs.IssueDepthCap links; nil for none.
func (r *Record) ResolvedPriority(key string, t time.Time) *int {
	for depth := 0; depth <= refs.IssueDepthCap && key != ""; depth++ {
		state, ok := r.IssueAt(key, t)
		if !ok {
			return nil
		}
		if state.Priority != nil {
			return state.Priority
		}
		key = state.Parent
	}
	return nil
}

// MainAt is the default branch's head at t.
func (r *Record) MainAt(t time.Time) string {
	if m, ok := last(r.Main, func(m MainAt) time.Time { return m.At }, t); ok {
		return m.SHA
	}
	return r.Main[0].SHA
}

// UnreadAt is the first Unread of kind whose span holds t and that match accepts.
func (r *Record) UnreadAt(kind string, t time.Time, match func(Unread) bool) (Unread, bool) {
	if u := r.unreadAt(kind, t, match); u != nil {
		return *u, true
	}
	return Unread{}, false
}

// unreadAt is UnreadAt's Unread as the record's own entry, nil for none, so that a check the
// judge leaves open names the Unread of the record it stems from.
func (r *Record) unreadAt(kind string, t time.Time, match func(Unread) bool) *Unread {
	for i := range r.Unread {
		if u := &r.Unread[i]; u.Kind == kind && !t.Before(u.From) && t.Before(u.To) && match(*u) {
			return u
		}
	}
	return nil
}

// answerIndex is the record's answers decoded once into pointer-free per-base tables: each base
// maps encoded [3]int32 questions ({below+1 or 0, head, protected} in commits) to -1 for clean or
// the index of the entry in that base's BaseAnswers.Other, and forward maps each forward-merge
// triple to its position in Record.ForwardMerges.
type answerIndex struct {
	commits   map[string]int32
	conflicts map[string]baseAnswerIndex
	forward   map[[3]string]int
}

type baseAnswerIndex struct {
	base      int // index into Record.Answers
	questions map[[3]int32]int32
}

// answers decodes the per-base sets once. It reads a validated record; an index outside its table
// is skipped.
func (r *Record) answers() *answerIndex {
	r.indexOnce.Do(func() {
		commits := make(map[string]int32, len(r.Commits))
		for i, c := range r.Commits {
			if _, seen := commits[c]; !seen {
				commits[c] = int32(i)
			}
		}
		canon := func(k int) (int32, bool) {
			if k < 0 || k >= len(r.Commits) {
				return 0, false
			}
			return commits[r.Commits[k]], true
		}
		encode := func(q [3]int) ([3]int32, bool) {
			var below int32
			if q[0] > 0 {
				c, ok := canon(q[0] - 1)
				if !ok {
					return [3]int32{}, false
				}
				below = c + 1
			}
			head, okHead := canon(q[1])
			protected, okProtected := canon(q[2])
			return [3]int32{below, head, protected}, okHead && okProtected
		}
		index := &answerIndex{
			commits:   commits,
			conflicts: make(map[string]baseAnswerIndex, len(r.Answers)),
			forward:   make(map[[3]string]int, len(r.ForwardMerges)),
		}
		for bi, set := range r.baseSets() {
			b := &r.Answers[bi]
			questions := make(map[[3]int32]int32, len(set))
			for q := range set {
				if key, ok := encode(q); ok {
					questions[key] = -1
				}
			}
			for oi := range b.Other {
				if key, ok := encode(b.Other[oi].Question); ok {
					questions[key] = int32(oi)
				}
			}
			index.conflicts[r.Commits[b.Base]] = baseAnswerIndex{base: bi, questions: questions}
		}
		for i := range r.ForwardMerges {
			f := &r.ForwardMerges[i]
			index.forward[[3]string{f.Base, f.From, f.To}] = i
		}
		r.index = index
	})
	return r.index
}

// baseSets yields, uncached, each entry of Answers whose Base indexes Commits, by its place in
// Answers, with the set of questions answered at its base: the running set over the entries
// before it, plus its Added, minus its Removed. The set is one map that each entry changes, so a
// caller reads it before the next entry and keeps none of it.
func (r *Record) baseSets() iter.Seq2[int, map[[3]int]bool] {
	return func(yield func(int, map[[3]int]bool) bool) {
		set := map[[3]int]bool{}
		for i := range r.Answers {
			b := &r.Answers[i]
			if b.Base < 0 || b.Base >= len(r.Commits) {
				continue
			}
			for _, q := range b.Added {
				set[q] = true
			}
			for _, q := range b.Removed {
				delete(set, q)
			}
			if !yield(i, set) {
				return
			}
		}
	}
}

// cleanAnswer is the worker's clean answer to q, by method conflicts.MethodVersion.
func cleanAnswer(q conflicts.Question) conflicts.Answer {
	return conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Files: []string{}, Method: conflicts.MethodVersion}
}

// AnswerAt is the conflict worker's recorded answer to q at base, and false where the record
// holds none.
func (r *Record) AnswerAt(base string, q conflicts.Question) (conflicts.Answer, bool) {
	idx := r.answers()
	ba, ok := idx.conflicts[base]
	if !ok {
		return conflicts.Answer{}, false
	}
	var below int32
	if q.Below != "" {
		c, ok := idx.commits[q.Below]
		if !ok {
			return conflicts.Answer{}, false
		}
		below = c + 1
	}
	head, okHead := idx.commits[q.Head]
	protected, okProtected := idx.commits[q.Protected]
	if !okHead || !okProtected {
		return conflicts.Answer{}, false
	}
	otherIdx, ok := ba.questions[[3]int32{below, head, protected}]
	if !ok {
		return conflicts.Answer{}, false
	}
	if otherIdx < 0 {
		return cleanAnswer(q), true
	}
	a := &r.Answers[ba.base].Other[otherIdx]
	files := make([]string, 0, len(a.Files))
	for _, f := range a.Files {
		if f >= 0 && f < len(r.Paths) {
			files = append(files, r.Paths[f])
		}
	}
	return conflicts.Answer{Question: q, Verdict: a.Verdict, Files: files,
		FileCount: a.FileCount, Error: a.Error, Method: conflicts.MethodVersion}, true
}

// ForwardMergeAt is the worker's recorded answer whether pair.To only merges base into pair.From,
// and false where the record holds none.
func (r *Record) ForwardMergeAt(base string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool) {
	i, ok := r.answers().forward[[3]string{base, pair.From, pair.To}]
	if !ok {
		return conflicts.ForwardMergeAnswer{}, false
	}
	f := &r.ForwardMerges[i]
	return conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: f.Only, Error: f.Error}, true
}
