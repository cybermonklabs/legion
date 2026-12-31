// Package lanerepair reads a repository's named CI objects from GitHub and publishes each answer
// on notifications.github.<owner>.<repo>.ci.repair. Dispatch's CI intake applies each answer.
// A read and its publish are two calls (Publisher.Read and Publisher.PublishRead), so a caller
// sees the answers before the last message goes out; Publisher.Repair runs both. The package keeps
// no store, queue or timer: a caller names each object and decides when to read it.
//
// Only publisher.go touches the hub; this file holds the read's types and its readers.
package lanerepair

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// SuiteRuns is the Object kind of one check suite's newest-attempt runs, listed with
// filter=latest: each listed run is its own Answer of kind check_run, and the listing's last
// message carries listing_last and the step's listing_result.
const SuiteRuns = "suite_runs"

// Object is the one object a read names: its kind (a CI-lane kind, or SuiteRuns), its repository
// as owner/repo, its head commit, its id (0 for a status), the attempt it is read at (0 where none
// applies; for SuiteRuns the counted newest attempt), and for a status its context.
type Object struct {
	Kind, Repo, HeadSHA string
	ID                  int64
	Attempt             int
	Name                string
}

func (o Object) answerKind() string {
	if o.Kind == SuiteRuns {
		return "check_suite"
	}
	return o.Kind
}

// Answer is one answer of a read: its kind and id, GitHub's HTTP status, the phase it failed in
// (contracts.RepairPhaseToken where minting the installation's token failed, else
// contracts.RepairPhaseObject), whether GitHub's body was past what the hub or the client takes
// (TooLarge), and GitHub's body, nil where GitHub answered none or the read failed.
type Answer struct {
	Kind     string
	ID       int64
	Status   int
	Phase    string
	TooLarge bool
	Body     json.RawMessage
}

// Reader reads o from GitHub once with token, an installation token of o's repository, through
// client. A short suite's runs listing answers one Answer for each listed run, and where GitHub
// answers a page of it with another status than 200, the runs listed before that page and one
// Answer of the suite with that status and no body; every other reader answers one. A read GitHub
// answers with another status than 200 answers one Answer with that status and no body. An error is
// a read that got no answer from GitHub (a transport failure, or a rate limit the client holds),
// which publishes nothing.
type Reader func(ctx context.Context, client *githubapp.Client, token string, o Object) ([]Answer, error)

// GroupReader reads objects, which the installation of token holds, from GitHub in one request, through
// client. It answers the answers of each object in the order of objects, none for one of which GitHub's
// answer holds nothing. An error is a request that answered none of them.
type GroupReader func(ctx context.Context, client *githubapp.Client, token string, objects []Object) ([][]Answer, error)

// Read is one read of an object: the object, the notification stream's last sequence when the read
// began and the stream's epoch (bus.StreamEpoch: microseconds), the read's time, and its answers.
type Read struct {
	Object        Object
	Boundary      uint64
	BoundaryEpoch int64
	ReadAt        time.Time
	Answers       []Answer
}

// Fields are what a caller adds to every message of a read: its reason (one of contracts' repair
// reasons), the need of D7 that started it ("1" to "10"), the listing's outcome (on a SuiteRuns
// read's last message alone), and W1-D's marker delivery and cuts (reason
// contracts.RepairBodyOmitted alone).
type Fields struct {
	Reason, Need, ListingResult, Delivery string
	Cut                                   []contracts.Cut
}

// ReadCheckRun is the Reader of a check run: GET /repos/{owner}/{repo}/check-runs/{id}
// (githubapp's CheckRunJSON), its answer AnswerOf's.
func ReadCheckRun(ctx context.Context, client *githubapp.Client, token string, o Object) ([]Answer, error) {
	owner, repo, err := o.OwnerRepo()
	if err != nil {
		return nil, err
	}
	body, status, err := client.CheckRunJSON(ctx, token, owner, repo, o.ID)
	answer, err := AnswerOf(contracts.GithubCheckRun, o.ID, body, status, err)
	if err != nil {
		return nil, fmt.Errorf("lanerepair: read check run %d of %s: %w", o.ID, o.Repo, err)
	}
	return []Answer{answer}, nil
}

// OwnerRepo is o's repository's owner and name.
func (o Object) OwnerRepo() (owner, repo string, err error) {
	owner, repo, ok := strings.Cut(o.Repo, "/")
	if !ok {
		return "", "", fmt.Errorf("lanerepair: the repository %q is no owner/repo", o.Repo)
	}
	return owner, repo, nil
}

// AnswerOf is the Answer of kind and id that one of githubapp's raw CI reads made (CheckRunJSON
// and its kin answer body, status and err): GitHub's body where it answered 200; a 200 with
// TooLarge and no body where the body was past the client's limit; GitHub's status with no body
// where it answered another. Any other err is a read GitHub gave no answer to, returned as it came.
func AnswerOf(kind string, id int64, body []byte, status int, err error) (Answer, error) {
	answer := Answer{Kind: kind, ID: id, Status: status, Phase: contracts.RepairPhaseObject}
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		answer.Status, answer.TooLarge = http.StatusOK, true
	case err != nil:
		return Answer{}, err
	case status == http.StatusOK:
		answer.Body = body
	}
	return answer, nil
}

func (r Read) inputs(f Fields, traceID string) []contracts.RepairInput {
	inputs := make([]contracts.RepairInput, len(r.Answers))
	for i, answer := range r.Answers {
		kind := answer.Kind
		if kind == "" {
			kind = r.Object.answerKind()
		}
		reason := f.Reason
		if answer.Status != http.StatusOK || answer.Phase == contracts.RepairPhaseToken {
			reason = contracts.RepairReadFailed
		}
		phase := answer.Phase
		if phase == "" {
			phase = contracts.RepairPhaseObject
		}
		last := r.Object.Kind == SuiteRuns && i == len(r.Answers)-1
		inputs[i] = contracts.RepairInput{
			Kind: kind, Repo: r.Object.Repo, ObjectID: answer.ID, ObjectName: r.Object.Name,
			Attempt: r.Object.Attempt, Need: f.Need, HeadSHA: r.Object.HeadSHA, Reason: reason,
			Boundary: r.Boundary, BoundaryEpoch: r.BoundaryEpoch, ReadAt: r.ReadAt,
			Status: answer.Status, Phase: phase, TooLarge: answer.TooLarge,
			ListingLast: last, Delivery: f.Delivery, Cut: f.Cut,
			BackfillStartedAt: r.ReadAt, Body: answer.Body,
			EventID: newID(), TraceID: traceID,
		}
		if last {
			inputs[i].ListingResult = f.ListingResult
		}
	}
	return inputs
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
