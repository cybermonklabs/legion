package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type itemHeadEvidence struct {
	check       headAttributionCheck
	inputs      AttributionInputs
	body        attributiontext.BodyInputs
	commitsRead bool
	whole       bool
}

// readWhole answers whether the evidence can stand for every word of repo's pull request until one changes. The digest of
// a head that was read through another repository leaves out the title and the body, so a change of them would not show.
func (e *itemHeadEvidence) readWhole(repo string) bool {
	return e != nil && e.whole && strings.EqualFold(e.check.facts.Repo, repo)
}

func (e *itemHeadEvidence) readElsewhere(repo string) bool {
	return e != nil && !strings.EqualFold(e.check.facts.Repo, repo)
}

func (e *itemHeadEvidence) ownInputs(head itemAnswerHead) itemOwnInputs {
	inputs := e.inputs
	inputs.TitleOnlyKeys, inputs.TitleKeys = nonNil(inputs.TitleOnlyKeys), nonNil(inputs.TitleKeys)
	inputs.CitedIssues, inputs.BranchKeys = nonNil(inputs.CitedIssues), nonNil(inputs.BranchKeys)
	inputs.BodyTrailerKeys = nonNil(inputs.BodyTrailerKeys)
	if e.commitsRead {
		inputs.CommitKeys, inputs.CommitTrailerKeys = nonNil(inputs.CommitKeys), nonNil(inputs.CommitTrailerKeys)
	}
	return itemOwnInputs{
		Version: attributiontext.Version, Head: head.HeadSHA, Base: head.BaseRef, Branch: head.HeadRef,
		Title: head.Title, URL: head.URL, EventAt: head.EventAt, Inputs: inputs,
	}
}

type itemHeadAnswer struct {
	head     itemAnswerHead
	evidence *itemHeadEvidence
	stamp    bool
}

type itemAnswerRow struct {
	Head     itemAnswerHead `json:"head"`
	Evidence *itemWords     `json:"evidence"`
	Stamp    bool           `json:"stamp"`
}

type itemWords struct {
	itemOwnInputs
	CommitsRead bool `json:"commits_read"`
	Whole       bool `json:"whole"`
}

type itemAnswerHead struct {
	Repo                string     `json:"repo"`
	Number              int        `json:"number"`
	HeadSHA             string     `json:"head_sha"`
	BaseRef             string     `json:"base_ref"`
	HeadRef             string     `json:"head_ref"`
	State               string     `json:"state"`
	IssueKey            *string    `json:"issue_key"`
	AttributionSource   string     `json:"attribution_source"`
	AttributionComplete bool       `json:"attribution_complete"`
	AttributionRule     int        `json:"attribution_rule"`
	UncreditedRule      int        `json:"uncredited_rule"`
	PullRequestID       int64      `json:"pull_request_id"`
	Title               string     `json:"title"`
	URL                 string     `json:"url"`
	EventAt             *time.Time `json:"event_at"`
	CheckedAt           *time.Time `json:"checked_at"`
	MergeCommitSHA      string     `json:"merge_commit_sha"`
	MergedAt            *time.Time `json:"merged_at"`
	ReadVia             *string    `json:"read_via"`
	CommitKeysHead      *string    `json:"commit_keys_head"`
	CommitKeysBase      *string    `json:"commit_keys_base"`
	CommitKeysVersion   *int       `json:"commit_keys_version"`
	CommitKeys          []string   `json:"commit_keys"`
	CommitTrailerKeys   []string   `json:"commit_trailer_keys"`
}

