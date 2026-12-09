package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// runRecreate deletes the bucket's stream and adds it again with the config it had, so the
// listener's watcher finds a stream with a new creation time (its stream probe, or kvwatch Check),
// then fills it. With -fill-log it writes a fillLog: when the stream was deleted, created and
// filled, both streams' last sequences, and when each record of the fill was acknowledged.
func runRecreate(args []string) error {
	flags := flag.NewFlagSet("recreate", flag.ContinueOnError)
	url := flags.String("nats", "", "NATS URL")
	kind := flags.String("bucket", "", "sessions or interests")
	spec := flags.String("sets", "", "record sets the new bucket holds, name=count[:variant],...")
	role := flags.String("role", "", "role the first session of each set holds")
	markers := flags.Int("markers", 0, "delete markers to write after the records")
	fillLogPath := flags.String("fill-log", "", "file to write the fill's timeline to, as JSON")
	if err := flags.Parse(args); err != nil {
		return err
	}
	config, err := bucketConfig(*kind)
	if err != nil {
		return err
	}
	sets, err := parseSets(*spec)
	if err != nil {
		return err
	}
	conn, js, err := connect(*url)
	if err != nil {
		return err
	}
	defer conn.Close()
	return recreate(conn, js, recreateOptions{
		kind: *kind, bucket: config.Bucket, sets: sets, role: *role,
		markers: *markers, fillLogPath: *fillLogPath,
	})
}

type recreateOptions struct {
	kind        string
	bucket      string
	sets        []recordSet
	role        string
	markers     int
	fillLogPath string
}

