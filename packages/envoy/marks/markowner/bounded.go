package markowner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/marks"
)

// recordAnswersWithin is the deadline of each call to the owner's record. A pass loads each row three times, and a fourth
// time while complete is missing, so one that never answers takes 15 or 20 of its 30 seconds.
const recordAnswersWithin = 5 * time.Second

// errNoAnswer is wrapped by the error of a call to the record that ran out of time. Such a call can have landed all the
// same, so the loop reads the row again before it decides anything about its agent.
var errNoAnswer = errors.New("markowner: the owner's record gave no answer")

// bounded gives each call to the owner's record a deadline of its own. Run has none, and a row that never answers would
// hold back every wake behind it.
type bounded struct{ records Records }

type boundedRow struct{ Row }

// within makes call with that deadline. What a call says after it is only told: a conflict that comes late is no reason
// to try again at once.
func within(ctx context.Context, call func(context.Context) error) error {
	bound, cancel := context.WithTimeout(ctx, recordAnswersWithin)
	defer cancel()
	err := call(bound)
	if err != nil && bound.Err() != nil && ctx.Err() == nil {
		return fmt.Errorf("%w within %s: %w: %s", errNoAnswer, recordAnswersWithin, bound.Err(), err)
	}
	return err
}

func (b bounded) Sessions(ctx context.Context) (sessions []string, err error) {
	err = within(ctx, func(ctx context.Context) error {
		sessions, err = b.records.Sessions(ctx)
		return err
	})
	return sessions, err
}

func (b bounded) Load(ctx context.Context, session string) (row Row, isKnown bool, err error) {
	err = within(ctx, func(ctx context.Context) error {
		row, isKnown, err = b.records.Load(ctx, session)
		return err
	})
	if err != nil || !isKnown {
		return nil, false, err
	}
	return boundedRow{row}, true, nil
}

func (r boundedRow) Save(ctx context.Context, agent marks.Agent, why string) error {
	return within(ctx, func(ctx context.Context) error { return r.Row.Save(ctx, agent, why) })
}
