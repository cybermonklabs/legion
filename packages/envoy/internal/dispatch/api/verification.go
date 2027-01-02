package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
)

type verificationQuery struct {
	Repo     string `query:"repo" required:"true"`
	Number   int    `query:"number" required:"true" min:"1" max:"2147483647"`
	Revision *int64 `query:"revision" min:"1"`
	Live     bool   `query:"live"`
}

type verificationV2 struct {
	Repo     string                  `json:"repo"`
	Number   int                     `json:"number"`
	Head     string                  `json:"head"`
	Issue    *string                 `json:"issue"`
	Revision int64                   `json:"revision"`
	Pass     bool                    `json:"pass"`
	LegionPR bool                    `json:"legion_pr"`
	Counted  []verificationRecordV2  `json:"counted" nullable:"false"`
	Missing  []verificationMissingV2 `json:"missing" nullable:"false"`
}

type verificationRecordV2 struct {
	Kind    string               `json:"kind" enum:"design_gate,check,attestation,acceptance"`
	ID      string               `json:"id"`
	Commit  string               `json:"commit"`
	Source  string               `json:"source"`
	Detail  string               `json:"detail"`
	Carried *verificationCarryV2 `json:"carried"`
}

type verificationCarryV2 struct {
	From string `json:"from"`
}

type verificationMissingV2 struct {
	Kind   string `json:"kind" enum:"design_gate,check,attestation,acceptance"`
	Detail string `json:"detail"`
}

var verificationRefusals = []apicode.Refusal{
	core.UndeclaredKeyRefusal, core.RepositoryPathInvalidRefusal,
	{Condition: apicode.VerificationNumberInvalid, Code: apicode.InvalidQuery},
	{Condition: apicode.VerificationRevisionAndLive, Code: apicode.InvalidQuery},
	{Condition: apicode.VerificationOff, Code: apicode.FeatureOff},
	{Condition: apicode.VerificationPullRequestUnknown, Code: apicode.NotFound},
	{Condition: apicode.VerificationRevisionUnknown, Code: apicode.NotFound},
}

var verificationPullRequestRead = `
	select h.head_sha, h.head_ref, h.state, verification_pr_issue($1, $2)
	from pull_request_heads h
	where lower(h.repo) = $1 and h.number = $2 and ` + delivery.HeadWinsItsSpellings

var verificationStoredRead = `
	with current_viewer as materialized (select $4::jsonb as arg)
	select d.revision, d.head_sha, d.issue_key, d.pass, d.legion_pr, d.counted, d.missing, can_read.issue,
		case when can_read.issue then array(
			select entry.ordinality
			from jsonb_array_elements(d.counted) with ordinality as entry(value, ordinality)
			cross join lateral (select entry.value->>'result_id' as id) ref
			where entry.value->>'kind' = 'check'
				and not starts_with(coalesce(entry.value->>'source', ''), 'ci job ')
				and not starts_with(coalesce(entry.value->>'detail', ''), 'task ')
				and not exists (
					select from check_results result
					where result.id = case when pg_input_is_valid(ref.id, 'uuid') then ref.id::uuid end
						and ` + access.ResultClause("result", "current_viewer.arg") + `
				)
		) end
	from (
		select revision, head_sha, issue_key, pass, legion_pr, counted, missing
		from verification_decisions
		where lower(repo) = $1 and number = $2 and ($3::bigint is null or revision = $3)
		order by revision desc
		limit 1
	) d
	cross join current_viewer
	cross join lateral (select ` + access.IssueProjectClause("d.issue_key", "current_viewer.arg") + ` as issue) can_read`

// verificationStored is a row of verification_decisions.
type verificationStored struct {
	revision int64
	head     string
	issue    string
	visible  bool
	decision verification.Decision
}

