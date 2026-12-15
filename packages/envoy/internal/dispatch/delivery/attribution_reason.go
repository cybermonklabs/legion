package delivery

import (
	"fmt"
	"slices"
	"strings"
)

const noAttributionReason = "no source names an issue Dispatch holds"

// reason describes the candidate's actual input, not merely its shared source name. The facts
// are the same read that produced inputs, so trailer lines and commit positions are still known.
// Quoted trailer literals keep controls visible and NUL representable in an event's JSONB text.
func (candidate attributionCandidate) reason(facts attributionFacts, inputs AttributionInputs) string {
	key := candidate.key
	switch candidate.rank {
	case rankExternalLink:
		return "the external link " + facts.URL + " on " + key
	case rankCitedIssue:
		return "the body cites " + inputs.CitedIssues[candidate.n-1] + ", which " + key + " links"
	case rankBranch:
		return "the head branch " + facts.HeadRef
	case rankBodyTrailer:
		return fmt.Sprintf("the body's trailer %q", decidingTrailer(facts.Body, key))
	case rankCommitTrailer:
		for i, message := range facts.CommitMessages {
			_, below, _ := strings.Cut(message, "\n")
			if line := decidingTrailer(below, key); line != "" {
				return fmt.Sprintf("the trailer %q of commit %d of %d", line, i+1, len(facts.CommitMessages))
			}
		}
	case rankTitleBodyMention:
		if mentionsIssue(facts.Title, key) {
			return key + " mentioned in the title"
		}
		return key + " mentioned in the body"
	case rankCommitMention:
		for i, message := range facts.CommitMessages {
			if mentionsIssue(message, key) {
				return fmt.Sprintf("%s mentioned in commit %d of %d", key, i+1, len(facts.CommitMessages))
			}
		}
	}
	panic(fmt.Sprintf("attribution candidate %s at rank %d has no deciding input", key, candidate.rank))
}

// storedReason describes the candidate's input as a stored delivery row holds it
// (AttributePullRequests): url is the pull request's own URL, headRef its head branch as its head
// row holds it, and cited the GitHub issues its body cites. The row stores the keys its texts name
// and not the texts, so where reason quotes a trailer line or names the commit it is in, this
// names the key and the kind of text it came from.
func (candidate attributionCandidate) storedReason(url, headRef string, cited []string) string {
	key := candidate.key
	switch candidate.rank {
	case rankExternalLink:
		return "the external link " + url + " on " + key
	case rankCitedIssue:
		if candidate.n >= 1 && candidate.n <= len(cited) {
			return "the body cites " + cited[candidate.n-1] + ", which " + key + " links"
		}
		return "the body cites a GitHub issue " + key + " links"
	case rankBranch:
		if headRef != "" {
			return "the head branch " + headRef
		}
		return "the head branch names " + key
	case rankBodyTrailer:
		return "a Dispatch: trailer of the body names " + key
	case rankCommitTrailer:
		return "a Dispatch: trailer of a commit names " + key
	case rankTitleBodyMention:
		return key + " mentioned in the title or the body"
	case rankCommitMention:
		return key + " mentioned in a commit message"
	}
	panic(fmt.Sprintf("attribution candidate %s at rank %d has no deciding input", key, candidate.rank))
}

func mentionsIssue(text, key string) bool {
	return slices.Contains(issueKeyCandidate.FindAllString(text, -1), key)
}

// decidingTrailer keeps the first line that names key, trimmed of surrounding spaces, tabs and
// carriage returns: dispatchTrailer's `.` matches a `\r`, so a line of a text with CRLF line
// endings (GitHub's web editor writes them) ends in one.
func decidingTrailer(text, key string) string {
	for _, match := range dispatchTrailer.FindAllStringSubmatch(text, -1) {
		if !mentionsIssue(match[1], key) {
			continue
		}
		return strings.Trim(match[0], " \t\r")
	}
	return ""
}
