package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	mrand "math/rand/v2"
	"regexp"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	neighbourListFits   = 6
	neighbourListProbes = 3
)

var (
	untypedParam  = regexp.MustCompile(`could not determine data type of parameter \$(\d+)`)
	statementCall = regexp.MustCompile(`\$(\d+)(::)?`)
)

// prepareNeighbourStatement prepares text, naming the type text at each constant that Query
// Insights turned into a parameter where nothing beside it tells the server its type.
func prepareNeighbourStatement(ctx context.Context, conn *pgx.Conn, text string) (string, *pgconn.StatementDescription, error) {
	for {
		desc, err := conn.Prepare(ctx, "", text)
		var pgErr *pgconn.PgError
		if err == nil || !errors.As(err, &pgErr) || pgErr.Code != "42P18" {
			return text, desc, err
		}
		m := untypedParam.FindStringSubmatch(pgErr.Message)
		if m == nil {
			return text, desc, err
		}
		typed := statementCall.ReplaceAllStringFunc(text, func(p string) string {
			if p == "$"+m[1] {
				return p + "::text"
			}
			return p
		})
		if typed == text {
			return text, desc, err
		}
		text = typed
	}
}

// fitLists gives each list s takes as many values as bring its calls to the blocks production's
// touch, since Query Insights tells no list's length. It probes a statement with no list once, so
// the record shows before any load what each statement touches against production's.
func (s *neighbourDrivenStatement) fitLists(ctx context.Context, conn *pgx.Conn, r *mrand.Rand) error {
	s.run.ProductionBlocks = s.s.MeanBlocks
	i := slices.IndexFunc(s.draw.params, func(p neighbourParam) bool { return p.Kind == paramColumn && p.Array })
	if s.s.MeanBlocks <= 0 {
		return nil
	}
	fits, most := 1, 1
	if i >= 0 {
		fits, most = neighbourListFits, max(1, len(s.draw.pools[s.draw.params[i].Table].rows))
	}
	for range fits {
		blocks, err := s.probeBlocks(ctx, conn, r)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			s.run.FirstError = truncText(err.Error(), 300)
			break
		}
		if err != nil {
			return fmt.Errorf("probe the blocks of statement %s: %w", s.s.Hash, err)
		}
		s.run.ProbedBlocks = blocks
		if i < 0 {
			return nil
		}
		s.run.ListValues = s.draw.list
		next := min(most, max(1, int(math.Round(float64(s.draw.list)*s.s.MeanBlocks/max(1, blocks)))))
		if next == s.draw.list || math.Abs(blocks-s.s.MeanBlocks) <= 0.1*s.s.MeanBlocks {
			break
		}
		s.draw.list = next
	}
	s.draw.list = max(1, s.run.ListValues)
	return nil
}

func (s *neighbourDrivenStatement) probeBlocks(ctx context.Context, conn *pgx.Conn, r *mrand.Rand) (float64, error) {
	var total float64
	for range neighbourListProbes {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return 0, err
		}
		var raw []byte
		err = tx.QueryRow(ctx, "explain (analyze, buffers, serialize text, timing off, format json) "+s.s.Text, s.draw.args(r)...).Scan(&raw)
		if rbErr := tx.Rollback(ctx); err == nil {
			err = rbErr
		}
		if err != nil {
			return 0, err
		}
		var plans []struct {
			Plan struct {
				Hit  float64 `json:"Shared Hit Blocks"`
				Read float64 `json:"Shared Read Blocks"`
			} `json:"Plan"`
			Serialization struct {
				Hit  float64 `json:"Shared Hit Blocks"`
				Read float64 `json:"Shared Read Blocks"`
			} `json:"Serialization"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil {
			return 0, err
		}
		for _, p := range plans {
			total += p.Plan.Hit + p.Plan.Read + p.Serialization.Hit + p.Serialization.Read
		}
	}
	return total / neighbourListProbes, nil
}
