package prtext

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type wholeBodyCitation struct {
	at  int
	url string
}

func creditedOverTheWholeBody(body string, match []int) (wholeBodyCitation, bool) {
	if !citesGitHubIssue(body[:match[1]], match[0]) {
		return wholeBodyCitation{}, false
	}
	return wholeBodyCitation{match[0], "https://github.com/" + body[match[2]:match[3]] + "/" + body[match[4]:match[5]] + "/issues/" + body[match[6]:match[7]]}, true
}

func bareOverTheWholeBody(repo, body string) []wholeBodyCitation {
	var citations []wholeBodyCitation
	for _, match := range githubBareReference.FindAllStringSubmatchIndex(body, -1) {
		citations = append(citations, wholeBodyCitation{match[2], "https://github.com/" + repo + "/issues/" + body[match[2]:match[3]]})
	}
	return citations
}

func appendUniqueByScan(list []string, values ...string) []string {
	for _, value := range values {
		if !slices.Contains(list, value) {
			list = append(list, value)
		}
	}
	return list
}

func TestUniqueStringsAnswersAsTheScanDid(t *testing.T) {
	t.Parallel()
	draw := rand.New(rand.NewPCG(5041, 2026))
	keyTexts := 0
	for range 500 {
		var text strings.Builder
		for range draw.IntN(300) {
			key := [...]string{"ATTR", "INFRA", "LEGION", "attr"}[draw.IntN(4)] + "-" + strconv.Itoa(draw.IntN(400))
			text.WriteString(key + [...]string{" ", ", ", "\n", "x"}[draw.IntN(4)])
		}
		if got, want := Keys(text.String()), appendUniqueByScan([]string{}, issueKey.FindAllString(text.String(), -1)...); !slices.Equal(got, want) {
			t.Fatalf("Keys keeps %v, want the scan's %v", got, want)
		}
		if got, want := Keys(strings.Split(text.String(), "\n")...), appendUniqueByScan([]string{}, issueKey.FindAllString(text.String(), -1)...); !slices.Equal(got, want) {
			t.Fatalf("Keys across text segments keeps %v, want the scan's %v", got, want)
		}
		keyTexts++
	}
	for range 500 {
		var body strings.Builder
		for range draw.IntN(100) {
			key := [...]string{"ATTR-1", "ATTR-10", "ATTR-2", "attr-1"}[draw.IntN(4)]
			line := [...]string{"Dispatch: ", "\tdIsPaTcH:\t", "mentions ", "dispatch://"}[draw.IntN(4)] + key
			body.WriteString(line + " " + key + "\n")
			n := strconv.Itoa(10 + draw.IntN(20))
			body.WriteString("#" + n + " https://GitHub.COM/acme/old/issues/" + n + " github.com/acme/widgets/issues/" + n + "\n")
		}
		scanTrailers := func(text string, kept []string) []string {
			for _, match := range dispatchTrailer.FindAllStringSubmatch(text, -1) {
				kept = appendUniqueByScan(kept, issueKey.FindAllString(match[1], -1)...)
			}
			return kept
		}
		if got, want := TrailerKeys(body.String()), scanTrailers(body.String(), []string{}); !slices.Equal(got, want) {
			t.Fatalf("TrailerKeys keeps %v, want the scan's %v", got, want)
		}
		text := body.String()
		citations := bareOverTheWholeBody("acme/old", text)
		for _, match := range githubIssuePath.FindAllStringSubmatchIndex(text, -1) {
			if citation, credited := creditedOverTheWholeBody(text, match); credited {
				citations = append(citations, citation)
			}
		}
		slices.SortStableFunc(citations, func(a, b wholeBodyCitation) int { return cmp.Compare(a.at, b.at) })
		wantURLs := []string{}
		for _, citation := range citations {
			wantURLs = appendUniqueByScan(wantURLs, citation.url)
		}
		if got := CitedIssues("acme/old", NewBody(text)); !slices.Equal(got, wantURLs) {
			t.Fatalf("CitedIssues keeps %v, want the scan's %v", got, wantURLs)
		}
	}
	if Keys("") == nil || Keys() == nil || TrailerKeys("") == nil || CitedIssues("acme/widgets", NewBody("")) == nil {
		t.Errorf("a reading that finds nothing answers nil, want an empty list: a nil stored input means it was never read")
	}
	t.Logf("%d key texts, 500 Dispatch trailer bodies, 500 citation bodies checked", keyTexts)
}
