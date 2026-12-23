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
	"strconv"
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

func ReadCheckRun(ctx context.Context, client *githubapp.Client, token string, o Object) ([]Answer, error) {
	owner, repo, ok := strings.Cut(o.Repo, "/")
	if !ok {
		return nil, fmt.Errorf("lanerepair: the repository %q is no owner/repo", o.Repo)
	}
	body, status, _, err := client.Read(ctx, token, githubapp.RepoPath(owner, repo)+"/check-runs/"+strconv.FormatInt(o.ID, 10))
	answer := Answer{Kind: contracts.GithubCheckRun, ID: o.ID, Status: status, Phase: contracts.RepairPhaseObject}
	var tooLarge *githubapp.ResponseTooLargeError
	switch {
	case errors.As(err, &tooLarge):
		answer.Status, answer.TooLarge = http.StatusOK, true
	case err != nil:
		return nil, fmt.Errorf("lanerepair: read check run %d of %s: %w", o.ID, o.Repo, err)
	case status == http.StatusOK:
		answer.Body = body
	}
	return []Answer{answer}, nil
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
