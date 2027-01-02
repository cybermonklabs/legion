package roleservice

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestWhichProjectsATextNames(t *testing.T) {
	const lane = `"topic":"notifications.role.ACME.reviewer"`
	const session = "envoy.roles.v1.send.session.ses_a.c0"
	event := func(fields string) string {
		return `{"source":"dispatch",` + lane + `,"payload":"{\"id\":1,\"type\":\"comment.created\",` + fields + `\"actor\":{\"kind\":\"user\",\"id\":\"alice\"},\"payload\":{}}"}`
	}
	protectedBy := func(list string) string {
		return event(`\"issue_key\":\"ACME-1\",\"protected_projects\":` + list + `,`)
	}
	tells := func(kind, payload string) string {
		return strings.NewReplacer("comment.created", kind, `\"payload\":{}`, `\"payload\":`+payload).Replace(event(`\"issue_key\":\"ACME-1\",`))
	}
	many := make([]string, native.RoleSendProjectsMax+6)
	for i := range many {
		many[i] = fmt.Sprintf("P%02d", i)
	}
	for _, row := range []struct {
		what, origin, text string
		projects           []string
		placed             bool
		login              native.LoginEntry
	}{
		{"its lane", session, `{` + lane + `}`, []string{"ACME"}, true, ""},
		{"a mark of another project than its lane", session, `{` + lane + `,"role":"PRIV.reviewer"}`, []string{"ACME", "PRIV"}, true, ""},
		{"a mark beside an agent's topic", session, `{"topic":"notifications.agent.ses_b","role":"PRIV.reviewer"}`, []string{"PRIV"}, true, ""},
		{"two marks", session, `{` + lane + `,"role":"ACME.reviewer","role":"PRIV.reviewer"}`, nil, false, ""},
		{"no JSON", session, `not JSON`, nil, false, ""},
		{"an event of another project", session, event(`\"issue_key\":\"PRIV-1\",\"project\":\"PRIV\",`), []string{"ACME", "PRIV"}, true, ""},
		{"an event of no project", session, event(``), nil, false, ""},
		{"an event that two projects protect", session, protectedBy(`[\"HIDE\",\"PRIV\"]`), []string{"ACME", "HIDE", "PRIV"}, true, ""},
		{"an event that more projects protect than a send can state", session, protectedBy(`[\"` + strings.Join(many, `\",\"`) + `\"]`), append([]string{"ACME"}, many...), true, ""},
		{"an event that asks the login for one of two projects beside a project that protects it", session, protectedBy(`[\"HIDE\",\"login:OTHER,PRIV\"]`), []string{"ACME", "HIDE"}, true, "login:OTHER,PRIV"},
		{"an event for no login", session, protectedBy(`[\"login:\"]`), []string{"ACME"}, true, "login:"},
		{"an event that asks the login in no known form", session, protectedBy(`[\"login:PRIV,\"]`), nil, false, ""},
		{"an event whose list of protecting projects nobody can read", session, protectedBy(`\"PRIV\"`), nil, false, ""},
		{"an event that was not delivered, of another project", session, tells("role.undelivered", `{\"event_projects\":[\"PRIV\"]}`), []string{"ACME", "PRIV"}, true, ""},
		{"an event that was not delivered, of a project beside one that it does not tell", session, tells("role.undelivered", `{\"event_projects\":[\"PRIV\",\"\"]}`), []string{"ACME", "PRIV"}, false, ""},
		{"an event that was not delivered, of a project beside an entry that is no project", session, tells("role.undelivered", `{\"event_projects\":[\"PRIV\",\"no project\"]}`), []string{"ACME", "PRIV"}, false, ""},
		{"an event that was not delivered and names no project", session, tells("role.undelivered", `{\"event_id\":7}`), []string{"ACME"}, false, ""},
		{"what became of a delivery to another project's role", session, tells("comment.delivery", `{\"target\":\"role:PRIV.reviewer\",\"session_id\":\"ses_a\"}`), []string{"ACME", "PRIV"}, true, ""},
		{"what became of a delivery that nobody can read", session, tells("comment.delivery", `7`), []string{"ACME"}, false, ""},
		{"an event of which nobody can take out what a reader may not see", session, tells("comment.created", `{\"deliveries\":7}`), []string{"ACME"}, false, ""},
		{"such an event for no login", session, strings.Replace(tells("comment.created", `{\"deliveries\":7}`), `\"actor\"`, `\"protected_projects\":[\"login:\"],\"actor\"`, 1), []string{"ACME"}, false, "login:"},
		{"another project in the subject of its publish alone", "notifications.dispatch.issue.PRIV.PRIV-1.comment", `{` + lane + `}`, []string{"ACME", "PRIV"}, true, ""},
		{"such a subject, and a text that nobody can read", "notifications.dispatch.issue.PRIV.PRIV-1.comment", `not JSON`, []string{"PRIV"}, false, ""},
	} {
		t.Run(row.what, func(t *testing.T) {
			got := mentionsOf(rolelease.Role{Project: "ACME", Name: "reviewer"}, row.origin, []byte(row.text))
			slices.Sort(got.Projects)
			if got.Projects = slices.Compact(got.Projects); !slices.Equal(got.Projects, row.projects) || got.Placed != row.placed || got.Login != row.login {
				t.Errorf("mentionsOf = %+v, want %q, %t, %q", got, row.projects, row.placed, row.login)
			}
		})
	}
}
