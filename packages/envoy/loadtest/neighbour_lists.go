package main

import (
	"cmp"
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
	neighbourListFits = 10
	// neighbourListStep is how many times as long a list may be as the one probed before it.
	neighbourListStep = 8
	// neighbourListProbes is how many calls give a length's mean: the other parameters are drawn at random.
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

// fitLists gives the list s takes as many values as bring its calls to the blocks production's touch,
// since Query Insights tells no list's length, or as many as it had in the trial that the profile
// carries: a factor holds for calls of the length it was read at. It probes a statement with no list
// once, so the record shows before any load what each statement touches against production's.
func (s *neighbourDrivenStatement) fitLists(ctx context.Context, conn *pgx.Conn, r *mrand.Rand) error {
	s.run.ProductionBlocks, s.run.ProductionRows = s.s.MeanBlocks, s.s.MeanRows
	i := slices.IndexFunc(s.draw.params, func(p neighbourParam) bool { return p.Kind == paramColumn && p.Array })
	if i >= 0 && s.s.ListValues > 0 {
		s.draw.list = s.s.ListValues
	}
	if s.s.MeanBlocks <= 0 {
		return nil
	}
	probe := func(list int) (listProbe, error) {
		s.draw.list = list
		return s.probe(ctx, conn, r)
	}
	var got listProbe
	var err error
	if i < 0 || s.s.ListValues > 0 {
		got, err = probe(s.draw.list)
	} else {
		got, err = fitListLength(s.draw.list, max(1, len(s.draw.pools[s.draw.params[i].Table].rows)), s.s.MeanBlocks, s.s.MeanRows, probe)
	}
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr):
		s.run.FirstError = truncText(err.Error(), 300)
		got.list = max(got.list, s.s.ListValues)
	case err != nil:
		return fmt.Errorf("probe the blocks of statement %s: %w", s.s.Hash, err)
	}
	s.run.ProbedBlocks, s.run.ProbedRows = got.blocks, got.rows
	if i >= 0 {
		s.draw.list = max(1, got.list)
		s.run.ListValues = s.draw.list
	}
	return nil
}

// listProbe is what a call of a statement with a list of that length touches and returns.
type listProbe struct {
	list         int
	blocks, rows float64
}

// fitListLength probes lengths of a list from start on, up to most, and answers the probe nearest to
// production's blocks, beside the error that ended them. A row returned costs time and few blocks, so
// where the rows grow with the list, a probe of up to 1.2 times production's rows goes before each that
// returns more, and of probes that touch the same blocks the one nearest production's rows stands.
// Each length comes from the line through the last two probes, since a part of a call's blocks can be
// the same at any length.
func fitListLength(start, most int, blocks, rows float64, probe func(list int) (listProbe, error)) (listProbe, error) {
	var probes []listProbe
	var grow bool
	for next := start; len(probes) < neighbourListFits; {
		p, err := probe(next)
		if err != nil {
			return nearestProbe(probes, listProbe{list: start}, blocks, rows, grow), err
		}
		probes = append(probes, p)
		ofBlocks, ofRows := func(p listProbe) float64 { return p.blocks }, func(p listProbe) float64 { return p.rows }
		next = nextListLength(probes, blocks, ofBlocks)
		if n := len(probes); n > 1 {
			grow = rowsGrow(probes[n-2], p)
		}
		if rows >= 1 && (grow || len(probes) == 1 && nearList(next, p.list)) && p.rows > 0 {
			next = min(next, nextListLength(probes, rows, ofRows))
		}
		next = max(1, min(next, most, neighbourListStep*p.list))
		if nearList(next, p.list) {
			break
		}
	}
	return nearestProbe(probes, listProbe{list: start}, blocks, rows, grow), nil
}

func nearestProbe(probes []listProbe, none listProbe, blocks, rows float64, grow bool) listProbe {
	if len(probes) == 0 {
		return none
	}
	over := func(p listProbe) float64 {
		if !grow || rows < 1 {
			return 0
		}
		return max(0, p.rows/rows-1.2)
	}
	return slices.MinFunc(probes, func(a, b listProbe) int {
		return cmp.Or(cmp.Compare(over(a), over(b)), cmp.Compare(math.Abs(a.blocks-blocks), math.Abs(b.blocks-blocks)), cmp.Compare(math.Abs(a.rows-rows), math.Abs(b.rows-rows)))
	})
}

func nextListLength(probes []listProbe, target float64, of func(p listProbe) float64) int {
	last := probes[len(probes)-1]
	if len(probes) > 1 {
		before := probes[len(probes)-2]
		if slope := (of(last) - of(before)) / float64(last.list-before.list); slope > 0 {
			return int(math.Round(min(math.MaxInt32, float64(last.list)+(target-of(last))/slope)))
		}
	}
	return int(math.Round(float64(last.list) * target / max(1, of(last))))
}

// rowsGrow is whether the rows of two probes follow their lists' lengths: calls of one length differ
// too, by the values drawn.
func rowsGrow(a, b listProbe) bool {
	if a.list > b.list {
		a, b = b, a
	}
	return b.rows > 0 && math.Log(b.rows/max(1, a.rows)) > 0.3*math.Log(float64(b.list)/float64(a.list))
}

func nearList(a, b int) bool { return math.Abs(float64(a-b)) <= 0.1*float64(b) }

// probe is the mean of the blocks that a few calls of s touch and of the rows they return. It prepares
// the statement as a call does and has it planned for its values as often as Postgres does before it weighs the general
// plan, so that the probed calls run the plan the driven ones run: the two can touch far different blocks.
func (s *neighbourDrivenStatement) probe(ctx context.Context, conn *pgx.Conn, r *mrand.Rand) (listProbe, error) {
	oids := make([]uint32, len(s.draw.params))
	for i, p := range s.draw.params {
		oids[i] = p.oid
	}
	var types []string
	if err := conn.QueryRow(ctx, `select coalesce(array_agg(format_type(t, null) order by n), '{}')
		from unnest($1::oid[]) with ordinality as param(t, n)`, oids).Scan(&types); err != nil {
		return listProbe{}, err
	}
	declared := ""
	if len(types) > 0 {
		declared = " (" + strings.Join(types, ", ") + ")"
	}
	if _, err := conn.Exec(ctx, "prepare neighbour_probe"+declared+" as "+s.s.Text); err != nil {
		return listProbe{}, err
	}
	defer conn.Exec(context.WithoutCancel(ctx), "deallocate neighbour_probe")
	for range neighbourValuePlans {
		call, err := s.probeCall(conn, r)
		if err != nil {
			return listProbe{}, err
		}
		if _, err := conn.Exec(ctx, "explain "+call); err != nil {
			return listProbe{}, err
		}
	}
	var blocks, rows float64
	for range neighbourListProbes {
		call, err := s.probeCall(conn, r)
		if err != nil {
			return listProbe{}, err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return listProbe{}, err
		}
		var raw []byte
		err = tx.QueryRow(ctx, "explain (analyze, buffers, serialize text, timing off, format json) "+call).Scan(&raw)
		if rbErr := tx.Rollback(ctx); err == nil {
			err = rbErr
		}
		if err != nil {
			return listProbe{}, err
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
			return listProbe{}, err
		}
		for _, p := range plans {
			blocks += p.Plan.Hit + p.Plan.Read + p.Serialization.Hit + p.Serialization.Read
			rows += p.Plan.Rows
		}
	}
	return listProbe{list: s.draw.list, blocks: blocks / neighbourListProbes, rows: rows / neighbourListProbes}, nil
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
