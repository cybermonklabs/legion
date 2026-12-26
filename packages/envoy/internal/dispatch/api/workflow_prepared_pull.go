package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type preparedPullCheckInput struct {
	Repository string            `json:"repository" required:"true"`
	Branch     string            `json:"branch" required:"true"`
	Number     *int              `json:"number,omitempty" nullable:"false" min:"1"`
	Head       *string           `json:"head,omitempty" nullable:"false"`
	Task       string            `json:"task" required:"true"`
	Generation int64             `json:"generation" required:"true" min:"1"`
	Attempt    *int              `json:"attempt" required:"true" nullable:"false" min:"0"`
	Inputs     map[string]string `json:"inputs" required:"true" nullable:"false"`
}

type preparedPullCheckResult struct {
	Reason string        `json:"reason"`
	Pull   *preparedPull `json:"pull,omitempty"`
}

type preparedPull struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
	BaseRef    string `json:"base_ref"`
}

type preparedPullBasis struct {
	plan       *workflowstore.Plan
	repository string
	heads      []delivery.AttributedHead
}

type preparedPullObservation struct {
	preparedPull
	updatedAt time.Time
}

func (s *server) checkPreparedPull(w http.ResponseWriter, r *http.Request) {
	writer, err := s.runReportWriter(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	ctx, issue := r.Context(), r.PathValue("key")
	if hidesIssue(ctx, issue) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	input := v2Body[preparedPullCheckInput](r)
	decoded, _ := decodedV2(r)
	if err := input.validate(decoded.members); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer, err := s.readPreparedPullCheck(ctx, writer, issue, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (input preparedPullCheckInput) validate(members map[string]json.RawMessage) error {
	if _, _, err := refs.SplitGitHubRepo(input.Repository); err != nil || strings.HasSuffix(strings.ToLower(input.Repository), ".git") {
		return errorf(apicode.RunReportInput, "repository must name owner/repo")
	}
	if input.Generation < 1 || input.Attempt == nil || *input.Attempt < 0 ||
		!preparedPullNonblank(input.Branch) || !preparedPullNonblank(input.Task) || len(input.Inputs) == 0 {
		return errorf(apicode.RunReportInput, "a positive generation, nonnegative attempt, branch, task and nonempty saved inputs are required")
	}
	for key := range members {
		switch strings.ToLower(key) {
		case "number":
			if input.Number == nil || *input.Number < 1 || *input.Number > math.MaxInt32 {
				return errorf(apicode.RunReportInput, "number must be a positive pull request number")
			}
		case "head":
			if input.Head == nil || !preparedPullCommit(*input.Head) {
				return errorf(apicode.RunReportInput, "head must be a nonzero whole commit SHA")
			}
		}
	}
	for name, sha := range input.Inputs {
		if !preparedPullNonblank(name) || !preparedPullCommit(sha) {
			return errorf(apicode.RunReportInput, "each saved input must have a name and a nonzero whole commit SHA")
		}
	}
	return nil
}

func preparedPullNonblank(value string) bool {
	return value != "" && strings.TrimSpace(value) == value
}

func preparedPullCommit(sha string) bool {
	return commitid.Valid(sha) && !commitid.Zero(sha)
}

func (s *server) readPreparedPullCheck(ctx context.Context, writer issueWriter, issue string, input preparedPullCheckInput) (preparedPullCheckResult, error) {
	answer := func(reason string) (preparedPullCheckResult, error) {
		return preparedPullCheckResult{Reason: reason}, nil
	}
	before, reason, err := s.preparedPullBasis(ctx, writer, issue, input)
	if err != nil {
		return preparedPullCheckResult{}, err
	}
	if reason != "" {
		return answer(reason)
	}
	owner, repo, err := refs.SplitGitHubRepo(before.repository)
	if err != nil {
		return answer("repository_mismatch")
	}
	client := s.deps.GitHub
	listToken, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return answer("pull_unavailable")
	}
	observed, reason := readPreparedOpenPull(ctx, client, owner, repo, listToken, input.Branch)
	if reason != "" {
		return answer(reason)
	}
	if input.Number != nil && *input.Number != observed.Number || input.Head != nil && *input.Head != observed.Head {
		return answer("pull_mismatch")
	}
	stored, conflict := before.recorded(observed)
	if conflict {
		return answer("pull_changed")
	}
	if !stored {
		if reason := s.preparedPullAttribution(ctx, issue, observed); reason != "" {
			return answer(reason)
		}
	}
	contents, _, err := client.RepositoryContentsToken(ctx, owner, repo)
	if err != nil {
		return answer("input_unavailable")
	}
	for _, name := range slices.Sorted(maps.Keys(input.Inputs)) {
		contains, err := client.CommitOnBranch(ctx, contents, owner, repo, observed.Head, input.Inputs[name])
		if err != nil {
			return answer("input_unavailable")
		}
		if !contains {
			return answer("input_missing")
		}
	}
	current, reason := readPreparedOpenPull(ctx, client, owner, repo, listToken, input.Branch)
	if reason == "pull_unavailable" {
		return answer(reason)
	}
	if reason != "" || current.preparedPull != observed.preparedPull || !current.updatedAt.Equal(observed.updatedAt) {
		return answer("pull_changed")
	}
	if !stored {
		if reason := s.preparedPullAttribution(ctx, issue, current); reason != "" {
			return answer(reason)
		}
	}
	after, reason, err := s.preparedPullBasis(ctx, writer, issue, input)
	if err != nil {
		return preparedPullCheckResult{}, err
	}
	if reason != "" || before.repository != after.repository || !reflect.DeepEqual(before.plan, after.plan) {
		return answer("plan_changed")
	}
	confirmed, conflict := after.recorded(current)
	if conflict || stored && !confirmed {
		return answer("pull_changed")
	}
	return preparedPullCheckResult{Reason: "prepared", Pull: &current.preparedPull}, nil
}

func (s *server) preparedPullBasis(ctx context.Context, writer issueWriter, issue string, input preparedPullCheckInput) (basis preparedPullBasis, reason string, err error) {
	pool, err := s.readyPool()
	if err != nil {
		return basis, "", err
	}
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var project string
		err := tx.QueryRow(ctx, `select project_key from issues where key = $1`, issue).Scan(&project)
		if errors.Is(err, pgx.ErrNoRows) {
			return errorf(apicode.IssueNotFound, "issue not found")
		}
		if err != nil {
			return err
		}
		if !writer.provesProjectDaemon(project) {
			return errorf(apicode.RunReportForbidden, "only the issue's own proved daemon may check the saved inputs")
		}
		basis.plan, err = workflowstore.NewestPlan(ctx, tx, issue)
		if err != nil {
			return err
		}
		if basis.plan == nil {
			reason = "plan_missing"
			return nil
		}
		if basis.plan.TaskForm() || basis.plan.Generation != input.Generation || !slices.ContainsFunc(basis.plan.Tasks, func(task workflowstore.PlanTask) bool {
			return task.ID == input.Task
		}) {
			reason = "plan_mismatch"
			return nil
		}
		if !preparedPullBranch(issue, input.Task, input.Branch) {
			reason = "branch_not_owned"
			return nil
		}
		repository, err := refs.IssueRepository(ctx, tx, issue)
		if err != nil {
			return err
		}
		if repository == nil || !strings.EqualFold(refs.RepoKey(*repository), input.Repository) {
			reason = "repository_mismatch"
			return nil
		}
		basis.repository = refs.RepoKey(*repository)
		basis.heads, err = s.deps.Attributor.HeadsAttributedTo(ctx, tx, issue, delivery.HeadAnswers{}, nil, nil)
		if err != nil {
			return err
		}
		for i := range basis.heads {
			head := &basis.heads[i]
			if !head.Open || head.PullRepo != "" || !strings.EqualFold(head.Repo, basis.repository) || head.HeadRef != input.Branch || head.CheckedAt == nil {
				continue
			}
			var complete bool
			if err := tx.QueryRow(ctx, `
				select exists (select from pull_request_heads
					where repo = $1 and number = $2 and issue_key = $3 and attribution_complete)`,
				head.Repo, head.Number, issue).Scan(&complete); err != nil {
				return err
			}
			if !complete {
				head.CheckedAt = nil
			}
		}
		return nil
	})
	return basis, reason, err
}

