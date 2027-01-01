//go:build testhooks

package prtext

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

// If this test fails because it is brittle, delete it.
func TestCitedIssuesCostsNoMoreForACitationFarFromASpace(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	bySpace, byComma := citationsFarFromASpace()
	var space, comma Reads
	CitedIssues(repo, countedBody(bySpace, &space))
	CitedIssues(repo, countedBody(byComma, &comma))
	t.Logf("separated by spaces %+v, by commas %+v", space, comma)
	for _, problem := range append(holdToTheReader("the citations separated by spaces", bySpace, space), holdToTheReader("the citations separated by commas", byComma, comma)...) {
		t.Error(problem)
	}
	if comma != space {
		t.Errorf("citing %d bytes separated by commas read %+v, and separated by spaces %+v, want the same: a path is read back to the nearest space rather than a bounded run", len(byComma), comma, space)
	}
}

func citationsFarFromASpace() (bySpace, byComma string) {
	one := "github.com/acme/widgets/issues/7"
	prose := strings.Repeat("a", 65536)
	return prose + " " + strings.TrimSuffix(strings.Repeat(one+" ", 200), " "),
		prose + "," + strings.TrimSuffix(strings.Repeat(one+",", 200), ",")
}

func holdToTheReader(what, body string, reads Reads) []string {
	paths := githubIssuePath.FindAllStringIndex(body, -1)
	bares := len(githubBareReference.FindAllStringIndex(body, -1))
	longestPath := 0
	for _, path := range paths {
		longestPath = max(longestPath, path[1]-path[0])
	}
	var problems []string
	if reads.Passes < 1 || reads.Passes > 2 {
		problems = append(problems, what+": "+strconv.Itoa(reads.Passes)+" passes over the body, want 1 or 2, one for each finder")
	}
	if reads.Spans < len(paths) || reads.Handed == 0 {
		problems = append(problems, what+": "+strconv.Itoa(reads.Spans)+" spans for "+strconv.Itoa(len(paths))+" issue paths, "+strconv.Itoa(reads.Handed)+" bytes: a path was decided without a counted span, so the count saw nothing of it")
	}
	if most := 4*len(paths) + bares; reads.Spans > most {
		problems = append(problems, what+": "+strconv.Itoa(reads.Spans)+" spans, want at most "+strconv.Itoa(most)+", four for each issue path and one for each bare reference: a path is read more than its decision needs")
	}
	if most := citationReach + longestPath; reads.Longest > most {
		problems = append(problems, what+": one span handed "+strconv.Itoa(reads.Longest)+" bytes, want at most "+strconv.Itoa(most)+" (citationReach and the longest issue path): a path is read back to the nearest space rather than a bounded run")
	}
	return problems
}

// If this test fails because it is brittle, delete it.
func TestCitedIssuesCostsNoMoreThanTheBodyIsLong(t *testing.T) {
	t.Parallel()
	const cited = "https://github.com/acme/widgets/issues/7"
	body := citationBigBody()
	reading := citationBigBodyReading()
	got, reads := reading.urls, reading.reads
	t.Logf("a body of %d bytes: %+v", len(body), reads)
	for _, problem := range holdToTheReader("a body of "+strconv.Itoa(len(body))+" bytes", body, reads) {
		t.Error(problem)
	}
	if !slices.Equal(got, []string{cited}) {
		t.Fatalf("a body of %d bytes cites %v, want %s and nothing else", len(body), got, cited)
	}
}
