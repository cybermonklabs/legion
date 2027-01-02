package delivery

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

func answeredHeadsRelation(first int, keeps string) string {
	parameters := make([]string, len(answerArrays))
	arrayOf := make(map[string]answerArray, len(answerArrays))
	for index, array := range answerArrays {
		parameters[index] = fmt.Sprintf("$%d::%s[] as %s", first+index, array.kind, array.name)
		arrayOf[array.name] = array
	}
	columns := strings.Split(headLaidColumns, ", ")
	compare := headComparisons{
		headColumn: "head_code", stateColumn: "state_code", merged: strconv.Itoa(int(headStateCode("merged"))),
		otherPull: anotherPullRequest("stored.pull_request_id", "excluded.pull_request_id"),
		headRules: headRules{credited: "excluded.attribution_rule", uncredited: "excluded.uncredited_rule", hasIssue: func(place string) string {
			return "(select case step.issue when 0 then stored.stored_issue_key else " + arrayOf["issue_key"].at("step.issue") +
				" end from (select " + place + " as issue) step) is not null"
		}},
	}
	rules, guard, _ := headLaidRules("excluded.attribution_complete", "excluded.has_merge_commit", "excluded.has_read_via", "", "", "", "", compare)
	applies := "(" + guard + ")"
	lay := func(column, rule string) string {
		unstored := "excluded." + column
		if column == "attribution_rule" {
			unstored = compare.rule("excluded.issue_key")
		}
		return fmt.Sprintf("case when not stored.found then %s when %s then %s else stored.%s end",
			unstored, applies, rule, column)
	}
	started := make([]string, len(columns))
	excluded := make([]string, len(columns), len(columns)+7)
	laying := make([]string, len(columns))
	laid := make([]string, len(columns))
	var storedNames, stored, carried []string
	for index, column := range columns {
		laying[index] = lay(column, rules[index])
		if arrayOf[column].kind == "text" {
			started[index] = "0::bigint"
			excluded[index] = "stored.next_place as " + column
			laid[index] = fmt.Sprintf("case laid.%s when 0 then laid.stored_%s else %s end",
				column, column, arrayOf[column].at("laid."+column))
			storedNames = append(storedNames, "stored_"+column)
			stored = append(stored, "stored."+column)
			carried = append(carried, "stored.stored_"+column)
			continue
		}
		started[index] = "stored." + column
		excluded[index] = arrayOf[column].at("stored.next_place") + " as " + column
		laid[index] = "laid." + column
	}
	excluded = append(excluded,
		arrayOf["has_merge_commit"].at("stored.next_place")+" as has_merge_commit",
		arrayOf["head_code"].at("stored.next_place")+" as head_code",
		arrayOf["state_code"].at("stored.next_place")+" as state_code",
		arrayOf["has_read_via"].at("stored.next_place")+" as has_read_via",
		arrayOf["uncredited_rule"].at("stored.next_place")+" as uncredited_rule",
		arrayOf["pull_request_id"].at("stored.next_place")+" as pull_request_id",
		arrayOf["pull_repository_id"].at("stored.next_place")+" as pull_repository_id")
	startedCodes := "coalesce((select code.head_code from unnest(" + arrayOf["head_sha"].sql() + ", " +
		arrayOf["head_code"].sql() + ") as code (head_sha, head_code) where code.head_sha = stored.head_sha limit 1), 0), " +
		storedStateCode("stored.state")
	if rules[slices.Index(columns, "head_sha")] != "excluded.head_sha" || rules[slices.Index(columns, "state")] != "excluded.state" {
		panic("answeredHeadsRelation: a read's head or state rule is no longer the write's own value, so head_code and state_code no longer follow it")
	}
	// An answer lays pull_repository_id and pull_request_id as the write's upsert lays them
	// (upsertHeadNewIdentity, upsertHeadSameIdentity, upsertHeadPullID): an answer is no event, so it
	// replaces no head (upsertHeadReplaced). An answer without both ids clears both, unless the stored
	// row carries both and the answer's pull request id is the stored one.
	newIdentity := "excluded.pull_repository_id > 0 and excluded.pull_request_id > 0 and (excluded.state_code <> " +
		compare.merged + " or excluded.has_merge_commit)"
	sameIdentity := "stored.pull_repository_id > 0 and stored.pull_request_id > 0 and excluded.pull_request_id = stored.pull_request_id" +
		" and (excluded.pull_repository_id <= 0 or excluded.pull_repository_id = stored.pull_repository_id)"
	layIdentity := func(column string) string {
		newID := "case when " + newIdentity + " then excluded." + column + " end"
		return fmt.Sprintf("case when not stored.found then %[1]s when %[2]s then coalesce(%[1]s, case when %[3]s then stored.%[4]s end) "+
			"else stored.%[4]s end", newID, applies, sameIdentity, column)
	}
	layingCodes := lay("head_code", "excluded.head_code") + ", " + lay("state_code", "excluded.state_code") + ", " +
		layIdentity("pull_request_id") + ", " + layIdentity("pull_repository_id")
	unnest := func(names ...string) string {
		arrays := make([]string, len(names))
		for index, column := range names {
			arrays[index] = arrayOf[column].sql()
		}
		return `unnest(` + strings.Join(arrays, ", ") + `) with ordinality as answer (` +
			strings.Join(names, ", ") + `, place)`
	}
	kept, keptPulls := "true", ""
	if keeps != "" {
		kept = "(lower(answer.repo), answer.number) in (select pull.repo, pull.number from kept_pulls pull)"
		keptPulls = `kept_pulls as materialized (
		select distinct lower(answer.repo) as repo, answer.number from ` + unnest("repo", "number", "head_sha") + `
		where ` + keeps + `
	),
	`
	}
	return `answers as materialized (
		select ` + strings.Join(parameters, ", ") + `
	),
	answered_heads as (
		select answer.*,
			row_number() over pull as step,
			lead(answer.place, 1, 0::bigint) over pull as next_place
		from ` + unnest("repo", "number") + `
		window pull as (partition by lower(answer.repo), answer.number order by answer.place)
	),
	` + keptPulls + `answer_places as materialized (
		select array_agg(answer.next_place order by answer.place) as next_places from answered_heads answer
	),
	laid_heads (repo, number, next_place, found, head_code, state_code, pull_request_id, pull_repository_id, ` + headLaidColumns + `, ` + strings.Join(storedNames, ", ") + `, ` + headCIReadWholeColumns + `) as (
		select coalesce(stored.repo, answer.repo),
			answer.number, answer.place, stored.repo is not null, ` + startedCodes + `, stored.pull_request_id, stored.pull_repository_id,
			` + strings.Join(started, ", ") + `,
			` + strings.Join(stored, ", ") + `, stored.ci_read_whole_sha, coalesce(stored.ci_read_whole_asks, 0)
		from answered_heads answer
		left join lateral (
			select spelled.* from public.pull_request_heads spelled
			where lower(spelled.repo) = lower(answer.repo) and spelled.number = answer.number
			order by spelled.repo
			limit 1
		) stored on true
		where answer.step = 1 and ` + kept + `
		union all
		select stored.repo, stored.number, (select places.next_places from answer_places places)[stored.next_place],
			true, ` + layingCodes + `,
			` + strings.Join(laying, ",\n\t\t\t") + `,
			` + strings.Join(carried, ", ") + `, stored.ci_read_whole_sha, stored.ci_read_whole_asks
		from laid_heads stored
		cross join lateral (select ` + strings.Join(excluded, ", ") + `) excluded
		where stored.next_place <> 0
	),
	pull_request_heads (repo, number, ` + headLaidColumns + `, ` + headCIReadWholeColumns + `, pull_repository_id, pull_request_id) as not materialized (
		select repo, number, ` + headLaidColumns + `, ` + headCIReadWholeColumns + `, pull_repository_id, pull_request_id from (
			select repo, number, ` + headLaidColumns + `, ` + headCIReadWholeColumns + `, pull_repository_id, pull_request_id, false as laid from public.pull_request_heads
			union all
			select laid.repo, laid.number, ` + strings.Join(laid, ", ") + `, laid.ci_read_whole_sha, laid.ci_read_whole_asks, laid.pull_repository_id, laid.pull_request_id, true from laid_heads laid
			where laid.next_place = 0
		) heads
		where heads.laid or (heads.repo, heads.number) not in (
			select laid.repo, laid.number from laid_heads laid where laid.next_place = 0
			union all
			select answer.repo, answer.number from answered_heads answer where ` + kept + `)
	)`
}

