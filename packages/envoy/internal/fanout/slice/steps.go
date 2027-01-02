package slice

import (
	"log/slog"
	"time"
)

// steps are the times that the steps of a takeover took, in their order. A step that is done again adds to its time.
type steps struct {
	began time.Time
	took  []slog.Attr
}

func (s *steps) done(name string) {
	now := time.Now()
	took := now.Sub(s.began).Milliseconds()
	s.began = now
	for i := range s.took {
		if s.took[i].Key == name {
			s.took[i].Value = slog.Int64Value(s.took[i].Value.Int64() + took)
			return
		}
	}
	s.took = append(s.took, slog.Int64(name, took))
}
