package outbox

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// topicSendID is the Nats-Msg-Id of a topic send, or of the stand-in sent in its place, under its
// row's form. A stand-in carries its send's topic, so it goes under the id of the send it replaces.
func topicSendID(row formedRow, item contracts.Envelope) string {
	if id := newFormID(row, item); id != "" {
		return id
	}
	return bus.StoredMsgID(item)
}

// predictForms answers the form recordForms would record for each row now, writing nothing.
func predictForms(ctx context.Context, db store.Queryer, ids []int64) (map[int64]formedRow, error) {
	read, err := db.Query(ctx, `
		select e.id, coalesce(m.message_id_form, `+deciding+`), m.message_id_value
		from events e left join event_message_ids m on m.event_id = e.id
		where e.id = any($1::bigint[])
	`, ids)
	if err != nil {
		return nil, fmt.Errorf("predict the topic sends' message ID forms: %w", err)
	}
	defer read.Close()
	forms := make(map[int64]formedRow, len(ids))
	for read.Next() {
		var id int64
		var form int16
		var value uuid.NullUUID
		if err := read.Scan(&id, &form, &value); err != nil {
			return nil, fmt.Errorf("predict the topic sends' message ID forms: %w", err)
		}
		forms[id] = formedRow{form: idForm(form), value: value.UUID}
	}
	if err := read.Err(); err != nil {
		return nil, fmt.Errorf("predict the topic sends' message ID forms: %w", err)
	}
	return forms, nil
}
