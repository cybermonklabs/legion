package githubtest

import (
	"bytes"
	"cmp"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
)

// FakeRepo is one repository of PUT /__fixture/repos, whose body is a JSON object of them keyed by
// "owner/repo", as e2e/fake-github-helpers.ts writes it: a repository the fake's App is installed
// on, unless installation_missing says otherwise. A member left out answers as fake-github.ts
// answered it: the GitHub value of a repository that has none.
type FakeRepo struct {
	// Contents, Actions and PullRequests are the permissions the installation reports for the
	// repository ("read", "write", "none"), in both installation answers; one left out is not
	// named there.
	Contents     *string `json:"contents,omitempty"`
	Actions      *string `json:"actions,omitempty"`
	PullRequests *string `json:"pull_requests,omitempty"`
	// InstallationID is the installation the repository belongs to; the installation token the
	// fake mints for it is ghs_fake_<installation_id>.
	InstallationID int64 `json:"installation_id"`
	// Files are the Markdown files of .dispatch/architecture, by name. The repository's one
	// commit is derived from them (commitFor), so a seed with other files moves the commit as a
	// push does.
	Files *FakeFiles `json:"files,omitempty"`
	// Branches are the repository's branches, each at the commit Files derives; ["main"] when
	// left out (or null). The exact branch read answers 404 for any other name.
	Branches []string `json:"branches,omitempty"`
	// Pulls are the pull requests by number; a number not here answers a server error.
	Pulls map[string]FakePull `json:"pulls,omitempty"`
	// CheckRuns are the check runs by commit, in any order, paged as GitHub pages them.
	CheckRuns map[string][]FakeCheckRun `json:"check_runs,omitempty"`
	// CheckRunFaults is what the check-runs read of a commit does in place of answering at once,
	// by commit.
	CheckRunFaults map[string]FakeCheckRunFault `json:"check_run_faults,omitempty"`
	// WorkflowRuns are the workflow runs by head commit.
	WorkflowRuns map[string][]FakeWorkflowRun `json:"workflow_runs,omitempty"`
	// DefaultBranch is the repository's default branch; "main" when left out.
	DefaultBranch *string `json:"default_branch,omitempty"`
	// CommitPulls are the numbers of the pull requests GitHub names for a commit, by commit: what
	// GET /repos/{o}/{r}/commits/{sha}/pulls answers, read from Pulls.
	CommitPulls map[string][]int64 `json:"commit_pulls,omitempty"`
	// BranchCommits are the commits each branch holds, by branch: what the compare read answers
	// behind (identical, for the last of them) about, and diverged about any other.
	BranchCommits map[string][]string `json:"branch_commits,omitempty"`
	// Commits are commits the repository holds with nothing else attached to them, which the
	// commits read answers 200 for beside the commits the members above name (heldCommits).
	Commits []string `json:"commits,omitempty"`
	// InstallationMissing makes a repository the App is not installed on: every read of it
	// answers, but its installation lookup is GitHub's 404.
	InstallationMissing bool `json:"installation_missing,omitempty"`
}

// FakePull is one pull request of FakeRepo.Pulls: the GitHub link's title, state and head commit,
// and the branch, base and body Dispatch's pull-request head tracking attributes it by. A member
// left out answers as its comment says.
type FakePull struct {
	HeadSHA string `json:"head_sha"`
	Merged  bool   `json:"merged,omitempty"`
	State   string `json:"state"`
	Title   string `json:"title"`
	Body    string `json:"body,omitempty"`
	// HeadRef is the head branch; branch-<number> when left out.
	HeadRef *string `json:"head_ref,omitempty"`
	// HeadRepo is GitHub's head.repo.full_name, the repository the head branch lives in: the pull
	// request's own when left out. Dispatch attributes a pull request only where the two are
	// the same, so a fork's name here describes a pull request that attributes nobody.
	HeadRepo *string `json:"head_repo,omitempty"`
	// BaseRef is the base branch; main when left out.
	BaseRef *string `json:"base_ref,omitempty"`
	// UpdatedAt is GitHub's updated_at; 2026-01-01T00:00:00Z when left out.
	UpdatedAt *string `json:"updated_at,omitempty"`
	// MergeCommitSHA and MergedAt are null when left out.
	MergeCommitSHA *string `json:"merge_commit_sha,omitempty"`
	MergedAt       *string `json:"merged_at,omitempty"`
}

