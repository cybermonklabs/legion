// Package citargets reads what a pull request head's own ci run shows of one Bazel test target, or of
// one test case in it: the bazel-bep artifact that the latest attempt of ci.yaml's newest
// pull_request run at the head uploaded. It answers a check whose ci_check is
// "bazel://<package>:<target>" or "bazel://<package>:<target>#<TestCase>".
//
// The evidence is the attempt's test stream (bep.json), whole to Bazel's lastMessage and carrying
// the run and attempt in its build metadata, and the test.xml files that the job keeps beside it,
// which test-xml-index.json ties to the stream's test results. A target passes where the stream's
// test summary of it is PASSED, a result Bazel took from its cache included: the cache key covers
// the test's inputs at the tested commit. A stream is whole only where it posts each event it
// announces. A case passes where the target has a whole outcome and each of its test.xml files
// reads, and they report the case run and never failed or skipped, a failed try before a retry
// counted as a failure. A target or case the stream shows failed, or that failed to build, fails.
// Only a whole test stream of that attempt, finished with Bazel's success, test failure or no-test
// exit, that names no event of the target shows that the run did not run it (NotRun). Each other
// outcome is NoResult: no run, an unfinished, skipped or cancelled run, no artifact of the attempt,
// an expired or unreadable artifact, a build-only or cut-off stream, a target cut off before its
// summary, and a case with no whole report.
package citargets