// readStoredVerification reads the stored decision the query asks for; found is false where the
// writer stored none.
func readStoredVerification(ctx context.Context, pool *store.Pool, pr verification.PR, revision *int64, credential []byte) (stored verificationStored, found bool, err error) {
	var counted, missing []byte
	var hiddenSourcePositions []int64
	var priorViewer []byte
	if err := pool.QueryRow(ctx, `select `+access.ResolveArgumentSQL("$1"), credential).Scan(&priorViewer); err != nil {
		return verificationStored{}, false, err
	}
	err = pool.QueryRow(ctx, verificationStoredRead, pr.Repo, pr.Number, revision, priorViewer).Scan(
		&stored.revision, &stored.head, &stored.issue, &stored.decision.Pass, &stored.decision.LegionPR,
		&counted, &missing, &stored.visible, &hiddenSourcePositions)
	if errors.Is(err, pgx.ErrNoRows) {
		return verificationStored{}, false, nil
	}
	if err != nil {
		return verificationStored{}, false, fmt.Errorf("read the stored decision of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	var records []struct {
		verification.Record
		ResultID string `json:"result_id"`
	}
	if err := json.Unmarshal(counted, &records); err != nil {
		return verificationStored{}, false, fmt.Errorf("read the counted records of %s#%d at revision %d: %w", pr.Repo, pr.Number, stored.revision, err)
	}
	if err := json.Unmarshal(missing, &stored.decision.Missing); err != nil {
		return verificationStored{}, false, fmt.Errorf("read the missing items of %s#%d at revision %d: %w", pr.Repo, pr.Number, stored.revision, err)
	}
	for _, position := range hiddenSourcePositions {
		record := &records[position-1]
		record.Source = ""
		if record.ResultID != "" {
			record.ID = strings.TrimSuffix(record.ID, "/"+record.ResultID)
		}
	}
	stored.decision.Counted = make([]verification.Record, len(records))
	for index, record := range records {
		stored.decision.Counted[index] = record.Record
	}
	return stored, true, nil
}

func (s *server) getVerification(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	query := core.V2Query[verificationQuery](r)
	owner, name, err := core.ParseSourceRepo(query.Repo)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidRepository, fmt.Sprintf(`repo must name a repository "owner/name" (got %q)`, query.Repo))
		return
	}
	if query.Number < 1 {
		core.WriteError(w, r, apicode.InvalidQuery, fmt.Sprintf("number must be a positive pull request number (got %d)", query.Number))
		return
	}
	if query.Revision != nil && query.Live {
		core.WriteError(w, r, apicode.InvalidQuery, "revision names a stored decision and live=true asks for a decision made for this read: give one of them")
		return
	}
	if !s.Deps.Verification {
		core.WriteError(w, r, apicode.FeatureOff, "DISPATCH_VERIFICATION is off: this Dispatch decides no pull request")
		return
	}
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := access.CredentialArgument(caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	pr := verification.PR{Repo: strings.ToLower(owner + "/" + name), Number: query.Number}
	if query.Revision != nil {
		// A stored decision stays readable by its revision whatever became of the pull request since,
		// so the link a posted check run gives to it answers after the pull request closes.
		stored, found, err := readStoredVerification(r.Context(), pool, pr, query.Revision, credential)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !found {
			core.WriteError(w, r, apicode.NotFound, fmt.Sprintf("Dispatch stores no decision of %s#%d at revision %d", pr.Repo, pr.Number, *query.Revision))
			return
		}
		core.WriteJSON(w, http.StatusOK, stored.answer(pr))
		return
	}
	var state string
	var issue *string
	err = pool.QueryRow(r.Context(), verificationPullRequestRead, pr.Repo, pr.Number).Scan(&pr.Head, &pr.HeadRef, &state, &issue)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (issue == nil || state != "open" && state != "merged") {
		core.WriteError(w, r, apicode.NotFound, fmt.Sprintf("Dispatch holds no open or merged head of %s#%d that an issue owns", pr.Repo, pr.Number))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("read the stored head of %s#%d: %w", pr.Repo, pr.Number, err))
		return
	}
	if !query.Live {
		stored, found, err := readStoredVerification(r.Context(), pool, pr, nil, credential)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if found {
			core.WriteJSON(w, http.StatusOK, stored.answer(pr))
			return
		}
	}
	reader := apidelivery.NewVerificationReaderForCaller(s.Deps, credential)
	decision, decideErr := verification.Decide(r.Context(), reader, *issue, pr)
	visible, err := verificationIssueVisible(r.Context(), pool, *issue, credential)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if decideErr != nil && !visible {
		s.Log().Error("dispatch: verification decision failed", "repo", pr.Repo, "number", pr.Number, "issue", *issue, "error", docs.LoggedFault(decideErr))
		core.WriteError(w, r, apicode.InternalError, "internal server error")
		return
	}
	if decideErr != nil {
		s.WriteHandlerError(w, r, decideErr)
		return
	}
	core.WriteJSON(w, http.StatusOK, verificationV2Of(pr, *issue, 0, decision, visible))
}

func (stored verificationStored) answer(pr verification.PR) verificationV2 {
	pr.Head = stored.head
	return verificationV2Of(pr, stored.issue, stored.revision, stored.decision, stored.visible)
}

// verificationIssueVisible reports whether the viewer can see the issue's project.
func verificationIssueVisible(ctx context.Context, pool *store.Pool, issue string, credential []byte) (bool, error) {
	statement := `
		with current_viewer as materialized (select ` + access.ResolveArgumentSQL("$2") + ` as arg)
		select ` + access.IssueProjectClause("$1::text", "current_viewer.arg") + ` from current_viewer`
	var visible bool
	if err := pool.QueryRow(ctx, statement, issue, credential).Scan(&visible); err != nil {
		return false, fmt.Errorf("read the visibility of %s: %w", issue, err)
	}
	return visible, nil
}

// verificationV2Of answers a decision of the pull request at pr.Head, stored at revision (0 for a
// decision made for the read). A viewer who cannot see the issue's project reads no issue, each
// counted record's kind and commit alone and each missing item's kind alone.
func verificationV2Of(pr verification.PR, issue string, revision int64, decision verification.Decision, visible bool) verificationV2 {
	answer := verificationV2{Repo: pr.Repo, Number: pr.Number, Head: pr.Head, Revision: revision, Pass: decision.Pass, LegionPR: decision.LegionPR,
		Counted: make([]verificationRecordV2, 0, len(decision.Counted)), Missing: make([]verificationMissingV2, 0, len(decision.Missing))}
	if visible {
		answer.Issue = &issue
	}
	for _, record := range decision.Counted {
		item := verificationRecordV2{Kind: record.Kind, Commit: record.Commit}
		if visible {
			item.ID, item.Source, item.Detail = record.ID, record.Source, record.Detail
			if record.Carried != nil {
				item.Carried = &verificationCarryV2{From: record.Carried.From}
			}
		}
		answer.Counted = append(answer.Counted, item)
	}
	for _, missing := range decision.Missing {
		item := verificationMissingV2{Kind: missing.Kind}
		if visible {
			item.Detail = missing.Detail
		}
		answer.Missing = append(answer.Missing, item)
	}
	return answer
}
