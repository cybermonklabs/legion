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

// add counts one read of issue that answered read, or failed with err.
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

// logResultsReads writes one line for each repository of reads, in repository order: its reads, the
// reads that failed, the reads that selected heads of a check CI proves and those heads in all
// (IssueResults.CIHeads), each of which a read that listed check runs listed once, and the reads of
// each issue as sorted KEY:n pairs.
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
