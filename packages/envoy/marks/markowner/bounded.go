package markowner

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/marks"
)

const recordAnswersWithin = 5 * time.Second

var errNoAnswer = errors.New("markowner: the owner's record gave no answer")

type bounded struct{ records Records }

type boundedRow struct{ Row }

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
