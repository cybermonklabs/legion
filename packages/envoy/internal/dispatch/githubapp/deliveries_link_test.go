package githubapp

import (
	"net/http"
	"strings"
	"testing"
)

// Numeric and cursor listings use the same origin check. Only rel="next" is checked.
func TestNextLinkStaysOnTheAPIOrigin(t *testing.T) {
	const base = "https://api.github.com"
	client := pageTestClient(t, base)
	for _, value := range []string{
		`<https://api.github.com/app/hook/deliveries?cursor=v1_2&per_page=100>; rel="next"`,
		`<https://collector.example/app/hook/deliveries?cursor=v1_2>; rel="first"`,
	} {
		if err := checkPageLinks(http.Header{"Link": {value}}, base, client.isAPIOrigin); err != nil {
			t.Errorf("link %s: %v, want no refusal", value, err)
		}
	}
	foreign := `<https://collector.example/app/hook/deliveries?cursor=v1_2>; rel="next"`
	if err := checkPageLinks(http.Header{"Link": {foreign}}, base, client.isAPIOrigin); err == nil || !strings.Contains(err.Error(), "leaves the API origin") {
		t.Fatalf("foreign next page: got %v, want a refusal", err)
	}
}

// The length check bounds a next-page target; the refusal shows only the start
// of a link past the bound and names its size.
func TestANextLinkPastItsBoundIsRefusedAndShownToABound(t *testing.T) {
	const base = "https://api.github.com"
	client := pageTestClient(t, base)
	start := base + "/app/hook/deliveries?per_page=100&cursor="
	long := start + strings.Repeat("v", 1<<20)
	err := checkPageLinks(http.Header{"Link": {"<" + long + `>; rel="next"`}}, base, client.isAPIOrigin)
	if err == nil {
		t.Fatalf("a next page link of %d bytes was accepted, want a refusal", len(long))
	}
	text := err.Error()
	t.Logf("bytes=%d", len(text))
	if len(text) > 1024 || !strings.Contains(text, start) || !strings.Contains(text, "bytes)") {
		t.Errorf("the refusal of a next page link of %d bytes is %d bytes and begins %.160q, want at most 1,024 that keep the start of the link and its size", len(long), len(text), text)
	}
	atBound := start + strings.Repeat("v", nextLinkMaxBytes-len(start))
	if err := checkPageLinks(http.Header{"Link": {"<" + atBound + `>; rel="next"`}}, base, client.isAPIOrigin); err != nil {
		t.Errorf("a next page link of %d bytes, the bound: %v, want it accepted", len(atBound), err)
	}
}
