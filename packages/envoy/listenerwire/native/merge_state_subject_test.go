package native_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The merge-state parser reads back the tokens MergeStateSubject writes, the GitHub producers' own
// owner and name among them and a copy for a session named ci, stream or pr, and refuses every
// other subject: one with a token short or over, one whose session, repository or number is not
// of its form, one of another GitHub kind, and the copy's superseded spelling.
func TestTheMergeStateParserReadsItsBuildersSubjectsAndNoOther(t *testing.T) {
	t.Parallel()
	cases := []struct {
		subject string
		want    []string
	}{
		{"notifications.github._._.merge_state.ses_a.Acme.site_io.120", []string{"Acme", "site_io", "120", "ses_a"}},
		{"notifications.github._._.merge_state.ses_a.acme.widget.7", []string{"acme", "widget", "7", "ses_a"}},
		{"notifications.github._._.merge_state.ci.acme.widget.7", []string{"acme", "widget", "7", "ci"}},
		{"notifications.github._._.merge_state.stream.acme.widget.7", []string{"acme", "widget", "7", "stream"}},
		{"notifications.github._._.merge_state.pr.acme.widget.7", []string{"acme", "widget", "7", "pr"}},
		{"notifications.github._._.merge_state.ses_a.acme.widget.07", nil},
		{"notifications.github._._.merge_state.ses_a.acme.widget.0", nil},
		{"notifications.github._._.merge_state.ses_a.acme.widget.x", nil},
		{"notifications.github._._.merge_state.ses_a.acme.widget", nil},
		{"notifications.github._._.merge_state.ses_a.acme.widget.7.x", nil},
		{"notifications.github._._.merge_state.ses*a.acme.widget.7", nil},
		{"notifications.github._._.merge_state.ses_a.*.widget.7", nil},
		{"notifications.github.acme.widget.merge_state.ses_a.acme.widget.7", nil},
		{"notifications.github._._.review.ses_a.acme.widget.7", nil},
		{"notifications.github.acme.widget.pr.7.merge_state.ses_a", nil},
		{"notifications.github.acme.widget.push", nil},
		{"notifications.ci._._.merge_state.ses_a.acme.widget.7", nil},
	}
	for _, c := range cases {
		owner, repo, pullRequest, sid, ok := native.ParseMergeStateSubject(c.subject)
		got := []string{owner, repo, pullRequest, sid}
		if ok != (c.want != nil) || (ok && !slices.Equal(got, c.want)) {
			t.Errorf("ParseMergeStateSubject(%q) = %q, %t; want %q, %t", c.subject, got, ok, c.want, c.want != nil)
		}
	}
}