// FakeCheckRun is one check run of a commit (FakeRepo.CheckRuns), in the check suite
// CheckSuiteID names. GitHub always answers completed_at, html_url and output, so the fake does
// too: a run that leaves CompletedAt unset answers null, as a run not yet completed does, one
// that leaves HTMLURL unset answers the run's page on github.com, one that leaves Output unset
// answers a null title and summary, as a GitHub Actions job does, and one that leaves AppID unset
// is GitHub Actions' (15368).
type FakeCheckRun struct {
	AppID        *int64          `json:"app_id,omitempty"`
	CheckSuiteID int64           `json:"check_suite_id"`
	CompletedAt  *string         `json:"completed_at,omitempty"`
	Conclusion   *string         `json:"conclusion"`
	HTMLURL      *string         `json:"html_url,omitempty"`
	ID           int64           `json:"id"`
	Name         string          `json:"name"`
	Output       *CheckRunOutput `json:"output,omitempty"`
	Status       string          `json:"status"`
}

// CheckRunOutput is a check run's output as GitHub answers it, each member null where the run has
// none: a FakeCheckRun's seed of it, and its answer.
type CheckRunOutput struct {
	Summary *string `json:"summary"`
	Title   *string `json:"title"`
}

// FakeCheckRunFault is what the check-runs read of one commit does in place of answering at once
// (FakeRepo.CheckRunFaults), one of two: {"status": <n>} answers that status with GitHub's error
// body, and {"hold": true} holds the read open until a reseed (PUT /__fixture/repos) or Close
// releases it, when it answers as it would have, or until its caller goes away, when it answers
// nothing (plan.md, decision 12). fake-github.ts's hold_ms, a wait of a fixed time, is gone: a
// body naming it is refused, as every member the fake does not know is. Every such read is
// counted (GET /__fixture/requests).
type FakeCheckRunFault struct {
	Status *int `json:"status,omitempty"`
	Hold   bool `json:"hold,omitempty"`
}

// FakeWorkflowRun is one workflow run of a commit (FakeRepo.WorkflowRuns): its workflow's name,
// its triggering event and its check suite.
type FakeWorkflowRun struct {
	CheckSuiteID int64  `json:"check_suite_id"`
	Event        string `json:"event"`
	ID           int64  `json:"id"`
	Name         string `json:"name"`
}

// FakeFiles is FakeRepo.Files: file names and their contents, in the order fake-github.ts's
// JavaScript object held them, which is the order of the seed's members but for an array index
// ("0", "10"), each of which comes first, ascending (jsPropertyOrder). That order is part of the
// commit the files derive and of the tree read's order, so it is kept. A name given twice keeps
// its first place and its last value, as JSON.parse keeps them.
type FakeFiles struct {
	names    []string
	contents map[string]string
}

// UnmarshalJSON decodes a JSON object of strings, keeping the order of its members.
func (f *FakeFiles) UnmarshalJSON(data []byte) error {
	files, err := decodeOrdered[string](json.NewDecoder(bytes.NewReader(data)))
	if err != nil {
		return fmt.Errorf("files: %w", err)
	}
	f.names, f.contents = files.names, files.values
	return nil
}

// MarshalJSON is the files as fake-github.ts's JSON.stringify wrote them (jsStringify).
func (f *FakeFiles) MarshalJSON() ([]byte, error) {
	return f.jsStringify(), nil
}

// jsStringify is JavaScript's JSON.stringify of the files, byte for byte: each name and its
// content in order, each string quoted as JSON.stringify quotes one (writeJSString), and {} for
// none. A string a seed wrote with a lone surrogate escape decodes to U+FFFD in Go, so only such
// a string hashes otherwise than in fake-github.ts.
func (f *FakeFiles) jsStringify() []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	if f != nil {
		for i, name := range f.names {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSString(&b, name)
			b.WriteByte(':')
			writeJSString(&b, f.contents[name])
		}
	}
	b.WriteByte('}')
	return b.Bytes()
}