var (
	preparedPlainTaskSlug  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	preparedHashedTaskSlug = regexp.MustCompile(`^t-[0-9a-f]{12}$`)
	preparedLaterBranch    = regexp.MustCompile(`^(?:[2-9]|[1-9][0-9]+)$`)
)

func preparedPullBranch(issue, task, branch string) bool {
	if !workflowstore.IsLegionBranch(issue, branch) {
		return false
	}
	if branch == "legion/"+issue {
		return true
	}
	slug := task
	if !preparedPlainTaskSlug.MatchString(slug) || preparedHashedTaskSlug.MatchString(slug) || slug == "lock" || slug == "removing" || slug == "join" {
		digest := sha256.Sum256([]byte(task))
		slug = fmt.Sprintf("t-%x", digest[:6])
	}
	name, give, numbered := strings.Cut(strings.TrimPrefix(branch, "legion/"+issue+"."), ".")
	return name == slug && (!numbered || preparedLaterBranch.MatchString(give))
}

func (basis preparedPullBasis) recorded(pull preparedPullObservation) (matched, conflict bool) {
	for _, head := range basis.heads {
		if !head.Open || head.PullRepo != "" || !head.InRepo || !strings.EqualFold(head.Repo, pull.Repository) || head.HeadRef != pull.Branch {
			continue
		}
		if head.Number != pull.Number || head.HeadSHA != pull.Head || head.BaseRef != pull.BaseRef {
			return false, true
		}
		if head.CheckedAt != nil && head.EventAt != nil && head.EventAt.Equal(pull.updatedAt) && head.AttributionRule == delivery.AttributionRuleVersion {
			matched = true
		}
	}
	return matched, false
}

