package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
)

// answered is what a caller can tell of an answer: the kinds of its error, or its value without the times
// of its writes.
func answered(t *testing.T, value any, err error) string {
	t.Helper()
	if err != nil {
		var kinds []string
		for _, kind := range []error{ErrNotFound, ErrUnavailable, ErrUnreachable, ErrRefilling} {
			if errors.Is(err, kind) {
				kinds = append(kinds, kind.Error())
			}
		}
		if HandsOff(err) {
			kinds = append(kinds, "its daemon takes it")
		}
		return "error: " + strings.Join(kinds, ", ")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %+v: %v", value, err)
	}
	return string(encoded)
}

func untimed(sessions []Session) []map[string]any {
	shown := make([]map[string]any, 0, len(sessions))
	for _, found := range sessions {
		shown = append(shown, map[string]any{
			"id": found.SessionID, "title": found.Title, "dir": found.Dir, "machine": found.MachineID, "host": found.Host, "label": found.MachineLabel,
			"place": found.TmuxPlace, "roles": found.Roles, "capabilities": found.Capabilities, "state": found.State, "from_record": found.FromRecord,
		})
	}
	slices.SortFunc(shown, func(a, b map[string]any) int { return strings.Compare(a["id"].(string), b["id"].(string)) })
	return shown
}

func untimedRows(rows []listenerwire.InterestRow) []listenerwire.InterestRow {
	shown := slices.Clone(rows)
	for index := range shown {
		shown[index].LastSeen, shown[index].UpdatedAt = 0, 0
		shown[index].Topics = slices.Sorted(slices.Values(shown[index].Topics))
	}
	slices.SortFunc(shown, func(a, b listenerwire.InterestRow) int { return strings.Compare(a.SessionID, b.SessionID) })
	return shown
}

