//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

type acq129Message struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Header   []byte    `json:"hdrs"`
	Data     []byte    `json:"data"`
	Time     time.Time `json:"time"`
}

type acq129Consumer struct {
	Info jetstream.ConsumerInfo
	Raw  []byte
}

type acq129Stream struct {
	Name      string
	Account   string
	Observed  time.Time
	Created   time.Time
	Config    json.RawMessage
	RawInfo   []byte
	State     jetstream.StreamState
	Subjects  map[string]uint64
	Messages  []acq129Message
	Consumers []acq129Consumer
}

type acq129Baseline struct {
	Streams  []acq129Stream
	Complete bool
	Error    string
}

type acq129Reset struct {
	Actual              acq129Baseline
	Equal               bool
	CreationDifferences map[string][2]time.Time
	AdmittedFirstSeq    map[string][2]uint64
	OperationalError    string
	ComparisonError     string
	Error               string
}

func acq129JSONEqual(a, b []byte) bool {
	var left, right any
	return json.Unmarshal(a, &left) == nil && json.Unmarshal(b, &right) == nil && reflect.DeepEqual(left, right)
}

func acq129WriteJSON(path string, value any) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	encodeErr := json.NewEncoder(file).Encode(value)
	return errors.Join(encodeErr, file.Close())
}

func acq129ReadStream(ctx context.Context, w *world, name string) (out acq129Stream, err error) {
	out.Name, out.Observed = name, time.Now()
	out.Account = testnats.ConnAccount(acq129TB(ctx), w.ops.Conn(name))
	return acq129ReadStreamOn(ctx, w, out)
}

type acq129TestKey struct{}

func acq129TB(ctx context.Context) *testing.T { return ctx.Value(acq129TestKey{}).(*testing.T) }

