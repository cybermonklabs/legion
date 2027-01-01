package mergebotstore

import (
	"context"
	"fmt"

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

const stackChainSHA256 = `sha256(convert_to($2::jsonb::text, 'UTF8'))`

// RecordStackConversion records that the merge bot made a GitHub stack of chain in repo, the
// layers bottom first at their heads. A second record of the same chain changes nothing.
func (s *Store) RecordStackConversion(ctx context.Context, repo string, chain []mergebot.Member) error {
	if _, err := s.pool.Exec(ctx, `insert into merge_bot_stack_conversions (repo, chain_sha256, chain)
		values (lower($1), `+stackChainSHA256+`, $2::jsonb)
		on conflict (repo, chain_sha256) do nothing`, repo, stackLayersOf(chain)); err != nil {
		return fmt.Errorf("record the stack that the merge bot made in %s: %w", repo, err)
	}
	return nil
}

// StackConversionRecorded is whether RecordStackConversion recorded exactly chain in repo: the
// same numbers at the same heads in the same order.
func (s *Store) StackConversionRecorded(ctx context.Context, repo string, chain []mergebot.Member) (bool, error) {
	var recorded bool
	if err := s.pool.QueryRow(ctx, `select exists (select from merge_bot_stack_conversions
		where repo = lower($1) and chain_sha256 = `+stackChainSHA256+` and chain = $2::jsonb)`,
		repo, stackLayersOf(chain)).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether the merge bot made a stack of a chain in %s: %w", repo, err)
	}
	return recorded, nil
}
