// Package calibration is the recorded calibration of a cold migration of Dispatch's migration set:
// what coldmigration measured in a CI job, and the counts of shared-buffer
// blocks that a cold migration may take for a time. calibration.json holds the calibration in force,
// which names the newest baseline of the set that it measured. coldmigration writes a record
// (--calibrate), baseline cut puts it in place, and coldmigration_test takes its bound from it.
package calibration

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

// Path is where a checkout of the repository holds the calibration in force.
const Path = "packages/envoy/internal/dispatch/store/cmd/coldmigration/calibration/calibration.json"

// CutCommand is the command that makes a baseline and records its calibration, run from the root of
// a checkout. With no flag it prints what it needs next.
const CutCommand = "go run ./packages/envoy/internal/dispatch/store/cmd/baseline cut"

// HowToCut says where to run CutCommand and what it does, for each test that asks for a cut.
const HowToCut = "from the root of a checkout, run `" + CutCommand + "`, and do what it prints. If the checkout holds a cut that an earlier session started, the command goes on with it"

// Limit is the most seconds that a cold migration of the set may take in ci.
const Limit = 40

// Mark is the seconds in ci at which a new baseline is due, so that a cut has room before Limit.
const Mark = 24

//go:embed calibration.json
var inForce []byte

// Migration is what one measured migration of an empty database took.
type Migration struct {
	Files  int           `json:"files"`
	Time   time.Duration `json:"time_ns"`
	Blocks int64         `json:"blocks"`
}

var reference = Migration{Files: 1223, Time: 26_654_960_141, Blocks: 1_241_008}

const ciOverReference = 1.28

func (m Migration) perBlock() float64 {
	return m.Time.Seconds() / float64(m.Blocks)
}

// Record is one calibration. Set is the migration of the set as built, from its newest baseline.
// Replay is the migration of every file of the set but the baselines, and Newest the part of Replay
// that the newest files took, whose blocks can cost more time than those of the whole. Race is
// whether the measured binary was built with the race detector: a build without it would raise the
// bound. Runner, the class of the machine that ran the measurement, Processor and Load, its load
// average before the measurement, tell a reader where it ran, and no program compares them.
type Record struct {
	Baseline  string    `json:"baseline"`
	Commit    string    `json:"commit"`
	Job       string    `json:"job"`
	Runner    string    `json:"runner"`
	Processor string    `json:"processor,omitempty"`
	Load      string    `json:"load,omitempty"`
	Race      bool      `json:"race"`
	Set       Migration `json:"set"`
	Replay    Migration `json:"replay"`
	Newest    Migration `json:"newest"`
}

// Cost is the seconds that a block added to the set takes: the dearer of the two replays' averages.
func (r Record) Cost() float64 {
	return max(r.Replay.perBlock(), r.Newest.perBlock())
}

// LoadFactor is how many times longer a block of the replay takes in ci than it took on the machine of
// this record, and never less than 1. 95 of 100 runs in ci take at most ciOverReference times as long
// as the machine of the reference. The other work on a machine makes each block slower, so the figures
// of a quiet machine would allow a cold migration that takes too long on a busy one. The replay runs no
// baseline, so a new baseline leaves its time for a block as it is.
func (r Record) LoadFactor() float64 {
	return max(1, ciOverReference*reference.perBlock()/r.Replay.perBlock())
}

// Figure is the count of blocks at which a cold migration takes the given seconds in ci.
func (r Record) Figure(seconds float64) int64 {
	load := r.LoadFactor()
	blocks, took := float64(r.Set.Blocks), r.Set.Time.Seconds()*load
	return int64(math.Floor(min(blocks*seconds/took, blocks+(seconds-took)/(r.Cost()*load))))
}

// Bound is the most blocks that a cold migration of the set may take: the figure of Limit, rounded
// down to a thousand.
func (r Record) Bound() int64 {
	return r.Figure(Limit) / 1000 * 1000
}

// Measures refuses a set whose newest baseline this record did not measure. The refusal names both
// baselines and the command that makes the calibration.
func (r Record) Measures(set []pgmigrate.Migration) error {
	newest, ok := pgmigrate.NewestBaseline(set)
	switch {
	case !ok:
		return errors.New("the set holds no baseline")
	case newest.Name != r.Baseline:
		return fmt.Errorf("the set's newest baseline %s has no calibration of its own: %s measured %s; %s", newest.Name, Path, r.Baseline, HowToCut)
	}
	return nil
}

// Text is the record as a file holds it.
func (r Record) Text() []byte {
	text, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(text, '\n')
}

// InForce is the calibration that this build's checkout records.
func InForce() (Record, error) {
	record, err := Read(inForce)
	if err != nil {
		return Record{}, fmt.Errorf("%s: %w", Path, err)
	}
	return record, nil
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Read reads a record from text. It refuses a record that lacks a value, and text after the record.
func Read(text []byte) (Record, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	var r Record
	if err := decoder.Decode(&r); err != nil {
		return Record{}, fmt.Errorf("it is no calibration record: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Record{}, errors.New("it is no calibration record: more text comes after the record")
	}
	var problems []error
	if r.Baseline == "" {
		problems = append(problems, errors.New("it names no baseline"))
	}
	if !fullCommit.MatchString(r.Commit) {
		problems = append(problems, errors.New("its commit is not 40 lower-case hex digits"))
	}
	if r.Job == "" {
		problems = append(problems, errors.New("it names no job"))
	}
	if r.Runner == "" {
		problems = append(problems, errors.New("it names no runner class"))
	}
	for _, part := range []struct {
		name string
		m    Migration
	}{{"set", r.Set}, {"replay", r.Replay}, {"newest", r.Newest}} {
		if part.m.Files <= 0 || part.m.Time <= 0 || part.m.Blocks <= 0 {
			problems = append(problems, fmt.Errorf("its %s has no count of files, time or count of blocks above zero", part.name))
		}
	}
	if len(problems) > 0 {
		return Record{}, errors.Join(problems...)
	}
	return r, nil
}
