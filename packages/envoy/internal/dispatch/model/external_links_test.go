package model

import (
	"encoding/json"
	"os"
	"testing"
)

func TestTheAddressOfAnExternalLinkDecidesItsKind(t *testing.T) {
	t.Parallel()
	type example struct{ address, want string }
	examples := []example{
		{"https://github.com/acme/widgets/pull/7", "github_pr"},
		{"http://GitHub.com/Acme/Widgets/pull/7/?w=1#issuecomment-12", "github_pr"},
		{"https://github.com/acme/widgets/issues/8#issuecomment-12", "github_issue"},
		{" \r\n\thttps://github.com/acme/widgets/pull/7\n ", "github_pr"},
		{"https://user:word@github.com:0443/acme/widgets/pull/7", "github_pr"},
		{"https://\uff47ithub.com/acme/widgets/pull/7", "github_pr"},
		{"https://git%68ub.com/acme/widgets/issues/7", "github_issue"},
		{"https://github.com/-acme/.../pull/7", "github_pr"},
		{"https://github.com/acme/widgets/issues/9007199254740991", "github_issue"},
		{"https://github.com/acme/widgets/issues/9007199254740992", "url"},
		{"https://github.com:65536/acme/widgets/pull/7", "url"},
		{"https://github.com/acme/widgets/Pull/7", "url"},
		{"https://github.com/acme/widgets/pull/7/files", "url"},
		{"https://github.com/acme/../pull/7", "url"},
		{"https://github.com/./widgets/pull/7", "url"},
		{"https://github.com/acme/widgets/pull/0", "url"},
		{"https://tracker.example/acme/widgets/pull/7", "url"},
		{"", "url"},
	}

	raw, err := os.ReadFile("../../prtext/testdata/github-addresses.json")
	if err != nil {
		t.Fatalf("read the addresses that the page's parser is tested with: %v", err)
	}
	var rows []struct {
		Value   string `json:"value"`
		Address *struct {
			Kind string `json:"kind"`
		} `json:"address"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse the addresses that the page's parser is tested with: %v", err)
	}
	kinds := map[string]string{"pull": "github_pr", "issue": "github_issue"}
	shared := map[string]int{}
	for _, row := range rows {
		want := "url"
		if row.Address != nil {
			want = kinds[row.Address.Kind]
		}
		shared[want]++
		examples = append(examples, example{row.Value, want})
	}
	if shared["github_pr"] == 0 || shared["github_issue"] == 0 || shared["url"] == 0 || len(shared) != 3 {
		t.Fatalf("the shared addresses hold the kinds %v, want some of github_pr, github_issue and url and no other", shared)
	}

	for _, example := range examples {
		if got := ExternalLinkAt(example.address); got != (ExternalLink{URL: example.address, Kind: example.want}) {
			t.Errorf("the link at %q is %+v, want the kind %s", example.address, got, example.want)
		}
	}
}