func itemEvidenceOf(facts, own attributionFacts, headRepo string, attributor *Attributor, whole bool) *itemHeadEvidence {
	held, body := ownedBodyInputs(facts), ownedBodyInputs(own)
	own.CommitMessages, own.commits = facts.CommitMessages, facts.commits
	inputs := attributionInputsFrom(own)
	inputs.CommitKeys, inputs.CommitTrailerKeys = slices.Clone(inputs.CommitKeys), slices.Clone(inputs.CommitTrailerKeys)
	commitsRead := facts.CommitMessages != nil || facts.commits != nil
	inputs.HeadRepo = &headRepo
	facts.Body, facts.CommitMessages, facts.commits = "", nil, nil
	facts.body = &held
	return &itemHeadEvidence{
		check:  headAttributionCheck{attributor: attributor, facts: facts, headRepo: headRepo},
		inputs: inputs, body: body, commitsRead: commitsRead, whole: whole,
	}
}

func ownedBodyInputs(facts attributionFacts) attributiontext.BodyInputs {
	body := facts.bodyInputs()
	body.Keys, body.Cites, body.Trailers = slices.Clone(body.Keys), slices.Clone(body.Cites), slices.Clone(body.Trailers)
	return body
}

func itemAnswerOf(head PullRequestHead, stamp bool) itemHeadAnswer {
	var readVia *string
	if head.ReadVia != "" {
		readVia = &head.ReadVia
	}
	credited, uncredited := head.attributionRules()
	return itemHeadAnswer{
		head: itemAnswerHead{
			Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA, BaseRef: head.BaseRef,
			HeadRef: head.HeadRef, State: head.State, IssueKey: head.IssueKey,
			AttributionSource: head.AttributionSource, AttributionComplete: head.AttributionComplete,
			AttributionRule: credited, UncreditedRule: uncredited, PullRequestID: head.PullRequestID,
			Title: head.Title, URL: head.URL,
			EventAt: head.EventAt, CheckedAt: head.CheckedAt, MergeCommitSHA: head.MergeCommitSHA,
			MergedAt: head.MergedAt, ReadVia: readVia,
		},
		evidence: head.itemEvidence, stamp: stamp,
	}
}

func (a *HeadAnswers) addItemAnswer(head PullRequestHead, stamp bool) {
	answer := itemAnswerOf(head, stamp)
	key := pullRequestKey{repo: strings.ToLower(head.Repo), number: head.Number}
	if at, found := a.itemPlaces[key]; found && a.itemAnswers[at].sameClaims(&answer) {
		return
	}
	if a.itemPlaces == nil {
		a.itemPlaces = make(map[pullRequestKey]int)
	}
	a.itemPlaces[key] = len(a.itemAnswers)
	a.itemAnswers = append(a.itemAnswers, answer)
}

func (a *itemHeadAnswer) sameClaims(b *itemHeadAnswer) bool {
	left, right := &a.head, &b.head
	if a.stamp != b.stamp || left.Repo != right.Repo || left.Number != right.Number ||
		left.HeadSHA != right.HeadSHA || left.BaseRef != right.BaseRef || left.HeadRef != right.HeadRef ||
		left.State != right.State || !sameText(left.IssueKey, right.IssueKey) ||
		left.AttributionSource != right.AttributionSource || left.AttributionComplete != right.AttributionComplete ||
		left.PullRequestID != right.PullRequestID ||
		left.Title != right.Title || left.URL != right.URL || !sameMoment(left.EventAt, right.EventAt) ||
		left.MergeCommitSHA != right.MergeCommitSHA || !sameMoment(left.MergedAt, right.MergedAt) ||
		!sameText(left.ReadVia, right.ReadVia) {
		return false
	}
	if a.evidence == nil || b.evidence == nil {
		return a.evidence == b.evidence
	}
	l, r := a.evidence, b.evidence
	return l.check.headRepo == r.check.headRepo && l.check.facts.Repo == r.check.facts.Repo &&
		l.check.facts.URL == r.check.facts.URL && l.check.facts.Title == r.check.facts.Title &&
		l.check.facts.HeadRef == r.check.facts.HeadRef && l.body.Version == r.body.Version &&
		slices.Equal(l.body.Keys, r.body.Keys) && slices.Equal(l.body.Cites, r.body.Cites) &&
		slices.Equal(l.body.Trailers, r.body.Trailers) &&
		l.commitsRead == r.commitsRead &&
		slices.Equal(l.inputs.CommitKeys, r.inputs.CommitKeys) &&
		slices.Equal(l.inputs.CommitTrailerKeys, r.inputs.CommitTrailerKeys)
}

