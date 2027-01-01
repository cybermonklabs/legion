package workflowstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// ReadOpeningGitHubReference reads the immutable opening subject and any later verification of that subject.
func ReadOpeningGitHubReference(ctx context.Context, q store.Queryer, issue string, repository *string) (*model.OpeningGitHubReference, error) {
	reference, _, err := readOpeningGitHubReference(ctx, q, issue, repository)
	return reference, err
}

func readOpeningGitHubReference(ctx context.Context, q store.Queryer, issue string, repository *string) (*model.OpeningGitHubReference, bool, error) {
	event := model.Event{Type: model.IssueCreated.Type()}
	var stored []byte
	err := q.QueryRow(ctx, `select id, payload, created_at from events where issue_key = $1 and type = $2 order by seq limit 1`, issue, event.Type).Scan(&event.ID, &stored, &event.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if event.Payload, err = model.DecodeEventPayload(event.Type, stored); err != nil {
		return nil, false, fmt.Errorf("decode event %d (%s) of issue %s: %w", event.ID, event.Type, issue, err)
	}
	opened, err := model.IssueCreated.Payload(event)
	if err != nil {
		return nil, false, err
	}
	reference := opened.OpeningGitHubReference
	if reference == nil {
		reference = nativeGitHubOpening(opened.ExternalLinks)
	}
	inIssueRepository := reference != nil && (repository != nil && strings.EqualFold(*repository, reference.Repository) ||
		opened.ResolvedRepo != nil && strings.EqualFold(*opened.ResolvedRepo, reference.Repository))
	if reference == nil || reference.Kind == "issue" || reference.RepositoryID != 0 || reference.PullID != 0 {
		return reference, inIssueRepository, nil
	}
	var verified model.OpeningGitHubReference
	err = q.QueryRow(ctx, `
		select payload->'opening_github_reference'
		from events where issue_key = $1 and type = 'issue.updated'
		  and payload->'opening_github_reference'->>'repository' = $2
		  and payload->'opening_github_reference'->>'number' = $3
		  and payload->'opening_github_reference'->>'kind' in ('issue', 'pull_request')
		order by (payload->'opening_github_reference' ? 'pull_id') desc, seq limit 1`,
		issue, reference.Repository, strconv.Itoa(reference.Number)).Scan(&verified)
	if err == nil {
		reference.Kind, reference.RepositoryID, reference.PullID = verified.Kind, verified.RepositoryID, verified.PullID
		return reference, inIssueRepository, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, false, err
	}
	if reference.Kind == "pull_request" || !inIssueRepository {
		return reference, inIssueRepository, nil
	}
	head, err := ReadTaskPullHead(ctx, q, reference.Repository, reference.Number)
	if err != nil {
		return nil, false, err
	}
	if head.InRepository != nil && *head.InRepository && commitid.Valid(head.Head) && head.Branch != "" &&
		(head.Issue == "" || head.Issue == issue) &&
		(opened.OpeningGitHubReference == nil || head.FactsAt != nil && head.FactsAt.After(event.CreatedAt)) {
		reference.Kind = "pull_request"
	}
	return reference, inIssueRepository, nil
}

func nativeGitHubOpening(links []model.ExternalLink) *model.OpeningGitHubReference {
	if len(links) != 1 || (links[0].Kind != "github_issue" && links[0].Kind != "github_pr") {
		return nil
	}
	kind, separator := "", "/issues/"
	if links[0].Kind == "github_pr" {
		kind, separator = "pull_request", "/pull/"
	}
	path, github := strings.CutPrefix(links[0].URL, "https://github.com/")
	repository, numberText, nativePath := strings.Cut(path, separator)
	if !github || !nativePath {
		return nil
	}
	owner, name, err := refs.SplitGitHubRepo(repository)
	number, numberErr := strconv.ParseUint(numberText, 10, 31)
	if err != nil || numberErr != nil || number == 0 {
		return nil
	}
	return &model.OpeningGitHubReference{Repository: refs.ExternalRepo(owner, name), Number: int(number), Kind: kind}
}

func (w *TaskWorkflow) taskOpeningReference() *model.OpeningGitHubReference {
	if !w.openingInIssueRepo {
		return nil
	}
	return w.OpeningGitHubReference
}

// TaskOpeningPull returns the issue's opening pull when the selected default plan checks that pull.
// It refuses an implicit check of a pull that belongs to neither of the issue's repositories.
func (w *TaskWorkflow) TaskOpeningPull(task PlanTask) (*report.ResultPullRequest, error) {
	check := task.Testing() || task.Role == "reviewer" || task.Role == "acceptance" || task.Type == "review" || task.Type == "reviewing"
	if w.OpeningGitHubReference == nil || task.Type == "production" || !check || !w.checkOnlyDefaultPlan() {
		return nil, nil
	}
	if reference := w.OpeningGitHubReference.PullRequest(); reference != nil {
		if task.PullRequest > 0 && task.PullRequest != reference.Number ||
			task.Repository != "" && !strings.EqualFold(task.Repository, reference.Repository) {
			return nil, nil
		}
		if w.taskOpeningReference() == nil {
			if task.Repository != "" || task.PullRequest > 0 {
				return nil, nil
			}
			return nil, ErrTaskStale
		}
		return reference, nil
	}
	if task.PullRequest == 0 && task.Repository == "" {
		if pull := w.OpeningTaskPull(); pull != nil {
			return &report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}, nil
		}
	}
	return nil, nil
}

func (w *TaskWorkflow) checkOnlyDefaultPlan() bool {
	return w.Plan != nil && w.Plan.Source == "default" && !slices.ContainsFunc(w.Plan.Tasks, PlanTask.ProducesWork)
}

// OpeningTaskPull is the single assigned subject of a selected check-only opening-pull default.
func (w *TaskWorkflow) OpeningTaskPull() *TaskPull {
	opening := w.taskOpeningReference()
	if opening == nil || !w.checkOnlyDefaultPlan() {
		return nil
	}
	for _, task := range w.Plan.Tasks {
		if task.Checking() && task.PullRequest == opening.Number &&
			(task.Repository == "" || strings.EqualFold(task.Repository, opening.Repository)) {
			return w.Pull(opening.Repository, task.PullRequest)
		}
	}
	return nil
}
