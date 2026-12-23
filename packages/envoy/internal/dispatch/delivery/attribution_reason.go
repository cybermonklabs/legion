package delivery

import (
	"fmt"
	"slices"
	"strings"
)

const noAttributionReason = "no source names an issue of the pull request's repository"

// attributedTo is the verdict both judges of a pull request's issue give from what they read: the
// head write (headAttribution) and the walk of the stored rows (AttributePullRequests). It credits
// nobody, with source none, where headRepo, the repository the head branch lives in, is not the
// pull request's own (headInOwnRepository: a fork's head, or "" for a deleted fork's), whatever
// the candidates name, since anyone may open a pull request from a fork at a commit of their
// choosing and title it after an issue; else the first held candidate's issue and source (picked,
// nil where none is held); else nobody. headAttribution passes the head repository its caller
// read: headRepositoryOf's answer for a read of GitHub, the envelope's head repository for an
// envelope; the walk passes the one the stored inputs hold, which it judges only once a read
// stored one (attributionInputsUnread).
func attributedTo(repo, headRepo string, picked *attributionCandidate) (*string, attributionSource) {
	if picked == nil || !headInOwnRepository(repo, headRepo) {
		return nil, sourceNone
	}
	return &picked.key, picked.source
}

// attributionReasonOf is the deciding input of attributedTo's verdict, as non-empty text: the
// head's repository where it holds the pull request to nobody; else the picked candidate's input;
// else the first candidate's input (passed, the first candidate of the first source that names an
// issue, held or not) and that its issue is not one of the pull request's repository; else that no
// source names an issue. describe states a candidate's input (decidingInput, with what the caller
// holds of the pull request); it is not called on the fork's path.
func attributionReasonOf(repo, headRepo string, picked, passed *attributionCandidate, describe func(attributionCandidate) string) string {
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

// decidingInput describes the candidate's actual input, not merely its shared source name: url is
// the pull request's own URL, headRef its head branch, cited the GitHub issues its body cites, and
// texts the read of its title, body and commit messages where the caller holds one
// (headAttribution), nil where it holds only the keys they name (the walk of the stored rows,
// AttributePullRequests). With the texts it quotes the deciding trailer line and names the commit
// it is in; quoted trailer literals keep controls visible and NUL representable in an event's
// JSONB text. Without them it names the key and the kind of text it came from.
func (candidate attributionCandidate) decidingInput(url, headRef string, cited []string, texts *attributionFacts) string {
	key := candidate.key
	switch candidate.rank {
	case rankExternalLink:
		return "the external link " + url + " on " + key
	case rankCitedIssue:
		// The citations the row stores are the body's, in its order, and n indexes them
		// (attributionCandidates), so cited[n-1] always exists.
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
		return fmt.Sprintf("the body's trailer %q", decidingTrailer(texts.Body, key))
	case rankCommitTrailer:
		if texts == nil {
			return "a Dispatch: trailer of a commit names " + key
		}
		for i, message := range texts.CommitMessages {
			_, below, _ := strings.Cut(message, "\n")
			if line := decidingTrailer(below, key); line != "" {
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
		if texts == nil {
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
