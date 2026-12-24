//go:build natslive

package fanouttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrOperatorEndRefused is the operator end command's refusal of an end whose --mark and --binding
// the record of the session still names, at that N or a higher one: the record's own end applies.
var ErrOperatorEndRefused = errors.New("fanouttest: the record names that binding at that N or a higher one")

// operatorWait is how long the operator waits for the stream's answer to its put.
const operatorWait = 10 * time.Second

// Operator stands in for INFRA-7057's operator end command with --mark <N> --actor <uid> --binding
// <generation>, all three taken from fan-out's log line: it puts the operator's end key,
// end.<owner>.<sid>.op, from nativeaccounts.EndToolAccount's connection through its one import, by
// a compare-and-set that carries Nats-Expected-Last-Subject-Sequence alone. It reads the record and
// the key's last sequence as the operator of the buckets' account, since ENDTOOL imports nothing
// else.
type Operator struct {
	conn *natsgo.Conn
	ops  Operators
}

// NewOperator is the operator end command on member, connected as ENDTOOL's user until the test
// ends, reading as ops.
func NewOperator(t testing.TB, rig *Rig, member int, ops Operators) *Operator {
	t.Helper()
	return &Operator{conn: rig.Connect(t, member, rig.EndTool), ops: ops}
}

// End ends owner's mark of sid with an end (b) at mark of binding, naming actor and binding in
// place of any record's: where the direct get of mark.<sid> finds no record, or one that names
// another binding or another N, it puts the end at the .op key's last sequence, 0 where none
// stands, and returns the stored sequence; where the record names binding at mark or a higher N it
// refuses (ErrOperatorEndRefused). A put the stream refuses, a compare-and-set whose sequence
// another put passed among them, is its error.
func (o *Operator) End(ctx context.Context, owner, sid string, mark uint64, actor string, binding uint64) (uint64, error) {
	marks := "KV_" + native.MarksBucket
	stream, err := o.ops.JetStream(marks).Stream(ctx, marks)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", marks, err)
	}
	stored, err := stream.GetLastMsgForSubject(ctx, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid)
	switch {
	case errors.Is(err, jetstream.ErrMsgNotFound):
	case err != nil:
		return 0, fmt.Errorf("read the record of %s: %w", sid, err)
	default:
		record, err := native.DecodeMarkRecord(stored.Data)
		if err == nil && record.BindingGeneration == binding && record.N >= mark {
			return 0, fmt.Errorf("%w: %s's record names binding %d at N %d", ErrOperatorEndRefused, sid, record.BindingGeneration, record.N)
		}
	}
	key, err := native.MarkEndKey(owner, sid, true)
	if err != nil {
		return 0, err
	}
	subject := "$KV." + native.EndsBucket + "." + key
	ends := "KV_" + native.EndsBucket
	var last uint64
	msg, err := o.ops.Leader(ends).LastBySubject(ctx, ends, subject)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
	case err != nil:
		return 0, fmt.Errorf("read %s's last sequence: %w", subject, err)
	default:
		last = msg.Sequence
	}
	value, err := native.EncodeMarkEnd(native.MarkEnd{Kind: native.MarkEndCaseB, N: mark, Actor: actor, BindingGeneration: binding})
	if err != nil {
		return 0, err
	}
	answer, err := o.conn.RequestMsg(&natsgo.Msg{Subject: subject, Header: natsgo.Header{jetstream.ExpectedLastSubjSeqHeader: []string{strconv.FormatUint(last, 10)}}, Data: value}, operatorWait)
	if err != nil {
		return 0, fmt.Errorf("put %s at its last sequence %d: %w", subject, last, err)
	}
	var ack struct {
		jetstream.PubAck
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &ack); err != nil {
		return 0, fmt.Errorf("the answer to the put of %s: %s: %w", subject, answer.Data, err)
	}
	if ack.Error != nil {
		return 0, fmt.Errorf("put %s at its last sequence %d: %w", subject, last, ack.Error)
	}
	return ack.Sequence, nil
}
