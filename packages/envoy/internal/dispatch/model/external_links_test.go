package model

import "testing"

func TestTheAddressOfAnExternalLinkDecidesItsKind(t *testing.T) {
	t.Parallel()
	for address, want := range map[string]string{
		"https://github.com/acme/widgets/pull/7":                     "github_pr",
		"http://GitHub.com/Acme/Widgets/Pull/7/?w=1#issuecomment-12": "github_pr",
		"https://github.com/acme/widgets/issues/8#issuecomment-12":   "github_issue",
		"https://github.com/acme/widgets/pull/7/files":               "url",
		"https://github.com/acme/../pull/7":                          "url",
		"https://github.com/acme/widgets/pull/0":                     "url",
		"https://tracker.example/acme/widgets/pull/7":                "url",
	} {
		if got := ExternalLinkAt(address); got != (ExternalLink{URL: address, Kind: want}) {
			t.Errorf("the link at %s is %+v, want the kind %s", address, got, want)
		}
	}
}