// writeJSString writes s as JSON.stringify quotes a string: a quotation mark, a reverse solidus
// and the five control characters with a short escape escaped so, every other control character
// as \u00xx in lower-case hex, and everything else as it is: unlike encoding/json, no escape of
// <, >, & or of U+2028 and U+2029.
func writeJSString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// commitFor is the repository's one commit: the SHA-1, in hex, of its files as JSON.stringify
// writes them, as fake-github.ts derived it, so every row that read a commit from that fake reads
// the same one from this.
func commitFor(files *FakeFiles) string {
	sum := sha1.Sum(files.jsStringify())
	return hex.EncodeToString(sum[:])
}

// seededRepo is one repository of the last seed, with what the fake derives from it once.
type seededRepo struct {
	name string
	repo FakeRepo
	// commit is commitFor(repo.Files), the commit every branch is at.
	commit string
	// held is every commit the repository holds (heldCommits).
	held map[string]bool
}

func newSeededRepo(name string, repo FakeRepo) seededRepo {
	seeded := seededRepo{name: name, repo: repo, commit: commitFor(repo.Files)}
	seeded.held = heldCommits(seeded)
	return seeded
}

// heldCommits is every commit a repository holds, which the commits read answers 200 for: each
// commit the fixture attaches something to (the pull requests GitHub names for a commit, each
// pull request's head, the commits a branch holds, and the commits check runs and workflow runs
// hang off), the commit its files derive, and the bare commits the fixture names.
func heldCommits(seeded seededRepo) map[string]bool {
	repo := seeded.repo
	held := map[string]bool{seeded.commit: true}
	for sha := range repo.CommitPulls {
		held[sha] = true
	}
	for _, pull := range repo.Pulls {
		held[pull.HeadSHA] = true
	}
	for _, commits := range repo.BranchCommits {
		for _, sha := range commits {
			held[sha] = true
		}
	}
	for sha := range repo.CheckRuns {
		held[sha] = true
	}
	for sha := range repo.WorkflowRuns {
		held[sha] = true
	}
	for _, sha := range repo.Commits {
		held[sha] = true
	}
	return held
}

// fixture answers a control route, and reports whether r named one: PUT /__fixture/repos, which
// replaces every repository, empties the counts of check-runs reads and releases every held read,
// and GET /__fixture/requests, which answers those counts. The caller holds f.mu.
func (f *Fake) fixture(r request) (written, bool) {
	switch {
	case r.Method == http.MethodPut && r.path == "/__fixture/repos":
		repos, err := decodeRepos(r.body)
		if err != nil {
			return jsonAnswer(http.StatusBadRequest, controlRefusal{Code: invalidFixtureCode, Error: r.Method + " " + r.path + ": " + err.Error()}), true
		}
		f.release(func(*hold) bool { return true })
		f.state = fakeState{repos: repos, checkRunReads: map[string]map[string]int{}}
		return jsonAnswer(http.StatusOK, okBody{OK: true}), true
	case r.Method == http.MethodGet && r.path == "/__fixture/requests":
		return jsonAnswer(http.StatusOK, checkRunReadCounts{CheckRuns: f.state.checkRunReads}), true
	}
	return written{}, false
}

