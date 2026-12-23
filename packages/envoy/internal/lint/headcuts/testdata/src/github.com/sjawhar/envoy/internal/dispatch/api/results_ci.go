package api // want `^headcuts: api/results_ci\.go ciUnreadDetail is an entry of headcuts\.Exempt and makes no plain cut any more: take it off the list$`

import "github.com/sjawhar/envoy/internal/dispatch/text"

// ciObserved, ciAnswerOfSelection and ciMapUnreadDetail are listed sites; ciUnreadDetail, listed
// beside them, is gone.
func ciObserved(output string) []string {
	var parts []string
	parts = append(parts, text.HeadRunes(output, 2000)) // allowed: a listed site
	return parts
}

func ciAnswerOfSelection(detail string) string {
	return text.HeadRunes(detail, 500) // allowed: a listed site
}

func ciMapUnreadDetail(detail string) string {
	return text.HeadRunes(detail, 500) // allowed: a listed site
}
