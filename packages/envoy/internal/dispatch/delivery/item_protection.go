package delivery

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// GitHubItemUse is what Dispatch's stored links and pull-request claims say of one item to a
// caller. It names no project or issue, so a caller can be answered from it about hidden records.
type GitHubItemUse struct {
	Hidden         bool
	UnobservedKind bool
}

// PullRequestItemUse includes claim projects only for an admitted identity. TargetProjectKeys
// carries EveryProjectTarget while unread words require an every-project reader. Observed says that
// Dispatch holds a record of the pull request, and says it of an admitted one alone, so it tells no
// caller a hidden pull request from one that Dispatch never saw.
type PullRequestItemUse struct {
	GitHubItemUse
	TargetProjectKeys []string
	Observed          bool
}

// ReadPullRequestItemUses reads all identities in one statement and keeps their input order.
// q must see every project's rows in the same snapshot that established projects and everyProject.
// Hidden and unknown-kind answers contain no claim projects.
//
// A renamed repository's pull request is stored and linked under each of its names, so it is judged
// under all that Dispatch stores. A project that names a repository by a former name hides no words
// under the present one.
func ReadPullRequestItemUses(ctx context.Context, q store.Queryer, pulls []PullRequestKey, projects []string, everyProject, open bool) ([]PullRequestItemUse, error) {
	return ReadPullRequestItemUsesWithAnswers(ctx, q, pulls, projects, everyProject, open, HeadAnswers{})
}

// ReadPullRequestItemUsesWithAnswers classifies the exact response-only head evidence without
// storing it. q and the viewer's grants must share one snapshot; only admitted targets leave it.
func ReadPullRequestItemUsesWithAnswers(ctx context.Context, q store.Queryer, pulls []PullRequestKey, projects []string, everyProject, open bool, answers HeadAnswers) ([]PullRequestItemUse, error) {
	return readItemUsesWithAnswers(ctx, q, pulls, projects, everyProject, open, answers)
}

func readItemUsesWithAnswers(ctx context.Context, q store.Queryer, pulls []PullRequestKey, projects []string, everyProject, open bool, answers HeadAnswers) ([]PullRequestItemUse, error) {
	if len(pulls) == 0 {
		return nil, nil
	}
	repositories := make([]string, len(pulls))
	numbers := make([]int, len(pulls))
	for index, pull := range pulls {
		repositories[index], numbers[index] = refs.RepoKey(pull.Repo), pull.Number
	}
	relations, claimQuery, observed := "", "public.pull_request_item_current_claims(p.repo, p.number)", "c.observed"
	args := []any{repositories, numbers}
	if !answers.empty() {
		encoded, err := answers.itemArgs(ctx, q, pulls)
		if err != nil {
			return nil, fmt.Errorf("prepare response-only pull request evidence: %w", err)
		}
		args = append(args, encoded)
		relations = itemAnswerReadRelations + ", "
		claimQuery = itemAnswerClaimQuery
		observed = pullRequestItemObserved("c.repo", "c.number", "item_effective_heads", "item_effective_deliveries")
	}
	projectParam := fmt.Sprintf("$%d::text[]", len(args)+1)
	everyParam := fmt.Sprintf("$%d::boolean", len(args)+2)
	openParam := fmt.Sprintf("$%d::boolean", len(args)+3)
	args = append(args, projects, everyProject, open)
	decision := pullRequestItemDecisionQuery(observed, projectParam, everyParam, openParam, "true")
	rows, err := q.Query(ctx, `with recursive repository_identities as materialized (`+store.RepositoryIdentitiesSQL+`
		), repository_names as materialized (
			select asked.name as asked, other.name,
				coalesce(other.name = (select lower(last.repository) from (`+store.RepositoryNameNowSQL("other.repository_id")+`) last), true) as present
			from repository_identities asked
			join repository_identities other on other.repository_id = asked.repository_id and other.name <> asked.name
		), item_listed as materialized (
			select p.repo, p.number, p.place, true as present
			from unnest($1::text[], $2::integer[]) with ordinality as p(repo, number, place)
			union all
			select other.name, p.number, p.place, other.present
			from unnest($1::text[], $2::integer[]) with ordinality as p(repo, number, place)
			join repository_names other on other.asked = p.repo
		), `+relations+`claims as materialized (
			select p.repo, p.number, p.place, p.present, c.*
			from item_listed p
			cross join lateral `+claimQuery+` c
		), `+pullRequestItemNamedSQL(observed, projectParam)+`
		select c.place, c.words_unread, d.hidden,
			case when d.unobserved_kind and not c.present then exists (`+refs.GitHubItemLinkIssueKeysSQL("c.repo", "c.number")+`) else d.unobserved_kind end,
			d.target_project_keys, `+observed+`
		from claims c cross join lateral (`+decision+`) d`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the claims of %d pull requests: %w", len(pulls), err)
	}
	uses := make([]PullRequestItemUse, len(pulls))
	wordsRead, linkedElsewhere := make([]bool, len(pulls)), make([]bool, len(pulls))
	var place int
	var wordsUnread bool
	var judged PullRequestItemUse
	if _, err := pgx.ForEachRow(rows, []any{&place, &wordsUnread, &judged.Hidden, &judged.UnobservedKind, &judged.TargetProjectKeys, &judged.Observed}, func() error {
		use := &uses[place-1]
		use.Hidden = use.Hidden || judged.Hidden
		use.UnobservedKind = use.UnobservedKind || judged.UnobservedKind
		use.Observed = use.Observed || judged.Observed
		use.TargetProjectKeys = append(use.TargetProjectKeys, judged.TargetProjectKeys...)
		wordsRead[place-1] = wordsRead[place-1] || judged.Observed && !wordsUnread
		linkedElsewhere[place-1] = linkedElsewhere[place-1] || !judged.Observed && len(judged.TargetProjectKeys) != 0
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the claims of %d pull requests: %w", len(pulls), err)
	}
	for index := range uses {
		use := &uses[index]
		if use.Observed {
			// What leaves the kind of an unstored number open withholds a stored pull request until its words are read.
			use.Hidden = use.Hidden || use.UnobservedKind && !wordsRead[index]
			use.UnobservedKind = false
			// A linked pull request with unread words can name any project.
			if linkedElsewhere[index] && !wordsRead[index] {
				use.TargetProjectKeys = append(use.TargetProjectKeys, store.EveryProjectTarget)
			}
		}
		if use.Hidden || use.UnobservedKind {
			*use = PullRequestItemUse{GitHubItemUse: GitHubItemUse{Hidden: use.Hidden, UnobservedKind: !use.Hidden}}
			continue
		}
		slices.Sort(use.TargetProjectKeys)
		use.TargetProjectKeys = slices.Compact(use.TargetProjectKeys)
	}
	return uses, nil
}
