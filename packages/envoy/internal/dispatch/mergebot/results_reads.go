package mergebot

import (
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// resultsReads counts the issue-results reads one step made of one repository (Bot.issueResults),
// across every judgement the step drained, so the step writes one line for the repository
// (logResultsReads), which an operator sets beside GitHub's count of the hour.
type resultsReads struct {
	reads, failed, ciReads, ciHeads int
	issues                          map[string]int
}

func (r *resultsReads) add(issue string, read IssueResults, err error) {
	r.reads++
	r.issues[issue]++
	switch {
	case err != nil:
		r.failed++
	case read.CIHeads > 0:
		r.ciReads++
		r.ciHeads += read.CIHeads
	}
}

func logResultsReads(log *slog.Logger, reads map[string]*resultsReads) {
	for _, repo := range slices.Sorted(maps.Keys(reads)) {
		r := reads[repo]
		counts := make([]string, 0, len(r.issues))
		for _, issue := range slices.Sorted(maps.Keys(r.issues)) {
			counts = append(counts, issue+":"+strconv.Itoa(r.issues[issue]))
		}
		log.Info("dispatch: merge bot: read the issues' results", "repo", repo, "reads", r.reads, "failed", r.failed,
			"ci_reads", r.ciReads, "ci_heads", r.ciHeads, "issues", strings.Join(counts, ","))
	}
}
