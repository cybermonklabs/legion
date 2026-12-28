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
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	neighbourListFits = 6
	// neighbourListProbes is enough calls that a statement whose other parameters are drawn at random is
	// read near its mean.
	neighbourListProbes = 9
	// neighbourValuePlans is how many calls of a prepared statement Postgres plans for their values
	// before it weighs its general plan.
	neighbourValuePlans = 5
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
// touch, since Query Insights tells no list's length. A row returned costs time and few blocks, so no
// list is so long that its calls return more rows than production's. It probes a statement with no
// list once, so the record shows before any load what each statement touches against production's.
func (s *neighbourDrivenStatement) fitLists(ctx context.Context, conn *pgx.Conn, r *mrand.Rand) error {
	s.run.ProductionBlocks, s.run.ProductionRows = s.s.MeanBlocks, s.s.MeanRows
	i := slices.IndexFunc(s.draw.params, func(p neighbourParam) bool { return p.Kind == paramColumn && p.Array })
	if s.s.MeanBlocks <= 0 {
		return nil
	}
	fits, most := 1, 1
	if i >= 0 {
		fits, most = neighbourListFits, max(1, len(s.draw.pools[s.draw.params[i].Table].rows))
	}
	for range fits {
		blocks, rows, err := s.probe(ctx, conn, r)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			s.run.FirstError = truncText(err.Error(), 300)
			break
		}
		if err != nil {
			return fmt.Errorf("probe the blocks of statement %s: %w", s.s.Hash, err)
		}
		s.run.ProbedBlocks, s.run.ProbedRows = blocks, rows
		if i < 0 {
			return nil
		}
		s.run.ListValues = s.draw.list
		if s.s.MeanRows >= 1 && rows > s.s.MeanRows {
			most = int(math.Round(float64(s.draw.list) * s.s.MeanRows / rows))
		}
		next := max(1, min(most, int(math.Round(float64(s.draw.list)*s.s.MeanBlocks/max(1, blocks)))))
		if math.Abs(float64(next-s.draw.list)) <= 0.1*float64(s.draw.list) {
			break
		}
		s.draw.list = next
	}
	s.draw.list = max(1, s.run.ListValues)
	return nil
}

// probe is the mean of the blocks that a few calls of s touch and of the rows they return. It prepares
// the statement as a call does and has it planned for its values as often as Postgres does before it weighs the general
// plan, so that the probed calls run the plan the driven ones run: the two can touch far different blocks.
func (s *neighbourDrivenStatement) probe(ctx context.Context, conn *pgx.Conn, r *mrand.Rand) (blocks, rows float64, err error) {
	oids := make([]uint32, len(s.draw.params))
	for i, p := range s.draw.params {
		oids[i] = p.oid
	}
	var types []string
	if err := conn.QueryRow(ctx, `select coalesce(array_agg(format_type(t, null) order by n), '{}')
		from unnest($1::oid[]) with ordinality as param(t, n)`, oids).Scan(&types); err != nil {
		return 0, 0, err
	}
	declared := ""
	if len(types) > 0 {
		declared = " (" + strings.Join(types, ", ") + ")"
	}
	if _, err := conn.Exec(ctx, "prepare neighbour_probe"+declared+" as "+s.s.Text); err != nil {
		return 0, 0, err
	}
	defer conn.Exec(context.WithoutCancel(ctx), "deallocate neighbour_probe")
	for range neighbourValuePlans {
		call, err := s.probeCall(conn, r)
		if err != nil {
			return 0, 0, err
		}
		if _, err := conn.Exec(ctx, "explain "+call); err != nil {
			return 0, 0, err
		}
	}
	for range neighbourListProbes {
		call, err := s.probeCall(conn, r)
		if err != nil {
			return 0, 0, err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return 0, 0, err
		}
		var raw []byte
		err = tx.QueryRow(ctx, "explain (analyze, buffers, serialize text, timing off, format json) "+call).Scan(&raw)
		if rbErr := tx.Rollback(ctx); err == nil {
			err = rbErr
		}
		if err != nil {
			return 0, 0, err
		}
		var plans []struct {
			Plan struct {
				Hit  float64 `json:"Shared Hit Blocks"`
				Read float64 `json:"Shared Read Blocks"`
				Rows float64 `json:"Actual Rows"`
			} `json:"Plan"`
			Serialization struct {
				Hit  float64 `json:"Shared Hit Blocks"`
				Read float64 `json:"Shared Read Blocks"`
			} `json:"Serialization"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil {
			return 0, 0, err
		}
		for _, p := range plans {
			blocks += p.Plan.Hit + p.Plan.Read + p.Serialization.Hit + p.Serialization.Read
			rows += p.Plan.Rows
		}
	}
	return blocks / neighbourListProbes, rows / neighbourListProbes, nil
}

func (s *neighbourDrivenStatement) probeCall(conn *pgx.Conn, r *mrand.Rand) (string, error) {
	var values []string
	for i, v := range s.draw.args(r) {
		text, err := conn.TypeMap().Encode(s.draw.params[i].oid, pgtype.TextFormatCode, v, nil)
		if err != nil {
			return "", err
		}
		if text == nil {
			values = append(values, "null")
			continue
		}
		values = append(values, sqlLiteral(string(text)))
	}
	if len(values) == 0 {
		return "execute neighbour_probe", nil
	}
	return "execute neighbour_probe (" + strings.Join(values, ", ") + ")", nil
}
