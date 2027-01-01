package mergebotstore

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type stackLayerRow struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

func stackLayersOf(chain []mergebot.Member) []stackLayerRow {
	layers := make([]stackLayerRow, len(chain))
	for i, m := range chain {
		layers[i] = stackLayerRow{Number: m.Number, Head: m.Head}
	}
	return layers
}

// RecordStackConversion records that the merge bot made a GitHub stack of chain in repo, the
// layers bottom first at their heads. A second record of the same chain changes nothing.
func (s *Store) RecordStackConversion(ctx context.Context, repo string, chain []mergebot.Member) error {
	if _, err := s.pool.Exec(ctx, `insert into merge_bot_stack_conversions (repo, chain_sha256, chain)
		values (lower($1), sha256(convert_to($2::jsonb::text, 'UTF8')), $2::jsonb)
		on conflict (repo, chain_sha256) do nothing`, repo, stackLayersOf(chain)); err != nil {
		return fmt.Errorf("record the stack that the merge bot made in %s: %w", repo, err)
	}
	return nil
}

// StackConversions is each chain RecordStackConversion recorded in repo whose bottom layer is
// bottom, at the same number and head, each bottom first.
func (s *Store) StackConversions(ctx context.Context, repo string, bottom mergebot.Member) ([][]mergebot.Member, error) {
	rows, err := s.pool.Query(ctx, `select chain from merge_bot_stack_conversions
		where repo = lower($1) and chain -> 0 = $2::jsonb
		order by stacked_at, chain::text`, repo, stackLayerRow{Number: bottom.Number, Head: bottom.Head})
	if err != nil {
		return nil, fmt.Errorf("read the stacks that the merge bot made in %s: %w", repo, err)
	}
	chains, err := pgx.CollectRows(rows, scanStackChain)
	if err != nil {
		return nil, fmt.Errorf("read the stacks that the merge bot made in %s: %w", repo, err)
	}
	return chains, nil
}

// RecordLandingStack records that the landing of staging in repo made a GitHub stack of chain, the
// layers bottom first at their heads. A second record of the same chain changes nothing.
func (s *Store) RecordLandingStack(ctx context.Context, repo string, staging uuid.UUID, chain []mergebot.Member) error {
	if _, err := s.pool.Exec(ctx, `insert into merge_bot_landing_stacks (repo, staging, chain_sha256, chain)
		values ($1, $2, sha256(convert_to($3::jsonb::text, 'UTF8')), $3::jsonb)
		on conflict (repo, staging, chain_sha256) do nothing`, repo, staging, stackLayersOf(chain)); err != nil {
		return fmt.Errorf("record the stack that the landing of %s made in %s: %w", staging, repo, err)
	}
	return nil
}

// LandingStacks is each chain RecordLandingStack recorded for the landing of staging in repo whose
// bottom layer is bottom, at the same number and head, each bottom first.
func (s *Store) LandingStacks(ctx context.Context, repo string, staging uuid.UUID, bottom mergebot.Member) ([][]mergebot.Member, error) {
	rows, err := s.pool.Query(ctx, `select chain from merge_bot_landing_stacks
		where repo = $1 and staging = $2 and chain -> 0 = $3::jsonb
		order by stacked_at, chain::text`, repo, staging, stackLayerRow{Number: bottom.Number, Head: bottom.Head})
	if err != nil {
		return nil, fmt.Errorf("read the stacks that the landing of %s made in %s: %w", staging, repo, err)
	}
	chains, err := pgx.CollectRows(rows, scanStackChain)
	if err != nil {
		return nil, fmt.Errorf("read the stacks that the landing of %s made in %s: %w", staging, repo, err)
	}
	return chains, nil
}

func scanStackChain(row pgx.CollectableRow) ([]mergebot.Member, error) {
	var layers []stackLayerRow
	if err := row.Scan(&layers); err != nil {
		return nil, err
	}
	chain := make([]mergebot.Member, len(layers))
	for i, l := range layers {
		chain[i] = mergebot.Member{Number: l.Number, Head: l.Head}
	}
	return chain, nil
}
