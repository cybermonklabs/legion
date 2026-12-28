package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// neighbourAddedPrefix has Postgres run a read whole and write each of its values as for a client that asks
// for them in binary, as pgx does, and then throw them away.
const neighbourAddedPrefix = "explain (analyze, serialize binary, buffers, timing off, format json) "

// neighbourIOTimes together make the I/O time that pg_stat_statements gives a plain read.
var neighbourIOTimes = [...]string{`"Shared I/O Read Time": `, `"Shared I/O Write Time": `, `"Local I/O Read Time": `, `"Local I/O Write Time": `, `"Temp I/O Read Time": `, `"Temp I/O Write Time": `}

type neighbourAddedRead struct{ ms, ioMs, planMs, blocks, planBlocks, rows, bytes float64 }

type neighbourAddedReads struct {
	calls float64
	sum   neighbourAddedRead
}

func (r *neighbourAddedReads) add(a neighbourAddedRead) {
	r.calls++
	r.sum.ms += a.ms
	r.sum.ioMs += a.ioMs
	r.sum.planMs += a.planMs
	r.sum.blocks += a.blocks
	r.sum.planBlocks += a.planBlocks
	r.sum.rows += a.rows
	r.sum.bytes += a.bytes
}

func explainNeighbourRead(ctx context.Context, conn neighbourQuerier, text string, args []any, ioTiming bool) (neighbourAddedRead, error) {
	rows, err := conn.Query(ctx, text, args...)
	if err != nil {
		return neighbourAddedRead{}, err
	}
	defer rows.Close()
	if !rows.Next() {
		return neighbourAddedRead{}, cmp.Or(rows.Err(), errors.New("the explain of an added read gave no answer"))
	}
	got, err := parseNeighbourAdded(rows.RawValues()[0], ioTiming)
	rows.Close()
	return got, cmp.Or(rows.Err(), err)
}

// parseNeighbourAdded finds each figure by its name and decodes nothing else, since a plan can be 10 kB long
// and a drive reads up to 25,000 a second. A node's own figures come before those of the nodes under it, and
// a quote inside a condition's text is escaped, so no such text passes for a name. Postgres fetches a value
// kept out of line only as it writes the row, so the serialization has blocks and I/O time that the top node
// lacks and pg_stat_statements counts in a plain read. A server that times no I/O names no I/O time.
func parseNeighbourAdded(answer []byte, ioTiming bool) (neighbourAddedRead, error) {
	planning, serialization := bytes.LastIndex(answer, []byte(`"Planning": {`)), bytes.LastIndex(answer, []byte(`"Serialization": {`))
	if planning < 0 || serialization < planning {
		return neighbourAddedRead{}, errors.New("the explain's answer holds no Planning with a Serialization after it")
	}
	node, plan, output := answer[:planning], answer[planning:serialization], answer[serialization:]
	var out neighbourAddedRead
	for _, f := range [...]struct {
		part []byte
		name string
		into *float64
	}{
		{node, `"Actual Rows": `, &out.rows},
		{node, `"Shared Hit Blocks": `, &out.blocks}, {node, `"Shared Read Blocks": `, &out.blocks},
		{plan, `"Shared Hit Blocks": `, &out.planBlocks}, {plan, `"Shared Read Blocks": `, &out.planBlocks},
		{plan, `"Planning Time": `, &out.planMs},
		{output, `"Output Volume": `, &out.bytes},
		{output, `"Shared Hit Blocks": `, &out.blocks}, {output, `"Shared Read Blocks": `, &out.blocks},
		{output, `"Execution Time": `, &out.ms},
	} {
		if err := addExplainFigure(f.into, f.part, f.name); err != nil {
			return neighbourAddedRead{}, err
		}
	}
	out.bytes *= 1024
	if !ioTiming {
		return out, nil
	}
	for _, name := range neighbourIOTimes {
		if err := cmp.Or(addExplainFigure(&out.ioMs, node, name), addExplainFigure(&out.ioMs, output, name)); err != nil {
			return neighbourAddedRead{}, err
		}
	}
	return out, nil
}

func addExplainFigure(into *float64, part []byte, name string) error {
	_, after, _ := bytes.Cut(part, []byte(name))
	end := bytes.IndexAny(after, ",\n")
	if end < 0 {
		return fmt.Errorf("the explain's answer holds no %s", strings.Trim(name, `": `))
	}
	v, err := strconv.ParseFloat(string(after[:end]), 64)
	if err != nil {
		return fmt.Errorf("the explain's %s: %w", strings.Trim(name, `": `), err)
	}
	*into += v
	return nil
}

// productionCalls is what production itself makes of s's calls. A profile made before production_calls gives
// the same from the figures they come from: a database's own statement from the series' calls
// (measured_calls), and a borrowed one, of which production's records name no call, from the lender's calls
// (base_calls) and the two databases' work.
func (d neighbourDatabase) productionCalls(s neighbourStatement, multiple float64) (neighbourMinutes, error) {
	switch {
	case s.ProductionCalls != nil:
		return *s.ProductionCalls, nil
	case s.MeasuredCalls != nil:
		return roundMinutes(s.MeasuredCalls.scaled(multiple)), nil
	case d.Mix != nil && strings.HasPrefix(s.Origin, neighbourSourceBorrowed+":"):
		return d.Mix.borrowedCalls(s.BaseCalls, multiple), nil
	}
	return neighbourMinutes{}, fmt.Errorf("the profile does not tell production's own calls of %s's statement %s: it holds no production_calls of it, and neither the measured_calls nor the borrowed mix that they come from; make the profile again with loadgen neighbour-profile", d.Name, s.Hash)
}

