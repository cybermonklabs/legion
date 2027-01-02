package asks

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ID is the id under which the answers of Dispatch list the act.
func (d Decided) ID() string { return strconv.FormatInt(d.Event, 10) }

// At is the time that the ask itself keeps of the act.
func (d Decided) At() time.Time {
	if d.Answer != nil {
		return d.Answer.At
	}
	return d.Decline.At
}

// By is the login of the person who decided.
func (d Decided) By() string {
	if d.Answer != nil {
		return d.Answer.User
	}
	return d.Decline.Actor.ID
}

// DecisionsUnchecked reads what people decided of an ask, the oldest first.
func DecisionsUnchecked(ctx context.Context, q store.Queryer, askID string) ([]Decided, error) {
	var decisions []Decided
	part := DecidedPartUnchecked(`array[$1::text]`, &decisions)
	found, err := q.Query(ctx, `select * from (`+part.Select+`) decisions order by 1`, askID)
	if err != nil {
		return nil, fmt.Errorf("read the decisions of ask %s: %w", askID, err)
	}
	defer found.Close()
	for found.Next() {
		if err := part.Keep(found); err != nil {
			return nil, err
		}
	}
	if err := found.Err(); err != nil {
		return nil, fmt.Errorf("read the decisions of ask %s: %w", askID, err)
	}
	return decisions, nil
}