func TestBothDirectoriesGiveTheSameAnswers(t *testing.T) {
	t.Parallel()
	const (
		live, twoRoles, stopped, agent = "ses_live", "ses_two_roles", "ses_stopped", "ses_stopped_agent"
		replaced, first, second        = "ses_replaced", "ses_first_successor", "ses_second_successor"
		following, wider, running      = "ses_following", "ses_following_wider", "ses_runs_unregistered"
		byClient, byDirect             = "ses_ended_by_client", "ses_ended_by_direct"
		unknown, unfit                 = "ses_unknown", "ses fits no key"

		issue, everyIssue, team = "notifications.dispatch.issue.TEST.TEST-1.comment.created", "notifications.dispatch.issue.TEST.>", "notifications.team.deploy"
		person                  = "person:ada@example.com"
	)
	server := listenerservertest.Start(t, listenerservertest.WithDispatchEndpoints())
	client := New(server.URL, WithAccountTokenFile(server.AccountTokenFile(t)))
	direct := NewDirect(client, server.DispatchSessions(t))

	stands := map[string]*listenerservertest.Session{}
	for id, topics := range map[string][]string{
		live: {}, twoRoles: {}, stopped: {}, replaced: {}, first: {}, second: {}, running: {},
		following: {issue, team}, wider: {everyIssue}, byClient: {issue, team}, byDirect: {issue, team},
	} {
		stands[id] = server.RegisterRequest(t, listenerwire.SubscribeRequest{
			SessionID: id, Dir: "/work/" + id, Title: "The session " + id, Topics: topics, Capabilities: []string{"btw", "steer"},
			Host: "host-of-" + id, MachineLabel: "box-7", Plugin: "pi-envoy", PluginVersion: "9.1.0", ClientInstanceID: "instance-of-" + id,
			TmuxPlace: &listenerwire.TmuxPlace{
				Socket: "default", ServerPID: "4711", SessionName: "work", WindowID: "@2", WindowIndex: 2, WindowName: "agents", PaneID: "%5", PaneIndex: 1, Layout: "tiled", Zoomed: true,
			},
		})
		server.RecordIdentity(t, id, person, "thumbprint-of-"+id, "proof-of-"+id)
	}
	server.Claim(t, twoRoles, "builder")
	server.Claim(t, twoRoles, "reviewer")
	server.RecordLegionAgent(t, agent, "TEST-4", "implementer")
	server.RecordHandover(t, "planner", replaced, first)
	server.RecordHandover(t, "tester", replaced, second)
	for _, id := range []string{stopped, replaced} {
		stands[id].Close()
		server.Deregister(t, id)
	}
	server.Deregister(t, running)

	all := func(ctx context.Context, directory Directory) string {
		sessions, err := directory.Sessions(ctx)
		return answered(t, untimed(sessions), err)
	}
	var listed string
	testwait.Until(t, "the listener to list the sessions as they stand", func() (string, bool) {
		listed = all(t.Context(), client)
		return listed, strings.Contains(listed, `"roles":["builder","reviewer"]`) && strings.Contains(listed, `"from_record":true`) &&
			!strings.Contains(listed, stopped) && !strings.Contains(listed, replaced)
	})
	if got := all(t.Context(), direct); got != listed {
		t.Errorf("Sessions of Direct:\n%s\nand of the Client:\n%s", got, listed)
	}

	// Each of these is a difference that no caller tells from the Client's answer.
	const notFound, unavailable = "error: session not found", "error: envoy listener is unavailable"
	none := func(id string) string {
		return answered(t, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: id, Topics: []string{}}}, nil)
	}
	meant := map[string]struct{ client, direct string }{
		"Interest " + unknown:                 {notFound, none(unknown)},
		"Interest " + unfit:                   {notFound, none(unfit)},
		"LiveMoveRegistration " + unfit:       {unavailable, notFound},
		"StoppedMoveOwner " + unfit:           {unavailable, notFound},
		"StoppedMoveRegistration " + unfit:    {unavailable, notFound},
		"Unsubscribe " + unfit:                {unavailable, "[]"},
		"SessionPlugin " + running:            {`["pi-envoy","9.1.0"]`, `["",""]`},
		"SessionsByID " + running:             {"", "[]"},
		"the forms of no call of " + unknown: {},
	}
	_ = meant
	ids := []string{live, twoRoles, stopped, agent, replaced, first, second, following, wider, running, unknown, unfit}
	for _, method := range []struct {
		name string
		ask  func(ctx context.Context, directory Directory, id string) string
		// holds is what the Client's answer about the session holds, so that the two are not equal for want of an answer.
		holds map[string]string
	}{
		{"Session", func(ctx context.Context, directory Directory, id string) string {
			found, err := directory.Session(ctx, id)
			found.Roles = nil
			return answered(t, untimed([]Session{found}), err)
		}, map[string]string{live: `"label":"box-7"`, running: `"state":"unresponsive"`, stopped: notFound, unfit: notFound}},
		{"SessionPlugin", func(ctx context.Context, directory Directory, id string) string {
			plugin, version, err := directory.SessionPlugin(ctx, id)
			return answered(t, []string{plugin, version}, err)
		}, map[string]string{live: "9.1.0", stopped: notFound}},
		{"SessionsByID", func(ctx context.Context, directory Directory, id string) string {
			sessions, err := directory.SessionsByID(ctx, []string{id, live})
			for index := range sessions {
				sessions[index].Roles = nil
			}
			return answered(t, untimed(sessions), err)
		}, map[string]string{twoRoles: twoRoles, live: live}},
		{"SessionIncludingStopped", func(ctx context.Context, directory Directory, id string) string {
			found, err := directory.SessionIncludingStopped(ctx, id)
			return answered(t, []any{found.SessionID, found.Title, found.Capabilities, found.State}, err)
		}, map[string]string{live: `"live"`, stopped: `"stopped"`, running: `"unresponsive"`, agent: notFound + ", its daemon takes it", unknown: notFound}},
		{"LiveMoveRegistration", func(ctx context.Context, directory Directory, id string) string {
			registration, err := directory.LiveMoveRegistration(ctx, id)
			return answered(t, registration, err)
		}, map[string]string{live: "proof-of-" + live, stopped: notFound}},
		{"StoppedMoveOwner", func(ctx context.Context, directory Directory, id string) string {
			owner, err := directory.StoppedMoveOwner(ctx, id)
			return answered(t, owner, err)
		}, map[string]string{stopped: "ada@example.com", live: notFound}},
		{"StoppedMoveRegistration", func(ctx context.Context, directory Directory, id string) string {
			registration, err := directory.StoppedMoveRegistration(ctx, id)
			return answered(t, registration, err)
		}, map[string]string{stopped: "thumbprint-of-" + stopped, live: notFound}},
		{"Successors", func(ctx context.Context, directory Directory, id string) string {
			successors, err := directory.Successors(ctx, id)
			return answered(t, successors, err)
		}, map[string]string{replaced: second}},
		{"Interest", func(ctx context.Context, directory Directory, id string) string {
			row, err := directory.Interest(ctx, id, issue)
			return answered(t, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: row.SessionID, Topics: row.Topics}}, err)
		}, map[string]string{following: issue, wider: everyIssue, unknown: notFound}},
	} {
		for _, id := range ids {
			t.Run(method.name+" "+id, func(t *testing.T) {
				want, got := method.ask(t.Context(), client, id), method.ask(t.Context(), direct, id)
				if !strings.Contains(want, method.holds[id]) {
					t.Fatalf("control: the Client answers %s, which does not hold %s", want, method.holds[id])
				}
				if want != got {
					t.Errorf("the Client answers\n%s\nand Direct\n%s", want, got)
				}
			})
		}
	}

	rows := func(directory Directory, subject string) string {
		listed, err := directory.ListInterests(t.Context(), subject)
		return answered(t, untimedRows(listed), err)
	}
	for _, subject := range []string{issue, team, "notifications.team.nobody"} {
		if want, got := rows(client, subject), rows(direct, subject); want != got || strings.Contains(want, following) != (subject != "notifications.team.nobody") {
			t.Errorf("ListInterests(%s) of the Client:\n%s\nand of Direct:\n%s", subject, want, got)
		}
	}

	left := func(id, subject string) string {
		row, err := client.Interest(t.Context(), id, subject)
		return answered(t, row.Topics, err)
	}
	for _, step := range []struct {
		name   string
		topics []string
		asker  func(id string) Asker
		ended  string
	}{
		{"a person's removal", []string{issue}, func(string) Asker { return Asker{} }, `["` + issue + `"]`},
		{"the same one again", []string{issue}, func(string) Asker { return Asker{} }, ""},
		{"the session's own removal of its last topic", []string{team}, func(id string) Asker { return Asker{SessionID: id} }, `["` + team + `"]`},
		{"a removal from a session that follows nothing", []string{team}, func(string) Asker { return Asker{} }, ""},
	} {
		remove := func(directory Directory, id string) string {
			removed, err := directory.Unsubscribe(t.Context(), id, step.topics, step.asker(id))
			return fmt.Sprintf("%s, and it still follows %s and %s", answered(t, removed, err), left(id, issue), left(id, team))
		}
		want, got := remove(client, byClient), remove(direct, byDirect)
		if want != got || !strings.Contains(want, step.ended) {
			t.Errorf("%s: the Client answers\n%s\nand Direct\n%s\nwant them equal, with %s", step.name, want, got, step.ended)
		}
	}
	for _, id := range []string{unknown, unfit} {
		removed, err := client.Unsubscribe(t.Context(), id, []string{team}, Asker{})
		got, gotErr := direct.Unsubscribe(t.Context(), id, []string{team}, Asker{})
		t.Logf("Unsubscribe %s: %s and %s", id, answered(t, removed, err), answered(t, got, gotErr))
	}
}
