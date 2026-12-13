//go:build engineparity

package pmdoc

// The ask blocks a text declares (QuestionBlocks).
func init() {
	parityFacts["question_blocks"] = func(markdown string) (any, error) {
		return parityResult(QuestionBlocks, markdown)
	}
}
