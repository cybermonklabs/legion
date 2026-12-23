package native_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Each direct-mail form's parser reads back the tokens its builder writes, the GitHub producers'
// own owner and name among them and a merge-state copy for a session named ci, stream or pr, and
// refuses every other subject of its family: one with a token short or over, one whose session,
// project, repository or number is not of its form, and one of a sibling form, the merge-state
// copy's superseded spelling among them.
func TestEachDirectMailFormParsesItsBuildersSubjectsAndNoOther(t *testing.T) {
	t.Parallel()
	cases := []struct {
		subject string
		parse   func(string) ([]string, bool)
		want    []string
	}{
		{"notifications.envoy.brokerwake.ses_a", brokerWake, []string{"ses_a"}},
		{"notifications.envoy.brokerwake.ses_a.x", brokerWake, nil},
		{"notifications.envoy.brokerwake.", brokerWake, nil},
		{"notifications.envoy.brokerwake.ses*a", brokerWake, nil},
		{"notifications.envoy.notice.ses_a", brokerWake, nil},
		{"notifications.envoy.notice.INFRA.ses_a", notice, []string{"INFRA", "ses_a"}},
		{"notifications.envoy.notice._.ses_a", notice, []string{"_", "ses_a"}},
		{"notifications.envoy.notice.infra.ses_a", notice, nil},
		{"notifications.envoy.notice.INFRA", notice, nil},
		{"notifications.envoy.notice.INFRA.ses_a.x", notice, nil},
		{"notifications.envoy.notice.INFRA.ses*a", notice, nil},
		{"notifications.envoy.kept.session.INFRA.ses_a", notice, nil},
		{"notifications.github._._.merge_state.ses_a.Acme.site_io.120", mergeState, []string{"Acme", "site_io", "120", "ses_a"}},
		{"notifications.github._._.merge_state.ses_a.acme.widget.7", mergeState, []string{"acme", "widget", "7", "ses_a"}},
		{"notifications.github._._.merge_state.ci.acme.widget.7", mergeState, []string{"acme", "widget", "7", "ci"}},
		{"notifications.github._._.merge_state.stream.acme.widget.7", mergeState, []string{"acme", "widget", "7", "stream"}},
		{"notifications.github._._.merge_state.pr.acme.widget.7", mergeState, []string{"acme", "widget", "7", "pr"}},
		{"notifications.github._._.merge_state.ses_a.acme.widget.07", mergeState, nil},
		{"notifications.github._._.merge_state.ses_a.acme.widget.0", mergeState, nil},
		{"notifications.github._._.merge_state.ses_a.acme.widget.x", mergeState, nil},
		{"notifications.github._._.merge_state.ses_a.acme.widget", mergeState, nil},
		{"notifications.github._._.merge_state.ses_a.acme.widget.7.x", mergeState, nil},
		{"notifications.github._._.merge_state.ses*a.acme.widget.7", mergeState, nil},
		{"notifications.github._._.merge_state.ses_a.*.widget.7", mergeState, nil},
		{"notifications.github.acme.widget.merge_state.ses_a.acme.widget.7", mergeState, nil},
		{"notifications.github._._.review.ses_a.acme.widget.7", mergeState, nil},
		{"notifications.github.acme.widget.pr.7.merge_state.ses_a", mergeState, nil},
		{"notifications.github.acme.widget.push", mergeState, nil},
		{"notifications.ci._._.merge_state.ses_a.acme.widget.7", mergeState, nil},
	}
	for _, c := range cases {
		got, ok := c.parse(c.subject)
		if ok != (c.want != nil) || (ok && !slices.Equal(got, c.want)) {
			t.Errorf("parse(%q) = %q, %t; want %q, %t", c.subject, got, ok, c.want, c.want != nil)
		}
	}
}

func brokerWake(subject string) ([]string, bool) {
	sid, ok := native.ParseBrokerWakeSubject(subject)
	return []string{sid}, ok
}

func notice(subject string) ([]string, bool) {
	project, sid, ok := native.ParseNoticeSubject(subject)
	return []string{project, sid}, ok
}

func mergeState(subject string) ([]string, bool) {
	owner, repo, pullRequest, sid, ok := native.ParseMergeStateSubject(subject)
	return []string{owner, repo, pullRequest, sid}, ok
}