func (a HeadAnswers) itemArgs(ctx context.Context, q store.Queryer, pulls []PullRequestKey) ([]byte, error) {
	wanted := make(map[PullRequestKey]bool, len(pulls))
	for _, pull := range pulls {
		wanted[PullRequestKey{Repo: refs.RepoKey(pull.Repo), Number: pull.Number}] = true
	}
	rows := make([]itemAnswerRow, 0, len(a.itemAnswers))
	for _, answer := range a.itemAnswers {
		if !wanted[PullRequestKey{Repo: refs.RepoKey(answer.head.Repo), Number: answer.head.Number}] {
			continue
		}
		row := itemAnswerRow{Head: answer.head, Stamp: answer.stamp}
		if evidence := answer.evidence; evidence != nil && !answer.stamp {
			facts := evidence.check.facts
			commitsRead := evidence.commitsRead
			if commitsRead {
				facts.commits = &commitKeys{keys: evidence.inputs.CommitKeys, trailerKeys: evidence.inputs.CommitTrailerKeys}
			}
			attributed, err := evidence.check.attributor.headAttribution(ctx, silentLog, q, facts, evidence.check.headRepo)
			if err != nil {
				return nil, fmt.Errorf("classify the response-only claims of %s#%d: %w", answer.head.Repo, answer.head.Number, err)
			}
			if attributed.commitMessagesCanDecide() && !commitsRead {
				attributed.refuseCommitRead()
			}
			if evidence.check.headRepo == "" {
				attributed.complete = true
			}
			row.Head.IssueKey, row.Head.AttributionSource = attributed.issueKey, attributed.source
			row.Head.AttributionComplete = attributed.complete
			if !attributed.complete {
				before, err := attributionBefore(ctx, q, answer.head.Repo, answer.head.Number)
				if err != nil {
					return nil, err
				}
				row.Head.IssueKey, row.Head.AttributionSource = before.issue, before.source
			}
			words := evidence.ownInputs(row.Head)
			if commitsRead {
				row.Head.CommitKeysHead, row.Head.CommitKeysBase = &row.Head.HeadSHA, &row.Head.BaseRef
				version := attributiontext.Version
				row.Head.CommitKeysVersion = &version
				row.Head.CommitKeys, row.Head.CommitTrailerKeys = words.Inputs.CommitKeys, words.Inputs.CommitTrailerKeys
			}
			row.Evidence = &itemWords{itemOwnInputs: words, CommitsRead: commitsRead, Whole: evidence.readWhole(answer.head.Repo)}
		}
		rows = append(rows, row)
	}
	return json.Marshal(rows)
}

const itemHeadRecordColumns = `repo text, number integer, head_sha text, base_ref text, state text, issue_key text,
    event_at timestamptz, checked_at timestamptz, head_ref text, merge_commit_sha text, merged_at timestamptz,
    attribution_rule integer, uncredited_rule integer, pull_request_id bigint,
    attribution_complete boolean, read_via text, attribution_source text, title text, url text,
    commit_keys_head text, commit_keys_base text, commit_keys_version integer, commit_keys text[], commit_trailer_keys text[]`

