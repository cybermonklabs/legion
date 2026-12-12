package envoyload

// settle.go is H10's settle (COUNTERS.md, "Settle, then compare"; the state table "Settle", rows
// S1 to S5). The run's own settle after its last phase records the fence as it stops the
// generators (S1) and keeps draining while live work before the fence remains, within the run's
// settle bound, intentionally absent work, a silenced session's among it, not holding it (S2); this
// settle reads it once, and a run's settle that ended with live work before the fence left, or
// with no consumer-list read, fails it at once (S4). It then compares at the first cut where the
// taps are flushed, no relevant event entered between the paired tap snapshots around the scrape,
// and, in a run that compares the census, the committed record covers every independently stored
// sequence through the fence and each listener serves that record (S3); a relevant event between
// the snapshots discards the cut and another is taken within the bound (S5); the bound passing, or
// a required read the run has no source for, fails the settle with its reason and makes no
// numerical pass (S4).
//
// The census at the fence is H10B's evidence (census_evidence.go): the harness reads
// census/frontier with its own user before each scrape, and on a normal build each listener's
// scrape must serve U, the baseline sequence and the baseline time equal to that record, with no
// control route asked; on a tagged build each listener's control must also serve the record's
// bucket incarnation, revision and nonce. A frontier or a quiet stream alone is never completion:
// every stored sequence through the fence, from the independent ordered stream consumer, must be
// covered by the record and not awaited, on both kinds of build.

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// The settle's states (the state table "Settle").
const (
	SettleGenerating = "generating"
	SettleSettling   = "settling"
	SettleCompared   = "compared"
	SettleFailed     = "failed"
)

// settleRetry is the pace of the settle's attempts where Settle.Retry is not set.
const settleRetry = time.Second

// SettleFence is the phase's fence: when the generators were stopped and the stream's last
// sequence then.
type SettleFence struct {
	At        time.Time `json:"at"`
	StreamSeq uint64    `json:"stream_seq"`
}

// SettleWork is the work the settle waits on: Live, the live work before the fence still
// outstanding, and Absent, the intentionally absent work, which holds nothing.
type SettleWork struct {
	Live   int `json:"live"`
	Absent int `json:"absent"`
}

// TapSnapshot is one snapshot of the taps: whether every tap is flushed, and how many relevant
// events the taps had seen by then.
type TapSnapshot struct {
	At       time.Time `json:"at"`
	Flushed  bool      `json:"flushed"`
	Relevant uint64    `json:"relevant"`
}

// SettleScrape is one scrape of every program, with each listener's census observation.
type SettleScrape struct {
	StartedAt   time.Time           `json:"started_at"`
	CompletedAt time.Time           `json:"completed_at"`
	Census      []CensusObservation `json:"census"`
}

// SettleWorkload is the run's own settle after its last phase as the settle reads it: the fence it
// recorded as it stopped the generators, the work it left (its live work before the fence still
// outstanding, and its intentionally absent work), and why its consumer-list read is missing, nil
// where the run recorded it complete.
type SettleWorkload struct {
	Fence     SettleFence
	Work      SettleWork
	Consumers error
}

// SettleSource is what the settle reads.
type SettleSource interface {
	// Workload is the run's own settle after its last phase, which stopped the generators at its
	// fence and drained the live work before it within the run's settle bound; the settle stops and
	// drains nothing itself.
	Workload(context.Context) (SettleWorkload, error)
	// TapSnapshot flushes the taps and snapshots them.
	TapSnapshot(context.Context) (TapSnapshot, error)
	// Scrape scrapes every program.
	Scrape(context.Context) (SettleScrape, error)
}

// SettleCensus is the census's part of the settle in a run that compares the census: the build's
// kind, the harness's read of the committed record, the independently stored sequences through
// the fence, and, on a tagged build alone, each listener's control census read.
type SettleCensus struct {
	Build         CensusBuildKind
	ReadCommitted func(context.Context) (CensusCommitted, error)
	Identities    func(context.Context, SettleFence) ([]uint64, error)
	Control       func(ctx context.Context, instance string) (CensusControlRead, error)
}

// Settle settles a phase within Bound of its fence, trying a cut each Retry, on the clock Now and
// Sleep.
type Settle struct {
	Bound  time.Duration
	Retry  time.Duration
	Now    func() time.Time
	Sleep  func(context.Context, time.Duration) error
	Source SettleSource
	Census *SettleCensus
}

// SettleCut is the cut a settle compares at: the paired tap snapshots, the scrape between them
// and the committed record read before the scrape.
type SettleCut struct {
	Before    TapSnapshot      `json:"before"`
	Scrape    SettleScrape     `json:"scrape"`
	After     TapSnapshot      `json:"after"`
	Committed *CensusCommitted `json:"committed"`
}

// SettleAttempt is one attempt at a cut: what held it, none for the attempt that compared, and
// whether a relevant event between its snapshots discarded it (S5).
type SettleAttempt struct {
	At        time.Time `json:"at"`
	Holds     []string  `json:"holds"`
	Discarded bool      `json:"discarded"`
}

// SettleResult is a settle's end: compared at Cut, or failed with Reason and no cut.
type SettleResult struct {
	State     string          `json:"state"`
	Fence     SettleFence     `json:"fence"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at"`
	Cut       *SettleCut      `json:"cut"`
	Attempts  []SettleAttempt `json:"attempts"`
	Reason    string          `json:"reason,omitempty"`
}

