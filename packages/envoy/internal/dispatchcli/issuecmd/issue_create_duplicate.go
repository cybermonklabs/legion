package issuecmd

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire/issues"
)

func duplicateRefusal(err error, title string, link func(string) string) error {
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) || remote.Problem.Code != "POSSIBLE_DUPLICATE" {
		return err
	}
	candidates := duplicateCandidates(remote)
	if len(candidates) == 0 {
		return err
	}
	return clikit.Failure(clikit.Problem{Code: "POSSIBLE_DUPLICATE", Status: 409, Applied: clikit.AppliedNo, Detail: duplicateDetail(title, candidates, link), Members: remote.Members()})
}

func duplicateCandidates(remote *dispatchclient.Error) []issues.DuplicateCandidate {
	var refusal issues.DuplicateRefusal
	if json.Unmarshal(remote.Body, &refusal) != nil {
		return nil
	}
	return refusal.Candidates
}

func duplicateDetail(title string, candidates []issues.DuplicateCandidate, link func(string) string) string {
	lines := []string{`Not created: "` + title + `" is a near copy of an open issue.`}
	for _, candidate := range candidates {
		href := candidate.Href
		if strings.HasPrefix(href, "/") {
			href = link(href)
		}
		lines = append(lines, candidate.Key+" ["+candidate.Status+"] "+candidate.Title+" → "+href)
	}
	lines = append(lines,
		"Read each issue above. If one is the same work, fold this into it by the duplicate rule of skill://using-dispatch.",
		"If none is, run dispatch issue create again with --force, and write in the new issue's spec why it is not each issue named here.")
	return strings.Join(lines, "\n")
}