// namedCalls is production's part of s's calls. A statement whose profile does not tell it has no other
// calls: trials set a read's only beside it.
func (d neighbourDatabase) namedCalls(s neighbourStatement, multiple float64) neighbourMinutes {
	if production, err := d.productionCalls(s, multiple); err == nil {
		return production
	}
	return s.Calls
}

func (x neighbourMixScale) borrowedCalls(base neighbourMinutes, multiple float64) neighbourMinutes {
	for m := range base {
		base[m] *= ratio(x.WorkUs[m], x.BaseWorkUs[m]) * multiple
	}
	return roundMinutes(base)
}

// neighbourAddedCalls is the calls of s in each minute whose rows the server does not send.
func neighbourAddedCalls(db neighbourDatabase, s neighbourStatement, multiple float64) (neighbourMinutes, error) {
	var added neighbourMinutes
	if !s.Serialize {
		return added, nil
	}
	production, err := db.productionCalls(s, multiple)
	if err != nil {
		return added, err
	}
	for m := range added {
		added[m] = max(0, s.Calls[m]-production[m])
	}
	return added, nil
}

// neighbourAddedAt spreads a minute's added reads evenly among its n calls.
func neighbourAddedAt(i, n, added int) bool { return (i+1)*added/n > i*added/n }

// neighbourCarry is the part of a call that the whole calls of the minutes so far leave over.
type neighbourCarry float64

// take is how many whole calls are due in a minute that adds calls of them, at most most. A minute that adds
// none gets none, whatever is left over: its calls are production's own.
func (c *neighbourCarry) take(calls float64, most int) int {
	if calls <= 0 {
		return 0
	}
	*c += neighbourCarry(calls)
	n := min(most, int(*c))
	*c -= neighbourCarry(n)
	return n
}

func (s *neighbourDrivenStatement) countAdded(into *neighbourAddedReads, a neighbourAddedRead) {
	s.mu.Lock()
	defer s.mu.Unlock()
	into.add(a)
}

func (s *neighbourDrivenStatement) recordAdded() {
	r := &s.run
	for m, a := range s.addedReads {
		if a.calls == 0 {
			continue
		}
		r.AddedCalls[m] = a.calls
		r.AddedMeanMs[m], r.AddedIOMeanMs[m], r.AddedPlanMeanMs[m] = a.sum.ms/a.calls, a.sum.ioMs/a.calls, a.sum.planMs/a.calls
		r.AddedBlocks[m], r.AddedPlanBlocks[m], r.AddedRows[m], r.AddedBytes[m] = a.sum.blocks, a.sum.planBlocks, a.sum.rows, a.sum.bytes
	}
	r.AddedMeanBlocks = ratio(r.AddedBlocks.sum(), r.AddedCalls.sum())
	if w := s.addedWarmup; w.calls > 0 {
		r.WarmupAddedCalls = w.calls
		r.WarmupAddedMeanMs, r.WarmupAddedIOMeanMs, r.WarmupAddedPlanMeanMs = w.sum.ms/w.calls, w.sum.ioMs/w.calls, w.sum.planMs/w.calls
	}
}

// serverWarmup gives each statement its plain calls of the warm-up, by the server's counters as the schedule
// starts and at the window's first edge.
func serverWarmup(dbs []neighbourDatabaseRun, start, edge neighbourReadings) {
	shapes := neighbourShapes{}
	counted := shapes.statementsBetween(start, edge)
	for i := range dbs {
		for j := range dbs[i].Statements {
			s := &dbs[i].Statements[j]
			if got := counted[neighbourShapeKey{dbs[i].TestDatabase, shapes.of(s.Text)}]; got.Calls > 0 {
				s.WarmupCalls, s.WarmupMeanMs = float64(got.Calls), got.ExecMs/float64(got.Calls)
			}
		}
	}
}

// answered is the calls of s in each minute that the server gave a time for, both forms of a read, and their
// mean time.
func (s neighbourStatementRun) answered() (calls, mean neighbourMinutes) {
	for m := range calls {
		calls[m] = s.ServerCalls[m] + s.AddedCalls[m]
		mean[m] = ratio(s.ServerCalls[m]*s.ServerMeanMs[m]+s.AddedCalls[m]*s.AddedMeanMs[m], calls[m])
	}
	return calls, mean
}

// touched is the calls of s that the server gave blocks for, both forms of a read, and the blocks of them all.
func (s neighbourStatementRun) touched() (calls, blocks float64) {
	if s.ServerCalls == nil {
		return 0, 0
	}
	plain := s.ServerCalls.sum()
	return plain + s.AddedCalls.sum(), plain*s.ServerMeanBlocks + s.AddedBlocks.sum()
}

func (s neighbourStatementRun) touchedMean() float64 {
	calls, blocks := s.touched()
	return ratio(blocks, calls)
}