// decodeRepos decodes the body of PUT /__fixture/repos, one JSON object of FakeRepo by
// "owner/repo", with every member the fake does not know refused, at any depth, and answers the
// repositories in the order a JavaScript object of them holds them (decodeOrdered): the order of
// both installation lists. A check-runs fault that names neither or both of its two forms, or a
// status no HTTP answer has, is refused too.
func decodeRepos(body []byte) ([]seededRepo, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	repos, err := decodeOrdered[FakeRepo](decoder)
	if err != nil {
		return nil, err
	}
	if _, next := decoder.Token(); !errors.Is(next, io.EOF) {
		return nil, errors.New("the body holds more than one JSON value")
	}
	seeded := make([]seededRepo, 0, len(repos.names))
	for _, name := range repos.names {
		repo := repos.values[name]
		for sha, fault := range repo.CheckRunFaults {
			if (fault.Status != nil) == fault.Hold {
				return nil, fmt.Errorf("%s: check_run_faults of %s: name one of status and hold: true", strconv.Quote(name), sha)
			}
			if fault.Status != nil && (*fault.Status < 100 || *fault.Status > 599) {
				return nil, fmt.Errorf("%s: check_run_faults of %s: status %d is no HTTP status", strconv.Quote(name), sha, *fault.Status)
			}
		}
		seeded = append(seeded, newSeededRepo(name, repo))
	}
	return seeded, nil
}

// ordered is a JSON object's members decoded in the order a JavaScript object holds them.
type ordered[T any] struct {
	names  []string
	values map[string]T
}

// decodeOrdered reads one JSON object from decoder, decoding each member's value into a T with
// decoder's own settings, and answers its names in the order JSON.parse gives a JavaScript object
// them (jsPropertyOrder); a name given twice keeps its first place and its last value. A failure
// names the member it came from.
func decodeOrdered[T any](decoder *json.Decoder) (ordered[T], error) {
	start, err := decoder.Token()
	if err != nil {
		return ordered[T]{}, err
	}
	if start != json.Delim('{') {
		return ordered[T]{}, fmt.Errorf("want a JSON object, not %v", start)
	}
	object := ordered[T]{values: map[string]T{}}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return ordered[T]{}, err
		}
		name, _ := key.(string)
		var value T
		if err := decoder.Decode(&value); err != nil {
			return ordered[T]{}, fmt.Errorf("%s: %w", strconv.Quote(name), err)
		}
		if _, again := object.values[name]; !again {
			object.names = append(object.names, name)
		}
		object.values[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return ordered[T]{}, err
	}
	jsPropertyOrder(object.names)
	return object, nil
}

// jsPropertyOrder sorts names as a JavaScript object orders its own string keys: every array
// index (a canonical decimal from "0" to "4294967294") first, ascending, then every other key in
// the order it was added.
func jsPropertyOrder(names []string) {
	slices.SortStableFunc(names, func(a, b string) int {
		indexA, isA := arrayIndex(a)
		indexB, isB := arrayIndex(b)
		switch {
		case isA && isB:
			return cmp.Compare(indexA, indexB)
		case isA:
			return -1
		case isB:
			return 1
		}
		return 0
	})
}

// arrayIndex reports whether name is an array index of a JavaScript object, and which.
func arrayIndex(name string) (uint64, bool) {
	if name == "" || (len(name) > 1 && name[0] == '0') {
		return 0, false
	}
	index, err := strconv.ParseUint(name, 10, 32)
	return index, err == nil && index < math.MaxUint32
}

// invalidFixtureCode is the code of a control body that does not decode (decodeRepos).
const invalidFixtureCode = "invalid_fixture"

// controlRefusal is the answer to a control body that does not decode: {code, error}, the error
// naming the route and what did not decode, an unknown member by its name.
type controlRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// okBody is the body of PUT /__fixture/repos and of /healthz.
type okBody struct {
	OK bool `json:"ok"`
}

// checkRunReadCounts is GET /__fixture/requests's answer: how many check-runs reads the fake has
// answered, one a page, faulted and held ones included, since the last seed, by "owner/repo" and
// then by commit.
type checkRunReadCounts struct {
	CheckRuns map[string]map[string]int `json:"check_runs"`
}

// hold is one check-runs read held open (FakeCheckRunFault.Hold): released is closed once, at a
// reseed or Close, or as its caller goes away.
type hold struct {
	released chan struct{}
}

// release releases each held read match names, which then answers what it would have answered,
// unless its caller went away. The caller holds f.mu.
func (f *Fake) release(match func(*hold) bool) {
	f.state.holds = slices.DeleteFunc(f.state.holds, func(held *hold) bool {
		if !match(held) {
			return false
		}
		close(held.released)
		return true
	})
}
