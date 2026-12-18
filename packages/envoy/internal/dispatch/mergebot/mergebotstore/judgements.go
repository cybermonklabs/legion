package mergebotstore

import "context"

// LatestJudgement includes an accepted evaluation even when its group did not change, and one
// the release before this one accepted in merge_bot_judgements while this one rolls.
func (s *Store) LatestJudgement(ctx context.Context, repo string) (int64, error) {
	var latest int64
	err := s.pool.QueryRow(ctx, `select greatest(coalesce((select number from merge_bot_marks where repo = $1 and kind = 'judgement'), 0),
		coalesce((select judgement from merge_bot_judgements where repo = $1), 0))`, repo).Scan(&latest)
	return latest, err
}

// StagingWindowInput follows the window's input while publication is pending,
// then its completed input. Numeric judgement markers order group writes only.
func (s *Store) StagingWindowInput(ctx context.Context, repo string) (string, error) {
	var input string
	err := s.pool.QueryRow(ctx, `select coalesce((select coalesce(nullif(pending,''),completed) from merge_window_passes where repo=$1),'')`, repo).Scan(&input)
	return input, err
}
