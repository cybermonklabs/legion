// rules.go is the typed contract of a window repository's rules observation
// (dispatch://INFRA-6597/artifact/plan-md, "Rules observation contract"): whether GitHub requires
// the merge-window check on the window's exact trunk, bound to the App that posts it. Dispatch
// keeps it in merge_window_rules_observations: the merge window's reconcile writes the rules half
// at each rules read (delivery.WindowReconcile) and the evaluator the writer half at each pass
// (Evaluator), and delivery.WindowRulesSource answers it (dispatch://INFRA-7889). Its consumers are
// the API's check before a merge order is written, the window's snapshot (Snapshot.Coverage) and
// the activation gate. A consumer reads it only through RulesSource and judges it only by
// CoverageOf, through CoverageAt.

package mergewindow

import (
	"context"
	"time"
)

// TrunkSource answers a window repository's exact window trunk, the ref CoverageOf holds an
// observation to: "refs/heads/" and the repository's default branch as the window last read it
// (merge_window_repositories.default_branch under the window), "" where the window has not read
// it. An error is a read that failed.
type TrunkSource interface {
	Trunk(ctx context.Context, repo string) (string, error)
}

// CoverageFresh is how old an observation may be and still enforce: the window keeps a
// repository's facts for 15 minutes after its reconcile last read it, and judges it unread after
// that (dispatch://INFRA-6534/artifact/plan-window-md@v20, Decision 8).
const CoverageFresh = 15 * time.Minute

// RulesObservation is one read of a window repository's rules for one exact trunk.
type RulesObservation struct {
	// Repo is the repository, owner/name; Trunk is the exact ref read, "refs/heads/<branch>".
	Repo, Trunk string
	// Known false is a read that failed; Unread names what was not read.
	Known  bool
	Unread string
	// RequiredCheck is that an active rule on Trunk requires the context merge-window.
	RequiredCheck bool
	// IntegrationID is the App that required context is bound to, 0 when unbound. When several
	// active rules require it, it is WriterAppID where any of them binds it, else the first bound
	// App's ID, else 0.
	IntegrationID int64
	// WriterAppID is the App the active check writer posts as.
	WriterAppID int64
	// WriterRevision is the full commit of the active check writer's build.
	WriterRevision string
	// ObservedAt is when the read was made.
	ObservedAt time.Time
}

// RulesSource answers a window repository's latest rules observation. An error is a read that
// failed, which a consumer judges unread (CoverageOf of the zero observation).
type RulesSource interface {
	Rules(ctx context.Context, repo string) (RulesObservation, error)
}

// Coverage is whether an observation enforces merge-window, and the first reason it does not.
type Coverage struct {
	Enforced bool
	Reason   string
}

// The reasons CoverageOf gives an observation that does not enforce, in the order it tries them.
const (
	CoverageUnread      = "unread"
	CoverageWrongTrunk  = "wrong_trunk"
	CoverageNotRequired = "not_required"
	CoverageWrongApp    = "wrong_app"
	CoverageNoWriter    = "no_writer"
	CoverageStale       = "stale"
)

// CoverageOf judges o against trunk, the repository's exact window trunk
// ("refs/heads/" and its default branch under the window), at now. It is enforced only when the
// read is known, of trunk, requires merge-window, binds it to a nonzero App that is the writer's
// own, names the writer's build and is at most CoverageFresh old; otherwise it gives the first
// failing reason in the order of the constants above. The zero observation, which no source and a
// source's error both give, is unread.
func CoverageOf(o RulesObservation, trunk string, now time.Time) Coverage {
	switch {
	case !o.Known:
		return Coverage{Reason: CoverageUnread}
	case trunk == "" || o.Trunk != trunk:
		return Coverage{Reason: CoverageWrongTrunk}
	case !o.RequiredCheck:
		return Coverage{Reason: CoverageNotRequired}
	case o.IntegrationID == 0 || o.IntegrationID != o.WriterAppID:
		return Coverage{Reason: CoverageWrongApp}
	case o.WriterRevision == "":
		return Coverage{Reason: CoverageNoWriter}
	case now.Sub(o.ObservedAt) > CoverageFresh:
		return Coverage{Reason: CoverageStale}
	}
	return Coverage{Enforced: true}
}

// CoverageAt is CoverageOf of repo's observation, which rules answers, against its window trunk,
// which trunks answers, at now: the one judgement every consumer makes of a source. A source that
// is nil or whose read fails gives the zero observation or the empty trunk, which CoverageOf
// judges unread, so no read that failed reads as enforced.
func CoverageAt(ctx context.Context, rules RulesSource, trunks TrunkSource, repo string, now time.Time) Coverage {
	var observation RulesObservation
	if rules != nil {
		if read, err := rules.Rules(ctx, repo); err == nil {
			observation = read
		}
	}
	var trunk string
	if trunks != nil {
		if read, err := trunks.Trunk(ctx, repo); err == nil {
			trunk = read
		}
	}
	return CoverageOf(observation, trunk, now)
}
