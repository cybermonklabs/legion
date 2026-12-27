package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type attemptRequests struct {
	attempt context.Context
	conn    *nats.Conn
}

func (r attemptRequests) ConnectedClusterName() string { return r.conn.ConnectedClusterName() }

func (r attemptRequests) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.attempt, cancel)
	defer func() { stop(); cancel() }()
	if err := r.attempt.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !r.conn.IsConnected() {
		return nil, nats.ErrConnectionClosed
	}
	return bus.RequestConfirmedOnConn(ctx, r.conn, subject, body)
}

type leaderRecords struct {
	requests attemptRequests
	js       nats.JetStreamContext
}

func newLeaderRecords(attempt context.Context, conn *nats.Conn) (*leaderRecords, error) {
	js, err := conn.JetStream(nats.MaxWait(bus.RequestTimeout))
	if err != nil {
		return nil, err
	}
	return &leaderRecords{requests: attemptRequests{attempt, conn}, js: js}, nil
}

func (r *leaderRecords) get(ctx context.Context, bucket, key string) (*nats.RawStreamMsg, error) {
	if err := bus.CheckFilterSubject(key); err != nil {
		return nil, err
	}
	for _, c := range key {
		if c == '*' || c == '>' {
			return nil, errors.New("a record read requires one literal key")
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.requests.attempt, cancel)
	defer func() { stop(); cancel() }()
	if err := r.requests.attempt.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stream, subject := "KV_"+bucket, "$KV."+bucket+"."+key
	read, err := bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: r.requests}, stream, subject, "role_service")
	if errors.Is(err, bus.ErrUnreadableSubject) {
		return nil, fmt.Errorf("%w: %w", rolelease.ErrUnreadableSubject, err)
	}
	if err != nil {
		return nil, err
	}
	if !read.Listed || read.Marker {
		return nil, nats.ErrKeyNotFound
	}
	message, err := r.js.GetMsg(stream, read.Seq, nats.Context(ctx))
	if err != nil {
		return nil, err
	}
	if message.Subject != subject || message.Sequence != read.Seq || message.Time.IsZero() {
		return nil, errors.New("the leader returned another record or no stored time")
	}
	for _, name := range []string{"Status", "KV-Operation", "Nats-Marker-Reason", nats.JSStream, nats.JSSubject, nats.JSSequence, nats.JSTimeStamp, "Nats-Stream-Source"} {
		if message.Header.Get(name) != "" {
			return nil, fmt.Errorf("record %s carries a server-written or operation header", key)
		}
	}
	if err := r.requests.attempt.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return message, nil
}

type legacyReader struct {
	*leaderRecords
	roles.Windows
}

func (r *legacyReader) RoleClaim(ctx context.Context, role string) (store.RoleClaim, error) {
	message, err := r.get(ctx, bus.RoleClaimBucket, role)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return store.RoleClaim{}, nil
	}
	if err != nil {
		return store.RoleClaim{}, err
	}
	claim, err := store.DecodeRoleClaim(message.Data)
	if err != nil {
		return store.RoleClaim{}, err
	}
	claim.Revision = message.Sequence
	return claim, nil
}

func (r *legacyReader) Holder(ctx context.Context, sid string) (session.SessionEntry, error) {
	message, err := r.get(ctx, bus.SessionBucket, sid)
	if err != nil {
		return session.SessionEntry{}, err
	}
	return session.DecodeEntry(sid, message.Data)
}

func (r *legacyReader) LastSeen(string) int64 { return 0 }

func (r *legacyReader) resolve(ctx context.Context, role string) (*rolelease.HolderSnapshot, error) {
	resolved, err := roles.ResolveHolder(ctx, r, r, role)
	if err != nil {
		return nil, err
	}
	if resolved.State == roles.Unclaimed {
		return nil, nil
	}
	return &rolelease.HolderSnapshot{Session: resolved.Holder, Process: resolved.HolderClientInstanceID, State: rolelease.HolderState(resolved.HolderState)}, nil
}

type presenceReader struct{ *leaderRecords }