func itemAnswerRelations() string {
	version := strconv.Itoa(attributiontext.Version)
	compare := headComparisons{
		headColumn: "head_sha", stateColumn: "state", merged: "'merged'",
		otherPull:    anotherPullRequest("stored.pull_request_id", "excluded.pull_request_id"),
		creditedRule: "excluded.attribution_rule", uncreditedRule: "excluded.uncredited_rule",
		hasIssue: func(issue string) string { return "(" + issue + ") is not null" },
	}
	rules, guard, _ := headLaidRules("excluded.attribution_complete", "excluded.merge_commit_sha <> ''", "excluded.read_via is not null", "", "", "", "", compare)
	updates := make([]string, 0, len(rules)+6)
	for index, column := range strings.Split(headLaidColumns, ", ") {
		rule := rules[index]
		if column == "issue_key" || column == "attribution_complete" {
			rule = "case when step.stamp then stored." + column + " else " + rule + " end"
		}
		updates = append(updates, "'"+column+"', "+rule)
	}
	updates = append(updates,
		"'repo', laid.repo", "'number', laid.number",
		"'pull_request_id', case when excluded.pull_request_id > 0 then excluded.pull_request_id else stored.pull_request_id end",
		"'attribution_source', case when step.stamp then stored.attribution_source when excluded.attribution_complete then excluded.attribution_source when "+
			compare.otherPull+" then 'none' else stored.attribution_source end",
		"'title', case when step.stamp then stored.title else excluded.title end",
		"'url', case when step.stamp then stored.url else excluded.url end")
	return `item_requested as materialized (
    select distinct p.repo, p.number from item_listed p
), item_answer_steps as materialized (
    select a.value->'head' as head, nullif(a.value->'evidence', 'null'::jsonb) as evidence,
        (a.value->>'stamp')::boolean as stamp, a.place,
        row_number() over item as step, lead(a.place, 1, 0::bigint) over item as next_place
    from jsonb_array_elements($3::jsonb) with ordinality as a(value, place)
    window item as (partition by lower(a.value->'head'->>'repo'), (a.value->'head'->>'number')::integer order by a.place)
), item_laid (repo, number, next_place, found, held, evidence, followed) as (
    select coalesce(h.repo, a.head->>'repo'), (a.head->>'number')::integer, a.place, h.repo is not null,
        to_jsonb(h), null::jsonb, '[]'::jsonb
    from item_answer_steps a
    left join lateral (
        select stored.* from public.pull_request_heads stored
        where lower(stored.repo) = lower(a.head->>'repo') and stored.number = (a.head->>'number')::integer
        order by stored.repo limit 1
    ) h on true
    where a.step = 1
    union all
    select laid.repo, laid.number, step.next_place, true,
        case when not laid.found then step.head || jsonb_build_object('repo', laid.repo, 'attribution_rule', ` + compare.rule("excluded.issue_key") + `)
            when ` + guard + ` then laid.held || jsonb_build_object(` + strings.Join(updates, ", ") + `)
                || case when not step.stamp and (step.evidence->>'commits_read')::boolean
                    then jsonb_build_object('commit_keys_head', excluded.commit_keys_head, 'commit_keys_base', excluded.commit_keys_base,
                        'commit_keys_version', excluded.commit_keys_version,
                        'commit_keys', to_jsonb(coalesce(stored.commit_keys, '{}'::text[]) || coalesce(excluded.commit_keys, '{}'::text[])),
                        'commit_trailer_keys', to_jsonb(coalesce(stored.commit_trailer_keys, '{}'::text[]) || coalesce(excluded.commit_trailer_keys, '{}'::text[]))) else '{}'::jsonb end
            else laid.held end,
        case when (not laid.found or (` + guard + `)) and not step.stamp then step.evidence else laid.evidence end,
        case when (not laid.found or (` + guard + `)) and not step.stamp and excluded.attribution_complete
            then laid.followed || jsonb_build_array(excluded.issue_key) else laid.followed end
    from item_laid laid
    join item_answer_steps step on step.place = laid.next_place
    cross join lateral jsonb_to_record(laid.held) as stored(` + itemHeadRecordColumns + `)
    cross join lateral jsonb_to_record(step.head) as excluded(` + itemHeadRecordColumns + `)
    where laid.next_place <> 0
), item_final_answers as materialized (
    select * from item_laid where next_place = 0
), item_effective_heads as materialized (
    select h.* from public.pull_request_heads h join item_requested p on lower(h.repo) = p.repo and h.number = p.number
    where not exists (select from item_final_answers a where lower(a.repo) = lower(h.repo) and a.number = h.number)
    union all
    select h.* from item_final_answers a
    cross join lateral jsonb_populate_record(null::public.pull_request_heads, a.held) h
), item_effective_deliveries as materialized (
    select d.repo, d.number, d.title,
        case when jsonb_array_length(a.followed) > 0 then a.followed ->> -1 else d.issue_key end as issue_key,
        d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
        d.attribution_commit_keys, d.attribution_body_trailer_keys, d.attribution_commit_trailer_keys,
        d.attribution_title_only_keys, d.attribution_head_repo,
        d.attribution_inputs_stale or exists (
            select from jsonb_array_elements_text(a.followed) f(issue_key) where f.issue_key is distinct from d.issue_key
        ) as attribution_inputs_stale
    from public.delivery_pull_requests d join item_requested p on lower(d.repo) = p.repo and d.number = p.number
    left join item_final_answers a on a.repo = d.repo and a.number = d.number
), item_effective_saved as materialized (
    select i.repo, i.number, i.own_issue_keys, i.item_claims_gone_since,
        case when a.evidence is not null
            and (i.own_inputs->>'version')::integer = (a.evidence->>'version')::integer
            and i.own_inputs->>'head_sha' = a.evidence->>'head_sha'
            and i.own_inputs->>'base_ref' = a.evidence->>'base_ref'
            and i.own_inputs->>'head_ref' = a.evidence->>'head_ref'
            and i.own_inputs->>'title' = a.evidence->>'title'
            and (i.own_inputs->>'event_at')::timestamptz is not distinct from (a.evidence->>'event_at')::timestamptz
            and ((i.own_inputs->'inputs') - 'CommitKeys'::text - 'CommitTrailerKeys'::text) =
                ((a.evidence->'inputs') - 'CommitKeys'::text - 'CommitTrailerKeys'::text)
            then i.own_inputs
            when (a.evidence->>'commits_read')::boolean then null::jsonb else i.own_inputs end as own_inputs
    from public.pull_request_items i join item_requested p on i.repo = p.repo and i.number = p.number
    left join item_final_answers a on lower(a.repo) = i.repo and a.number = i.number
), item_answer_words as materialized (
    select a.repo, a.number, a.evidence->>'url' as url, input."TitleKeys" as title_keys,
        input."CitedIssues" as cited_issues, input."BranchKeys" as branch_keys, input."CommitKeys" as commit_keys,
        input."BodyTrailerKeys" as body_trailer_keys, input."CommitTrailerKeys" as commit_trailer_keys,
        input."TitleOnlyKeys" as title_only_keys, input."HeadRepo" as head_repo,
        coalesce((a.evidence->>'whole')::boolean, false) as complete
    from item_final_answers a
    cross join lateral jsonb_to_record(a.evidence->'inputs') as input(
        "TitleKeys" text[], "CitedIssues" text[], "BranchKeys" text[], "CommitKeys" text[],
        "BodyTrailerKeys" text[], "CommitTrailerKeys" text[], "TitleOnlyKeys" text[], "HeadRepo" text)
    where (a.evidence->>'version')::integer = ` + version + `
        and a.held->>'head_sha' = a.evidence->>'head_sha'
        and a.held->>'base_ref' = a.evidence->>'base_ref'
        and a.held->>'head_ref' = a.evidence->>'head_ref'
        and a.held->>'title' = a.evidence->>'title'
        and (a.held->>'event_at')::timestamptz is not distinct from (a.evidence->>'event_at')::timestamptz
)`
}

func itemAnswerClaimSources(repo, number string) itemClaimSources {
	return itemClaimSources{
		repo: repo, number: number, heads: "item_effective_heads", deliveries: "item_effective_deliveries",
		saved: "item_effective_saved", words: "item_answer_words",
	}
}

var (
	itemAnswerReadRelations = itemAnswerRelations()
	itemAnswerClaimQuery    = "(" + pullRequestItemClaimsQuery(itemAnswerClaimSources("p.repo", "p.number")) + ")"
)
