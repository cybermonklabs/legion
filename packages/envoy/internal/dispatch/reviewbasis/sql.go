package reviewbasis

const ParentOwner = "parent_owner"

// RecordedParentApprovalSQL is a parent architect's approval, as the parent approval route records
// it or as Dispatch carries it over an edit of how the child's work runs alone (docs.executionCarryCases).
const RecordedParentApprovalSQL = `(kind = '` + ParentOwner + `' and actor->>'kind' = 'session' and actor->>'id' <> ''
	and actor->>'proven' = 'true' and state = 'approved' and parent_issue_key is not null)`

const CurrentParentSQL = `parent_issue_key = (select i.parent_key from artifacts a join issues i on i.key = a.issue_key
	where a.id = artifact_reviews.artifact_id)`

// CurrentReviewAuthoritySQL excludes historical parent approvals once the parent changes, and every
// review that no longer stands (ReviewStandsSQL).
const CurrentReviewAuthoritySQL = `((kind <> '` + ParentOwner + `' or (` + RecordedParentApprovalSQL + ` and ` + CurrentParentSQL + `)) and ` +
	ReviewStandsSQL + `)`

const ReviewOrder = `event_seq desc nulls last, created_at desc, artifact_reviews.id desc`

// ReviewStandsSQL holds of the review that the alias artifact_reviews names unless the person who gave
// it took back the answer it came from: the answer to an approval request that wrote it, or, for a
// review Dispatch carried forward (carries_version), the answer that wrote the approval it carries.
// An answer and the reviews it writes share one transaction (asking.Asks.Answer, AnswerRequest and
// the carry of writeCarriedReview), so the answer's at, which the take-back's ask.opened event names in
// withdrawn_answer, is its review's created_at. A carry names the version of the approval it carries
// and keeps its kind and its approver, and the approval it carries is that approver's newest approval
// of that version that carries none, among the reviews written before it. Only a carry reads a second
// review. At a cut, the events shadow holds only the take-backs made by then.
const ReviewStandsSQL = `(not exists (` + reviewAnswerWithdrawn + `)
	and (artifact_reviews.carries_version is null or not exists (` + carriedAnswerWithdrawn + `)))`

// ReviewStandsThroughSQL is ReviewStandsSQL for a read through the owner event sequence sequence: a
// take-back whose event comes after it leaves the review standing. The review and the approval
// request it answered share their owner, the document's issue or the document, so the two sequences
// order on one line.
func ReviewStandsThroughSQL(sequence string) string {
	through := ` and withdrawal.seq <= ` + sequence
	return `(not exists (` + reviewAnswerWithdrawn + through + `)
	and (artifact_reviews.carries_version is null or not exists (` + carriedAnswerWithdrawn + through + `)))`
}

const reviewAnswerWithdrawn = `select ` + reviewAnswerWithdrawalRows

const carriedAnswerWithdrawn = `select ` + carriedAnswerWithdrawalRows

// ReviewWithdrawnAtSQL is the time the given review or its original approval was taken back.
const ReviewWithdrawnAtSQL = `coalesce(
	(select min(withdrawal.created_at) ` + reviewAnswerWithdrawalRows + `),
	case when artifact_reviews.carries_version is not null then
		(select min(withdrawal.created_at) ` + carriedAnswerWithdrawalRows + `)
	end
)`

// The take-back's events are found by the ask's event keys (dispatch_ask_event_keys), listed in the FROM clause. A
// condition on the event's payload applies a function that is not leakproof to a value of the outer query; with the key
// list in the WHERE clause, Postgres turns ReviewStandsSQL's not exists into an anti join whose condition it treats as
// not leakproof. Under row security both plans lose the events index. With the keys in the FROM clause the subquery
// stays apart, and its join on id keeps the index.
const reviewAnswerWithdrawalRows = `from unnest(array(select id from public.dispatch_ask_event_keys(array[artifact_reviews.ask_id::text]))) as withdrawal_key(id)
		join events withdrawal on withdrawal.id = withdrawal_key.id
		where withdrawal.type = 'ask.opened'
			and (withdrawal.payload->'withdrawn_answer'->>'at')::timestamptz = artifact_reviews.created_at`

const carriedAnswerWithdrawalRows = `from (
			select carried.ask_id, carried.created_at from artifact_reviews carried
			where carried.artifact_id = artifact_reviews.artifact_id and carried.version = artifact_reviews.carries_version
				and carried.carries_version is null and carried.kind = artifact_reviews.kind and carried.state = 'approved'
				and carried.actor->>'kind' = artifact_reviews.actor->>'kind' and carried.actor->>'id' = artifact_reviews.actor->>'id'
				and carried.id <> artifact_reviews.id
				and (case when artifact_reviews.event_seq is null
					then carried.event_seq is null and carried.created_at <= artifact_reviews.created_at
					else carried.event_seq is null or carried.event_seq < artifact_reviews.event_seq end)
			order by carried.event_seq desc nulls last, carried.created_at desc, carried.id desc
			limit 1
		) origin
		cross join lateral unnest(array(select id from public.dispatch_ask_event_keys(array[origin.ask_id::text]))) as withdrawal_key(id)
		join events withdrawal on withdrawal.id = withdrawal_key.id
			and withdrawal.type = 'ask.opened'
			and (withdrawal.payload->'withdrawn_answer'->>'at')::timestamptz = origin.created_at`
