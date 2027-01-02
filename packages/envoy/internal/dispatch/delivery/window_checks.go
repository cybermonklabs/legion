package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func windowCheckRulesOf(ctx context.Context, tx pgx.Tx, repo string) (required []string, apps map[string][]int64, known bool, err error) {
	if rules, read := ctx.Value(windowCheckRulesKey{}).(windowCheckRules); read && strings.EqualFold(rules.repo, repo) {
		return rules.required, rules.apps, true, nil
	}
	err = tx.QueryRow(ctx, `select required_checks, coalesce(required_check_apps, '{}'::jsonb) from merge_window_repositories where repo = $1`, repo).Scan(&required, &apps)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, false, nil
	}
	if err != nil {
		return nil, nil, false, fmt.Errorf("read the required checks of %s: %w", repo, err)
	}
	return required, apps, true, nil
}

type windowCheckRules struct {
	repo     string
	required []string
	apps     map[string][]int64
}

type windowCheckRulesKey struct{}

func withWindowCheckRules(ctx context.Context, rules windowCheckRules) context.Context {
	return context.WithValue(ctx, windowCheckRulesKey{}, rules)
}

type windowReadAtKey struct{}

func withWindowReadAt(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, windowReadAtKey{}, at)
}

func windowObservedAt(ctx context.Context) time.Time {
	if at, ok := ctx.Value(windowReadAtKey{}).(time.Time); ok {
		return at
	}
	return time.Now()
}

func recordWindowFirstCheckRead(ctx context.Context, tx pgx.Tx, repo string, number int, head string, read mergewindow.CheckReads) (bool, error) {
	required, apps, known, err := windowCheckRulesOf(ctx, tx, repo)
	if err != nil {
		return false, err
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		return false, err
	}
	var start *time.Time
	if at, started := mergewindow.RequiredCheckStartedAt(repo, read, required, apps); known && started {
		start = &at
	}
	tag, err := tx.Exec(ctx, `insert into pull_request_window_check_first_reads (repo, number, head_sha, records, required_check_started_at)
		values ($1, $2, $3, $4, $5) on conflict (repo, number, head_sha) do nothing`, repo, number, head, encoded, start)
	if err != nil || tag.RowsAffected() == 1 {
		return tag.RowsAffected() == 1, err
	}
	var raw []byte
	var heldStart *time.Time
	if err := tx.QueryRow(ctx, `select records, required_check_started_at from pull_request_window_check_first_reads
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head).Scan(&raw, &heldStart); err != nil {
		return false, err
	}
	var held mergewindow.CheckReads
	if err := json.Unmarshal(raw, &held); err != nil {
		return false, err
	}
	merged := held.Merge(read)
	if heldStart == nil && known {
		if at, started := mergewindow.RequiredCheckStartedAt(repo, merged, required, apps); started {
			start = &at
		}
	}
	encoded, err = json.Marshal(merged)
	if err != nil {
		return false, err
	}
	tag, err = tx.Exec(ctx, `update pull_request_window_check_first_reads
		set records = $4, updated_at = now(), required_check_started_at = least(required_check_started_at, $5::timestamptz)
		where repo = $1 and number = $2 and head_sha = $3
		and (records is distinct from $4::jsonb or $5::timestamptz is not null and (required_check_started_at is null or $5 < required_check_started_at))`,
		repo, number, head, encoded, start)
	return tag.RowsAffected() != 0, err
}
