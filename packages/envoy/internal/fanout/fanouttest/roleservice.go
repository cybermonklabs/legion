//go:build natslive

package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MarkState is what the role service reads of a session's mark.<sid> at envoy_session_marks'
// leader.
type MarkState int

const (
	// MarkAbsent is a session with no record.
	MarkAbsent MarkState = iota
	// MarkStanding is a record no end has ended.
	MarkStanding
	// MarkEnded is a record an end has ended.
	MarkEnded
)

func (s MarkState) String() string {
	return [...]string{"absent", "standing", "ended"}[s]
}

// The role service's two series that the turn-on read takes of each replica.
const (
	RolesMarksReaderReady = "envoy_roles_marks_reader_ready"
	RolesLegacyPathRoles  = "envoy_roles_legacy_path_roles"
)

// RoleService stands in for one replica of the role service (INFRA-8538 with INFRA-7055's mark
// change) in the checks' setup, as the rig's role-service user in nativeaccounts.RoleAccount: it
// stores role messages for a role in ENVOY_MAILBOXES, reads a session's mark.<sid> at
// envoy_session_marks' leader as standing, ended or absent, and judges a session's role claim by
// it; and it exports RolesMarksReaderReady and RolesLegacyPathRoles on a registry of its own,
// which the turn-on read scrapes beside fan-out's.
type RoleService struct {
	js       jetstream.JetStream
	client   *bus.Client
	ops      Operators
	registry *metrics.Registry
	ready    *metrics.Gauge
	legacy   *metrics.Gauge
}

// NewRoleService is a replica of the role service on member, connected until the test ends, its
// setup's reads of ENVOY_MAILBOXES made as ops' operator, as the store's tests make them. It reads
// envoy_session_marks' reconcile-gen at the leader once under its grants, and exports
// RolesMarksReaderReady 1 where that read answered, as the release that reads marks exports it only
// after its fenced read answers, and 0 otherwise; RolesLegacyPathRoles starts at 0.
func NewRoleService(t testing.TB, rig *Rig, member int, ops Operators) *RoleService {
	t.Helper()
	conn := rig.Connect(t, member, rig.RoleService)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open the role service's JetStream: %v", err)
	}
	r := &RoleService{js: js, client: &bus.Client{Conn: conn}, ops: ops, registry: metrics.New()}
	r.ready = r.registry.NewGauge(RolesMarksReaderReady, "1 once the role service's fenced read of envoy_session_marks answers under its grants.")
	r.legacy = r.registry.NewGauge(RolesLegacyPathRoles, "The roles the role service holds on the legacy path, read at the leader of the store of the legacy-route claims.")
	marks := "KV_" + native.MarksBucket
	_, err = r.client.LastBySubject(testnats.Context(t), marks, "$KV."+native.MarksBucket+"."+native.ReconcileGenKey)
	if err == nil || errors.Is(err, bus.ErrNoMessage) {
		r.ready.Set(1)
	}
	return r
}

// Registry is the replica's own registry.
func (r *RoleService) Registry() *metrics.Registry { return r.registry }

// SetMarksReaderReady sets RolesMarksReaderReady, which a role fault sets to 0.
func (r *RoleService) SetMarksReaderReady(ready bool) {
	if ready {
		r.ready.Set(1)
	} else {
		r.ready.Set(0)
	}
}

// SetLegacyPathRoles sets RolesLegacyPathRoles, which a role fault sets above 0.
func (r *RoleService) SetLegacyPathRoles(n int64) { r.legacy.Set(n) }

// Mark reads sid's mark.<sid> at envoy_session_marks' leader: absent where the bucket holds no
// record, ended where its record carries an end, standing otherwise. A record it cannot decode is
// an error, which decides nothing.
func (r *RoleService) Mark(ctx context.Context, sid string) (MarkState, error) {
	marks := "KV_" + native.MarksBucket
	msg, err := r.client.LastBySubject(ctx, marks, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return MarkAbsent, nil
	case err != nil:
		return 0, fmt.Errorf("read %s's mark at the leader: %w", sid, err)
	}
	record, err := native.DecodeMarkRecord(msg.Data)
	if err != nil {
		return 0, fmt.Errorf("decode %s's mark: %w", sid, err)
	}
	if record.Ended != nil {
		return MarkEnded, nil
	}
	return MarkStanding, nil
}

// KeepsClaim reports whether the role service keeps sid's role claim while its session is away: a
// standing mark keeps it, and an ended or absent one leaves it to today's rules.
func (r *RoleService) KeepsClaim(ctx context.Context, sid string) (bool, error) {
	state, err := r.Mark(ctx, sid)
	return state == MarkStanding, err
}

// StoreRoleMessage stores a role message for project's role in ENVOY_MAILBOXES, a role copy of a
// message on originSubject that sender sent, under the publication id id, after the role mailbox's
// last message, and returns its sequence.
func (r *RoleService) StoreRoleMessage(ctx context.Context, project, role, originSubject, sender, id string, data []byte) (uint64, error) {
	mailbox, err := native.RoleMailboxSubject(project, role)
	if err != nil {
		return 0, err
	}
	stream, err := r.ops.JetStream(native.MailboxStream).Stream(ctx, native.MailboxStream)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", native.MailboxStream, err)
	}
	var last uint64
	msg, err := r.ops.Leader(native.MailboxStream).LastBySubject(ctx, native.MailboxStream, mailbox)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return 0, fmt.Errorf("read %s's last message: %w", mailbox, err)
	default:
		last = msg.Sequence
	}
	headers, err := native.BuildRoleCopyHeader(native.RoleCopy{
		OriginSubject: originSubject, Sender: sender, PublicationID: native.MsgIDPublicationID(id), OriginProject: project,
		MailboxSubject: mailbox, MailboxStreamID: stream.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey], Predecessor: last,
	})
	if err != nil {
		return 0, fmt.Errorf("build the role copy's header: %w", err)
	}
	header := natsgo.Header(headers.Map())
	header.Set(jetstream.MsgIDHeader, id)
	ack, err := r.js.PublishMsg(ctx, &natsgo.Msg{Subject: mailbox, Header: header, Data: data})
	if err != nil {
		return 0, fmt.Errorf("store the role message on %s: %w", mailbox, err)
	}
	return ack.Sequence, nil
}
