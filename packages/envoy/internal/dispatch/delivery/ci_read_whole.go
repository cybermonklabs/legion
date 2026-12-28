package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"
)

// CIWholeRead is one whole-read request: pull request Number of Repo, named in any case, at the
// commit SHA.
type CIWholeRead struct {
	Repo   string
	Number int
	SHA    string
}

// RequestCIWholeReads asks the CI reconcile for a whole read of each of reads in one statement,
// whatever their count, so a caller that asks for several heads adds one statement: it sets each
// request to its commit where the winning row is open and holds that commit as its head, and
// writes nothing elsewhere, nor where the request names that commit already. With no reads it
// sends nothing.
func RequestCIWholeReads(ctx context.Context, q dbWriter, reads []CIWholeRead) error {
	if len(reads) == 0 {
		return nil
	}
	repos, numbers, shas := make([]string, len(reads)), make([]int64, len(reads)), make([]string, len(reads))
	for i, read := range reads {
		repos[i], numbers[i], shas[i] = read.Repo, int64(read.Number), read.SHA
	}
	if _, err := q.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_sha = v.sha
		from unnest($1::text[], $2::bigint[], $3::text[]) as v(repo, number, sha)
		where lower(h.repo) = lower(v.repo) and h.number = v.number and h.state = 'open' and h.head_sha = v.sha
		  and h.ci_read_whole_sha is distinct from v.sha
		  and `+HeadWinsItsSpellings, repos, numbers, shas); err != nil {
		return fmt.Errorf("ask a whole CI read of %s#%d at %s and %d more: %w", reads[0].Repo, reads[0].Number, reads[0].SHA, len(reads)-1, err)
	}
	return nil
}

// OweCIWholeRead records that a part of what a read of read's commit wrote did not land, on the
// winning row of the open pull request that holds the commit as its head, stored under read.Repo or
// read through it (read_via). It asks a whole read, takes the row's read stamp away, leaves the
// deadline of the head's CI record passed for good ('-infinity') and raises the head's version. So
// the CI reconcile's next read of the head is whole even where its record carries it, and only a
// read that began after this moves the row: no settle clears the request (ClearCIWholeRead), and a
// read that found an earlier version neither stamps the head nor ends the request. A give-up of the
// head goes too, since the read it comes from was answered; a row read through another repository
// keeps its own.
func OweCIWholeRead(ctx context.Context, q dbWriter, read CIWholeRead) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h
		set ci_read_whole_sha = $3, ci_read_sha = null, ci_read_version = null, ci_record_expires_at = '-infinity',
		    ci_head_version = coalesce(h.ci_head_version, 0) + 1,
		    ci_gave_up_sha = case when lower(h.read_via) <> lower(h.repo) then h.ci_gave_up_sha end
		where (lower(h.repo) = lower($1) or lower(h.read_via) = lower($1)) and h.number = $2 and h.state = 'open' and h.head_sha = $3
		  and `+HeadWinsItsSpellings, read.Repo, read.Number, read.SHA); err != nil {
		return fmt.Errorf("owe %s#%d a whole CI read at %s: %w", read.Repo, read.Number, read.SHA, err)
	}
	return nil
}

// ClearCIWholeRead clears the whole-read request of pull request number of repo, named in any
// case, where the winning row's request names sha, and writes nothing elsewhere: a request a later
// head's settle set stays for the reconcile, and so does the request of a head that is owed its
// read (OweCIWholeRead).
func ClearCIWholeRead(ctx context.Context, q dbWriter, repo string, number int, sha string) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_sha = null
		where lower(h.repo) = lower($1) and h.number = $2 and h.ci_read_whole_sha = $3
		  and h.ci_record_expires_at is distinct from '-infinity'
		  and `+HeadWinsItsSpellings, repo, number, sha); err != nil {
		return fmt.Errorf("clear the whole CI read of %s#%d at %s: %w", repo, number, sha, err)
	}
	return nil
}

// EndCIWholeRead clears read's whole-read request for the CI reconcile, once its whole read of
// read's commit landed or no later read mends its failure, where the winning row still holds
// headVersion, the version of the head that read found (OweCIWholeRead). A row read through another
// repository (read_via) gives up a deadline passed for good with it; on any other row the reconcile
// moves that deadline as it stamps the head.
func EndCIWholeRead(ctx context.Context, q dbWriter, read CIWholeRead, headVersion pgtype.Int8) error {
	if _, err := q.Exec(ctx, `
		update pull_request_heads h
		set ci_read_whole_sha = null,
		    ci_record_expires_at = case when h.ci_record_expires_at = '-infinity' and lower(h.read_via) <> lower(h.repo)
		      then null else h.ci_record_expires_at end
		where lower(h.repo) = lower($1) and h.number = $2 and h.ci_read_whole_sha = $3
		  and h.ci_head_version is not distinct from $4::bigint
		  and `+HeadWinsItsSpellings, read.Repo, read.Number, read.SHA, headVersion); err != nil {
		return fmt.Errorf("end the whole CI read of %s#%d at %s: %w", read.Repo, read.Number, read.SHA, err)
	}
	return nil
}
