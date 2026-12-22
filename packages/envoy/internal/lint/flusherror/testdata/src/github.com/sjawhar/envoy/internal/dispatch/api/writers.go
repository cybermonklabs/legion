// Package api holds the writers the rule reads.
package api

// passing flushes and passes a failed flush up.
type passing struct{}

func (passing) Flush() {} // allowed: FlushError is declared beside it

func (passing) FlushError() error { return nil }

// elsewhere flushes here and passes a failed flush up in another file of the package.
type elsewhere struct{}

func (*elsewhere) Flush() {} // allowed: its FlushError is in passes_up.go

// swallowing flushes with no FlushError.
type swallowing struct{}

func (*swallowing) Flush() {} // want `^flusherror: swallowing\.Flush flushes with no FlushError\(\) error beside it`

// wrongShape has a FlushError that answers no error, which http.ResponseController does not call.
type wrongShape struct{}

func (wrongShape) Flush() {} // want `^flusherror: wrongShape\.Flush flushes with no FlushError\(\) error beside it`

func (wrongShape) FlushError() {}

// otherFlush has a Flush that is not http.Flusher's.
type otherFlush struct{}

func (otherFlush) Flush(force bool) {} // allowed: a Flush that takes an argument
