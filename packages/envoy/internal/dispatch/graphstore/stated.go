package graphstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// KindComponent is the kind of a component of the architecture, whose id is <project>/<component id>.
	KindComponent = "component"
	// KindURL is the kind of an address outside Dispatch, whose id is the address.
	KindURL = "url"
	// TupleHasAddress says that an issue has an address outside Dispatch.
	TupleHasAddress = "has_address"
)

// StatedLink is a link that somebody sets on an issue and ends, with the kind of its far end. The
// table stated_links holds each one that holds now. The trigger stated_links_keep keeps it there,
// and its condition names the same three links.
type StatedLink struct {
	kind   LinkKind
	toKind string
}

var (
	// StatedNeeds says that the issue waits for the issue whose key is the far end.
	StatedNeeds = StatedLink{kind: LinkNeeds, toKind: KindIssue}
	// StatedAffects says that the issue belongs to the component <project>/<component id>.
	StatedAffects = StatedLink{kind: LinkAffects, toKind: KindComponent}
	// StatedAddress says that the issue has the address, outside Dispatch, that is the far end. One
	// address belongs to one issue.
	StatedAddress = StatedLink{kind: LinkHasAddress, toKind: KindURL}
)

// StatedWrite is what a save says about the links of one kind of an issue. Each far end of Add
// holds after it, and none of End does. With Only, no far end outside Add holds, and End is not read.
type StatedWrite struct {
	Link  StatedLink
	Issue string
	Add   []string
	End   []string
	Only  bool
	Who   model.Actor
	At    time.Time
}

// StatedChange is what WriteStated added and ended. A far end that held already and still holds is
// in neither.
type StatedChange struct {
	Added, Ended []string
	rows         []int64
}

// Changed says whether the write appended a row.
func (c StatedChange) Changed() bool { return len(c.rows) > 0 }

// AddressTakenError answers a write of an address that another issue has. Addresses names each such
// address, and is empty where the other issue took one while this write ran. It names no issue,
// because the writer may not see it.
type AddressTakenError struct{ Addresses []string }

func (e *AddressTakenError) Error() string {
	if len(e.Addresses) == 0 {
		return "another issue took an address of this write while it ran"
	}
	return "another issue has " + strings.Join(e.Addresses, ", ")
}

const statedAddressKey = "stated_links_address"

// WriteStated makes the links of write's kind on write's issue what write says, and appends to the
// graph only what changes. The rows name no event until QueueStatedEvent, and no other transaction
// sees them before. lock is the lock of the issue in tx. Call it once for each kind of link in a
// save: one event can neither add nor end one link twice.
//
// After an AddressTakenError that names no address the transaction is over: PostgreSQL takes no
// further statement in it.
func WriteStated(ctx context.Context, tx pgx.Tx, lock store.OwnerLock, write StatedWrite) (StatedChange, error) {
	var change StatedChange
	if err := lock.Covers(tx, store.IssueOwner(write.Issue)); err != nil {
		return change, err
	}
	if err := checkLink(write.Link.kind, KindIssue, write.Issue, write.Link.toKind, ""); err != nil {
		return change, err
	}
	var writers writerEncoder
	who, err := writers.encode(write.Who)
	if err != nil {
		return change, fmt.Errorf("encode the writer of %s %s: %w", write.Link.kind, write.Issue, err)
	}
	var taken []string
	err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("write stated links", writeStatedSQL, write.Issue, write.Link.kind.String(), write.Link.toKind,
			textList(write.Add), textList(write.End), write.Only, write.At, who).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var row *int64
				var far string
				var asserted *bool
				if err := rows.Scan(&row, &far, &asserted); err != nil {
					return err
				}
				switch {
				case row == nil:
					taken = append(taken, far)
				case *asserted:
					change.Added, change.rows = append(change.Added, far), append(change.rows, *row)
				default:
					change.Ended, change.rows = append(change.Ended, far), append(change.rows, *row)
				}
			}
			return rows.Err()
		})
		return nil
	})
	if refused, ok := errors.AsType[*pgconn.PgError](err); ok && refused.Code == pgerrcode.UniqueViolation && refused.ConstraintName == statedAddressKey {
		return StatedChange{}, &AddressTakenError{}
	}
	if err != nil {
		return StatedChange{}, err
	}
	if len(taken) > 0 {
		return StatedChange{}, &AddressTakenError{Addresses: taken}
	}
	return change, nil
}

func textList(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

var writeStatedSQL = `
	with held as materialized (
		select to_id from stated_links
		where from_kind = '` + KindIssue + `' and from_id = $1 and kind = $2 and to_kind = $3
	),
	added as materialized (
		select distinct far.to_id from unnest($4::text[]) as far(to_id)
		where not exists (select from held where held.to_id = far.to_id)
	),
	taken as materialized (
		select other.to_id from stated_links other
		where $2 = '` + TupleHasAddress + `' and other.kind = '` + TupleHasAddress + `' and other.to_id in (select to_id from added)
	),
	changed as (
		select to_id, true as asserted from added
		union all
		select to_id, false from held
		where case when $6::boolean then to_id <> all($4::text[]) else to_id = any($5::text[]) end
	),
	appended as (
		insert into graph_tuples (` + tupleWriteColumns + `)
		select '` + KindIssue + `', $1, $2, $3, changed.to_id, $7::timestamptz, $8::jsonb, 0, null, changed.asserted
		from changed
		where not exists (select from taken)
		order by changed.asserted, changed.to_id
		returning seq, to_id, asserted
	)
	select null::bigint as seq, to_id, null::boolean as asserted from taken
	union all
	select seq, to_id, asserted from appended
	order by seq, to_id
`

// QueueStatedEvent gives the rows of changes the event that b has appended last in its transaction.
// Queue it right behind that event: until then the rows name none.
func QueueStatedEvent(b *store.WriteBatch, changes ...StatedChange) {
	var rows []int64
	for _, change := range changes {
		rows = append(rows, change.rows...)
	}
	if len(rows) == 0 {
		return
	}
	b.Queue("name the event of stated links", `
		update graph_tuples set source_event = `+store.LatestEventID+`
		where seq = any($1) and source_event = 0
	`, rows)
}
