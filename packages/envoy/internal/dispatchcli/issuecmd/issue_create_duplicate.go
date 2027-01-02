package issuecmd

import (
	"errors"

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
	return clikit.Failure(clikit.Problem{Code: "POSSIBLE_DUPLICATE", Status: 409, Applied: clikit.AppliedNo, Detail: duplicateDetail(title, candidates, link)})
}

func duplicateCandidates(*dispatchclient.Error) []issues.DuplicateCandidate {
	return nil
}

func duplicateDetail(string, []issues.DuplicateCandidate, func(string) string) string { return "" }
