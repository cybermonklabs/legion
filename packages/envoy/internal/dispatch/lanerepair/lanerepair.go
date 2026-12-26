package lanerepair

import (
	"bytes"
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

const SuiteRuns = "suite_runs"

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

type Read struct {
	Object        Object
	Boundary      uint64
	BoundaryEpoch int64
	ReadAt        time.Time
	Answers       []Answer
}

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

func withoutOutputText(body json.RawMessage) (json.RawMessage, error) {
	return withoutMember(body, func(key string, value json.RawMessage) (json.RawMessage, bool, error) {
		if key != "output" || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return value, true, nil
		}
		output, err := withoutMember(value, func(key string, value json.RawMessage) (json.RawMessage, bool, error) {
			return value, key != "text", nil
		})
		return output, true, err
	})
}

func withoutMember(object json.RawMessage, keep func(key string, value json.RawMessage) (json.RawMessage, bool, error)) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(object))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("lanerepair: the answer is no JSON object (%v)", err)
	}
	var out bytes.Buffer
	out.WriteByte('{')
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, fmt.Errorf("lanerepair: read the answer: %w", err)
		}
		key, _ := token.(string)
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, fmt.Errorf("lanerepair: read the answer's %q: %w", key, err)
		}
		value, kept, err := keep(key, value)
		if err != nil {
			return nil, err
		}
		if !kept {
			continue
		}
		if out.Len() > 1 {
			out.WriteByte(',')
		}
		name, _ := json.Marshal(key)
		out.Write(name)
		out.WriteByte(':')
		out.Write(value)
	}
	if _, err := decoder.Token(); err != nil {
		return nil, fmt.Errorf("lanerepair: read the answer's end: %w", err)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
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
