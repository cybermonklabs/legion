package deployread

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// Records are what the read takes from a stack, each value as fan-out stores it: what Read answers,
// and what Write puts in a recorded window's directory and ReadRecords takes back.
type Records struct {
	AppliedAt time.Time
	// Passes are the pass records stored at or after AppliedAt, oldest first.
	Passes []Stored
	// Owners holds each partition's owner key at the second reading by partition, nil where the key
	// holds no value; its length is the partition count.
	Owners   [][]byte
	Readings [2]RecordedReading
	// Readiness is the readiness key at the second reading, with its server-stored time and sequence.
	Readiness Stored
}

// Stored is one message's server-stored sequence, time and body.
type Stored struct {
	Seq  uint64
	Time time.Time
	Data []byte
}

// RecordedReading is one reading as Reading holds it, each checkpoint as fan-out stores it.
type RecordedReading struct {
	At          time.Time
	LastSeq     uint64
	Checkpoints [][]byte
}

// A recorded window's directory holds windowFile, which names what no stored value carries, each
// pass record's body as passesDir/<seq>.json, and each value read of envoy_fanout as
// <reading>/<key>.json, the reading's directory first or second; a key that held no value has no
// file.
const (
	windowFile = "window.json"
	passesDir  = "passes"
)

var readingDirs = [2]string{"first", "second"}

type windowJSON struct {
	AppliedAt  time.Time      `json:"applied_at"`
	Partitions uint32         `json:"partitions"`
	Passes     []storedJSON   `json:"passes"`
	Readiness  storedJSON     `json:"readiness"`
	Readings   [2]readingJSON `json:"readings"`
}

type storedJSON struct {
	Seq      uint64    `json:"seq"`
	StoredAt time.Time `json:"stored_at"`
}

type readingJSON struct {
	At                   time.Time `json:"at"`
	NotificationsLastSeq uint64    `json:"notifications_last_seq"`
}

// Window decodes r with fan-out's own decoders: each pass record as listenerwire's pass type, each
// owner key and checkpoint as its fan-out type. A value that does not decode is an error, as a read
// that fails is.
func (r Records) Window() (Window, error) {
	partitions := len(r.Owners)
	w := Window{AppliedAt: r.AppliedAt, Owners: make([]*listenerwire.FanoutOwner, partitions), Readiness: r.Readiness}
	for i, stored := range r.Passes {
		if i > 0 && stored.Seq <= r.Passes[i-1].Seq {
			return Window{}, fmt.Errorf("deployread: the pass record at %d follows the one at %d", stored.Seq, r.Passes[i-1].Seq)
		}
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupPassRecord](stored.Data)
		if err != nil {
			return Window{}, fmt.Errorf("deployread: the pass record at %d: %w", stored.Seq, err)
		}
		w.Passes = append(w.Passes, Pass{Seq: stored.Seq, Stored: stored.Time, Record: record})
	}
	for p, data := range r.Owners {
		if data == nil {
			continue
		}
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
		if err != nil {
			return Window{}, fmt.Errorf("deployread: partition %d's owner key: %w", p, err)
		}
		w.Owners[p] = &owner
	}
	for i, reading := range r.Readings {
		if len(reading.Checkpoints) != partitions {
			return Window{}, fmt.Errorf("deployread: the %s reading holds %d checkpoints for %d partitions", readingDirs[i], len(reading.Checkpoints), partitions)
		}
		w.Readings[i] = Reading{At: reading.At, LastSeq: reading.LastSeq, Checkpoints: make([]*listenerwire.FanoutCheckpoint, partitions)}
		for p, data := range reading.Checkpoints {
			if data == nil {
				continue
			}
			checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](data)
			if err != nil {
				return Window{}, fmt.Errorf("deployread: partition %d's checkpoint in the %s reading: %w", p, readingDirs[i], err)
			}
			w.Readings[i].Checkpoints[p] = &checkpoint
		}
	}
	return w, nil
}