import (
	"archive/zip"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// State is what the head's own ci run shows of a target or a test case.
type State string

const (
	Passed   State = "passed"
	Failed   State = "failed"
	NotRun   State = "not_run"
	NoResult State = "no_result"
	Unread   State = "unread"
)

// RunEvent is the event of the ci.yaml runs that the reader reads.
const RunEvent = "pull_request"

const (
	bepArtifact = "bazel-bep"
	bepFile     = "bep.json"
	bepMaxBytes = 512 << 20
	zipLimit    = 128 << 20
	keptMost    = 4096
	readsAtOnce = 2
)

// Selector names a Bazel test target by its label, //<package>:<target>, and, where Case is not
// empty, one test case of it by the name its test.xml gives the case.
type Selector struct {
	Label, Case string
}

func (s Selector) String() string {
	if s.Case == "" {
		return s.Label
	}
	return s.Label + "#" + s.Case
}

// Outcome is the answer for one selector at a head. Run, Attempt and URL name the run whose latest
// attempt decided it, where one did; At is when that run completed, and Expires when GitHub deletes
// the artifact that decided it. Pending marks a NoResult from a run whose latest attempt has not
// finished, whose later read can decide the selector.
type Outcome struct {
	State   State
	Detail  string
	Run     int64
	Attempt int
	URL     string
	At      time.Time
	Expires time.Time
	Pending bool
}

// Reader reads the runs and artifacts with a GitHub App client. The readers of one client share the
// outcomes they read from a complete artifact, by repository, run, attempt, artifact and selector,
// since that artifact does not change, and a bound on the artifacts they download at once. A read
// lists the runs at the head each time, since a new run or attempt can start there.
type Reader struct {
	client *githubapp.Client
	clock  clock.Clock
	*shared
}

type shared struct {
	slots chan struct{}
	mu    sync.Mutex
	kept  map[keptKey]Outcome
	order []keptKey
}

type keptKey struct {
	repo     string
	run      int64
	attempt  int
	artifact int64
	selector Selector
}

var (
	sharedMu  sync.Mutex
	sharedFor = map[*githubapp.Client]*shared{}
)

// NewReader reads with client. A nil client answers Unread.
func NewReader(client *githubapp.Client) *Reader {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	held, found := sharedFor[client]
	if !found {
		held = &shared{slots: make(chan struct{}, readsAtOnce), kept: map[keptKey]Outcome{}}
		sharedFor[client] = held
	}
	return &Reader{client: client, clock: clock.Real(), shared: held}
}

// Read answers each selector at head, a full commit SHA of repo (owner/name). It reads ci.yaml's
// pull_request runs at head and takes the newest. Its latest attempt must have completed with
// success or failure, and GitHub must tie exactly one bazel-bep artifact to the run at head, made
// after that attempt started, whose test stream names that run and attempt. Before it answers from
// that artifact, or from what it read of it before, it lists the runs at head again, and a new run
// or attempt started since answers NoResult for each selector. A failed GitHub read answers Unread; each other gap answers NoResult.
func (r *Reader) Read(ctx context.Context, repo, head string, asked []Selector) map[Selector]Outcome {
	all := func(o Outcome) map[Selector]Outcome {
		answers := make(map[Selector]Outcome, len(asked))
		for _, s := range asked {
			answers[s] = o
		}
		return answers
	}
	if r == nil || r.client == nil {
		return all(Outcome{State: Unread, Detail: "Dispatch has no GitHub App to read the head's ci run with."})
	}
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return all(Outcome{State: Unread, Detail: fmt.Sprintf("The repository %q is not owner/name.", repo)})
	}
	runs, err := delivery.ListRunsAt(ctx, r.clock, r.client, owner, name, RunEvent, head)
	if err != nil {
		return all(Outcome{State: Unread, Detail: fmt.Sprintf("GitHub did not list the ci.yaml pull_request runs of %s at %s: %s.", repo, head, githubapp.ErrorText(err, false))})
	}
	run, found := newestRun(runs, head)
	if !found {
		return all(Outcome{State: NoResult, Detail: fmt.Sprintf("GitHub lists no ci.yaml pull_request run of %s at %s.", repo, head)})
	}
	base := Outcome{State: NoResult, Run: run.RunID, URL: run.URL}
	if run.RunAttempt != nil {
		base.Attempt = *run.RunAttempt
	}
	if run.CompletedAt != nil {
		base.At = *run.CompletedAt
	}
	at := fmt.Sprintf("ci run %d attempt %d at %s", run.RunID, base.Attempt, head)
	conclusion := ""
	if run.Conclusion != nil {
		conclusion = *run.Conclusion
	}
	switch {
	case run.Status != "completed":
		base.Pending = true
		base.Detail = fmt.Sprintf("The newest attempt, %s, is %s: it has not finished.", at, cmp.Or(run.Status, "in no state GitHub names"))
		return all(base)
	case conclusion != "success" && conclusion != "failure":
		base.Detail = fmt.Sprintf("The newest attempt, %s, concluded %q, which leaves no whole test stream.", at, conclusion)
		return all(base)
	case base.Attempt < 1 || run.RunStartedAt == nil:
		base.Detail = fmt.Sprintf("GitHub's listing of ci run %d names no attempt or no start of it.", run.RunID)
		return all(base)
	}
	artifacts, err := delivery.ListWorkflowRunArtifacts(ctx, r.clock, r.client, owner, name, run.RunID, bepArtifact)
	if err != nil {
		base.State, base.Detail = Unread, fmt.Sprintf("GitHub did not list the artifacts of %s: %s.", at, githubapp.ErrorText(err, false))
		return all(base)
	}
	var tied []delivery.FetchedArtifact
	for _, a := range artifacts {
		if a.Name == bepArtifact && a.RunID == run.RunID && a.HeadSHA == head && a.CreatedAt.After(*run.RunStartedAt) {
			tied = append(tied, a)
		}
	}
	if len(tied) != 1 {
		base.Detail = fmt.Sprintf("GitHub ties %d %s artifacts to the latest attempt of %s, not one.", len(tied), bepArtifact, at)
		return all(base)
	}
	artifact := tied[0]
	if artifact.Expired {
		base.Detail = fmt.Sprintf("The %s artifact %d of %s expired.", bepArtifact, artifact.ID, at)
		return all(base)
	}
	answers := make(map[Selector]Outcome, len(asked))
	var missing []Selector
	for _, s := range asked {
		key := keptKey{repo: repo, run: run.RunID, attempt: base.Attempt, artifact: artifact.ID, selector: s}
		if o, held := r.get(key); held {
			answers[s] = o
		} else if !slices.Contains(missing, s) {
			missing = append(missing, s)
		}
	}
	fresh := map[Selector]Outcome{}
	if len(missing) > 0 {
		fresh = r.readMissing(ctx, owner, name, artifact, base, at, missing)
	}
	if since := r.stillNewest(ctx, owner, name, head, base); since != nil {
		return all(*since)
	}
	for s, o := range fresh {
		answers[s] = o
		if o.State != Unread {
			r.keep(keptKey{repo: repo, run: run.RunID, attempt: base.Attempt, artifact: artifact.ID, selector: s}, o)
		}
	}
	return answers
}