// HeadAnswers is the pull request heads one read-only results read's read-throughs learned from
// GitHub and stored nowhere (ReadCommitPulls), as that request's reads of the results path take
// them: column by column, the parameters of answeredHeadsRelation, in the order the request read
// them, and the merges among them, each of whose merge commits is on its base branch by the yes a
// writer's store of it would have written (mergeLearnedOnBranch). The request's reader makes one
// and drops it with the request, so no answer reaches another request. Its zero value holds no
// answer, which is what a writer's read passes, and every read over it answers as a writer's read
// of the stored rows does.
type HeadAnswers struct {
	columns     answerColumns
	merges      []PullRequestHead
	runs        map[pullRequestKey]heldRun
	headCodes   map[string]int32
	itemAnswers []itemHeadAnswer
	itemPlaces  map[pullRequestKey]int
}

type pullRequestKey struct {
	repo   string
	number int
}

type heldRun struct {
	place, held int
}

type answerColumns struct {
	repo, headSHA, baseRef, state, headRef, mergeCommit, readVia []string
	number, creditedRule, uncreditedRule, headCode, stateCode    []int32
	pullRequestID, pullRepositoryID                              []int64
	issueKey                                                     []*string
	complete, hasMerge, hasReadVia                               []bool
	eventAt, checkedAt, mergedAt                                 moments
}

