package delivery

import (
	"context"
	"fmt"
	"strings"
)

// CIWholeRead is one whole-read request: pull request Number of Repo, named in any case, at the
// commit SHA. ListingRepo, when set, is the repository whose live listing authorized the request.
type CIWholeRead struct {
	Repo        string
	Number      int
	SHA         string
	ListingRepo string
}

// RequestCIWholeReads asks the CI reconcile for a whole read of each of reads in one statement,
// whatever their count, so a caller that asks for several heads adds one statement: it sets each
// request to its commit where the row is open and holds that commit as its head, and
// writes nothing elsewhere. Every request raises the row's count of them
// (pull_request_heads.ci_read_whole_asks), also where the row names that commit already, so the end
// of a read that began before the request does not clear it (ClearCIWholeRead). The statement locks
// the rows in one order, so two calls that name the same rows cannot deadlock. With no reads it
// sends nothing.
func RequestCIWholeReads(ctx context.Context, q dbWriter, reads []CIWholeRead) error {
	if len(reads) == 0 {
		return nil
	}
	repos, shas, listings := make([]string, len(reads)), make([]string, len(reads)), make([]string, len(reads))
	numbers := make([]int64, len(reads))
	for i, read := range reads {
		repos[i], numbers[i], shas[i], listings[i] = read.Repo, int64(read.Number), read.SHA, read.ListingRepo
	}
	if _, err := q.Exec(ctx, `
		with v as (
			select h.repo, h.number, asked.sha
			from unnest($1::text[], $2::bigint[], $3::text[], $4::text[]) as asked(repo, number, sha, listing)
			join pull_request_heads h on lower(h.repo) = lower(asked.repo) and h.number = asked.number
			where h.state = 'open' and h.head_sha = asked.sha
				and (asked.listing = '' or lower(asked.listing) = lower(`+ciOrdinaryHeadRepository+`))
			order by h.repo, h.number for no key update of h
		)
		update pull_request_heads h set ci_read_whole_sha = v.sha, ci_read_whole_asks = h.ci_read_whole_asks + 1
		from v where h.repo = v.repo and h.number = v.number`, repos, numbers, shas, listings); err != nil {
		return fmt.Errorf("ask a whole CI read of %s#%d at %s and %d more: %w", reads[0].Repo, reads[0].Number, reads[0].SHA, len(reads)-1, err)
	}
	return nil
}