func (r presenceReader) Read(ctx context.Context, sid, process string) (rolelease.PresenceRecord, error) {
	key, err := native.PresenceKey(sid, process)
	if err != nil {
		return rolelease.PresenceRecord{}, err
	}
	message, err := r.get(ctx, native.PresenceBucket, key)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return rolelease.PresenceRecord{}, rolelease.ErrNotFound
	}
	if err != nil {
		return rolelease.PresenceRecord{}, err
	}
	record, err := native.DecodePresence(message.Data)
	if err != nil {
		return rolelease.PresenceRecord{}, err
	}
	if record.SessionID != sid || record.ClientInstanceID != process {
		return rolelease.PresenceRecord{}, errors.New("presence record does not name its key's session and process")
	}
	return rolelease.PresenceRecord{Session: sid, ClientInstanceID: process, StoredAt: message.Time}, nil
}

func publicProjectsOn(attempt context.Context, values Values, timer clock.Clock) func(context.Context, string) (bool, error) {
	if values.ProjectAccessMode == projectAccessNamedOnly {
		return nil
	}
	account := ciphertoken.NewAccountToken("ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", values.ProjectAccessTokenFile)
	httpClient := projectAccessHTTPClient(values)
	context.AfterFunc(attempt, httpClient.CloseIdleConnections)
	access := projectaccess.NewOn(timer, values.ProjectAccessURL, account, httpClient)
	return func(ctx context.Context, project string) (bool, error) {
		ctx, cancel := timer.WithTimeout(ctx, projectaccess.RelayedReadBound)
		stop := context.AfterFunc(attempt, cancel)
		defer func() { stop(); cancel() }()
		if err := attempt.Err(); err != nil {
			return false, err
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		public, err := access.Public(projectaccess.Fresh(ctx), project)
		if err != nil {
			return false, err
		}
		if err := attempt.Err(); err != nil {
			return false, err
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return public, nil
	}
}

func roleWake(ctx context.Context, record rolelease.SendRecord) (string, []byte, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if !record.WakePending || record.WakeID == "" {
		return "", nil, errors.New("the SEND record has no pending wake identity")
	}
	report := struct {
		Kind string `json:"kind"`
		Role string `json:"role,omitempty"`
		At   int64  `json:"at"`
		Kept bool   `json:"kept,omitempty"`
	}{Kind: "role_message", Role: record.Role, At: record.CreatedAt.UnixMilli(), Kept: true}
	payload, err := json.Marshal(report)
	if err != nil {
		return "", nil, err
	}
	item := contracts.Envelope{
		EventID: record.WakeID, Source: "envoy", SourceEventID: record.WakeID,
		Topic: bus.LegionWakeTopic, DedupeKey: record.WakeID, IssuedAt: report.At,
		PayloadSummary: "legion wake: " + report.Kind + " " + record.Role, Payload: string(payload), TraceID: record.WakeID,
	}
	if err := item.Validate(); err != nil {
		return "", nil, err
	}
	body, err := json.Marshal(item)
	return bus.LegionWakeTopic, body, err
}

func legacyOn(records *leaderRecords, timer clock.Clock) *legacyReader {
	return &legacyReader{leaderRecords: records, Windows: roles.Windows{Live: session.LiveWindow, Horizon: session.GoneHorizon, Now: timer.Now}}
}

var _ rolelease.Presence = presenceReader{}
var _ roles.ClaimStore = (*legacyReader)(nil)
var _ roles.SessionLookup = (*legacyReader)(nil)

// MarkEvidenceFrom qualifies evidence for the role decisions. A mark record names no session, so the
// caller passes the session and the mode that it read with; only a fresh read's own fence can take a
// role.
func MarkEvidenceFrom(session string, evidence jsstore.MarkEvidence, mode jsstore.MarkReadMode) rolelease.MarkEvidence {
	mark := rolelease.MarkEvidence{Session: session}
	switch mode {
	case jsstore.MarkReadFresh:
		mark.Basis = rolelease.MarkDecisionFence
	case jsstore.MarkReadCached, jsstore.MarkReadWithhold:
		mark.Basis = rolelease.MarkFenced
	default:
		return rolelease.MarkEvidence{}
	}
	if evidence.Origin.Fence == 0 {
		mark.Basis = rolelease.MarkUnqualified
		return mark
	}
	switch {
	case evidence.Record != nil && evidence.Record.Ended != nil:
		mark.State = rolelease.MarkEnded
	case evidence.Record != nil:
		mark.State = rolelease.MarkStanding
	case evidence.Absent:
		mark.State = rolelease.MarkAbsentConfirmed
	}
	return mark
}
