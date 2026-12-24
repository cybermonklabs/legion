package independent

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type Window struct {
	From time.Time
	To   time.Time
}

func (w Window) String() string {
	return w.From.UTC().Format(time.RFC3339) + " to " + w.To.UTC().Format(time.RFC3339)
}

type Reading struct {
	Project               string             `json:"project"`
	WindowFrom            string             `json:"window_from"`
	WindowTo              string             `json:"window_to"`
	Issues                int                `json:"issues"`
	Filings               int                `json:"filings"`
	ParkedHours           map[string]float64 `json:"parked_hours"`
	FilingsByClass        map[string]int     `json:"filings_by_class"`
	FirstClaimObservation *time.Time         `json:"first_claim_observation"`
	FirstSlotObservation  *time.Time         `json:"first_slot_observation"`
	Measures              []Measure          `json:"measures"`
}

func Read(ctx context.Context, db Querier, project string, window Window) (Reading, error) {
	window = Window{From: window.From.UTC(), To: window.To.UTC()}
	held, err := readPopulation(ctx, db, project, window)
	if err != nil {
		return Reading{}, err
	}
	measured := newReading(held)
	m := measuring{window: window, firstClaim: held.firstClaim, firstSlot: held.firstSlot}
	for _, key := range held.keys {
		one := held.issues[key]
		if one.closed == nil || one.status != "done" || !one.worked() {
			continue
		}
		m.closes = append(m.closes, *one.closed)
		if !one.closed.Before(window.From) && one.closed.Before(window.To) {
			m.finished = append(m.finished, measured.valuesOf(key))
		}
	}
	slices.SortFunc(m.closes, func(a, b time.Time) int { return a.Compare(b) })
	parked := map[string]float64{}
	for _, one := range m.finished {
		for status, hours := range one.parked {
			parked[status] = rounded(parked[status] + hours)
		}
	}
	byClass := map[string]int{}
	for _, class := range classes {
		byClass[class] = 0
	}
	for _, filed := range held.filings {
		if m.firstFiling == nil || filed.at.Before(*m.firstFiling) {
			m.firstFiling = new(filed.at)
		}
		if filed.at.Before(window.From) || !filed.at.Before(window.To) {
			continue
		}
		one := classified{class: measured.classOf(filed), root: measured.rootOf(filed.key) == filed.key}
		m.filed = append(m.filed, one)
		byClass[one.class]++
	}
	return Reading{
		Project:               project,
		WindowFrom:            window.From.Format(time.RFC3339),
		WindowTo:              window.To.Format(time.RFC3339),
		Issues:                len(m.finished),
		Filings:               len(m.filed),
		ParkedHours:           parked,
		FilingsByClass:        byClass,
		FirstClaimObservation: held.firstClaim,
		FirstSlotObservation:  held.firstSlot,
		Measures:              m.measures(),
	}, nil
}

func (r Reading) Measure(slug string) (Measure, bool) {
	for _, one := range r.Measures {
		if one.Slug == slug {
			return one, true
		}
	}
	return Measure{}, false
}

func (m Measure) Series(name string) (Statistics, bool) {
	for _, cut := range m.Cuts {
		if stats, held := cut.Series[name]; held {
			return stats, true
		}
	}
	return nil, false
}

func (m Measure) SeriesSince(name string) *string {
	for _, cut := range m.Cuts {
		if slices.Contains(cut.Unheld, name) {
			return nil
		}
	}
	return m.DataSince
}
