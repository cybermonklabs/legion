package benchtime

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/pgdsn"
)

// Measurement runs statement timings and plans on one connection. It prints each reading to
// the supplied writer and returns errors so callers can report failures without stopping other
// independent readings. It is not safe for concurrent use.
type Measurement struct {
	runner *Runner
	ctx    context.Context
	logf   func(string, ...any)
}

// Connect opens a connection to the seeded database and binds the measurement subjects.
func Connect(ctx context.Context, databaseURL string, out io.Writer) (*Measurement, error) {
	if err := pgdsn.CheckFlag("--database-url", databaseURL); err != nil {
		return nil, err
	}
	return openMeasurement(ctx, databaseURL, func(format string, args ...any) {
		fmt.Fprintf(out, format+"\n", args...)
	})
}

func openMeasurement(ctx context.Context, databaseURL string, logf func(string, ...any)) (*Measurement, error) {
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	// Re-plan every run instead of mixing the custom and cached generic plans in the median.
	config.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
	// The production database does not run LLVM JIT, so do not measure its compilation time.
	config.RuntimeParams["jit"] = "off"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to the measurement database: %w", pgdsn.ConnectError("measurement database", databaseURL, err))
	}
	r := &Runner{conn: conn}
	if err := r.logSettings(ctx, logf); err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	r.subjects, err = bindSubjects(ctx, conn)
	if err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	logf("measurement subjects: %s", r.subjects)
	return &Measurement{runner: r, ctx: ctx, logf: logf}, nil
}

// Close releases the measurement connection.
func (m *Measurement) Close() error { return m.runner.conn.Close(context.WithoutCancel(m.ctx)) }

// Conn is the measurement connection; use it for subject reads and rolled-back plans only.
func (m *Measurement) Conn() *pgx.Conn { return m.runner.conn }

// Subjects returns the rows bound from the seeded database.
func (m *Measurement) Subjects() Subjects { return m.runner.subjects }

// Pair reports both sides and requires the after median to be below the before median.
func (m *Measurement) Pair(name string, before, after Statement) error {
	return m.PairSeries(name, before, []Statement{after})
}

// PairSeries is Pair when the after side sends several statements in one transaction.
func (m *Measurement) PairSeries(name string, before Statement, after []Statement) error {
	a, b, err := m.bothSides(name, []Statement{before}, after)
	if err != nil {
		return err
	}
	return below(name, a.took, b.took)
}

// PairWithin reports both series and requires the after median to stay within the before bound.
func (m *Measurement) PairWithin(name string, before, after []Statement) error {
	a, b, err := m.bothSides(name, before, after)
	if err != nil {
		return err
	}
	return within(name, a.took, b.took)
}

// Report measures a pair without a timing bound.
func (m *Measurement) Report(name string, before, after Statement) error {
	_, _, err := m.bothSides(name, []Statement{before}, []Statement{after})
	return err
}

func below(name string, before, after time.Duration) error {
	if after >= before {
		return fmt.Errorf("%s: the after text's median is %v, not below the before text's %v; %s",
			name, after, before, plansLogged(name))
	}
	return nil
}

func within(name string, before, after time.Duration) error {
	if bound := withinBound(before); after > bound {
		return fmt.Errorf("%s: the after text's median is %v, above %v, the before text's %v times 1.10 plus %v; %s",
			name, after, bound, before, withinSpread, plansLogged(name))
	}
	return nil
}

func (m *Measurement) bothSides(name string, before, after []Statement) (reading, reading, error) {
	if err := requireSeries(name, beforeSide, before); err != nil {
		return reading{}, reading{}, err
	}
	if err := requireSeries(name, afterSide, after); err != nil {
		return reading{}, reading{}, err
	}
	var beforeRuns, afterRuns [runs]reading
	for i := range runs {
		var err error
		beforeRuns[i], err = m.runner.explain(m.ctx, beforeSide, before)
		if err != nil {
			return reading{}, reading{}, fmt.Errorf("%s: %w", name, err)
		}
		afterRuns[i], err = m.runner.explain(m.ctx, afterSide, after)
		if err != nil {
			return reading{}, reading{}, fmt.Errorf("%s: %w", name, err)
		}
	}
	a, b := median(beforeRuns[discarded:]), median(afterRuns[discarded:])
	logSide(m.logf, name, beforeSide, a, runs)
	logSide(m.logf, name, afterSide, b, runs)
	return a, b, nil
}

// Before measures only the before text on the database that holds its schema.
func (m *Measurement) Before(name string, before Statement) error {
	return m.oneSide(name, beforeSide, []Statement{before}, runs)
}

// After measures only the after text on the database that holds its schema.
func (m *Measurement) After(name string, after Statement) error {
	return m.AfterSeries(name, []Statement{after})
}

// AfterSeries measures only the after side's series of statements.
func (m *Measurement) AfterSeries(name string, after []Statement) error {
	return m.oneSide(name, afterSide, after, runs)
}

// AfterOnce reports a single execution, for writes whose rollback still changes later costs.
func (m *Measurement) AfterOnce(name string, after Statement) error {
	return m.oneSide(name, afterSide, []Statement{after}, 1)
}

func (m *Measurement) oneSide(name, side string, series []Statement, count int) error {
	if err := requireSeries(name, side, series); err != nil {
		return err
	}
	var readings [runs]reading
	for i := range count {
		taken, err := m.runner.explain(m.ctx, side, series)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		readings[i] = taken
	}
	taken := readings[0]
	if count > 1 {
		taken = median(readings[discarded:count])
	}
	logSide(m.logf, name, side, taken, count)
	return nil
}

func requireSeries(name, side string, series []Statement) error {
	if len(series) == 0 {
		return fmt.Errorf("%s: %s is a series of no statement, so there is nothing to measure", name, side)
	}
	return nil
}
