package delivery

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/attributiontext"
)

const noAttributionReason = "no source names an issue of the pull request's repository"

func attributedTo(repo, headRepo string, picked *attributionCandidate) (*string, attributionSource) {
	if picked == nil || picked.source != sourceTaskBinding && !headInOwnRepository(repo, headRepo) {
		return nil, sourceNone
	}
	return &picked.key, picked.source
}

func attributionReasonOf(repo, headRepo string, picked, passed *attributionCandidate, describe func(attributionCandidate) string) string {
	if picked != nil && picked.source == sourceTaskBinding {
		return describe(*picked)
	}
	if !headInOwnRepository(repo, headRepo) {
		if headRepo == "" {
			return "the head branch names no repository"
		}
		return "the head branch is in " + headRepo + ", not " + repo
	}
	switch {
	case picked != nil:
		return describe(*picked)
	case passed != nil:
		return describe(*passed) + ", but " + passed.key + " is not an issue of " + repo
	}
	return noAttributionReason
}

func (candidate attributionCandidate) decidingInput(url, headRef string, cited []string, texts *attributionFacts) string {
	key := candidate.key
	switch candidate.rank {
	case rankTaskBinding:
		return taskPullAttributionReason
	case rankExternalLink:
		return "the external link " + url + " on " + key
	case rankCitedIssue:
		return "the body cites " + cited[candidate.n-1] + ", which " + key + " links"
	case rankBranch:
		if headRef != "" {
			return "the head branch " + headRef
		}
		return "the head branch names " + key
	case rankSingleTitle:
		return key + " mentioned in the title"
	case rankBodyTrailer:
		if texts == nil {
			return "a Dispatch: trailer of the body names " + key
		}
		return fmt.Sprintf("the body's trailer %q", trailerLineNaming(texts.bodyTrailerLines(), key))
	case rankCommitTrailer:
		if texts == nil || texts.commits != nil {
			return "a Dispatch: trailer of a commit names " + key
		}
		for i, message := range texts.CommitMessages {
			_, below, _ := strings.Cut(message, "\n")
			if line := attributiontext.TrailerNaming(below, key); line != "" {
				return fmt.Sprintf("the trailer %q of commit %d of %d", line, i+1, len(texts.CommitMessages))
			}
		}
	case rankTitleBodyMention:
		switch {
		case texts == nil:
			return key + " mentioned in the title or the body"
		case mentionsIssue(texts.Title, key):
			return key + " mentioned in the title"
		}
		return key + " mentioned in the body"
	case rankCommitMention:
		if texts == nil || texts.commits != nil {
			return key + " mentioned in a commit message"
		}
		for i, message := range texts.CommitMessages {
			if mentionsIssue(message, key) {
				return fmt.Sprintf("%s mentioned in commit %d of %d", key, i+1, len(texts.CommitMessages))
			}
		}
	}
	panic(fmt.Sprintf("attribution candidate %s at rank %d has no deciding input", key, candidate.rank))
}

func mentionsIssue(text, key string) bool {
	return slices.Contains(attributiontext.Keys(text), key)
}

func trailerLineNaming(lines []string, key string) string {
	for _, line := range lines {
		if named := attributiontext.TrailerNaming(line, key); named != "" {
			return named
		}
	}
	return ""
}
