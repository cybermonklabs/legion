package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const fullLoopWork = 10

type pgTableWrites struct {
	Inserted int64 `json:"inserted"`
	Updated  int64 `json:"updated"`
	Deleted  int64 `json:"deleted"`
}

func (w pgTableWrites) rows() int64 { return w.Inserted + w.Updated + w.Deleted }

type productionTables struct {
	From   time.Time                `json:"from"`
	To     time.Time                `json:"to"`
	Tables map[string]pgTableWrites `json:"tables"`
}

type backgroundWork struct {
	ProductionFrom *time.Time `json:"production_from,omitempty"`
	ProductionTo   *time.Time `json:"production_to,omitempty"`
	Loops          []loopWork `json:"loops"`
}

type loopWork struct {
	Loop              string        `json:"loop"`
	Tables            []string      `json:"tables,omitempty"`
	Rows              pgTableWrites `json:"rows"`
	PerHour           float64       `json:"per_hour"`
	ProductionPerHour *float64      `json:"production_per_hour,omitempty"`
	Messages          *int64        `json:"messages,omitempty"`
}

func (w loopWork) times() (float64, bool) {
	if w.ProductionPerHour == nil || *w.ProductionPerHour == 0 {
		return 0, false
	}
	return w.PerHour / *w.ProductionPerHour, true
}

func readProductionTables(path string) (*productionTables, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-production-tables: %w", err)
	}
	var p productionTables
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return nil, fmt.Errorf("-production-tables %s is no reading with from, to and each table's rows: %w", path, err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("-production-tables %s holds more than one reading", path)
	}
	if !p.To.After(p.From) || len(p.Tables) == 0 {
		return nil, fmt.Errorf("-production-tables %s names no time after its start, or no table", path)
	}
	for name, w := range p.Tables {
		if min(w.Inserted, w.Updated, w.Deleted) < 0 {
			return nil, fmt.Errorf("-production-tables %s gives %s a number below 0", path, name)
		}
	}
	return &p, nil
}

func sumTables(names []string, tables map[string]pgTableWrites) pgTableWrites {
	var sum pgTableWrites
	for _, name := range names {
		w := tables[name]
		sum.Inserted += w.Inserted
		sum.Updated += w.Updated
		sum.Deleted += w.Deleted
	}
	return sum
}

func takenBetween(start, end *backgroundFile, loop string) *int64 {
	s, e := loopOf(start, loop), loopOf(end, loop)
	if s == nil || e == nil || s.Taken == nil || e.Taken == nil {
		return nil
	}
	n := *e.Taken - *s.Taken
	return &n
}

func backgroundWorkOf(defs []backgroundLoopDef, bg reportBackground, window *pgWritesWindow, windowS float64, production *productionTables) *backgroundWork {
	if window == nil || window.Tables == nil || windowS <= 0 {
		return nil
	}
	out := &backgroundWork{}
	if production != nil {
		out.ProductionFrom, out.ProductionTo = &production.From, &production.To
	}
	for _, def := range defs {
		w := loopWork{Loop: def.name, Tables: def.tables, Rows: sumTables(def.tables, window.Tables), Messages: takenBetween(bg.Start, bg.End, def.name)}
		w.PerHour = float64(w.Rows.rows()) * 3600 / windowS
		if production != nil && len(def.tables) > 0 {
			rate := float64(sumTables(def.tables, production.Tables).rows()) / production.To.Sub(production.From).Hours()
			w.ProductionPerHour = &rate
		}
		out.Loops = append(out.Loops, w)
	}
	return out
}

func renderBackgroundWorkMarkdown(b *strings.Builder, work *backgroundWork) {
	fmt.Fprint(b, "\n### What each loop did\n\n")
	if work == nil {
		fmt.Fprintf(b, "Not measured: %s gives no rows by table for the window.\n", pgStatementsFileName)
		return
	}
	fmt.Fprint(b, "Rows that were added, changed and deleted in each loop's own tables in the window. Requests write some of these tables too.\n")
	if work.ProductionFrom == nil {
		fmt.Fprint(b, "No hour of production stands beside them: the run had no -production-tables.\n")
	} else {
		fmt.Fprintf(b, "Production's rows are those of %s to %s.\n", work.ProductionFrom.UTC().Format(time.RFC3339), work.ProductionTo.UTC().Format(time.RFC3339))
	}
	fmt.Fprint(b, "\n| loop | added | changed | deleted | an hour | production, an hour | times |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	var under, messages, unmeasured []string
	for _, w := range work.Loops {
		switch {
		case len(w.Tables) > 0:
		case w.Messages != nil:
			messages = append(messages, fmt.Sprintf("%s %d", w.Loop, *w.Messages))
			continue
		default:
			unmeasured = append(unmeasured, w.Loop)
			continue
		}
		production, times := "—", "—"
		if w.ProductionPerHour != nil {
			production = fmt.Sprintf("%.0f", *w.ProductionPerHour)
		}
		if n, ok := w.times(); ok {
			times = fmt.Sprintf("%.1f", n)
			if n < fullLoopWork {
				under = append(under, w.Loop)
			}
		}
		fmt.Fprintf(b, "| %s | %d | %d | %d | %.0f | %s | %s |\n", w.Loop, w.Rows.Inserted, w.Rows.Updated, w.Rows.Deleted, w.PerHour, production, times)
	}
	if len(under) > 0 {
		fmt.Fprintf(b, "\nLess than %d times production's work: %s.\n", fullLoopWork, strings.Join(under, ", "))
	}
	if len(messages) > 0 {
		fmt.Fprintf(b, "\nMessages that the loops without a table of their own took from the bus, from the count at the window's start to the one at its end: %s.\n", strings.Join(messages, ", "))
	}
	if len(unmeasured) > 0 {
		fmt.Fprintf(b, "\nNeither rows nor messages measure: %s.\n", strings.Join(unmeasured, ", "))
	}
}
