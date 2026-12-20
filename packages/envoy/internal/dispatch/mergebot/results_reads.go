package mergebot

import (
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// stepResultsReads counts, by repository, the issue-results reads one step made to judge its
// windows (Bot.issueResults), across every judgement the step drained, so the step writes one line
// for each repository (log), which an operator sets beside GitHub's count of the hour. It is nil
// outside a step, and then counts nothing.
type stepResultsReads map[string]*resultsReads

// resultsReads is one repository's count: the reads of each issue, and of all of them the reads
// that failed, the reads that selected heads of a check CI proves, whether or not they failed, and
// those heads.
type resultsReads struct {
	failed, ciReads, ciHeads int
	issues                   map[string]int
}

// add counts read, the results of issue read in repo, which err failed; a failed read's heads count
// too, as IssueResults.CIHeads says.
func (s stepResultsReads) add(repo, issue string, read IssueResults, err error) {
	if s == nil {
		return
	}
	r := s[repo]
	if r == nil {
		r = &resultsReads{issues: map[string]int{}}
		s[repo] = r
	}
	r.issues[issue]++
	if err != nil {
		r.failed++
	}
	if read.CIHeads > 0 {
		r.ciReads++
		r.ciHeads += read.CIHeads
	}
}

// log writes one line for each repository the step read, in order. Its reads are the sum of its
// issues' reads.
func (s stepResultsReads) log(log *slog.Logger) {
	for _, repo := range slices.Sorted(maps.Keys(s)) {
		r := s[repo]
		reads := 0
		counts := make([]string, 0, len(r.issues))
		for _, issue := range slices.Sorted(maps.Keys(r.issues)) {
			reads += r.issues[issue]
			counts = append(counts, issue+":"+strconv.Itoa(r.issues[issue]))
		}
		log.Info("dispatch: merge bot: read the issues' results", "repo", repo, "reads", reads, "failed", r.failed,
			"ci_reads", r.ciReads, "ci_heads", r.ciHeads, "issues", strings.Join(counts, ","))
	}
}
