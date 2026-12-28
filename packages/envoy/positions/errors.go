package positions

import "github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"

type Outage struct {
	Op  string
	Err error
}

func (e *Outage) Error() string { return "positions: " + e.Op + ": " + e.Err.Error() }

func (e *Outage) Unwrap() error { return e.Err }

type Refused struct {
	Op  string
	Err error
}

func (e *Refused) Error() string { return "positions: " + e.Op + ": refused: " + e.Err.Error() }

func (e *Refused) Unwrap() error { return e.Err }

func writeFailure(op string, err error) error {
	if kvpublish.IsOutage(err) {
		return &Outage{Op: op, Err: err}
	}
	return &Refused{Op: op, Err: err}
}