// ClearCIWholeRead clears the whole-read request of pull request number of repo, named in any
// case, where the request names sha and the row counts asks requests, the count that
// the caller read before the read that answers the request began. It writes nothing elsewhere: a
// request that a later head's settle set, or one made since for the same commit, stays for the
// reconcile.
func ClearCIWholeRead(ctx context.Context, q dbWriter, repo string, number int, sha string, asks int64) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_sha = null
		where lower(h.repo) = lower($1) and h.number = $2 and h.ci_read_whole_sha = $3 and h.ci_read_whole_asks = $4`, repo, number, sha, asks); err != nil {
		return fmt.Errorf("clear the whole CI read of %s#%d at %s: %w", repo, number, sha, err)
	}
	return nil
}

type ScopedCIWholeRead struct {
	CIWholeRead
	RecordRepo string
	WebhookAt  int64
}

// ScopedCIReadState is one repository's scoped whole read of a row: the repository (lowercased),
// the request's own count (Asks), the webhook watermark it covers, and whether it is answered.
type ScopedCIReadState struct {
	Repo      string `json:"-"`
	Asks      int64  `json:"asks"`
	WebhookAt int64  `json:"webhook_at"`
	Done      bool   `json:"done"`
}

// ScopedCIReads is a row's scoped whole reads at its head, keyed by lowercased repository. A row
// holds one per repository, beside its own whole read (ci_read_whole_sha), as main held one whole
// read on each of the rows this row stands for: the fork-keyed row and the parent-keyed row.
type ScopedCIReads map[string]ScopedCIReadState

// Of is the scoped read of repo, with Repo set; the zero state where the row holds none, or where
// s is nil.
func (s *ScopedCIReads) Of(repo string) ScopedCIReadState {
	if s == nil {
		return ScopedCIReadState{}
	}
	key := strings.ToLower(repo)
	state, held := (*s)[key]
	if !held {
		return ScopedCIReadState{}
	}
	state.Repo = key
	return state
}

// ScopedCIReadEntries are the entries of h's scoped reads (ci_read_whole_scoped, a jsonb object
// keyed by lowercased repository) as rows e(key, value); none where the column holds no object.
const ScopedCIReadEntries = `jsonb_each(case when jsonb_typeof(h.ci_read_whole_scoped) = 'object'
	then h.ci_read_whole_scoped else '{}'::jsonb end) e`

const currentScopedCIEntry = `(e.value->>'sha' = h.head_sha)`

// PendingScopedCIEntry holds for an entry e of ScopedCIReadEntries that is unanswered at h's head.
const PendingScopedCIEntry = `(` + currentScopedCIEntry + ` and e.value->>'done' is distinct from 'true')`

// ScopedCIReadAsks is the request count of an entry e of ScopedCIReadEntries, 0 where it holds none.
const ScopedCIReadAsks = `coalesce((e.value->>'asks')::bigint, 0)`

// CurrentScopedCIReads is h's scoped reads at its head as a jsonb object keyed by repository, null
// where it holds none.
const CurrentScopedCIReads = `(select jsonb_object_agg(e.key, e.value) from ` + ScopedCIReadEntries + ` where ` + currentScopedCIEntry + `)`

// ScopedCIReadsWhere selects, for each entry e(key, value) of h's scoped reads for which where
// holds, in key order, what: an expression over the entry, aggregated to an array of elem (empty
// where none). Calls with the same where list the same entries in the same order.
func ScopedCIReadsWhere(what, elem, where string) string {
	return `coalesce((select array_agg(` + what + ` order by e.key) from ` + ScopedCIReadEntries + ` where ` + where + `), '{}'::` + elem + `[])`
}

const matchedCIForkRepair = `(h.ci_fork_repair->>'sha' = h.head_sha
	and h.ci_fork_repair->>'pull_id' = h.pull_request_id::text)`

const onlyCIForkRepair = `(` + matchedCIForkRepair + ` and h.ci_fork_repair->>'only_fork' = 'true')`

// CIOrdinaryRecordRepo selects the fork for a row known only from a fork's commit read-through.
// An independent parent webhook restores the parent as the ordinary CI record repository.
// ci_fork_repair keys the fork lowercased ('repo'), as ci_read_whole_scoped keys a scoped read's
// repository, and keeps the fork as the read-through spelled it ('spelling'), the key main kept
// this row under (readThroughRowKey's repoFull). GitHub and the CI record take the fork in that
// spelling (ciForkSpelling), as a scoped read of the fork does (ScopedCIReadRepo), so the row costs
// the installation lookups and record keys main's fork-keyed row cost.
const CIOrdinaryRecordRepo = `(case when h.read_via is null and ` + onlyCIForkRepair + `
	then ` + ciForkSpelling + ` else h.repo end)`

const ciForkSpelling = `coalesce(nullif(h.ci_fork_repair->>'spelling', ''), h.ci_fork_repair->>'repo')`

// ScopedCIReadRepo is the repository a scoped whole read of h keyed key names, in the spelling main
// read it under: the row's own repo, its read_via, or its CI repair's fork as the read-through
// spelled it, where the lowercased key names one of them; else its head_repo; else the key.
func ScopedCIReadRepo(key string) string {
	key = `lower(` + key + `)`
	return `(case
	when ` + key + ` = lower(h.repo) then h.repo
	when ` + key + ` = lower(h.read_via) then h.read_via
	when ` + matchedCIForkRepair + ` and ` + key + ` = lower(h.ci_fork_repair->>'repo') then ` + ciForkSpelling + `
	when ` + key + ` = lower(h.head_repo) then h.head_repo
	else ` + key + ` end)`
}

const storedCIForkRepair = `
	update pull_request_heads h
	set ci_fork_repair = jsonb_build_object(
		'repo', lower($3::text), 'spelling', $3::text, 'sha', $4::text, 'pull_id', $5::bigint,
		'only_fork', $6::boolean or coalesce(h.ci_fork_repair->>'pull_id' = $5::bigint::text
			and h.ci_fork_repair->>'only_fork' = 'true', false))
	where h.repo = $1 and h.number = $2 and h.head_sha = $4 and h.pull_request_id = $5
		and lower(h.head_repo) = lower($3)`

// A row's CI repair covers a scoped whole read of the row's read_via, else of its own repository
// unless its CI repair names the fork alone; and of the fork its matched CI repair names.
const (
	ciRepairScopeHead = `lower(coalesce(h.read_via, h.repo))`
	ciRepairScopeOwn  = `(h.read_via is not null or ` + onlyCIForkRepair + ` is not true)`
	ciRepairScopeFork = `lower(h.ci_fork_repair->>'repo')`
)

const automaticCIRepairScope = `(
	(lower(asked.record_repo) = ` + ciRepairScopeHead + ` and ` + ciRepairScopeOwn + `)
	or (` + matchedCIForkRepair + ` and ` + ciRepairScopeFork + ` = lower(asked.record_repo))
)`

// ScopedCIEntryInScope holds for an entry e of ScopedCIReadEntries that h's CI repair still covers:
// an entry asked through read_via ('via') while read_via still names its repository, else one
// RequestScopedCIWholeReads would ask now (automaticCIRepairScope). Main kept one row for a pull
// request read through read_via, and its whole read listed the row's own repository once read_via
// cleared, so an entry asked through read_via is not read after that, whatever the CI repair names.
const ScopedCIEntryInScope = `coalesce(case when (e.value->>'via')::boolean then e.key = lower(h.read_via)
	else (e.key = ` + ciRepairScopeHead + ` and ` + ciRepairScopeOwn + `)
		or (` + matchedCIForkRepair + ` and e.key = ` + ciRepairScopeFork + `) end, false)`

// RequestScopedCIWholeReads asks the CI reconcile for a whole read of each of reads in the
// repository its record is kept under (RecordRepo), one statement for all of them. A row holds one
// scoped read per repository, beside its own whole read, so a request for one repository neither
// waits for nor replaces another's: the reconcile reads each in the same pass, as main read each of
// the rows this row stands for. Where a row is asked for one repository more than once, the request
// with the newest webhook wins. A repository whose read stands unanswered at the head, or was
// answered for a webhook no older than the request's, is asked nothing. Each request raises that
// repository's own count (asks), so an answer to an older request does not mark a newer one done
// (AnswerScopedCIWholeRead). Entries of an earlier head are dropped.
func RequestScopedCIWholeReads(ctx context.Context, q dbWriter, reads []ScopedCIWholeRead) error {
	if len(reads) == 0 {
		return nil
	}
	repos, records, shas := make([]string, len(reads)), make([]string, len(reads)), make([]string, len(reads))
	numbers, webhooks := make([]int64, len(reads)), make([]int64, len(reads))
	for i, read := range reads {
		repos[i], records[i], shas[i], numbers[i], webhooks[i] = read.Repo, read.RecordRepo, read.SHA, int64(read.Number), read.WebhookAt
	}
	if _, err := q.Exec(ctx, `
		with requests as materialized (
			select lower(repo) as repo, number, sha, lower(record_repo) as record_repo, webhook_at
			from unnest($1::text[], $2::bigint[], $3::text[], $4::text[], $5::bigint[]) as asked(repo, number, sha, record_repo, webhook_at)
		), locked as materialized (
			select h.* from (select distinct repo, number from requests) keys
			join pull_request_heads h on lower(h.repo) = keys.repo and h.number = keys.number
			where h.state = 'open'
			order by h.repo, h.number for no key update of h
		), v as (
			select distinct on (h.repo, h.number, asked.record_repo)
				h.repo, h.number, asked.sha, asked.record_repo, asked.webhook_at,
				coalesce(asked.record_repo = lower(h.read_via), false) as via,
				case when h.ci_read_whole_scoped->asked.record_repo->>'sha' = h.head_sha
					then coalesce((h.ci_read_whole_scoped->asked.record_repo->>'asks')::bigint, 0) else 0 end as asks
			from locked h
			join requests asked on asked.repo = lower(h.repo) and asked.number = h.number and asked.sha = h.head_sha
			where asked.record_repo in (lower(h.repo), lower(pull_request_head_repository(h.repo, h.head_repo, h.read_via)))
			  and `+automaticCIRepairScope+`
			  and (h.ci_read_whole_scoped->asked.record_repo->>'sha' is distinct from h.head_sha or (
			      h.ci_read_whole_scoped->asked.record_repo->>'done' = 'true'
			      and asked.webhook_at > (h.ci_read_whole_scoped->asked.record_repo->>'webhook_at')::bigint))
			order by h.repo, h.number, asked.record_repo, asked.webhook_at desc
		), wanted as (
			select v.repo, v.number, jsonb_object_agg(v.record_repo, jsonb_build_object(
				'sha', v.sha, 'asks', v.asks + 1, 'via', v.via,
				'webhook_at', greatest(v.webhook_at, ceil(extract(epoch from clock_timestamp()) * 1000)::bigint))) as entries
			from v group by v.repo, v.number
		)
		update pull_request_heads h set ci_read_whole_scoped = coalesce((
			    select jsonb_object_agg(e.key, e.value) from `+ScopedCIReadEntries+` where `+currentScopedCIEntry+`
			), '{}'::jsonb) || wanted.entries
		from wanted where h.repo = wanted.repo and h.number = wanted.number`, repos, numbers, shas, records, webhooks); err != nil {
		return fmt.Errorf("ask a scoped whole CI read of %s#%d at %s and %d more: %w", reads[0].Repo, reads[0].Number, reads[0].SHA, len(reads)-1, err)
	}
	return nil
}

// AnswerScopedCIWholeRead marks done the scoped whole read of recordRepo on pull request number of
// repo at sha, where that read still stands unanswered and counts asks requests, the count the
// caller read before the read that answers it began.
func AnswerScopedCIWholeRead(ctx context.Context, q dbWriter, repo string, number int, sha, recordRepo string, asks int64) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_scoped = jsonb_set(h.ci_read_whole_scoped, array[lower($4::text)],
			(h.ci_read_whole_scoped->lower($4::text)) || '{"done":true}'::jsonb)
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and h.head_sha = $3
		  and h.ci_read_whole_scoped->lower($4::text)->>'sha' = h.head_sha
		  and coalesce((h.ci_read_whole_scoped->lower($4::text)->>'asks')::bigint, 0) = $5
		  and h.ci_read_whole_scoped->lower($4::text)->>'done' is distinct from 'true'`, repo, number, sha, recordRepo, asks); err != nil {
		return fmt.Errorf("answer the whole CI read of %s#%d at %s in %s: %w", repo, number, sha, recordRepo, err)
	}
	return nil
}
