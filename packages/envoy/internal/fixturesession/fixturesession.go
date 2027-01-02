// Package fixturesession puts sessions on the NATS server of a test or a rig as the read service leaves them
// there: the last list of each in the log, its presence, and the record that the service keeps of itself. It
// is for a rig whose subject is the listener or Dispatch, which then see sessions that no agent runs. Nothing
// takes the mail of such a session, so a rig reads it in the log.
package fixturesession

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// BeatEvery is how often a rig repeats Beat and Hear: less than the 90 seconds after which readers of the
// service's record take the service for away.
const BeatEvery = 30 * time.Second

const onBehalfOf = "person:fixture@example.com"

// Session is one session. Projects are the private projects that it may see, and none gives the rights of a
// session without a project.
type Session struct {
	native.Presence
	Projects []string
	Topics   []string
}

// New gives a session with each field that the presence of a running session holds, and every delivery mode.
func New(sessionID string, topics ...string) Session {
	return Session{
		Presence: native.Presence{
			SessionID: sessionID, ClientInstanceID: sessionID + "-1", Plugin: "fixture", PluginVersion: "0.0.0",
			MachineID: "fixture", Host: "fixture", Dir: "/fixture/" + sessionID, Title: "Fixture session " + sessionID,
			Capabilities: []string{"aside", "btw", "steer"},
		},
		Topics: topics,
	}
}

func (s Session) scope() native.CanonicalScope {
	scope := native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: onBehalfOf}
	if len(s.Projects) > 0 {
		scope.Scope, scope.Projects, scope.Owner, scope.BindingGeneration = native.RoleScopeNamed, s.Projects, "fixture", 1
	}
	return scope
}

// List stores the session's list as its last one. The log has to be there already, with the lists' subjects.
func (s Session) List(ctx context.Context, conn *nats.Conn) error {
	scope := s.scope()
	contextID, err := native.ContextID(s.SessionID, native.NewContextAuthority(
		scope.Scope, false, scope.Projects, scope.Owner, scope.BindingGeneration, scope.OnBehalfOf, ""))
	if err != nil {
		return fmt.Errorf("name the context of session %s: %w", s.SessionID, err)
	}
	rights, err := native.EncodeTokenAnswer(scope)
	if err != nil {
		return fmt.Errorf("encode the rights of session %s: %w", s.SessionID, err)
	}
	write := id.New()
	header, body, err := listentry.Encode(listentry.Entry{Write: write, Count: 1, List: listentry.List{
		ContextID: contextID, ListID: write, Scope: rights, Topics: append([]string{}, s.Topics...), TakenOff: map[string][]string{},
	}})
	if err != nil {
		return fmt.Errorf("encode the list of session %s: %w", s.SessionID, err)
	}
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	if _, err := js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + s.SessionID, Header: header, Data: body}, nats.Context(ctx)); err != nil {
		return fmt.Errorf("store the list of session %s: %w", s.SessionID, err)
	}
	return nil
}

// Beat stores the session's presence, as each heartbeat of a session does.
func (s Session) Beat(ctx context.Context, conn *nats.Conn) error {
	_, err := presence.Write(ctx, conn, s.SessionID, s.Presence)
	return err
}

// End removes the session's presence, as the last heartbeat of a session does.
func (s Session) End(ctx context.Context, conn *nats.Conn) error {
	return presence.End(ctx, conn, s.SessionID, s.ClientInstanceID)
}

// Hear stores the record of a read service that has heard every session for an hour, so that a session with
// no presence counts as gone. It is for a server where no read service runs.
func Hear(ctx context.Context, conn *nats.Conn) error {
	now := time.Now()
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-session.GoneHorizon), Previous: now})
	if err != nil {
		return err
	}
	_, err = kvpublish.Put(ctx, conn, "$KV."+native.PresenceBucket+"."+native.ReadServiceKey, record)
	return err
}
