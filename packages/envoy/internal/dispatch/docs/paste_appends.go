package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	pasteReads       = 5
	pasteReadTimeout = 5 * time.Second
)

var (
	errPasteBehind    = fmt.Errorf("%w: an edit that adds much text is stored only once its room has read the rows before it", ErrRoomBehindHead)
	errPastesTooLarge = fmt.Errorf("%w: the edits of two processes together take the document past its size limit", ErrServiceUnavailable)
)

func pastesFit(cursor documentCursor, behind bool, updates []BrowserUpdate) error {
	for _, update := range updates {
		switch {
		case !update.pasted:
		case behind:
			return errPasteBehind
		case cursor.tookOthersAfter(update.othersMeasured) && update.instance.text.Load() > pmdoc.MaxDocumentBytes:
			return errPastesTooLarge
		}
	}
	return nil
}

func (a *servicePersistenceAdapter) appendRun(ctx context.Context, room string, class *queuedClass, through uint64) (flush *RoomFlush, started time.Time, err error) {
	for reads := 0; ; reads++ {
		flush = &RoomFlush{service: a.service, room: room, cursor: class.cursor, caller: class}
		started = time.Now()
		if err = a.service.safeDeleteHooks.BeforeAppend(room); err == nil {
			_, err = a.store.AppendRoomFlush(ctx, room, flush, through, class.credit)
		}
		if !errors.Is(err, errPasteBehind) || reads == pasteReads {
			return flush, started, err
		}
		if err := a.service.readRowsBefore(ctx, room, class.instance); err != nil {
			return flush, started, err
		}
	}
}

func (s *Service) readRowsBefore(ctx context.Context, room string, instance *roomInstance) error {
	live := s.srv.GetDoc(room)
	if live == nil || s.instanceOf(live) != instance {
		return errPasteBehind
	}
	rooms, err := s.store.Pool.Rooms()
	if err != nil {
		return err
	}
	ctx, cancel := s.clock.WithTimeout(ctx, pasteReadTimeout)
	defer cancel()
	outcome, err := s.catchUpRoomFromPool(ctx, ctx, rooms, room, live)
	if err == nil && slices.Contains([]catchUpOutcome{catchUpGone, catchUpReplaced}, outcome) {
		return errPasteBehind
	}
	return err
}
