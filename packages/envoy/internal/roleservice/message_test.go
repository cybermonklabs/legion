package roleservice

import (
	"slices"
	"testing"
)

func TestWhichProjectsATextNames(t *testing.T) {
	const lane = `"topic":"notifications.role.ACME.reviewer"`
	const session = "envoy.roles.v1.send.session.ses_a.c0"
	event := func(fields string) string {
		return `{"source":"dispatch",` + lane + `,"payload":"{\"id\":1,\"type\":\"comment.created\",` + fields + `\"actor\":{\"kind\":\"user\",\"id\":\"alice\"},\"payload\":{}}"}`
	}
	for _, row := range []struct {
		what, origin, text string
		projects           []string
		placed             bool
	}{
		{"its lane", session, `{` + lane + `}`, []string{"ACME"}, true},
		{"a mark of another project than its lane", session, `{` + lane + `,"role":"PRIV.reviewer"}`, []string{"ACME", "PRIV"}, true},
		{"a mark beside an agent's topic", session, `{"topic":"notifications.agent.ses_b","role":"PRIV.reviewer"}`, []string{"PRIV"}, true},
		{"two marks", session, `{` + lane + `,"role":"ACME.reviewer","role":"PRIV.reviewer"}`, nil, false},
		{"no JSON", session, `not JSON`, nil, false},
		{"an event of another project", session, event(`\"issue_key\":\"PRIV-1\",\"project\":\"PRIV\",`), []string{"ACME", "PRIV"}, true},
		{"an event of no project", session, event(``), nil, false},
		{"another project in the subject of its publish alone", "notifications.dispatch.issue.PRIV.PRIV-1.comment", `{` + lane + `}`, []string{"ACME", "PRIV"}, true},
		{"such a subject, and a text that nobody can read", "notifications.dispatch.issue.PRIV.PRIV-1.comment", `not JSON`, []string{"PRIV"}, false},
	} {
		t.Run(row.what, func(t *testing.T) {
			projects, placed := projectsOf(row.origin, []byte(row.text))
			slices.Sort(projects)
			if projects = slices.Compact(projects); !slices.Equal(projects, row.projects) || placed != row.placed {
				t.Errorf("projectsOf = %q, %t, want %q, %t", projects, placed, row.projects, row.placed)
			}
		})
	}
}
