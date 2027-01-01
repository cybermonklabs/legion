//go:build testhooks

package pgchannels

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func faultOf(heard *pgconn.Notification) string {
	allowed, listed := entries[heard.Channel]
	if !listed {
		return "the channel has no entry"
	}
	if !regexp.MustCompile(`^(?:` + allowed.form + `)$`).MatchString(heard.Payload) {
		return fmt.Sprintf("its entry allows %q", allowed.form)
	}
	return ""
}

type outsider struct {
	conn *pgx.Conn
	pool *store.Pool
}

const marker = "outsider_marker"

func listenAsAnOutsider(t *testing.T, database *store.Store) *outsider {
	t.Helper()
	conn := storetest.LoginWithNoRights(t, database)
	for _, channel := range append(slices.Sorted(maps.Keys(entries)), marker) {
		if _, err := conn.Exec(testwait.Context(t), "listen "+pgx.Identifier{channel}.Sanitize()); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return &outsider{conn, database.Pool}
}

func (o *outsider) heard(t *testing.T) []*pgconn.Notification {
	t.Helper()
	if _, err := o.pool.Exec(testwait.Context(t), `select pg_notify($1, '')`, marker); err != nil {
		t.Fatalf("send the marker behind every other notification: %v", err)
	}
	var heard []*pgconn.Notification
	for {
		notification, err := o.conn.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("hear the marker: %v", err)
		}
		if notification.Channel == marker {
			return heard
		}
		heard = append(heard, notification)
	}
}