// Write puts r in dir as a recorded window, each value byte for byte as r holds it.
func (r Records) Write(dir string) error {
	window := windowJSON{
		AppliedAt: r.AppliedAt, Partitions: uint32(len(r.Owners)), Passes: make([]storedJSON, len(r.Passes)),
		Readiness: storedJSON{Seq: r.Readiness.Seq, StoredAt: r.Readiness.Time},
	}
	files := map[string][]byte{keyFile(1, fanoutready.Key): r.Readiness.Data}
	for i, pass := range r.Passes {
		window.Passes[i] = storedJSON{Seq: pass.Seq, StoredAt: pass.Time}
		files[passFile(pass.Seq)] = pass.Data
	}
	for p, owner := range r.Owners {
		files[keyFile(1, store.OwnerKey(uint32(p)))] = owner
	}
	for i, reading := range r.Readings {
		window.Readings[i] = readingJSON{At: reading.At, NotificationsLastSeq: reading.LastSeq}
		for p, checkpoint := range reading.Checkpoints {
			files[keyFile(i, listenerwire.CheckpointKey(uint32(p)))] = checkpoint
		}
	}
	text, err := json.MarshalIndent(window, "", "  ")
	if err != nil {
		return fmt.Errorf("deployread: encode %s: %w", windowFile, err)
	}
	files[windowFile] = append(text, '\n')
	for name, data := range files {
		if data == nil {
			continue
		}
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("deployread: %w", err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return fmt.Errorf("deployread: %w", err)
		}
	}
	return nil
}

// ReadRecords reads the recorded window Write put in dir.
func ReadRecords(dir string) (Records, error) {
	text, err := os.ReadFile(filepath.Join(dir, windowFile))
	if err != nil {
		return Records{}, fmt.Errorf("deployread: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	var window windowJSON
	if err := decoder.Decode(&window); err != nil {
		return Records{}, fmt.Errorf("deployread: read %s of %s: %w", windowFile, dir, err)
	}
	if window.Partitions == 0 {
		return Records{}, fmt.Errorf("deployread: %s of %s names no partition", windowFile, dir)
	}
	r := Records{
		AppliedAt: window.AppliedAt, Owners: make([][]byte, window.Partitions),
		Readiness: Stored{Seq: window.Readiness.Seq, Time: window.Readiness.StoredAt},
	}
	if r.Readiness.Data, err = readValue(dir, keyFile(1, fanoutready.Key)); err != nil {
		return Records{}, err
	}
	for _, pass := range window.Passes {
		data, err := os.ReadFile(filepath.Join(dir, passFile(pass.Seq)))
		if err != nil {
			return Records{}, fmt.Errorf("deployread: %w", err)
		}
		r.Passes = append(r.Passes, Stored{Seq: pass.Seq, Time: pass.StoredAt, Data: data})
	}
	for p := range r.Owners {
		if r.Owners[p], err = readValue(dir, keyFile(1, store.OwnerKey(uint32(p)))); err != nil {
			return Records{}, err
		}
	}
	for i, reading := range window.Readings {
		r.Readings[i] = RecordedReading{At: reading.At, LastSeq: reading.NotificationsLastSeq, Checkpoints: make([][]byte, window.Partitions)}
		for p := range r.Readings[i].Checkpoints {
			if r.Readings[i].Checkpoints[p], err = readValue(dir, keyFile(i, listenerwire.CheckpointKey(uint32(p)))); err != nil {
				return Records{}, err
			}
		}
	}
	return r, nil
}

// readValue is the value in dir's file name, nil where the window has no such file.
func readValue(dir, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("deployread: %w", err)
	}
	return data, nil
}

func passFile(seq uint64) string {
	return filepath.Join(passesDir, strconv.FormatUint(seq, 10)+".json")
}

func keyFile(reading int, key string) string {
	return filepath.Join(readingDirs[reading], key+".json")
}
