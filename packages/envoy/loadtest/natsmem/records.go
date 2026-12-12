package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
)

// casRecord names a source writer whose records carry no Nats-Msg-Id and whose every write names
// the sequence of its subject's previous message (Nats-Expected-Last-Subject-Sequence). Such a
// record costs stored bytes and makes no duplicate-map entry, so the run counts it as stored and
// never as an ID.
type casRecord int

const (
	noCASRecord casRecord = iota
	// cursorRecord is a kept-lane drain cursor: bus.KeptRoleCursor written with
	// bus.(*Client).PublishCursorAt, as cmd/listener's roleKeepLaneCursor.write writes it.
	cursorRecord
	// takeoverRecord is a takeover or handover record: bus.TakeoverRecord written with
	// bus.(*Client).WriteTakeoverRecordAt, whose body is bus's own takeoverBody.
	takeoverRecord
)

// casRecordOf is member's CAS writer, or noCASRecord for every member that is not a raw record
// with no ID naming one of the two writers.
func casRecordOf(member MixtureMember) casRecord {
	if member.Packet.Envelope != "raw_record" || member.Packet.IDForm != "none" {
		return noCASRecord
	}
	switch {
	case strings.Contains(member.Constructor, "PublishCursorAt"):
		return cursorRecord
	case strings.Contains(member.Constructor, "WriteTakeoverRecord"), strings.Contains(member.Constructor, "WriteHandoverRecord"):
		return takeoverRecord
	}
	return noCASRecord
}

// casLane reports whether subject is on a lane whose writes a CAS chain counts on: a kept-lane
// cursor (default or keep-time) or a takeover or handover record.
func casLane(subject string) bool {
	return strings.HasPrefix(subject, bus.TakeoverSubjectPrefix) ||
		strings.HasPrefix(subject, bus.KeptRoleCursorSubject("")) ||
		strings.HasPrefix(subject, bus.KeptRoleForPrefix) && strings.Contains(subject, ".cursor.")
}

// casRecordValue is the record member's writer stores as the n'th write (from 0) on subject, and
// its encoding. The fixed-width synthetic numbers are the widths the table's canonical bodies
// state: an 8-digit kept, claiming and next sequence, a 13-digit millisecond time.
//
// A handover record is given with its role and previous session empty, as bus's takeoverBody
// stores every handover record (it reads both from the subject), so the encoding here is the
// stored body itself and the writer's own encoder changes nothing. The writer still encodes it.
func casRecordValue(member MixtureMember, subject string, n uint64) (any, []byte, error) {
	var record any
	switch casRecordOf(member) {
	case cursorRecord:
		if !strings.HasPrefix(subject, bus.KeptRoleCursorSubject("")) && !(strings.HasPrefix(subject, bus.KeptRoleForPrefix) && strings.Contains(subject, ".cursor.")) {
			return nil, nil, fmt.Errorf("member %s: a cursor record goes on a kept-lane cursor subject, not %q", member.ID, subject)
		}
		kept := 10_000_000 + n
		record = bus.KeptRoleCursor{Kept: kept, Claiming: kept + 1}
	case takeoverRecord:
		rest, ok := strings.CutPrefix(subject, bus.TakeoverSubjectPrefix)
		tokens := strings.Split(rest, ".")
		if !ok || len(tokens) < 3 {
			return nil, nil, fmt.Errorf("member %s: a takeover record goes on a TakeoverSubject, not %q", member.ID, subject)
		}
		taken := bus.TakeoverRecord{ClaimedAt: syntheticIssuedAt, Next: 10_000_000 + n, HolderSeenAt: syntheticIssuedAt}
		_, handover := bus.TakeoverSuccessor(subject)
		if strings.Contains(member.Constructor, "WriteHandoverRecord") && !handover {
			return nil, nil, fmt.Errorf("member %s: WriteHandoverRecord writes a HandoverSubject, not %q", member.ID, subject)
		}
		if !handover {
			taken.Role, taken.Previous = strings.Join(tokens[:len(tokens)-2], "."), tokens[len(tokens)-2]
		}
		record = taken
	default:
		return nil, nil, fmt.Errorf("member %s (%s) names no CAS record writer", member.ID, member.Constructor)
	}
	data, err := json.Marshal(record)
	return record, data, err
}

// recordWriter writes the CAS records through the producers' own exported writers on a bus
// client, and keeps, for each subject, the sequence its previous write was acknowledged at, which
// the next write on that subject expects. A write the stream refuses for that expectation is the
// run's failure: nothing else writes these subjects (MixtureInput.validate), so a refusal means
// the chain is not what the rig wrote.
type recordWriter struct {
	client *bus.Client
	last   map[string]uint64
	writes map[string]uint64
}

// newRecordWriter connects a bus client to the cluster as the rig's own connection does: with no
// credential and no proxy from the environment, so its writes are the same user's. It honours
// ENVOY_ALLOW_REMOTE_NATS, which bus.Connect needs for a server that is not on this machine.
func (r *rig) newRecordWriter() (*recordWriter, error) {
	lookup := func(name string) (string, bool) {
		if name == bus.AllowRemoteEnvVar {
			return os.LookupEnv(name)
		}
		return "", false
	}
	client, err := bus.Connect(list(r.cfg.NATSURL), bus.WithName("natsmem-records"), bus.WithEnvironment(lookup))
	if err != nil {
		return nil, fmt.Errorf("connect the record writer: %w", err)
	}
	return &recordWriter{client: client, last: map[string]uint64{}, writes: map[string]uint64{}}, nil
}

// write stores member's next record on subject and returns the sequence it was stored at.
func (w *recordWriter) write(ctx context.Context, member MixtureMember, subject string) (uint64, error) {
	previous, n := w.last[subject], w.writes[subject]
	record, data, err := casRecordValue(member, subject, n)
	if err != nil {
		return 0, err
	}
	var stored uint64
	switch record := record.(type) {
	case bus.KeptRoleCursor:
		stored, err = w.client.PublishCursorAt(ctx, subject, data, previous)
	case bus.TakeoverRecord:
		stored, err = w.client.WriteTakeoverRecordAt(ctx, bus.StoredTakeoverRecord{Subject: subject, Sequence: previous}, record)
	}
	if err != nil {
		return 0, fmt.Errorf("member %s: CAS write %d on its subject expecting sequence %d: %w", member.ID, n+1, previous, err)
	}
	if stored <= previous {
		return 0, fmt.Errorf("member %s: CAS write stored at %d, not after %d", member.ID, stored, previous)
	}
	w.last[subject], w.writes[subject] = stored, n+1
	return stored, nil
}

func (w *recordWriter) close() {
	if w != nil {
		w.client.Close()
	}
}