// Run settles the phase: S1 and S2 are the run's own settle (Workload), which a settle that left
// live work before the fence, or no consumer-list read, fails at once (S4); then S3 to S5 until a
// cut compares or the bound passes.
func (s *Settle) Run(ctx context.Context) SettleResult {
	result := SettleResult{State: SettleGenerating, StartedAt: s.Now(), Attempts: []SettleAttempt{}}
	fail := func(reason string) SettleResult {
		result.State, result.Reason, result.Cut, result.EndedAt = SettleFailed, reason, nil, s.Now()
		return result
	}
	if missing := s.missingReads(); missing != "" {
		return fail("a required read is missing: " + missing)
	}
	w, err := s.Source.Workload(ctx)
	if err != nil {
		return fail("the run's settle: " + err.Error())
	}
	result.Fence = w.Fence
	switch {
	case w.Work.Live > 0:
		return fail(fmt.Sprintf("the run's settle ended its bound with %d live work before the fence remaining", w.Work.Live))
	case w.Consumers != nil:
		return fail("the consumer-list read: " + w.Consumers.Error())
	}
	fence := w.Fence
	result.State = SettleSettling
	deadline := s.Now().Add(s.Bound)
	retry := s.Retry
	if retry <= 0 {
		retry = settleRetry
	}
	for {
		cut, attempt := s.attempt(ctx, fence)
		result.Attempts = append(result.Attempts, attempt)
		if cut != nil {
			result.State, result.Cut, result.EndedAt = SettleCompared, cut, s.Now()
			return result
		}
		if err := ctx.Err(); err != nil {
			return fail("the settle was canceled: " + strings.Join(attempt.Holds, "; "))
		}
		if !s.Now().Before(deadline) {
			return fail(fmt.Sprintf("the settle bound %s passed: %s", s.Bound, strings.Join(attempt.Holds, "; ")))
		}
		if err := s.Sleep(ctx, min(retry, deadline.Sub(s.Now()))); err != nil {
			return fail("the settle was canceled: " + err.Error())
		}
	}
}

// missingReads names each read the run needs and has no source for.
func (s *Settle) missingReads() string {
	var missing []string
	if s.Source == nil {
		missing = append(missing, "the run's settle, the tap and the scrape reads")
	}
	if c := s.Census; c != nil {
		if c.ReadCommitted == nil {
			missing = append(missing, "the harness's read of census/frontier")
		}
		if c.Identities == nil {
			missing = append(missing, "the stored sequences through the fence")
		}
		if c.Build == CensusTagged && c.Control == nil {
			missing = append(missing, "the tagged control's census read")
		}
	}
	return strings.Join(missing, "; ")
}

// attempt tries one cut: a cut to compare at, or the attempt and what held it.
func (s *Settle) attempt(ctx context.Context, fence SettleFence) (*SettleCut, SettleAttempt) {
	attempt := SettleAttempt{At: s.Now()}
	hold := func(format string, args ...any) { attempt.Holds = append(attempt.Holds, fmt.Sprintf(format, args...)) }
	var committed *CensusCommitted
	if c := s.Census; c != nil {
		read, err := c.ReadCommitted(ctx)
		if err != nil {
			hold("the read of census/frontier: %v", err)
			return nil, attempt
		}
		committed = &read
		stored, err := c.Identities(ctx, fence)
		if err != nil {
			hold("the stored sequences through the fence: %v", err)
			return nil, attempt
		}
		for _, seq := range stored {
			if !read.Covers(seq) {
				hold("the stored sequence %d is not covered by the committed record (baseline %d, frontier %d, awaited %v)", seq, read.BaselineSequence, read.Frontier, read.Awaited)
			}
		}
		if len(attempt.Holds) > 0 {
			return nil, attempt
		}
	}
	before, err := s.Source.TapSnapshot(ctx)
	if err != nil || !before.Flushed {
		hold("the taps before the scrape are not flushed (%v)", err)
		return nil, attempt
	}
	scrape, err := s.Source.Scrape(ctx)
	if err != nil {
		hold("the scrape: %v", err)
		return nil, attempt
	}
	after, err := s.Source.TapSnapshot(ctx)
	if err != nil || !after.Flushed {
		hold("the taps after the scrape are not flushed (%v)", err)
		return nil, attempt
	}
	if after.Relevant != before.Relevant {
		attempt.Discarded = true
		hold("%d relevant events entered between the tap snapshots", after.Relevant-before.Relevant)
		return nil, attempt
	}
	if c := s.Census; c != nil {
		if len(scrape.Census) == 0 {
			hold("the scrape holds no listener's census observation")
		}
		for i := range scrape.Census {
			o := &scrape.Census[i]
			o.Kind, o.Control = c.Build, nil
			if c.Build == CensusTagged {
				read, err := c.Control(ctx, o.InstanceID)
				if err != nil {
					o.MatchesSnapshot = new(false)
					hold("%s's control census read: %v", o.InstanceID, err)
					continue
				}
				o.Control = &read
			}
			matches, why := o.Judge(*committed)
			o.MatchesSnapshot = new(matches)
			if !matches {
				hold("%s", why)
			}
		}
		if len(attempt.Holds) > 0 {
			return nil, attempt
		}
	}
	return &SettleCut{Before: before, Scrape: scrape, After: after, Committed: committed}, attempt
}
