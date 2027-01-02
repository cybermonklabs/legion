package serviceside

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/rolemove/atleader"
)

const comparisons = 20

type shelf struct {
	from   atleader.Stream
	prefix string
	keeps  int

	last   uint64
	lastAt time.Time
	held   map[string][]atleader.Found
}

func newShelf(from atleader.Stream, prefix string, keeps int) *shelf {
	return &shelf{from: from, prefix: prefix, keeps: keeps, held: map[string][]atleader.Found{}}
}

func (s *shelf) newest(subject string) (atleader.Found, bool) {
	values := s.held[subject]
	if len(values) == 0 {
		return atleader.Found{}, false
	}
	return values[len(values)-1], true
}

func (s *shelf) catchUp(ctx context.Context, shows func() bool) (listed atleader.State, lost []string, err error) {
	var patience atleader.Patience
	for compared := 0; ; {
		if err := s.readOn(ctx); err != nil {
			return listed, nil, err
		}
		if !shows() {
			if err := s.readBehind(ctx); err != nil && ctx.Err() == nil {
				return listed, nil, err
			}
		}
		if !shows() {
			if err := patience.Pause(ctx); err != nil {
				return listed, nil, fmt.Errorf("the leader of %s shows nothing of a cutoff that it confirmed before: %w", s.from.Name, err)
			}
			continue
		}
		if listed, err = s.from.Count(ctx, ">"); err != nil {
			return listed, nil, err
		}
		differs := s.differs(listed)
		if differs == nil {
			if lost, err = s.lacking(ctx, listed); err == nil {
				return listed, lost, nil
			}
			if !errors.Is(err, errChanges) {
				return listed, nil, err
			}
			differs = err
		}
		if compared++; compared == comparisons {
			*s = *newShelf(s.from, s.prefix, s.keeps)
			return listed, nil, differs
		}
		if atleader.Pause(ctx) != nil {
			return listed, nil, differs
		}
	}
}

func (s *shelf) readOn(ctx context.Context) error {
	for {
		f, err := s.from.Next(ctx, s.last+1, s.prefix+">")
		if atleader.NoMessage(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s is read up to %d: %w", s.from.Name, s.last, err)
		}
		if f.Seq <= s.last {
			return fmt.Errorf("the leader of %s answered with message %d, which was not asked for", s.from.Name, f.Seq)
		}
		s.hold(f)
		s.last, s.lastAt = f.Seq, f.At
	}
}

func (s *shelf) readBehind(ctx context.Context) error {
	if s.keeps > 1 {
		return nil
	}
	listed, err := s.from.Count(ctx, ">")
	if err != nil {
		return err
	}
	if s.differs(listed) != nil {
		return nil
	}
	if _, err = s.lacking(ctx, listed); errors.Is(err, errChanges) {
		return nil
	}
	return err
}

func (s *shelf) hold(f atleader.Found) {
	values := append(s.held[f.Subject], f)
	s.held[f.Subject] = values[max(0, len(values)-s.keeps):]
}

func (s *shelf) differs(listed atleader.State) error {
	if listed.Last < s.last {
		return fmt.Errorf("the leader of %s ends at message %d, and %d was read", s.from.Name, listed.Last, s.last)
	}
	total := uint64(0)
	for _, count := range listed.Subjects {
		total += count
	}
	if total != listed.Messages {
		return fmt.Errorf("the leader of %s counts %d messages, and its list has %d", s.from.Name, listed.Messages, total)
	}
	for subject, values := range s.held {
		switch count := int(listed.Subjects[subject]); {
		case count == 0:
			delete(s.held, subject)
		case count < len(values):
			s.held[subject] = values[len(values)-count:]
		}
	}
	return nil
}

var errChanges = errors.New("the store changes while it is read")

func (s *shelf) lacking(ctx context.Context, listed atleader.State) (lost []string, err error) {
	lacks := maps.Clone(listed.Subjects)
	maps.DeleteFunc(lacks, func(subject string, count uint64) bool { return uint64(len(s.held[subject])) == count })
	for subject, count := range lacks {
		f, err := s.from.Last(ctx, subject)
		switch {
		case err == nil && f.Seq > listed.Last && s.keeps == 1:
			delete(listed.Subjects, subject)
		case err == nil && s.keeps == 1:
			s.hold(f)
		case err == nil:
			return nil, fmt.Errorf("%w: %s lists %d values of %s, and %d were read", errChanges, s.from.Name, count, subject, len(s.held[subject]))
		case atleader.NoMessage(err):
			again, err := s.from.Count(ctx, subject)
			if err != nil {
				return nil, err
			}
			switch {
			case again.Subjects[subject] > 0:
				lost = append(lost, subject)
			case again.Last < listed.Last:
				return nil, fmt.Errorf("%w: %s ends at message %d, and its list before that at %d", errChanges, s.from.Name, again.Last, listed.Last)
			default:
				delete(listed.Subjects, subject)
			}
		default:
			return nil, err
		}
	}
	if len(lacks) > 0 && s.keeps == 1 {
		s.last, s.lastAt = listed.Last, listed.LastAt
	}
	slices.Sort(lost)
	return lost, nil
}
