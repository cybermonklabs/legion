package mergebotstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// RecordSilentHead stores head of repo, or keeps the one stored at the same head, with its time.
func (s *Store) RecordSilentHead(ctx context.Context, repo string, head mergebot.SilentHead) error {
	if repo == "" || head.Number <= 0 || head.Head == "" || head.Fact == "" {
		return errors.New("a silent head needs a repository, a number, a head and a fact")
	}
	_, err := duty.ExecFenced(ctx, s.pool, `insert into merge_bot_silent_heads(repo,number,head,fact,reason)
		values($1,$2,$3,$4,$5) on conflict (repo,number,head) do nothing`, repo, head.Number, head.Head, head.Fact, head.Reason)
	return err
}

// SilentHeads answers the stored heads of repo that candidates hold, at their heads, by number.
func (s *Store) SilentHeads(ctx context.Context, repo string, candidates []mergebot.Member) ([]mergebot.SilentHead, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	numbers, heads := stagingHeadKeys(candidates)
	rows, err := s.pool.Query(ctx, `select h.number,h.head,h.fact,h.reason,h.since
		from unnest($2::int[],$3::text[]) as wanted(number,head)
		join merge_bot_silent_heads h on h.repo=$1 and h.number=wanted.number and h.head=wanted.head
		order by h.number`, repo, numbers, heads)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.SilentHead, error) {
		var h mergebot.SilentHead
		err := row.Scan(&h.Number, &h.Head, &h.Fact, &h.Reason, &h.Since)
		return h, err
	})
}

// ForgetSilentHeads deletes each stored head of repo that open, the open pull requests of repo at
// their heads, does not hold, and each that answered holds: GitHub answered for it again.
func (s *Store) ForgetSilentHeads(ctx context.Context, repo string, open, answered []mergebot.Member) error {
	openNumbers, openHeads := stagingHeadKeys(open)
	answeredNumbers, answeredHeads := stagingHeadKeys(answered)
	_, err := duty.ExecFenced(ctx, s.pool, `delete from merge_bot_silent_heads h where h.repo=$1
		and (not exists (select from unnest($2::int[],$3::text[]) as o(number,head) where o.number=h.number and o.head=h.head)
			or exists (select from unnest($4::int[],$5::text[]) as a(number,head) where a.number=h.number and a.head=h.head))`,
		repo, openNumbers, openHeads, answeredNumbers, answeredHeads)
	return err
}
