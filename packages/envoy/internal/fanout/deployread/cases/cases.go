// Package cases writes the deploy read's recorded windows (Write): one directory for each case of
// its case set, each value in it written by fan-out's own encoders, and the README line that names
// the generator's command (../gen), which writes them again.
package cases

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/deployread"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Command writes the recorded windows again, from the repository's root.
const Command = "go -C packages/envoy run ./internal/fanout/deployread/gen internal/fanout/deployread/testdata/windows"

const readme = "Each directory is one synthetic recorded window of the deploy read's case set, named by the case's number.\n" +
	"Every body uses fan-out's production encoders; window.json holds server-stored times and sequences, with readiness in second/readiness.json.\n" +
	"All cases have fresh readiness except case 7, whose server-stored readiness is stale.\n" +
	"Generate with `" + Command + "`.\n" +
	"TestTheRecordedWindowsMatchTheirGenerator checks every byte and file; these records do not prove live service readiness.\n"

// Write puts README.md and each case's recorded window in dir.
func Write(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(readme), 0o644); err != nil {
		return err
	}
	for _, c := range all() {
		records, err := c.window.records()
		if err != nil {
			return fmt.Errorf("cases: %s: %w", c.name, err)
		}
		if err := records.Write(filepath.Join(dir, c.name)); err != nil {
			return fmt.Errorf("cases: %s: %w", c.name, err)
		}
	}
	return nil
}

type namedCase struct {
	name   string
	window window
}

// all are the cases, each a healthy window with the one change its name says.
func all() []namedCase {
	return []namedCase{
		{"1-one-project-fails-in-some-passes", healthy().with(func(w *window) {
			w.lines[6][0] = noVisibility(w.lines[6][0])
			w.lines[11][1] = readFailed(w.lines[11][1], passSeq(11))
		})},
		{"2-every-project-of-one-pass-reads-no-visibility", healthy().with(func(w *window) {
			for i := range w.lines[14] {
				w.lines[14][i] = noVisibility(w.lines[14][i])
			}
		})},
		{"3-every-project-of-one-pass-fails-its-repository-read", healthy().with(func(w *window) {
			for i := range w.lines[14] {
				w.lines[14][i] = readFailed(w.lines[14][i], passSeq(14))
			}
		})},
		{"4-one-project-fails-in-every-pass", healthy().with(func(w *window) {
			for k := range w.lines {
				w.lines[k][2] = readFailed(w.lines[k][2], passSeq(0))
			}
		})},
		{"5-an-owner-is-missing", healthy().with(func(w *window) {
			w.owners[1] = nil
			w.checkpoints[0][1], w.checkpoints[1][1] = nil, nil
		})},
		{"6-a-checkpoint-stops-while-the-stream-grows", healthy().with(func(w *window) {
			stopped := checkpoint(passSeq(19)-10, 19)
			w.checkpoints[0][1], w.checkpoints[1][1] = stopped, stopped
		})},
		{"7-readiness-is-stale", healthy().with(func(w *window) {
			w.readinessAt = readingsAt[1].Add(-fanoutready.Freshness - time.Nanosecond)
		})},
		{"8-no-pass-record-is-younger-than-60-seconds", healthy().with(func(w *window) {
			w.lines = w.lines[:20]
			for p := range w.checkpoints[1] {
				w.checkpoints[1][p] = checkpoint(lastSeqs[1]-10, 20)
			}
		})},
		// The lagging rule writes a line with no visibility and no revision where the line before it
		// was public and Dispatch answers the project private at a lower revision, as after a restore
		// of Dispatch's database, until Dispatch answers at the line's revision again.
		{"9-the-lagging-rule-empties-every-line-of-one-pass", healthy().with(func(w *window) {
			for k := range w.lines {
				for i, l := range w.lines[k] {
					switch {
					case k == 14 || k == 15:
						w.lines[k][i] = noVisibility(l)
					default:
						w.lines[k][i] = line(l.Project, native.ProjectVisibilityPublic, *l.VisibilityRevision)
					}
				}
			}
		})},
	}
}

