package serviceside

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/rolemove/atleader"
)

const questionsForOne = 2

type outcomes struct {
	from  atleader.Stream
	last  uint64
	known map[string]noted
}

func newOutcomes(from atleader.Stream) *outcomes {
	return &outcomes{from: from, known: map[string]noted{}}
}

func (o *outcomes) forget(last uint64) {
	o.last, o.known = last, map[string]noted{}
}

func (o *outcomes) catchUp(ctx context.Context) error {
	listed, err := o.from.Count(ctx, "")
	for compared := 1; err == nil && listed.Last < o.last; compared++ {
		behind := fmt.Errorf("the leader of %s ends at message %d, and %d was read", o.from.Name, listed.Last, o.last)
		if compared == comparisons {
			o.forget(0)
			return behind
		}
		if atleader.Pause(ctx) != nil {
			return behind
		}
		listed, err = o.from.Count(ctx, "")
	}
	if err != nil {
		return err
	}
	for o.last < listed.Last {
		if listed.Last-o.last > uint64(questionsForOne*len(o.known)) {
			o.forget(listed.Last)
			break
		}
		f, err := o.from.Next(ctx, o.last+1, outcomeSubjects+">")
		if atleader.NoMessage(err) {
			o.forget(listed.Last)
			break
		}
		if err != nil {
			return fmt.Errorf("%s is read up to %d: %w", o.from.Name, o.last, err)
		}
		if f.Seq <= o.last {
			return fmt.Errorf("the leader of %s answered with message %d, which was not asked for", o.from.Name, f.Seq)
		}
		id := strings.TrimPrefix(f.Subject, outcomeSubjects)
		if before, asked := o.known[id]; asked && before.revision < f.Seq {
			o.known[id] = notedIn(f)
		}
		o.last = f.Seq
	}
	for id, said := range o.known {
		if said.revision > 0 && said.revision < listed.First {
			o.known[id] = noted{}
		}
	}
	return nil
}

func (o *outcomes) bringUp(ctx context.Context, wanted map[string]bool, ask func(context.Context, string) (noted, error)) error {
	if len(wanted) == 0 {
		return nil
	}
	if err := o.catchUp(ctx); err != nil {
		return err
	}
	maps.DeleteFunc(wanted, func(id string, _ bool) bool { _, asked := o.known[id]; return asked })
	var mu sync.Mutex
	asks, ctx := errgroup.WithContext(ctx)
	asks.SetLimit(atOnce)
	for id := range wanted {
		asks.Go(func() error {
			said, err := ask(ctx, id)
			if err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			o.known[id] = said
			return nil
		})
	}
	return asks.Wait()
}