type answerArray struct {
	name, kind, present string
}

var answerArrays = [...]answerArray{
	{"repo", "text", ""}, {"number", "integer", ""}, {"head_sha", "text", ""}, {"base_ref", "text", ""},
	{"state", "text", ""}, {"issue_key", "text", ""}, {"attribution_complete", "boolean", ""},
	{"event_at", "timestamptz", "has_event_at"}, {"checked_at", "timestamptz", "has_checked_at"},
	{"has_event_at", "boolean", ""}, {"has_checked_at", "boolean", ""},
	{"head_ref", "text", ""}, {"merge_commit_sha", "text", ""},
	{"merged_at", "timestamptz", "has_merged_at"}, {"has_merged_at", "boolean", ""},
	{"attribution_rule", "integer", ""}, {"has_merge_commit", "boolean", ""},
	{"head_code", "integer", ""}, {"state_code", "integer", ""},
	{"read_via", "text", "has_read_via"}, {"has_read_via", "boolean", ""},
	{"uncredited_rule", "integer", ""}, {"pull_request_id", "bigint", ""}, {"pull_repository_id", "bigint", ""},
}

var headStates = [...]string{"open", "closed", "merged"}

func headStateCode(state string) int32 {
	return int32(slices.Index(headStates[:], state) + 1)
}

func storedStateCode(column string) string {
	code := "case " + column
	for index, state := range headStates {
		code += fmt.Sprintf(" when '%s' then %d", state, index+1)
	}
	return code + " else 0 end"
}

func (a answerArray) sql() string {
	return "(select answers." + a.name + " from answers)"
}

func (a answerArray) at(place string) string {
	element := a.sql() + "[" + place + "]"
	if a.present == "" {
		return element
	}
	return "case when " + answerArray{name: a.present}.sql() + "[" + place + "] then " + element + " end"
}

// Add lays pulls, the answer of one read-through of the request, after the answers the request
// read before it: each head GitHub named, in the order it named them, as the row StoreCommitPulls
// would write. A read that failed part-way is passed the part it attributed, which a writer's read
// stores all the same (ReadThroughCommitPulls).
//
// A head equal in every column but checked_at to the last answer held for its pull request
// (answerColumns.equalsButCheckedAt) repeats it. A writer's read stores the first answer of such a
// run alone (StoredCommitPulls). Upserts of all of it would leave the row's
// read time as the run's last answer leaves it, and its rule as the run's own
// (PullRequestHead.attributionRules) where any answer of the run carried a read time
// (headLaidRules). The event-time guard and the refusal of
// an un-merge let each answer through, or refuse each, as they let the first; the first may meet a
// row of its own second that it disagrees with, which leaves the row unread (headReadConflict);
// every answer after it meets the first's own facts, so it disagrees with nothing, and its read
// time is its own. So the run is held as at most three answers: the first; then one answer whose
// read time each later repeat replaces, so it carries the last repeat's; and a third only where
// that second answer carries a read time and a repeat carries none, so the read time that raised
// the rule is not lost, after which each repeat replaces the third's. A run of equal answers,
// which every result commit behind one pull request's head makes, is so laid on as at most three,
// and the cost of laying a request's answers grows with its distinct answers alone (plan D33). The
// merge of each head is kept all the same, as a writer's store of it writes its branch answer.
// Each answer carries the code of its head, one code for each head the request's answers name, and
// of its state (headStateCode), which answeredHeadsRelation compares where a step carries the head
// and the state by place.
func (a *HeadAnswers) Add(pulls CommitPulls) {
	c := &a.columns
	for _, head := range pulls.Heads {
		if head.State != "merged" {
			head.MergeCommitSHA, head.MergedAt = "", nil
		}
		a.addItemAnswer(head, pulls.stamped)
		if head.seedsBranch() && !pulls.stamped {
			a.merges = append(a.merges, head)
		}
		pull := pullRequestKey{repo: strings.ToLower(head.Repo), number: head.Number}
		run, known := a.runs[pull]
		held := 1
		if known && c.equalsButCheckedAt(run.place, head) {
			appends := run.held == 1 || (run.held == 2 && c.checkedAt.present[run.place] && head.CheckedAt == nil)
			if !appends {
				c.checkedAt.set(run.place, head.CheckedAt)
				continue
			}
			held = run.held + 1
		}
		if a.runs == nil {
			a.runs, a.headCodes = map[pullRequestKey]heldRun{}, map[string]int32{}
		}
		a.runs[pull] = heldRun{place: len(c.repo), held: held}
		headCode, coded := a.headCodes[head.HeadSHA]
		if !coded {
			headCode = int32(len(a.headCodes) + 1)
			a.headCodes[head.HeadSHA] = headCode
		}
		c.repo = append(c.repo, head.Repo)
		c.number = append(c.number, int32(head.Number))
		c.headSHA = append(c.headSHA, head.HeadSHA)
		c.baseRef = append(c.baseRef, head.BaseRef)
		c.state = append(c.state, head.State)
		c.issueKey = append(c.issueKey, head.IssueKey)
		c.complete = append(c.complete, head.AttributionComplete)
		c.eventAt.add(head.EventAt)
		c.checkedAt.add(head.CheckedAt)
		c.headRef = append(c.headRef, head.HeadRef)
		c.mergeCommit = append(c.mergeCommit, head.MergeCommitSHA)
		c.mergedAt.add(head.MergedAt)
		credited, uncredited := head.attributionRules()
		c.creditedRule, c.uncreditedRule = append(c.creditedRule, int32(credited)), append(c.uncreditedRule, int32(uncredited))
		c.pullRequestID, c.pullRepositoryID = append(c.pullRequestID, head.PullRequestID), append(c.pullRepositoryID, head.PullRepositoryID)
		c.hasMerge = append(c.hasMerge, head.MergeCommitSHA != "")
		c.headCode = append(c.headCode, headCode)
		c.stateCode = append(c.stateCode, headStateCode(head.State))
		c.readVia = append(c.readVia, head.ReadVia)
		c.hasReadVia = append(c.hasReadVia, head.ReadVia != "")
	}
}

