package checkapply

import (
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// VerificationBasis is what a joined approval proves of an issue's Verification: the document
// it read (Artifact), the branch of the pull request it approved (Branch), the RequiredWords and
// the Words of each check that applied to that branch, by check ID (Checks and Words), and the
// owner event sequence it was taken at (Sequence). Its JSON is a stored format: the joined
// approvals of workflow_task_carried_heads keep it as verification_basis, and Words beside it as
// verification_words, because a release that knows no Words ends an approval whose
// verification_basis holds more than its own. An approval that such a release recorded has none.
type VerificationBasis struct {
	Artifact string            `json:"artifact"`
	Branch   string            `json:"branch"`
	Checks   map[string]string `json:"checks"`
	Sequence int64             `json:"sequence"`
	Words    map[string]string `json:"-"`
}

// On reports whether the basis was taken on branch with words for each check it names.
func (b VerificationBasis) On(branch string) bool {
	return b.Branch == branch && !slices.Contains(slices.Collect(maps.Values(b.Checks)), "")
}

// Of is the basis with the words of the checks that ChecksForPR applies to a pull request on the
// basis's branch in repo.
func (b VerificationBasis) Of(repo string, checks []Check) VerificationBasis {
	return b.Holding(checks, ChecksForPR(DocOf(checks), repo, b.Branch))
}

// Holding is the basis with the words of the checks that applicable names. Where two checks share
// an ID, the later one's words stand.
func (b VerificationBasis) Holding(checks []Check, applicable []string) VerificationBasis {
	b.Checks, b.Words = make(map[string]string, len(applicable)), make(map[string]string, len(applicable))
	for _, check := range checks {
		if slices.Contains(applicable, check.ID) {
			b.Checks[check.ID], b.Words[check.ID] = check.RequiredWords, check.Words
		}
	}
	return b
}

// Matches reports whether checks apply in repo the same checks with the same words as the basis.
func (b VerificationBasis) Matches(repo string, checks []Check) bool {
	now := b.Of(repo, checks)
	for id := range now.Checks {
		if !b.holds(id, now.Words[id], now.Checks[id]) {
			return false
		}
	}
	return len(now.Checks) == len(b.Checks)
}

// Proves reports whether a pass recorded against check still proves the basis's check of that ID:
// its words are known and are the words the basis holds.
func (b VerificationBasis) Proves(check Check) bool {
	return b.holds(check.ID, check.Words, check.RequiredWords)
}

func (b VerificationBasis) holds(id, words, required string) bool {
	return required != "" && b.Checks[id] == required || words != "" && b.Words[id] == words
}

// RequiredWords is the text sum of a check block rendered without its branches attribute, since
// ChecksForPR, not the words, decides the branches a check applies to. It is "" where the block
// renders to nothing or does not render.
func RequiredWords(node *pmdoc.Node) string {
	text, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{withoutBranches(node)}})
	if err != nil || text == "" {
		return ""
	}
	return refs.BlockTextSum(text)
}

// Words is the sum of what a check block says, without its branches attribute. Unlike
// RequiredWords, it is the same for each way to write the check in Markdown.
func Words(node *pmdoc.Node) string { return pmdoc.BlockSum(withoutBranches(node)) }

func withoutBranches(node *pmdoc.Node) *pmdoc.Node {
	check := *node
	check.Attrs.Block = maps.Clone(node.Attrs.Block)
	delete(check.Attrs.Block, "branches")
	return &check
}
