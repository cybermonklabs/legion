package events

import (
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Package recipients imports no package of the server.
var staticRecipientRules = recipients.Rules{
	MentionSession:           model.MentionSessionSQL,
	MentionAbandoned:         model.MentionAbandonedSQL,
	RoleRoutePattern:         model.RoleRoutePattern,
	SessionRoutePattern:      model.SessionRoutePattern,
	PersonWordsTypes:         model.PersonWordsEventTypesSQL,
	RoleSubjectPrefix:        contracts.RoleTopicPrefix,
	MaxSessionAddresseeBytes: store.MaxSessionAddresseeBytes,
	MaxRoleSubjectBytes:      model.MaxRoleSubjectBytes,
}

// The statement finds the event as store.LatestEventID, so it is queued right after
// the event's insert, before anything else can append, and it reads the rows that
// decide the recipients as the transaction's earlier statements left them. payload
// is the JSON the insert stores, of which the arms read only fields that the insert
// stores as given.
func (b *Broker) queueStaticRecipients(batch *store.WriteBatch, event model.Event, payload []byte) error {
	decoded, err := recipients.DecodePayload(payload)
	if err != nil {
		return err
	}
	var args []any
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	statement, ok := recipients.Statement(recipients.Event{
		Type: event.Type, Notify: event.Notify, ActorKind: event.Actor.Kind, ActorID: event.Actor.ID,
		IssueKey: event.IssueKey, ArtifactID: event.ArtifactID, Payload: decoded,
	}, staticRecipientRules, store.LatestEventID, bind)
	if !ok {
		return nil
	}
	batch.Queue("record the event's static recipients", statement, args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var id int64
			var issue, route string
			if err := rows.Scan(&id, &issue, &route); err != nil {
				return err
			}
			b.log().Warn("dispatch: the route of an event's issue does not parse or names an addressee past its bound, so the route reaches nobody",
				"event_id", id, "issue", issue, "route", route)
		}
		return nil
	})
	return nil
}
