package checkapply

import (
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// VerificationBasis is what a joined approval proves of an issue's Verification: the document
// it read (Artifact), the branch of the pull request it approved (Branch), the RequiredWords of
// each check that applied to that branch, by check ID (Checks), and the owner event sequence it
// was taken at (Sequence). Its JSON is a stored format: the joined approvals of
// workflow_task_carried_heads keep it as verification_basis.
type VerificationBasis struct {
	Artifact string            `json:"artifact"`
	Branch   string            `json:"branch"`
	Checks   map[string]string `json:"checks"`
	Sequence int64             `json:"sequence"`
}

// On reports whether the basis was taken on branch with words for each check it names.
func (b VerificationBasis) On(branch string) bool {
	return b.Branch == branch && !slices.Contains(slices.Collect(maps.Values(b.Checks)), "")
}

// ChecksFor is RequiredWordsFor of the checks ChecksForPR applies to a pull request on the
// basis's branch in repo.
func (b VerificationBasis) ChecksFor(repo string, checks []Check) map[string]string {
	return RequiredWordsFor(checks, ChecksForPR(DocOf(checks), repo, b.Branch))
}

// Matches reports whether checks apply in repo the same checks with the same words as the basis.
func (b VerificationBasis) Matches(repo string, checks []Check) bool {
	return maps.Equal(b.Checks, b.ChecksFor(repo, checks))
}

// Proves reports whether a pass recorded against a check with the given words still proves the
// basis's check block: the words are known and are the words the basis holds for that block.
func (b VerificationBasis) Proves(block, words string) bool {
	return words != "" && b.Checks[block] == words
}

// RequiredWordsFor maps the ID of each check that applicable names to its RequiredWords. Where
// two checks share an ID, the later one's words stand.
func RequiredWordsFor(checks []Check, applicable []string) map[string]string {
	words := make(map[string]string, len(applicable))
	for _, check := range checks {
		if slices.Contains(applicable, check.ID) {
			words[check.ID] = check.RequiredWords
		}
	}
	return words
}

// RequiredWords is the text sum of a check block rendered without its branches attribute, since
// ChecksForPR, not the words, decides the branches a check applies to. It is "" where the block
// renders to nothing or does not render.
func RequiredWords(node *pmdoc.Node) string {
	check := *node
	check.Attrs.Block = maps.Clone(node.Attrs.Block)
	delete(check.Attrs.Block, "branches")
	text, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{&check}})
	if err != nil || text == "" {
		return ""
	}
	return refs.BlockTextSum(text)
}