// recreate keeps the prefill checkpoint before every application publish. conn is the guard's
// reader; js owns the native delete, create, marker lookup and fill.
func recreate(conn *nats.Conn, js nats.JetStreamContext, options recreateOptions) error {
	stream := "KV_" + options.bucket
	info, err := js.StreamInfo(stream)
	if err != nil {
		return fmt.Errorf("read %s: %w", stream, err)
	}
	started := time.Now()
	streamConfig := info.Config
	fill := fillLog{OldLastSeq: info.State.LastSeq, Deleted: time.Now().UnixNano()}
	if err := js.DeleteStream(stream); err != nil {
		return fmt.Errorf("delete %s: %w", stream, err)
	}
	created, err := js.AddStream(&streamConfig)
	fill.Created = time.Now().UnixNano()
	if err != nil {
		return fmt.Errorf("add %s again: %w", stream, err)
	}
	if err := guardRecreatedStream(conn, js, options.bucket, created); err != nil {
		return err
	}
	var steps *[]fillStep
	if options.fillLogPath != "" {
		steps = &fill.Steps
	}
	n, err := put(js, options.kind, options.sets, options.role, options.markers, steps)
	if err != nil {
		return fmt.Errorf("fill %s: %w", options.bucket, err)
	}
	fill.Filled = time.Now().UnixNano()
	if options.fillLogPath != "" {
		filled, err := js.StreamInfo(stream)
		if err != nil {
			return fmt.Errorf("read %s after its fill: %w", stream, err)
		}
		fill.NewLastSeq = filled.State.LastSeq
		data, err := json.Marshal(fill)
		if err != nil {
			return err
		}
		if err := os.WriteFile(options.fillLogPath, data, 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("recreated %s (created %s, was %s) with %d records and %d delete markers in %s\n", options.bucket,
		created.Created.UTC().Format(time.RFC3339Nano), info.Created.UTC().Format(time.RFC3339Nano), n,
		options.markers, time.Since(started).Round(time.Millisecond))
	return nil
}

func guardRecreatedStream(conn *nats.Conn, js nats.JetStreamContext, bucket string, created *nats.StreamInfo) error {
	stream := "KV_" + bucket
	if created.Config.MaxMsgsPerSubject != 1 {
		return fmt.Errorf("prefill guard refused %s: creation messages=%d, ordinary subjects=unknown: history must be 1 (MaxMsgsPerSubject=%d)",
			stream, created.State.Msgs, created.Config.MaxMsgsPerSubject)
	}
	keys, err := recreatedOrdinaryKeys(conn, js, bucket)
	if err != nil {
		return fmt.Errorf("prefill guard refused %s: creation messages=%d, ordinary subjects=unknown: %w", stream, created.State.Msgs, err)
	}
	if len(keys) != 0 {
		return fmt.Errorf("prefill guard refused %s: creation messages=%d, ordinary subjects=%d: the recreated stream already holds ordinary keys before fill",
			stream, created.State.Msgs, len(keys))
	}
	if err := recreatedMarker(js, bucket); err != nil {
		return fmt.Errorf("prefill guard refused %s: creation messages=%d, ordinary subjects=%d: %w", stream, created.State.Msgs, len(keys), err)
	}
	return nil
}

// recreatedOrdinaryKeys opens the existing config and inventories stored subjects, including
// ordinary DEL/PURGE records. No failed or partial list can establish an empty checkpoint.
func recreatedOrdinaryKeys(conn *nats.Conn, js nats.JetStreamContext, bucket string) ([]string, error) {
	ctx := context.Background()
	kv, err := bus.OpenKeyValue(ctx, conn, js, bucket)
	if err != nil {
		return nil, fmt.Errorf("open the prefill bucket handle: %w", err)
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the prefill stream state: %w", err)
	}
	keys, err := kv.StoredKeys(ctx, ">", state.LastSeq)
	if err != nil {
		return nil, fmt.Errorf("list the prefill ordinary subjects: %w", err)
	}
	return keys, nil
}

// StoredKeys excludes the reserved name, not malformed records under it. Under this rig's
// publisher invariant and checked history 1, replacing a canonical marker can hide no ordinary
// key. Neither a marker's sequence nor the create response's raw count is an emptiness proof.
func recreatedMarker(js nats.JetStreamContext, bucket string) error {
	stream := "KV_" + bucket
	subject := "$KV." + bucket + "." + bus.BarrierKey
	msg, err := js.GetLastMsg(stream, subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the prefill reserved marker: %w", err)
	}
	if msg.Subject != subject || msg.Header.Get("KV-Operation") != "DEL" ||
		len(msg.Data) != 0 || msg.Header.Get(nats.ExpectedStreamHdr) != stream {
		return fmt.Errorf("the prefill reserved marker is not canonical: subject=%q, operation=%q, bytes=%d, expected stream=%q",
			msg.Subject, msg.Header.Get("KV-Operation"), len(msg.Data), msg.Header.Get(nats.ExpectedStreamHdr))
	}
	return nil
}

// fillLog is what recreate writes with -fill-log, every time a Unix time in nanoseconds: a read
// that begins while the rig still fills the new bucket delivers the records stored by then, and the
// rest arrive as live updates, so a judge must know when each record was there to be read.
type fillLog struct {
	Deleted    int64      `json:"deleted"`
	Created    int64      `json:"created"`
	Filled     int64      `json:"filled"`
	OldLastSeq uint64     `json:"old_last_seq"`
	NewLastSeq uint64     `json:"new_last_seq"`
	Steps      []fillStep `json:"steps"`
}

// fillStep says the records of Set below index Upto were all acknowledged, so stored, by Acked.
type fillStep struct {
	Set   string `json:"set"`
	Upto  int    `json:"upto"`
	Acked int64  `json:"acked"`
}

// acked is when the record was acknowledged at the latest, or math.MaxInt64 for one the fill never
// wrote. Steps are in time order, so the first that covers the record is the earliest.
func (f fillLog) acked(set string, index int) int64 {
	for _, step := range f.Steps {
		if step.Set == set && index < step.Upto {
			return step.Acked
		}
	}
	return math.MaxInt64
}

func readFillLog(path string) (fillLog, error) {
	var f fillLog
	data, err := os.ReadFile(path)
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	if f.Deleted == 0 || f.Filled == 0 {
		return f, fmt.Errorf("%s: no delete or fill time", path)
	}
	return f, nil
}