func (r *Reader) readMissing(ctx context.Context, owner, name string, artifact delivery.FetchedArtifact, base Outcome, at string, missing []Selector) map[Selector]Outcome {
	answers := make(map[Selector]Outcome, len(missing))
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		base.State, base.Detail = Unread, fmt.Sprintf("The read of the %s artifact of %s waited past its deadline.", bepArtifact, at)
		for _, s := range missing {
			answers[s] = base
		}
		return answers
	}
	receipt := fmt.Sprintf("%d:%d:none", base.Run, base.Attempt)
	var read map[Selector]Outcome
	err := delivery.VisitArtifactArchive(ctx, r.clock, r.client, owner, name, artifact, zipLimit, func(archive *zip.Reader) error {
		var err error
		read, err = ReadArchive(ctx, archive, missing, receipt)
		return err
	})
	if err != nil {
		base.Detail = fmt.Sprintf("The %s artifact %d of %s cannot be read: %s.", bepArtifact, artifact.ID, at, githubapp.ErrorText(err, false))
		if !unusable(err) {
			base.State = Unread
		}
		for _, s := range missing {
			answers[s] = base
		}
		return answers
	}
	for _, s := range missing {
		o := read[s]
		o.Run, o.Attempt, o.URL, o.At = base.Run, base.Attempt, base.URL, base.At
		if o.State != NoResult {
			o.Expires = artifact.ExpiresAt
		}
		o.Detail = fmt.Sprintf("%s: %s", at, o.Detail)
		answers[s] = o
	}
	return answers
}

func (r *Reader) stillNewest(ctx context.Context, owner, name, head string, read Outcome) *Outcome {
	runs, err := delivery.ListRunsAt(ctx, r.clock, r.client, owner, name, RunEvent, head)
	at := fmt.Sprintf("ci run %d attempt %d", read.Run, read.Attempt)
	if err != nil {
		read.State, read.Detail = Unread, fmt.Sprintf("GitHub did not answer whether %s is still the newest attempt at %s: %s.", at, head, githubapp.ErrorText(err, false))
		return &read
	}
	now, _ := newestRun(runs, head)
	switch {
	case now.RunID != read.Run:
		read.State, read.Pending = NoResult, true
		read.Detail = fmt.Sprintf("ci run %d started at %s while Dispatch read the artifact of %s.", now.RunID, head, at)
	case now.RunAttempt == nil || *now.RunAttempt != read.Attempt:
		read.State, read.Pending = NoResult, true
		read.Detail = fmt.Sprintf("A new attempt of ci run %d started while Dispatch read the artifact of %s.", read.Run, at)
	default:
		return nil
	}
	return &read
}

func newestRun(runs []delivery.FetchedRun, head string) (delivery.FetchedRun, bool) {
	var atHead []delivery.FetchedRun
	for _, run := range runs {
		if run.HeadSHA == head && run.Event != nil && *run.Event == RunEvent {
			atHead = append(atHead, run)
		}
	}
	if len(atHead) == 0 {
		return delivery.FetchedRun{}, false
	}
	return slices.MinFunc(atHead, func(a, b delivery.FetchedRun) int {
		return cmp.Or(b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(b.RunID, a.RunID))
	}), true
}

func unusable(err error) bool {
	return errors.Is(err, errUnreadable) || errors.Is(err, delivery.ErrArtifactNotFound) || errors.Is(err, delivery.ErrArtifactTooLarge) ||
		errors.Is(err, delivery.ErrArtifactDigestMismatch) || errors.Is(err, delivery.ErrArtifactShape)
}

func (r *Reader) get(key keptKey) (Outcome, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, held := r.kept[key]
	return o, held
}

func (r *Reader) keep(key keptKey, o Outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, held := r.kept[key]; !held {
		r.order = append(r.order, key)
		if len(r.order) > keptMost {
			delete(r.kept, r.order[0])
			r.order = slices.Delete(r.order, 0, 1)
		}
	}
	r.kept[key] = o
}
