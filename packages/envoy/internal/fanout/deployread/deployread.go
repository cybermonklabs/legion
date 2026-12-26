// Package deployread is fan-out's post-deploy read: whether a stack keeps the apply it ran or
// reverts it, decided once, at the end of the 15 minutes after the apply, from what fan-out stored
// in them (Decide). The deploy step runs it against the running stack, `envoy-fanout deploy-read
// --applied-at <time>` in a fan-out pod (Read), and fanout-v-production against recorded windows,
// `envoy-fanout deploy-read --records <dir>` (ReadRecords), so the step and the check run one
// decision (Run).
//
// Readiness's body is second/readiness.json in a recorded window; window.json holds its server
// stored time and sequence. The shared decoder judges it at the second reading, independently of
// owner phases. Deployment reads use the stream leader; ownership and public progress readers
// retain their separate exact-key direct-get contracts.
package deployread

import (
	"slices"
	"time"

	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// passAge is how young the newest pass record must be at the window's end: partition 0's owner
// stores one every authority pass, 30 seconds apart.
const passAge = 60 * time.Second

// Window is what the read decides from: the apply's time, every pass record stored after it, each
// partition's owner key and readiness at the window's end, and two readings of each partition's
// checkpoint and ENVOY_NOTIFICATIONS' last sequence, five minutes apart, the second at the end.
type Window struct {
	AppliedAt time.Time
	// Passes are the pass records stored on the pass subject at or after AppliedAt, oldest first.
	Passes []Pass
	// Owners holds each partition's owner key by partition, nil where the key holds no value.
	Owners []*listenerwire.FanoutOwner
	// Readings are the reading five minutes before the window's end and the one at it.
	Readings [2]Reading
	// Readiness is the window-end entry, judged by its server-stored time.
	Readiness Stored
}

// Pass is one pass record with its sequence in ENVOY_NOTIFICATIONS and the time the stream stored
// it.
type Pass struct {
	Seq    uint64
	Stored time.Time
	Record listenerwire.CatchupPassRecord
}

// Reading is one reading of ENVOY_NOTIFICATIONS' last sequence, at the time its leader answered by
// its own clock, the clock that stamps each pass record, with each partition's checkpoint by
// partition, nil where the partition has none.
type Reading struct {
	At          time.Time
	LastSeq     uint64
	Checkpoints []*listenerwire.FanoutCheckpoint
}

// Outcome is what the read decides for the apply.
type Outcome string

const (
	Keep   Outcome = "keep"
	Revert Outcome = "revert"
)

// Rule is one of the read's reasons to revert an apply.
type Rule string

const (
	// RuleUnownedPartition: the partition's owner key holds no value at the window's end.
	RuleUnownedPartition Rule = "unowned_partition"
	// RuleCheckpointStopped: the partition's checkpoint did not move between the two readings while
	// ENVOY_NOTIFICATIONS' last sequence grew past it.
	RuleCheckpointStopped Rule = "checkpoint_stopped"
	// RuleNoRecentPass: no pass record is younger than 60 seconds at the window's end; PassSeq names
	// the newest, none where the window holds none.
	RuleNoRecentPass Rule = "no_recent_pass"
	// RulePassWithoutVisibility: no project of the pass record has a visibility, as a failed
	// credential or wiring of Dispatch's read leaves it, or the lagging rule's emptying of every line.
	RulePassWithoutVisibility Rule = "pass_without_visibility"
	// RulePassWithEveryReadFailed: the pass record names every project of it as failing its
	// repository read.
	RulePassWithEveryReadFailed Rule = "pass_with_every_read_failed"
	// RuleProjectFailingEveryPass: the project has no visibility or a failed repository read in every
	// pass record of the window.
	RuleProjectFailingEveryPass Rule = "project_failing_every_pass"
	// RuleStaleReadiness: the shared readiness decoder refuses the window-end entry.
	RuleStaleReadiness Rule = "stale_readiness"
)

// Reason is one rule that held, naming the partition, the pass record or the project it held for.
type Reason struct {
	Rule      Rule    `json:"rule"`
	Partition *uint32 `json:"partition,omitempty"`
	Project   string  `json:"project,omitempty"`
	PassSeq   uint64  `json:"pass_seq,omitempty"`
}

// Verdict is the read's decision with every reason that held: revert where any did.
type Verdict struct {
	Outcome Outcome  `json:"verdict"`
	Reasons []Reason `json:"reasons"`
}

// Decide is the verdict on w, made once at the window's end, so a replica that starts and takes its
// partitions inside the window reverts nothing.
func Decide(w Window) Verdict {
	reasons := slices.Concat(
		unownedPartitions(w),
		stoppedCheckpoints(w),
		staleNewestPass(w),
		passesWithoutVisibility(w),
		passesWithEveryReadFailed(w),
		projectsFailingEveryPass(w),
		staleReadiness(w),
	)
	if len(reasons) == 0 {
		return Verdict{Outcome: Keep, Reasons: []Reason{}}
	}
	return Verdict{Outcome: Revert, Reasons: reasons}
}

func staleReadiness(w Window) []Reason {
	if _, reason := fanoutready.DecodeStored(w.Readiness.Data, w.Readiness.Time, w.Readiness.Seq, w.Readings[1].At); reason != "" {
		return []Reason{{Rule: RuleStaleReadiness}}
	}
	return nil
}

func unownedPartitions(w Window) []Reason {
	var reasons []Reason
	for p, owner := range w.Owners {
		if owner == nil {
			reasons = append(reasons, partitionReason(RuleUnownedPartition, p))
		}
	}
	return reasons
}

func stoppedCheckpoints(w Window) []Reason {
	first, second := w.Readings[0], w.Readings[1]
	if second.LastSeq <= first.LastSeq {
		return nil
	}
	var reasons []Reason
	for p, now := range second.Checkpoints {
		before := first.Checkpoints[p]
		moved := now != nil && (before == nil || now.SourceStreamID != before.SourceStreamID || now.SourceSeq != before.SourceSeq)
		if !moved && (now == nil || now.SourceSeq < second.LastSeq) {
			reasons = append(reasons, partitionReason(RuleCheckpointStopped, p))
		}
	}
	return reasons
}

func staleNewestPass(w Window) []Reason {
	if len(w.Passes) == 0 {
		return []Reason{{Rule: RuleNoRecentPass}}
	}
	newest := w.Passes[len(w.Passes)-1]
	if w.Readings[1].At.Sub(newest.Stored) >= passAge {
		return []Reason{{Rule: RuleNoRecentPass, PassSeq: newest.Seq}}
	}
	return nil
}

// passesWithoutVisibility and passesWithEveryReadFailed pass over a pass record that names no
// project, since fan-out's settings refuse an empty project list.
func passesWithoutVisibility(w Window) []Reason {
	return passesWhereEvery(w, RulePassWithoutVisibility, func(line listenerwire.CatchupPassProject) bool {
		return line.Visibility == native.ProjectVisibilityUnknown
	})
}

func passesWithEveryReadFailed(w Window) []Reason {
	return passesWhereEvery(w, RulePassWithEveryReadFailed, func(line listenerwire.CatchupPassProject) bool {
		return line.Outcome == listenerwire.CatchupPassFailed
	})
}

// passesWhereEvery is a reason of rule for each pass record of w that names a project and each of
// whose lines failing holds for.
func passesWhereEvery(w Window, rule Rule, failing func(listenerwire.CatchupPassProject) bool) []Reason {
	var reasons []Reason
	for _, pass := range w.Passes {
		lines := pass.Record.Projects
		if len(lines) > 0 && !slices.ContainsFunc(lines, func(line listenerwire.CatchupPassProject) bool { return !failing(line) }) {
			reasons = append(reasons, Reason{Rule: rule, PassSeq: pass.Seq})
		}
	}
	return reasons
}

func projectsFailingEveryPass(w Window) []Reason {
	if len(w.Passes) == 0 {
		return nil
	}
	var reasons []Reason
	for _, line := range w.Passes[0].Record.Projects {
		if !slices.ContainsFunc(w.Passes, func(pass Pass) bool { return !failsIn(pass, line.Project) }) {
			reasons = append(reasons, Reason{Rule: RuleProjectFailingEveryPass, Project: line.Project})
		}
	}
	return reasons
}

// failsIn reports whether pass names project with no visibility or a failed repository read.
func failsIn(pass Pass, project string) bool {
	i := slices.IndexFunc(pass.Record.Projects, func(line listenerwire.CatchupPassProject) bool { return line.Project == project })
	if i < 0 {
		return false
	}
	line := pass.Record.Projects[i]
	return line.Visibility == native.ProjectVisibilityUnknown || line.Outcome == listenerwire.CatchupPassFailed
}

func partitionReason(rule Rule, p int) Reason {
	partition := uint32(p)
	return Reason{Rule: rule, Partition: &partition}
}
