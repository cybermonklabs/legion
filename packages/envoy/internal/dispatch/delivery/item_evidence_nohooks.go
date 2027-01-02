//go:build !testhooks

package delivery

type itemEvidenceSource struct{}

func itemEvidenceSourceOf(_, _ attributionFacts, _ string, _ *Attributor) itemEvidenceSource {
	return itemEvidenceSource{}
}

type itemAnswerList struct{}

func (*itemAnswerList) addItemAnswer(PullRequestHead, bool) {}