func TestALoginWithNoRightsHearsNoKey(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	pool := database.Pool
	const project, issue, login, repo, head = "QUILL", "QUILL-7", "thistledown", "acme/marmalade", "5c0f3e9a7b1d4c6e8f2a5c0f3e9a7b1d4c6e8f2a"
	exec := func(sql string, arguments ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, arguments...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ($1, $1, $2)`, project, login)
	daemon := httptest.NewServer(http.NotFoundHandler())
	defer daemon.Close()
	person := model.Actor{Kind: "user", ID: login}
	write := func(what string, write func(pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, write); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	newest := func(table, number string) int64 {
		t.Helper()
		var highest int64
		if err := pool.QueryRow(ctx, "select coalesce(max("+number+"), 0) from "+table).Scan(&highest); err != nil {
			t.Fatalf("read the newest number of %s: %v", table, err)
		}
		return highest
	}

	listener := listenAsAnOutsider(t, database)
	hears := func(what string, channels ...string) []*pgconn.Notification {
		t.Helper()
		heard := listener.heard(t)
		for _, notification := range heard {
			if fault := faultOf(notification); fault != "" {
				t.Errorf("%s: a login with no right hears %q on %s; %s", what, notification.Payload, notification.Channel, fault)
			}
			for _, word := range []string{project, login, repo, "marmalade", head} {
				if strings.Contains(strings.ToLower(notification.Payload), strings.ToLower(word)) {
					t.Errorf("%s: a login with no right hears %q on %s: %q", what, word, notification.Channel, notification.Payload)
				}
			}
		}
		for _, channel := range channels {
			if !slices.ContainsFunc(heard, func(n *pgconn.Notification) bool { return n.Channel == channel }) {
				t.Errorf("%s: nothing came on %s", what, channel)
			}
		}
		return heard
	}
	hearsANewNumber := func(what, channel, table, number string, write func()) int64 {
		t.Helper()
		before := newest(table, number)
		write()
		var carried []string
		for _, notification := range hears(what, channel) {
			if notification.Channel == channel {
				carried = append(carried, notification.Payload)
			}
		}
		if len(carried) != 1 {
			t.Errorf("%s: %q came on %s, want one number", what, carried, channel)
			return before
		}
		sent, err := strconv.ParseInt(carried[0], 10, 64)
		if err != nil || sent <= before {
			t.Errorf("%s: %q came on %s, want a number above %d, the newest one that a reader of %s could have kept", what, carried[0], channel, before, table)
			return before
		}
		return sent
	}

	setting, err := legion.PutSettings(ctx, pool, project, daemon.URL, person)
	if err != nil {
		t.Fatalf("name the project's daemon: %v", err)
	}
	if err := legion.NotifySettings(ctx, pool); err != nil {
		t.Fatal(err)
	}
	hears("a Legion setting", legion.SettingsChannel, legion.StateChannel)

	readDaemon := func() {
		t.Helper()
		if err := legion.ReadWhole(ctx, pool, setting, legion.ReadReasonStart); err != nil {
			t.Fatalf("read the daemon: %v", err)
		}
	}
	first := hearsANewNumber("a read of the project's daemon", legion.StateChannel, "legion_reads", "id", readDaemon)
	if second := hearsANewNumber("the next read of the same daemon", legion.StateChannel, "legion_reads", "id", readDaemon); second == first {
		t.Errorf("two reads of one project's daemon both sent %d, so the number says which project it is", first)
	}

	started := time.Now().UTC().Truncate(time.Second)
	run := workflowstore.StepWrite{
		ID: uuid.NewString(), Issue: issue, Project: new(project), Task: new("default"), Place: new(2), Kind: new(workflowstore.StepKindStep),
		Role: new("implementer"), Type: new("implementation"), Agent: new("legion-quill-quill-7-implementer"), Generation: new(int64(1)), StartedAt: new(started),
	}
	putRun := func() {
		t.Helper()
		write("write a run", func(tx pgx.Tx) error {
			_, _, err := workflowstore.PutStep(ctx, tx, run, person, started)
			return err
		})
	}
	first = hearsANewNumber("a run's start", workflowstore.RunsChannel, "workflow_tuples", "seq", putRun)
	run.Result, run.EndedAt = new(workflowstore.ResultPassed), new(started.Add(time.Minute))
	if second := hearsANewNumber("the same run's end", workflowstore.RunsChannel, "workflow_tuples", "seq", putRun); second == first {
		t.Errorf("two writes of one run both sent %d, so the number says which issue it is", first)
	}

	plan := workflowstore.PlanWrite{
		ID: uuid.NewString(), Issue: issue, Project: new(project), Generation: new(int64(1)), Source: new(workflowstore.PlanSourceDefault),
		Tasks: []workflowstore.PlanTask{{ID: "default", Steps: []string{"implementer", "reviewer"}}},
	}
	putPlan := func() {
		t.Helper()
		write("write a plan", func(tx pgx.Tx) error {
			_, _, err := workflowstore.PutPlan(ctx, tx, plan, person, started)
			return err
		})
	}
	first = hearsANewNumber("a plan", workflowstore.PlansChannel, "workflow_tuples", "seq", putPlan)
	plan.Source, plan.Document = new(workflowstore.PlanSourceOwner), workflowstore.PlanDocument{ArtifactID: uuid.NewString(), Version: 1}
	if second := hearsANewNumber("the owner's version of the same plan", workflowstore.PlansChannel, "workflow_tuples", "seq", putPlan); second == first {
		t.Errorf("two writes of one plan both sent %d, so the number says which issue it is", first)
	}

	for _, end := range []struct {
		what string
		end  func(*duty.Hold) error
	}{
		{"the release of a person's hold", func(hold *duty.Hold) error { return hold.Release(ctx) }},
		{"the lapse of a person's hold", func(hold *duty.Hold) error { return hold.Lapse(ctx) }},
	} {
		hold, err := duty.TryHold(ctx, pool, "short-card:"+login, uuid.New(), duty.HoldOptions{TTL: testwait.PastTheRun, Renew: time.Second, Margin: time.Second})
		if err != nil || hold == nil {
			t.Fatalf("take a person's hold: %v, %v", hold, err)
		}
		if err := end.end(hold); err != nil {
			t.Fatalf("%s: %v", end.what, err)
		}
		hears(end.what, duty.HoldReleasedChannel)
	}

	if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{Repo: repo, Number: 7, HeadSHA: head, HeadRef: "work", BaseRef: "main", State: "open"}); err != nil {
		t.Fatalf("write a pull request's head: %v", err)
	}
	for _, event := range []struct{ what, payload, channel string }{
		{"a pull request's facts", `{"kind":"pr","action":"opened","number":"7","repo":"` + repo + `","head_sha":"` + head + `","head_ref":"work","base_ref":"main","draft":"false"}`, mergewindow.MergeWindowChannel},
		{"a review", `{"kind":"review","action":"submitted","number":"7","repo":"` + repo + `","author":"` + login + `","review_id":"9","state":"approved","commit_id":"` + head + `","head_sha":"` + head + `","submitted_at":"2026-12-01T00:00:00Z"}`, delivery.MergeWindowRefreshChannel},
		{"a forced push to the base", `{"kind":"push","repo":"` + repo + `","ref":"refs/heads/main","before":"` + head + `","after":"` + strings.Repeat("a", 40) + `","forced":"true","pushed_at":"2026-12-01T00:01:00Z"}`, mergewindow.MergeWindowChannel},
	} {
		if _, err := delivery.RecordWindowEnvelope(ctx, pool, []string{repo}, event.payload); err != nil {
			t.Fatalf("%s: %v", event.what, err)
		}
		hears(event.what, event.channel)
	}

	if _, err := cancel.RecordEvent(ctx, pool, cancel.Delivery{
		Key: "key", GUID: "guid", Repo: repo, Workflow: "ci.yaml", Action: cancel.ChecksRequested, HeadRef: cancel.QueueRefPrefix + "main/pr-7-" + head,
		HeadSHA: head, BaseRef: "refs/heads/main", BaseSHA: head, IssuedAt: started,
	}, started); err != nil {
		t.Fatalf("record a merge group's event: %v", err)
	}
	hears("a merge group's event", cancel.Channel)

	exec(`select pg_notify($1, $2), pg_notify($3, $4)`, legion.StateChannel, project, mergewindow.MergeWindowChannel, repo)
	planted := listener.heard(t)
	if len(planted) != 2 || faultOf(planted[0]) == "" || faultOf(planted[1]) == "" {
		t.Errorf("control: a project's key and a repository's name pass as allowed: %+v", planted)
	}
}
