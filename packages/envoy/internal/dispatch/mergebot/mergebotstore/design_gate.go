package mergebotstore

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

func (s *Store) DesignGate(ctx context.Context, issue string) (open *bool, published, openPresent bool, err error) {
	err = s.pool.QueryRow(ctx, `select open,open_present from design_gate_publications where issue=$1`, issue).Scan(&open, &openPresent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, false, nil
	}
	return open, err == nil, openPresent, err
}