// The window every case changes: two partitions, each owned and copying, and partition 0's owner
// storing a pass record every store.AuthorityPassEvery, each reading three projects and their
// visibility.
const (
	partitions = 2
	passCount  = 30
)

var (
	appliedAt = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	// readingsAt are the two readings' times, five minutes apart, the second at the window's end,
	// and lastSeqs ENVOY_NOTIFICATIONS' last sequence at each.
	readingsAt = [2]time.Time{appliedAt.Add(10 * time.Minute), appliedAt.Add(15 * time.Minute)}
	lastSeqs   = [2]uint64{passSeq(20) + 50, passSeq(30) + 50}
)

// The identities of the stores the values name.
const (
	notificationsID = "5d0b6e2a9c1f4e7b8a3d2c1b0f9e8d7c"
	controlID       = "8e4f1a2b3c5d6e7f9a0b1c2d3e4f5a6b"
	mailboxesID     = "2c7e9b1d4f6a8c0e3b5d7f9a1c3e5b7d"
	presenceID      = "9a1b2c3d4e5f60718293a4b5c6d7e8f9"
	positionsID     = "f0e1d2c3b4a5968778695a4b3c2d1e0f"
)

// passSeq is the sequence of the window's pass record k, counted from 1; passSeq(0) is the pass
// record stored just before the window.
func passSeq(k int) uint64 { return 1000 + 100*uint64(k) }

// passStored is when ENVOY_NOTIFICATIONS stored the window's pass record k.
func passStored(k int) time.Time {
	return appliedAt.Add(time.Duration(k)*store.AuthorityPassEvery - 10*time.Second)
}

// window is a recorded window before its values are encoded: each pass record's project lines,
// each partition's owner at the second reading, and each reading's checkpoints, nil for a key that
// holds no value.
type window struct {
	lines       [][]listenerwire.CatchupPassProject
	owners      []*listenerwire.FanoutOwner
	checkpoints [2][]*listenerwire.FanoutCheckpoint
	readinessAt time.Time
}

func healthy() window {
	w := window{readinessAt: readingsAt[1].Add(-time.Minute)}
	for range passCount {
		w.lines = append(w.lines, []listenerwire.CatchupPassProject{
			line("DISPATCH", native.ProjectVisibilityPrivate, 4),
			line("INFRA", native.ProjectVisibilityPublic, 9),
			line("LEGION", native.ProjectVisibilityPrivate, 2),
		})
	}
	control := uint64(88)
	w.owners = []*listenerwire.FanoutOwner{
		{Term: 4, Holder: "envoy-fanout-7f9c6d8b5-q2w8r", Phase: listenerwire.FanoutPhaseActive, CopyFenceSeq: 1012, MailboxFenceSeq: 512, ControlFenceSeq: &control},
		{Term: 3, Holder: "envoy-fanout-7f9c6d8b5-m4k7t", Phase: listenerwire.FanoutPhaseActive, CopyFenceSeq: 1013, MailboxFenceSeq: 513},
	}
	for i, last := range lastSeqs {
		pass := 20 + 10*i
		for range partitions {
			w.checkpoints[i] = append(w.checkpoints[i], checkpoint(last-10, pass))
		}
	}
	return w
}

func (w window) with(change func(*window)) window {
	copied := window{owners: append([]*listenerwire.FanoutOwner(nil), w.owners...), readinessAt: w.readinessAt}
	for _, lines := range w.lines {
		copied.lines = append(copied.lines, append([]listenerwire.CatchupPassProject(nil), lines...))
	}
	for i := range w.checkpoints {
		copied.checkpoints[i] = append([]*listenerwire.FanoutCheckpoint(nil), w.checkpoints[i]...)
	}
	change(&copied)
	return copied
}

