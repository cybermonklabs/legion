package mergebotstore

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

var _ mergebot.OwnCIRecords = (*Store)(nil)

const ownCIRecordLife = 14 * 24 * time.Hour

// AttemptFact implements mergebot.OwnCIRecords.
func (s *Store) AttemptFact(ctx context.Context, attempt mergebot.OwnCIAttempt, rule int) (mergebot.OwnCIAttemptFact, bool, error) {
	fact := mergebot.OwnCIAttemptFact{OwnCI: mergebot.OwnCI{Run: attempt.Run}}
	err := s.pool.QueryRow(ctx, `select state, why, draft_skipped from merge_bot_own_ci_attempts
		where repo = $1 and number = $2 and head_sha = $3 and base_ref = $4 and run_id = $5 and attempt = $6 and conclusion = $7
			and rule = $8`,
		attempt.Repo, attempt.Number, attempt.Head, attempt.BaseRef, attempt.Run, attempt.Attempt, attempt.Conclusion, rule).
		Scan(&fact.State, &fact.Why, &fact.DraftSkipped)
	if errors.Is(err, pgx.ErrNoRows) {
		return mergebot.OwnCIAttemptFact{}, false, nil
	}
	if err != nil {
		return mergebot.OwnCIAttemptFact{}, false, fmt.Errorf("read the fact of run %d attempt %d: %w", attempt.Run, attempt.Attempt, err)
	}
	return fact, true, nil
}

// KeepAttemptFact implements mergebot.OwnCIRecords.
func (s *Store) KeepAttemptFact(ctx context.Context, attempt mergebot.OwnCIAttempt, rule int, fact mergebot.OwnCIAttemptFact) error {
	if _, err := s.pool.Exec(ctx, `insert into merge_bot_own_ci_attempts (repo, number, head_sha, base_ref, run_id, attempt, conclusion,
			rule, state, why, draft_skipped)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		on conflict (repo, number, head_sha, base_ref, run_id, attempt, conclusion) do update set rule = excluded.rule,
			state = excluded.state, why = excluded.why, draft_skipped = excluded.draft_skipped, read_at = excluded.read_at`,
		attempt.Repo, attempt.Number, attempt.Head, attempt.BaseRef, attempt.Run, attempt.Attempt, attempt.Conclusion, rule,
		fact.State, fact.Why, fact.DraftSkipped); err != nil {
		return fmt.Errorf("keep the fact of run %d attempt %d: %w", attempt.Run, attempt.Attempt, err)
	}
	if _, err := s.pool.Exec(ctx, `delete from merge_bot_own_ci_attempts where read_at < now() - $1::interval`, ownCIRecordLife); err != nil {
		return fmt.Errorf("drop the facts past their time: %w", err)
	}
	return nil
}

// RunList implements mergebot.OwnCIRecords.
func (s *Store) RunList(ctx context.Context, repo string, number int, head string) ([]byte, error) {
	var packed []byte
	err := s.pool.QueryRow(ctx, `select body from merge_bot_own_ci_lists where repo = $1 and number = $2 and head_sha = $3`,
		repo, number, head).Scan(&packed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the run list: %w", err)
	}
	unpacked, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, fmt.Errorf("the stored run list is damaged: %w", err)
	}
	body, err := io.ReadAll(unpacked)
	if err != nil {
		return nil, fmt.Errorf("the stored run list is damaged: %w", err)
	}
	return body, nil
}

// KeepRunList implements mergebot.OwnCIRecords.
func (s *Store) KeepRunList(ctx context.Context, repo string, number int, head string, body []byte) error {
	if err := s.replaceRunList(ctx, repo, number, head, body); err != nil {
		return fmt.Errorf("keep the run list: %w", err)
	}
	if _, err := s.pool.Exec(ctx, `delete from merge_bot_own_ci_lists l where l.read_at < now() - $1::interval
		or exists (select from pull_request_heads h where h.number = l.number and lower(h.repo) = lower(l.repo) and h.state <> 'open')`,
		ownCIRecordLife); err != nil {
		return fmt.Errorf("drop the run lists past their time: %w", err)
	}
	return nil
}

func (s *Store) replaceRunList(ctx context.Context, repo string, number int, head string, body []byte) error {
	if body == nil {
		_, err := s.pool.Exec(ctx, `delete from merge_bot_own_ci_lists where repo = $1 and number = $2`, repo, number)
		return err
	}
	var packed bytes.Buffer
	pack := gzip.NewWriter(&packed)
	if _, err := pack.Write(body); err != nil {
		return err
	}
	if err := pack.Close(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `insert into merge_bot_own_ci_lists (repo, number, head_sha, body) values ($1, $2, $3, $4)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, body = excluded.body, read_at = excluded.read_at`,
		repo, number, head, packed.Bytes())
	return err
}