func (s *server) preparedPullAttribution(ctx context.Context, issue string, observed preparedPullObservation) string {
	pull, err := s.deps.Attributor.ReadOriginalTaskPull(ctx, s.deps.Store.Pool, s.deps.GitHub, observed.Repository, observed.Number, s.clock().Now())
	if err != nil {
		return "pull_unavailable"
	}
	if !strings.EqualFold(pull.Repo, observed.Repository) || !strings.EqualFold(pull.VerifiedHeadRepository, observed.Repository) ||
		pull.State != "open" || pull.HeadRef != observed.Branch || pull.HeadSHA != observed.Head || pull.BaseRef != observed.BaseRef ||
		pull.EventAt == nil || !pull.EventAt.Equal(observed.updatedAt) {
		return "pull_changed"
	}
	if !pull.AttributionComplete || pull.IssueKey == nil || *pull.IssueKey != issue {
		return "pull_not_owned"
	}
	return ""
}

func readPreparedOpenPull(ctx context.Context, client *githubapp.Client, owner, repo, token, branch string) (preparedPullObservation, string) {
	query := url.Values{"head": {owner + ":" + branch}, "state": {"open"}}
	path := githubapp.RepoPath(owner, repo) + "/pulls?" + query.Encode()
	repository := owner + "/" + repo
	type pullRef struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	}
	var pull preparedPullObservation
	var ambiguous bool
	err := client.ReadListPages(ctx, token, path, 20, 1, githubapp.PollResponseLimit, nil, func(body []byte) (bool, error) {
		var page []struct {
			Number    int       `json:"number"`
			State     string    `json:"state"`
			Head      pullRef   `json:"head"`
			Base      pullRef   `json:"base"`
			UpdatedAt time.Time `json:"updated_at"`
		}
		if err := json.Unmarshal(body, &page); err != nil || page == nil {
			return false, errors.New("GitHub returned no complete open pull list")
		}
		for _, candidate := range page {
			if candidate.State != "open" || candidate.UpdatedAt.IsZero() || candidate.Head.Ref != branch ||
				!preparedPullCommit(candidate.Head.SHA) || !preparedPullNonblank(candidate.Base.Ref) ||
				!strings.EqualFold(candidate.Base.Repo.FullName, repository) || candidate.Head.Repo.FullName == "" ||
				candidate.Number < 1 || candidate.Number > math.MaxInt32 {
				return false, errors.New("GitHub returned incomplete or inconsistent pull evidence")
			}
			if !strings.EqualFold(candidate.Head.Repo.FullName, repository) {
				continue
			}
			if pull.Number != 0 {
				ambiguous = true
				return true, nil
			}
			pull = preparedPullObservation{
				preparedPull: preparedPull{Repository: repository, Number: candidate.Number, Branch: branch, Head: candidate.Head.SHA, BaseRef: candidate.Base.Ref},
				updatedAt:    candidate.UpdatedAt,
			}
		}
		return false, nil
	})
	switch {
	case err != nil:
		return preparedPullObservation{}, "pull_unavailable"
	case ambiguous:
		return preparedPullObservation{}, "pull_ambiguous"
	case pull.Number == 0:
		return preparedPullObservation{}, "pull_missing"
	default:
		return pull, ""
	}
}