// checkpoint is a partition's checkpoint at source, having applied the window's pass record k.
func checkpoint(source uint64, k int) *listenerwire.FanoutCheckpoint {
	copied, lastPass, presence, positions := 640+source/10, passSeq(k), source/4, source/3
	return &listenerwire.FanoutCheckpoint{
		SourceStreamID: notificationsID, SourceSeq: source, MailboxStreamID: mailboxesID, CoveredCopySeq: &copied,
		PassStreamID: notificationsID, PassControlStreamID: controlID, LastPassSeq: &lastPass, LastPassAt: passStored(k).Add(-time.Second),
		PresenceStreamID: presenceID, PresenceSeq: &presence, PositionsStreamID: positionsID, PositionsSeq: &positions,
	}
}

func line(project string, visibility native.ProjectVisibility, revision uint64) listenerwire.CatchupPassProject {
	applied := revision
	return listenerwire.CatchupPassProject{
		Project: project, Outcome: listenerwire.CatchupPassSucceeded,
		Visibility: visibility, VisibilityRevision: &revision, FanoutAppliedRevision: &applied,
	}
}

// noVisibility is l as a pass writes it where the project's visibility read failed, or where the
// lagging rule empties it.
func noVisibility(l listenerwire.CatchupPassProject) listenerwire.CatchupPassProject {
	l.Visibility, l.VisibilityRevision, l.FanoutAppliedRevision = native.ProjectVisibilityUnknown, nil, nil
	return l
}

// readFailed is l as a pass writes it where the project's repository read failed, after its read
// last succeeded in the pass record at lastSucceeded.
func readFailed(l listenerwire.CatchupPassProject, lastSucceeded uint64) listenerwire.CatchupPassProject {
	l.Outcome, l.LastSucceededSeq = listenerwire.CatchupPassFailed, &lastSucceeded
	return l
}

// records is w with each value encoded by fan-out's own encoders.
func (w window) records() (deployread.Records, error) {
	r := deployread.Records{AppliedAt: appliedAt, Owners: make([][]byte, len(w.owners))}
	readiness, err := json.Marshal(listenerwire.Health{
		Service: listenerwire.FanoutReadinessService, Partitions: partitions, Status: listenerwire.HealthHealthy,
		OwnerPhases: []listenerwire.FanoutOwnerPhase{
			{Slot: "0", Phase: listenerwire.FanoutReadinessActive},
			{Slot: "1", Phase: listenerwire.FanoutReadinessActive},
		},
	})
	if err != nil {
		return deployread.Records{}, fmt.Errorf("readiness: %w", err)
	}
	r.Readiness = deployread.Stored{Seq: 9500, Time: w.readinessAt, Data: readiness}
	for i, lines := range w.lines {
		k := i + 1
		data, err := listenerwire.EncodeCatchup(listenerwire.CatchupPassRecord{
			PredecessorSeq: passSeq(k - 1), AuthorityIndexSeq: passSeq(k) - 1, Projects: lines,
			ControlStreamID: controlID, NotificationsStreamID: notificationsID,
			CoveredSeq: passSeq(k) - 2, CoveredAt: passStored(k).Add(-time.Second),
		})
		if err != nil {
			return deployread.Records{}, fmt.Errorf("pass record %d: %w", k, err)
		}
		r.Passes = append(r.Passes, deployread.Stored{Seq: passSeq(k), Time: passStored(k), Data: data})
	}
	for p, owner := range w.owners {
		if owner == nil {
			continue
		}
		data, err := listenerwire.EncodeFanout(*owner)
		if err != nil {
			return deployread.Records{}, fmt.Errorf("partition %d's owner: %w", p, err)
		}
		r.Owners[p] = data
	}
	for i, checkpoints := range w.checkpoints {
		r.Readings[i] = deployread.RecordedReading{At: readingsAt[i], LastSeq: lastSeqs[i], Checkpoints: make([][]byte, len(checkpoints))}
		for p, checkpoint := range checkpoints {
			if checkpoint == nil {
				continue
			}
			data, err := listenerwire.EncodeFanout(*checkpoint)
			if err != nil {
				return deployread.Records{}, fmt.Errorf("partition %d's checkpoint: %w", p, err)
			}
			r.Readings[i].Checkpoints[p] = data
		}
	}
	return r, nil
}
