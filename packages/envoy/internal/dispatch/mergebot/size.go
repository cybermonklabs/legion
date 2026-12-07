package mergebot

import "math"

// The bounds of the group size rule (R4, dispatch://INFRA-7964/spec, "Group size").
const (
	// MinSize is the smallest group the bot builds: under it a group is one pull request, and
	// the groups buy nothing.
	MinSize = 2
	// MaxSize is the largest, which keeps a split of a red group at six levels or fewer.
	MaxSize = 50
	// UnmeasuredSize is the size until RateSample pull-request heads have ended.
	UnmeasuredSize = 10
	// RateSample is how many ended pull-request heads the failure rate is read over.
	RateSample = 100
)

// GroupSize is N, the largest group size at which a group passes at least half the time:
// N = floor(ln 0.5 / ln(1 - failureRate)), held between MinSize and MaxSize, where failureRate is
// p, the share of grouped pull requests a red group removed for a failure of their own
// (FailureRate). With one cause in a red group a split costs about log2(N) more runs, most of
// them on the cache, so a larger group lands more pull requests for each run until failures take
// over, and at a pass rate of one half they begin to. Until RateSample heads are measured
// (sample), there is no rate to read and the size is UnmeasuredSize.
func GroupSize(failureRate float64, sample int) int {
	if sample < RateSample {
		return UnmeasuredSize
	}
	size := MaxSize
	if failureRate > 0 {
		size = int(math.Floor(math.Log(0.5) / math.Log(1-failureRate)))
	}
	return min(max(size, MinSize), MaxSize)
}

// FailureRate is p, the share of the last RateSample pull-request heads that ended which a red
// group removed for a failure of their own (OutcomeLeftOwnFailure), and how many ended heads it
// was read over. outcomes are the bot's own records of heads that ended, newest first
// (Store.LastOutcomes): a head that merged, and one that left the merge queue for anything but
// its own failure, counts in the sample and not in the rate.
//
// Each head counts once however many of GitHub's cumulative merge groups held it: GitHub makes
// one merge group for each entry of a tested group, so one pull request can be in several, and
// counting its one failure once for each would read the rate as several times itself and build
// groups far smaller than the failures call for. The newest record of a head is the one that
// counts.
func FailureRate(outcomes []Outcome) (float64, int) {
	type head struct {
		number int
		sha    string
	}
	counted := make(map[head]bool, min(len(outcomes), RateSample))
	sample, failures := 0, 0
	for _, outcome := range outcomes {
		key := head{outcome.Number, outcome.Head}
		if counted[key] {
			continue
		}
		counted[key] = true
		sample++
		if outcome.Kind == OutcomeLeftOwnFailure {
			failures++
		}
		if sample == RateSample {
			break
		}
	}
	if sample == 0 {
		return 0, 0
	}
	return float64(failures) / float64(sample), sample
}