func acq129ReadStreamOn(ctx context.Context, w *world, out acq129Stream) (acq129Stream, error) {
	name := out.Name
	answer, err := w.ops.Conn(name).RequestWithContext(ctx, "$JS.API.STREAM.INFO."+name, []byte(`{"deleted_details":true}`))
	if err != nil {
		return out, err
	}
	out.RawInfo = bytes.Clone(answer.Data)
	var info struct {
		Config  json.RawMessage       `json:"config"`
		Created time.Time             `json:"created"`
		State   jetstream.StreamState `json:"state"`
		Cluster struct {
			Leader string `json:"leader"`
		} `json:"cluster"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &info); err != nil {
		return out, err
	}
	if info.Error != nil {
		return out, info.Error
	}
	if info.Cluster.Leader == "" {
		return out, errors.New("stream has no leader")
	}
	out.Created, out.Config, out.State = info.Created, bytes.Clone(info.Config), info.State
	if info.State.Msgs > 64 {
		return out, fmt.Errorf("%s has %d messages, beyond this small fixture's 64-message inventory bound", name, info.State.Msgs)
	}
	status, err := w.ops.Leader(name).StreamStatus(ctx, name, ">")
	if err != nil {
		return out, err
	}
	out.Subjects = status.Subjects
	if status.Bytes != info.State.Bytes || status.FirstSequence != info.State.FirstSeq || status.LastSequence != info.State.LastSeq || status.LostMessages != 0 {
		return out, errors.New("stream status disagrees with raw stream info or reports lost messages")
	}
	for next := info.State.FirstSeq; next != 0 && next <= info.State.LastSeq; {
		message, err := w.ops.Leader(name).NextBySubject(ctx, name, ">", next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return out, err
		}
		if message.Sequence < next || message.Sequence > info.State.LastSeq {
			return out, errors.New("message escaped inventory range")
		}
		body, _ := json.Marshal(map[string]uint64{"seq": message.Sequence})
		reply, err := w.ops.Conn(name).RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+name, body)
		if err != nil {
			return out, err
		}
		var read struct {
			Message *acq129Message      `json:"message"`
			Error   *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &read); err != nil {
			return out, err
		}
		if read.Error != nil {
			return out, read.Error
		}
		if read.Message == nil {
			return out, errors.New("raw message read has no message")
		}
		m := *read.Message
		out.Messages = append(out.Messages, m)
		if m.Sequence != message.Sequence || m.Subject != message.Subject || !bytes.Equal(m.Data, message.Data) || !m.Time.Equal(message.Time) {
			return out, errors.New("raw and guarded message reads disagree")
		}
		next = m.Sequence + 1
	}
	var storedBytes uint64
	counts := map[string]uint64{}
	for _, m := range out.Messages {
		storedBytes += uint64(topology.StoredRecordBytes(len(m.Subject), len(m.Header), len(m.Data)))
		counts[m.Subject]++
	}
	if uint64(len(out.Messages)) != info.State.Msgs || storedBytes != info.State.Bytes || !reflect.DeepEqual(counts, out.Subjects) && (len(counts) != 0 || len(out.Subjects) != 0) {
		return out, errors.New("message inventory does not account for stream messages, bytes or subject counts")
	}
	stream, err := w.ops.JetStream(name).Stream(ctx, name)
	if err != nil {
		return out, err
	}
	consumers := stream.ListConsumers(ctx)
	for c := range consumers.Info() {
		answer, err := w.ops.Conn(name).RequestWithContext(ctx, "$JS.API.CONSUMER.INFO."+name+"."+c.Name, nil)
		if err != nil {
			return out, err
		}
		var read struct {
			jetstream.ConsumerInfo
			Error *jetstream.APIError `json:"error"`
		}
		if err := json.Unmarshal(answer.Data, &read); err != nil {
			return out, err
		}
		if read.Error != nil {
			return out, read.Error
		}
		out.Consumers = append(out.Consumers, acq129Consumer{Info: read.ConsumerInfo, Raw: bytes.Clone(answer.Data)})
	}
	if err := consumers.Err(); err != nil {
		return out, err
	}
	slices.SortFunc(out.Consumers, func(a, b acq129Consumer) int { return bytes.Compare([]byte(a.Info.Name), []byte(b.Info.Name)) })
	if len(out.Consumers) != info.State.Consumers {
		return out, errors.New("consumer list does not cover stream consumer count")
	}
	return out, nil
}

func acq129Capture(ctx context.Context, w *world) (out acq129Baseline, err error) {
	for _, row := range w.stores {
		stream, readErr := acq129ReadStream(ctx, w, row.Name())
		out.Streams = append(out.Streams, stream)
		if readErr != nil {
			out.Error = fmt.Sprintf("read %s: %v", row.Name(), readErr)
			return out, errors.New(out.Error)
		}
	}
	out.Complete = true
	return out, nil
}

func acq129StreamOf(b acq129Baseline, name string) (acq129Stream, error) {
	for _, stream := range b.Streams {
		if stream.Name == name {
			return stream, nil
		}
	}
	return acq129Stream{}, fmt.Errorf("baseline lacks stream %s", name)
}

func acq129Last(b acq129Baseline, stream, subject string) (acq129Message, error) {
	s, err := acq129StreamOf(b, stream)
	if err != nil {
		return acq129Message{}, err
	}
	for i := len(s.Messages) - 1; i >= 0; i-- {
		if s.Messages[i].Subject == subject {
			return s.Messages[i], nil
		}
	}
	return acq129Message{}, fmt.Errorf("%s holds no message on %s", stream, subject)
}

func acq129SameBaseline(before, after acq129Baseline, creation map[string][2]time.Time) error {
	return acq129CompareBaseline(before, after, creation, nil)
}

func acq129FirstRestoredBaseline(before, after acq129Baseline, creation map[string][2]time.Time, admitted map[string][2]uint64) error {
	return acq129CompareBaseline(before, after, creation, admitted)
}

func acq129VirginFirstSeq(before, after acq129Stream) bool {
	if before.State.FirstSeq != 0 || after.State.FirstSeq != 1 {
		return false
	}
	for _, stream := range [2]*acq129Stream{&before, &after} {
		state := &stream.State
		if state.Msgs != 0 || state.Bytes != 0 || state.LastSeq != 0 || !state.FirstTime.IsZero() || !state.LastTime.IsZero() ||
			state.NumDeleted != 0 || len(state.Deleted) != 0 || state.Lost != nil || state.NumSubjects != 0 || len(state.Subjects) != 0 ||
			len(stream.Subjects) != 0 || len(stream.Messages) != 0 {
			return false
		}
	}
	return before.State.Consumers == after.State.Consumers &&
		reflect.DeepEqual(before.State.FirstTime, after.State.FirstTime) && reflect.DeepEqual(before.State.LastTime, after.State.LastTime) &&
		reflect.DeepEqual(before.State.Deleted, after.State.Deleted) && reflect.DeepEqual(before.State.Subjects, after.State.Subjects)
}

func acq129CompareBaseline(before, after acq129Baseline, creation map[string][2]time.Time, admitted map[string][2]uint64) error {
	for _, old := range before.Streams {
		for _, got := range after.Streams {
			if old.Name != got.Name {
				continue
			}
			if !old.Created.Equal(got.Created) {
				creation[old.Name] = [2]time.Time{old.Created, got.Created}
			}
			for _, c := range old.Consumers {
				for _, n := range got.Consumers {
					if c.Info.Name == n.Info.Name && !c.Info.Created.Equal(n.Info.Created) {
						creation[old.Name+"/"+c.Info.Name] = [2]time.Time{c.Info.Created, n.Info.Created}
					}
				}
			}
		}
	}
	if !before.Complete || !after.Complete || len(before.Streams) != len(after.Streams) {
		return errors.New("incomplete stream baseline")
	}
	for i, old := range before.Streams {
		got := after.Streams[i]
		firstSeqDifference := admitted != nil && acq129VirginFirstSeq(old, got)
		if old.Name != got.Name || old.Account != got.Account || !acq129JSONEqual(old.Config, got.Config) || !reflect.DeepEqual(old.State, got.State) && !firstSeqDifference ||
			!reflect.DeepEqual(old.Messages, got.Messages) || !reflect.DeepEqual(old.Subjects, got.Subjects) && (len(old.Subjects) != 0 || len(got.Subjects) != 0) || len(old.Consumers) != len(got.Consumers) {
			return fmt.Errorf("reset mismatch in %s config, account, state, subjects, messages or consumer count", old.Name)
		}
		for j, c := range old.Consumers {
			n := got.Consumers[j]
			left, _ := json.Marshal(c.Info.Config)
			right, _ := json.Marshal(n.Info.Config)
			if c.Info.Name != n.Info.Name || !acq129JSONEqual(left, right) ||
				c.Info.Delivered.Consumer != n.Info.Delivered.Consumer || c.Info.Delivered.Stream != n.Info.Delivered.Stream ||
				c.Info.AckFloor.Consumer != n.Info.AckFloor.Consumer || c.Info.AckFloor.Stream != n.Info.AckFloor.Stream ||
				c.Info.NumAckPending != n.Info.NumAckPending || c.Info.NumPending != n.Info.NumPending || c.Info.NumRedelivered != n.Info.NumRedelivered || c.Info.NumWaiting != n.Info.NumWaiting {
				return fmt.Errorf("reset mismatch in %s consumer %s configuration or positions", old.Name, c.Info.Name)
			}
		}
		if firstSeqDifference {
			admitted[old.Name] = [2]uint64{old.State.FirstSeq, got.State.FirstSeq}
		}
	}
	return nil
}

func acq129Snapshots(ctx context.Context, w *world, baseline acq129Baseline, output string) (map[string]testnats.StreamSnapshot, error) {
	out := map[string]testnats.StreamSnapshot{}
	for _, stream := range baseline.Streams {
		for _, c := range stream.Consumers {
			if c.Info.Delivered.Consumer != 0 || c.Info.AckFloor.Consumer != 0 || c.Info.NumAckPending != 0 || c.Info.NumWaiting != 0 {
				return out, fmt.Errorf("baseline consumer %s/%s has delivery history this reset cannot recreate", stream.Name, c.Info.Name)
			}
		}
		snap, err := testnats.SnapshotStream(ctx, w.ops.Conn(stream.Name), stream.Name)
		if err != nil {
			return out, err
		}
		out[stream.Name] = snap
		file, err := os.OpenFile(filepath.Join(output, stream.Name+".snapshot.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return out, err
		}
		writeErr := testnats.WriteStreamSnapshot(file, snap)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return out, err
		}
	}
	return out, nil
}

func acq129Restore(ctx context.Context, w *world, frozen, baseline acq129Baseline, snapshots map[string]testnats.StreamSnapshot) (out acq129Reset, err error) {
	out.CreationDifferences = map[string][2]time.Time{}
	out.Actual, err = acq129RestoreSnapshots(ctx, w, frozen, snapshots)
	if err != nil {
		out.OperationalError, out.Error = err.Error(), err.Error()
		return out, err
	}
	err = acq129SameBaseline(baseline, out.Actual, out.CreationDifferences)
	if err != nil {
		out.ComparisonError, out.Error = err.Error(), err.Error()
	}
	out.Equal = err == nil
	return out, err
}

func acq129InitialRestore(ctx context.Context, w *world, frozen acq129Baseline, snapshots map[string]testnats.StreamSnapshot) (out acq129Reset, err error) {
	out.CreationDifferences = map[string][2]time.Time{}
	out.AdmittedFirstSeq = map[string][2]uint64{}
	out.Actual, err = acq129RestoreSnapshots(ctx, w, frozen, snapshots)
	if err != nil {
		out.OperationalError, out.Error = err.Error(), err.Error()
		return out, err
	}
	err = acq129FirstRestoredBaseline(frozen, out.Actual, out.CreationDifferences, out.AdmittedFirstSeq)
	if err != nil {
		out.ComparisonError, out.Error = err.Error(), err.Error()
	}
	out.Equal = err == nil
	return out, err
}

func acq129RestoreSnapshots(ctx context.Context, w *world, baseline acq129Baseline, snapshots map[string]testnats.StreamSnapshot) (out acq129Baseline, err error) {
	for _, stream := range baseline.Streams {
		if err = w.ops.JetStream(stream.Name).DeleteStream(ctx, stream.Name); err != nil {
			return out, err
		}
	}
	for _, stream := range baseline.Streams {
		if err = testnats.RestoreStream(ctx, w.ops.Conn(stream.Name), stream.Name, snapshots[stream.Name]); err != nil {
			return out, err
		}
		legacy, openErr := w.ops.Conn(stream.Name).JetStream(testnats.MaxWait(acq129TB(ctx)))
		if openErr != nil {
			return out, openErr
		}
		testnats.AwaitStreamCopies(acq129TB(ctx), legacy, stream.Name, 3)
		for _, c := range stream.Consumers {
			if _, err = w.ops.JetStream(stream.Name).CreateConsumer(ctx, stream.Name, c.Info.Config); err != nil {
				return out, err
			}
		}
	}
	return acq129Capture(ctx, w)
}

func acq129SetCapacity(ctx context.Context, w *world, limit int64) error {
	stream, err := w.ops.JetStream(stateStream).Stream(ctx, stateStream)
	if err != nil {
		return err
	}
	cfg := stream.CachedInfo().Config
	if limit == 0 {
		if cfg.MaxBytes != -1 && cfg.MaxBytes != 0 {
			return fmt.Errorf("uncapped calibration expects unlimited stream, got MaxBytes=%d", cfg.MaxBytes)
		}
		return nil
	}
	cfg.MaxBytes = limit
	updated, err := w.ops.JetStream(stateStream).UpdateStream(ctx, cfg)
	if err != nil {
		return err
	}
	want, _ := json.Marshal(cfg)
	got, _ := json.Marshal(updated.CachedInfo().Config)
	if !acq129JSONEqual(want, got) {
		return errors.New("capacity update changed configuration beyond declared MaxBytes")
	}
	return nil
}

func acq129CapacityBaseline(before, after acq129Baseline, stream string, limit int64) error {
	if limit == 0 {
		return acq129SameBaseline(before, after, map[string][2]time.Time{})
	}
	expected := before
	expected.Streams = slices.Clone(before.Streams)
	found := false
	for i, old := range expected.Streams {
		if old.Name != stream {
			continue
		}
		var config map[string]json.RawMessage
		if err := json.Unmarshal(old.Config, &config); err != nil {
			return err
		}
		config["max_bytes"], _ = json.Marshal(limit)
		encoded, err := json.Marshal(config)
		if err != nil {
			return err
		}
		expected.Streams[i].Config = encoded
		found = true
	}
	if !found {
		return errors.New("capacity baseline stream missing")
	}
	creation := map[string][2]time.Time{}
	if err := acq129SameBaseline(expected, after, creation); err != nil {
		return err
	}
	if len(creation) != 0 {
		return errors.New("capacity update recreated stream or consumer")
	}
	return nil
}
