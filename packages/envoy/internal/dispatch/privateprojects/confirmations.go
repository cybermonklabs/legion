package privateprojects

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionDatabases is the privacy store that closes a private project's session database to everybody outside the
// project. A switch to private waits for its acknowledgement where DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY or
// DISPATCH_PRIVACY_STORES names it, and for no other store's.
const SessionDatabases = "session-databases"

const (
	listWait      = 10 * time.Second
	listenersRead = 3 * time.Second
	readAgain     = time.Second
)

var (
	errNotListed = errors.New("the private-projects bucket does not hold the project's newest switch in time")
	errNotHeld   = errors.New("the project's session database has not confirmed its newest switch to private in time")
)

// Confirmations is what Dispatch waits for before it answers a person's switch to private: that every listener has had
// 3 seconds to read the project's newest switch from the private-projects bucket (cmd/listener reads it again every 2
// seconds), and, where SessionDatabases is set, that the store of that name has acknowledged the same switch. List is
// the process's Writer, which says what the bucket holds. A Dispatch without NATS has none and waits for no listener.
type Confirmations struct {
	DB               store.Queryer
	List             *Writer
	SessionDatabases bool

	listWait      time.Duration
	listenersRead time.Duration
}

// Await waits for the confirmations of project's newest switch to private, and says what the project is then:
// model.ProjectPrivate, or model.ProjectPublic at once where the database says so. For a private project, unlisted and
// unheld say why the list and the session database do not confirm that switch. Each is nil where it does, and where
// nothing waits for it.
//
// Each look reads the database once and judges both by the newest switch of that read, so a switch by somebody else
// counts for both. There is a look each second and after each pass of List: the passes alone would not do, since none
// ends while NATS is out of reach. The list has 10 seconds from the look that first read the newest switch, and the
// session database has the whole wait, neither longer than until. While the wait goes on for one of them, the other can
// still come. A list that holds the switch by then always gets the listeners' 3 seconds, and it gets them again once it
// has lost the switch and holds it again, also where the database did not answer meanwhile.
//
// A read that fails, or that the database does not answer within a second, confirms nothing and ends nothing. The next
// look reads again, and once the time is over the last read that succeeded says what is missing. Whatever happens, the
// wait ends 4 seconds after until at the latest, or 4 seconds after its start where until is over by then.
func (c Confirmations) Await(ctx context.Context, project string, until time.Time) (visibility string, unlisted, unheld error) {
	wait, read := cmp.Or(c.listWait, listWait), cmp.Or(c.listenersRead, listenersRead)
	last := time.Now().Add(max(time.Until(until), 0) + read + readAgain)
	ctx, cancel := context.WithDeadline(ctx, last)
	defer cancel()
	listEnd := func(from time.Time) time.Time {
		if end := from.Add(wait); end.Before(until) {
			return end
		}
		return until
	}
	if c.SessionDatabases {
		unheld = errNotHeld
	}
	newest, listBy := int64(-1), listEnd(time.Now())
	var readBy time.Time
	for {
		var listed map[string]int64
		var passed <-chan struct{}
		if c.List != nil {
			listed, passed = c.List.lastListed()
		}
		found, private, held, err := c.read(ctx, project)
		now := time.Now()
		if err == nil {
			if !private {
				return model.ProjectPublic, nil, nil
			}
			if found != newest {
				newest, listBy, readBy = found, listEnd(now), time.Time{}
			}
			if readBy.IsZero() {
				readBy = now.Add(read)
			}
			unheld = nil
			if c.SessionDatabases && !held {
				unheld = errNotHeld
			}
		}
		if newest <= 0 || listed[project] != newest {
			readBy = time.Time{}
		}

		var left time.Duration
		switch {
		case c.List == nil:
		case readBy.IsZero():
			unlisted, left = errNotListed, listBy.Sub(now)
		case now.Before(readBy):
			unlisted, left = errNotListed, readBy.Sub(now)
		case err == nil:
			unlisted = nil
		case unlisted != nil:
			left = last.Sub(now)
		}
		if more := until.Sub(now); unheld != nil && more > 0 && (left <= 0 || more < left) {
			left = more
		}
		if left <= 0 {
			return model.ProjectPrivate, unread(unlisted, err), unread(unheld, err)
		}
		select {
		case <-passed:
		case <-clock.Real().After(min(readAgain, left)):
		case <-ctx.Done():
			return model.ProjectPrivate, unread(unlisted, err), unread(unheld, err)
		}
	}
}

func (c Confirmations) read(ctx context.Context, project string) (newest int64, private, held bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, readAgain)
	defer cancel()
	return access.ReadPrivacyHeld(ctx, c.DB, project, SessionDatabases)
}

func unread(missing, err error) error {
	if missing == nil || err == nil {
		return missing
	}
	return fmt.Errorf("%w; the last look at the database failed: %w", missing, err)
}