func (c *answerColumns) equalsButCheckedAt(place int, head PullRequestHead) bool {
	credited, uncredited := head.attributionRules()
	return c.repo[place] == head.Repo && c.headSHA[place] == head.HeadSHA && c.baseRef[place] == head.BaseRef &&
		c.state[place] == head.State && c.headRef[place] == head.HeadRef && c.mergeCommit[place] == head.MergeCommitSHA &&
		sameText(c.issueKey[place], head.IssueKey) && c.complete[place] == head.AttributionComplete &&
		c.creditedRule[place] == int32(credited) && c.uncreditedRule[place] == int32(uncredited) &&
		c.pullRequestID[place] == head.PullRequestID && c.pullRepositoryID[place] == head.PullRepositoryID &&
		sameMoment(c.mergedAt.at(place), head.MergedAt) &&
		sameMoment(c.eventAt.at(place), head.EventAt) && c.readVia[place] == head.ReadVia
}

func sameText(left, right *string) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func sameMoment(left, right *time.Time) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return left.Equal(*right)
}

type moments struct {
	times   []time.Time
	present []bool
}

func (m *moments) add(moment *time.Time) {
	var held time.Time
	if moment != nil {
		held = *moment
	}
	m.times, m.present = append(m.times, held), append(m.present, moment != nil)
}

func (m *moments) set(place int, moment *time.Time) {
	m.times[place], m.present[place] = time.Time{}, moment != nil
	if moment != nil {
		m.times[place] = *moment
	}
}

func (m *moments) at(place int) *time.Time {
	if !m.present[place] {
		return nil
	}
	return &m.times[place]
}

func (a HeadAnswers) empty() bool {
	return len(a.columns.repo) == 0
}

func (a HeadAnswers) args() []any {
	c := a.columns
	return []any{
		c.repo, c.number, c.headSHA, c.baseRef, c.state, c.issueKey, c.complete, c.eventAt.times, c.checkedAt.times,
		c.eventAt.present, c.checkedAt.present,
		c.headRef, c.mergeCommit, c.mergedAt.times, c.mergedAt.present, c.creditedRule, c.hasMerge,
		c.headCode, c.stateCode, c.readVia, c.hasReadVia, c.uncreditedRule, c.pullRequestID, c.pullRepositoryID,
	}
}

func mergeLearnedOnBranch(answers HeadAnswers, repoFull, branch, sha string) bool {
	for _, head := range answers.merges {
		if strings.EqualFold(head.Repo, repoFull) && head.BaseRef == branch && head.MergeCommitSHA == sha {
			return true
		}
	}
	return false
}
