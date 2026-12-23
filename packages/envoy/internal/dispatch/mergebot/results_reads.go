package mergebot

import (
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type stepResultsReads map[string]*resultsReads

type resultsReads struct {
	failed, ciReads, ciHeads int
	issues                   map[string]int
}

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
