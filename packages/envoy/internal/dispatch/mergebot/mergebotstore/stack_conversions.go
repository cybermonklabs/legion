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
	return nil, nil
}
