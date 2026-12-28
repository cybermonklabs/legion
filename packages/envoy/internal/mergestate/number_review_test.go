package mergestate

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestReviewPullRequestNumberUsesPositiveGraphQLInt(t *testing.T) {
	for _, number := range []string{"1", "2147483647", "0", "2147483648", "18446744073709551615", "-1", "+1", "01", "", "1.0"} {
		t.Run(number, func(t *testing.T) {
			want := number == "1" || number == "2147483647"
			if got := CheckNumbers([]string{number}) == nil; got != want {
				t.Errorf("CheckNumbers(%q) accepted=%t, want %t", number, got, want)
			}
			_, got := NamesPullRequest("notifications.github.acme.repo.pr." + number + ".>")
			if got != want {
				t.Errorf("NamesPullRequest(%q) accepted=%t, want %t", number, got, want)
			}
		})
	}
}

type numberBoundaryGitHub struct{ numbers []string }

func (g *numberBoundaryGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	g.numbers = append(g.numbers, numbers...)
	out := map[string]Answer{}
	for _, n := range numbers {
		out[n] = Answer{PullRequest: PullRequest{Owner: owner, Repo: repo, Number: n}, State: "OPEN", Head: "head", Base: "main", Mergeable: Mergeable}
	}
	return out, nil
}
func TestReviewInvalidNumberCannotPoisonValidReadOrStartDiscovery(t *testing.T) {
	b := newMemBucket()
	for _, p := range []PullRequest{{Owner: "acme", Repo: "repo", Number: "1"}, {Owner: "acme", Repo: "repo", Number: "2147483648"}, {Owner: "acme", Repo: "repo", Number: "2147483648", TopicOnly: true}} {
		if _, _, err := update(b, p, true, func(r *Record) error { r.Owe("main"); r.setInterest(Subscribed, false); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	gh := &numberBoundaryGitHub{}
	discoveries := 0
	reader := listening(&Reader{Bucket: func() (Bucket, error) { return b, nil }, GitHub: gh, Now: func() time.Time { return time.Unix(100, 0) }, NewResolver: func() RepositoryResolver {
		return func(context.Context, PullRequest) ([]PullRequest, error) { discoveries++; return nil, nil }
	}}, time.Unix(100, 0))
	reader.Pass(t.Context())
	if !slices.Equal(gh.numbers, []string{"1"}) || discoveries != 0 {
		t.Fatalf("read numbers=%v discoveries=%d, want only [1] and zero invalid discoveries", gh.numbers, discoveries)
	}
	valid, _ := readRecord(t, b, PullRequest{Owner: "acme", Repo: "repo", Number: "1"})
	if valid.Owed || valid.Claim != nil {
		t.Fatalf("invalid peer prevented valid read: %+v", valid)
	}
}
