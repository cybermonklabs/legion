package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
)

// legionBoardPopulation is one request's population, which holds the rows for that request alone:
// the control of the third rule's search.
type legionBoardPopulation struct {
	facts map[string]legionfacts.Row // allowed: a type other than server
}

// readLegionBoard is the board's read, with the plant.
func (s *server) readLegionBoard(project string, now time.Time) legionBoardPopulation {
	rows, took := legionfacts.ReadOpen(map[string]legionfacts.Row{}, now) // allowed: the board's read of the stored rows
	_ = took.Seconds()                                                    // allowed: a length that names no stored fact
	_ = legionfacts.ComputeProject(project)                               // want `^boardreadpath: the board's read path computes a fact \(a call of legionfacts\.ComputeProject\):`
	return legionBoardPopulation{facts: rows}
}
