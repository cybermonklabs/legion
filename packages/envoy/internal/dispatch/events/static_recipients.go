package events

import (
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/followrows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/recipients"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// StaticRecipientsRules is model's rules and the rows of asks' followers as package recipients
// reads them, since that package imports no package of the server: the one value every caller of
// recipients.Arms and recipients.Statement passes.
var StaticRecipientsRules = recipients.Rules{
	MentionSession:      model.MentionSessionSQL,
	MentionTaken:        func(row string) string { return row + ".state in " + model.DeliveryTakenStatesSQL },
	PersonWords:         model.PersonWordsSQL,
	RoleRoutePattern:    model.RoleRoutePattern,
	SessionRoutePattern: model.SessionRoutePattern,
	AskFollowers:        followrows.Unchecked,
}

// The statement finds the event as store.LatestEventID, so it is queued right after
// the event's insert, before anything else can append, and it reads the rows that
// decide the recipients as the transaction's earlier statements left them. payload
// is the JSON the insert stores, of which the arms read only fields that the insert
// stores as given. An event no arm can take (recipients.MayAdmitArm) gets no statement,
// and its payload is not decoded.
func (b *Broker) queueStaticRecipients(batch *store.WriteBatch, event model.Event, payload []byte) error {
	if !recipients.MayAdmitArm(event.Type, event.Notify) {
		return nil
	}
	decoded, err := recipients.DecodePayload(payload)
	if err != nil {
		return err
	}
	var args []any
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	statement, ok, err := recipients.Statement(recipients.Event{
		Type: event.Type, Notify: event.Notify, ActorKind: event.Actor.Kind, ActorID: event.Actor.ID,
		IssueKey: event.IssueKey, ArtifactID: event.ArtifactID, Payload: decoded,
	}, StaticRecipientsRules, store.LatestEventID, bind)
	if err != nil || !ok {
		return err
	}
	batch.Queue("record the event's static recipients", statement, args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var id int64
			var bytes int
			var issue, reason, route string
			if err := rows.Scan(&id, &issue, &reason, &bytes, &route); err != nil {
				return err
			}
			if route != "" {
				b.log().Warn("dispatch: the route of an event's issue does not parse, so the route reaches nobody",
					"event_id", id, "issue", issue, "route", route)
				continue
			}
			b.log().Warn("dispatch: a session id is past Envoy's bound, so the event has no row for the session and reaches it by no static route",
				"event_id", id, "issue", issue, "reason", reason, "bytes", bytes)
		}
		return nil
	})
	return nil
}
