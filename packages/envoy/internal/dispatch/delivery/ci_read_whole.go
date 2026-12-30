package delivery

import (
	"context"
	"fmt"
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

type ScopedCIReadState struct {
	Repo      string `json:"repo"`
	WebhookAt int64  `json:"webhook_at"`
	Done      bool   `json:"done"`
}

const CurrentScopedCIRead = `(h.ci_read_whole_sha is null
	and h.ci_read_whole_scoped->>'sha' = h.head_sha
	and h.ci_read_whole_scoped->>'asks' = h.ci_read_whole_asks::text)`

const PendingScopedCIRead = `(` + CurrentScopedCIRead + `
	and h.ci_read_whole_scoped->>'done' is distinct from 'true')`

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

// ScopedCIReadRepo is the repository a pending scoped whole read of h names, in the spelling main
// read it under: the row's own repo, its read_via, or its CI repair's fork as the read-through
// spelled it, where the lowercased key names one of them; else its head_repo; else the key.
const ScopedCIReadRepo = `(case
	when lower(h.ci_read_whole_scoped->>'repo') = lower(h.repo) then h.repo
	when lower(h.ci_read_whole_scoped->>'repo') = lower(h.read_via) then h.read_via
	when ` + matchedCIForkRepair + ` and lower(h.ci_read_whole_scoped->>'repo') = lower(h.ci_fork_repair->>'repo')
		then ` + ciForkSpelling + `
	when lower(h.ci_read_whole_scoped->>'repo') = lower(h.head_repo) then h.head_repo
	else h.ci_read_whole_scoped->>'repo' end)`

const storedCIForkRepair = `
	update pull_request_heads h
	set ci_fork_repair = jsonb_build_object(
		'repo', lower($3::text), 'spelling', $3::text, 'sha', $4::text, 'pull_id', $5::bigint,
		'only_fork', $6::boolean or coalesce(h.ci_fork_repair->>'pull_id' = $5::bigint::text
			and h.ci_fork_repair->>'only_fork' = 'true', false))
	where h.repo = $1 and h.number = $2 and h.head_sha = $4 and h.pull_request_id = $5
		and lower(h.head_repo) = lower($3)`

const automaticCIRepairScope = `(
	(lower(asked.record_repo) = lower(coalesce(h.read_via, h.repo))
		and (h.read_via is not null or ` + onlyCIForkRepair + ` is not true))
	or (` + matchedCIForkRepair + ` and lower(h.ci_fork_repair->>'repo') = lower(asked.record_repo))
)`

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
			where h.state = 'open' and h.ci_read_whole_sha is distinct from h.head_sha
			order by h.repo, h.number for no key update of h
		), v as (
			select h.repo, h.number, picked.sha, picked.record_repo, picked.webhook_at
			from locked h
			cross join lateral (
				select asked.sha, asked.record_repo, asked.webhook_at
				from requests asked
				where asked.repo = lower(h.repo) and asked.number = h.number and asked.sha = h.head_sha
				  and asked.record_repo in (lower(h.repo), lower(pull_request_head_repository(h.repo, h.head_repo, h.read_via)))
				  and `+automaticCIRepairScope+`
				  and (not coalesce(`+CurrentScopedCIRead+`, false) or (
				      h.ci_read_whole_scoped->>'done' = 'true'
				      and asked.webhook_at > (h.ci_read_whole_scoped->>'webhook_at')::bigint))
				order by asked.record_repo <> lower(h.repo), asked.webhook_at desc, asked.record_repo
				limit 1
			) picked
		)
		update pull_request_heads h set ci_read_whole_sha = null, ci_read_whole_asks = h.ci_read_whole_asks + 1,
		    ci_read_whole_scoped = jsonb_build_object(
		        'sha', v.sha, 'repo', lower(v.record_repo), 'asks', h.ci_read_whole_asks + 1,
		        'webhook_at', greatest(v.webhook_at, ceil(extract(epoch from clock_timestamp()) * 1000)::bigint))
		from v where h.repo = v.repo and h.number = v.number`, repos, numbers, shas, records, webhooks); err != nil {
		return fmt.Errorf("ask a scoped whole CI read of %s#%d at %s and %d more: %w", reads[0].Repo, reads[0].Number, reads[0].SHA, len(reads)-1, err)
	}
	return nil
}

func AnswerScopedCIWholeRead(ctx context.Context, q dbWriter, repo string, number int, sha, recordRepo string, asks int64) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_scoped = h.ci_read_whole_scoped || '{"done":true}'::jsonb
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and h.head_sha = $3
		  and h.ci_read_whole_scoped->>'repo' = lower($4)
		  and h.ci_read_whole_asks = $5 and `+PendingScopedCIRead, repo, number, sha, recordRepo, asks); err != nil {
		return fmt.Errorf("answer the whole CI read of %s#%d at %s in %s: %w", repo, number, sha, recordRepo, err)
	}
	return nil
}
