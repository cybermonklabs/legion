//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

const envoySilence = 10 * time.Second

type recipientRoles struct {
	claims   roleresolution.ClaimStore
	sessions roleresolution.SessionLookup
}

func silentUntil(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(envoySilence):
	}
}

type silentRoles struct {
	roleresolution.Windows
	wait func(context.Context)
}

func (s silentRoles) RoleClaim(ctx context.Context, _ string) (roleresolution.RoleClaim, error) {
	s.wait(ctx)
	return roleresolution.RoleClaim{}, context.DeadlineExceeded
}

func (silentRoles) Holder(context.Context, string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{}, context.DeadlineExceeded
}

func (silentRoles) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
}

type recipientDeadline struct {
	mu       sync.Mutex
	request  context.Context
	envoy    func() context.Context
	earliest time.Time
	deadline time.Time
}

func (f *recipientFixture) observeRecipientDeadline(t *testing.T) *recipientDeadline {
	t.Helper()
	d := &recipientDeadline{}
	f.mu.Lock()
	f.observeResolve = func(ctx context.Context, envoy func() context.Context) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.request, d.envoy, d.earliest = ctx, envoy, time.Now()
	}
	f.mu.Unlock()
	t.Cleanup(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.deadline.IsZero() {
			t.Error("no recipient question exposed the shared Envoy deadline")
		}
	})
	return d
}

func (d *recipientDeadline) question(t *testing.T, ctx context.Context) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	asked := time.Now()
	limited := d.envoy()
	deadline, bounded := limited.Deadline()
	if !bounded || deadline.Before(d.earliest.Add(time.Second)) || deadline.After(asked.Add(time.Second)) {
		t.Errorf("the Envoy deadline is %s (bounded %t), want one second after the first question, between %s and %s",
			deadline, bounded, d.earliest.Add(time.Second), asked.Add(time.Second))
	}
	if !d.deadline.IsZero() && !deadline.Equal(d.deadline) {
		t.Errorf("the Envoy deadline changed from %s to %s between recipient questions", d.deadline, deadline)
	}
	d.deadline = deadline
	if until, bounded := ctx.Deadline(); !bounded || !until.Equal(deadline) {
		t.Errorf("the recipient question has deadline %s (bounded %t), want the shared Envoy deadline %s", until, bounded, deadline)
	}
	if until, bounded := d.request.Deadline(); bounded && !until.After(deadline) {
		t.Errorf("the database request deadline is %s, want it later than the Envoy deadline %s", until, deadline)
	}
}

func (d *recipientDeadline) expired(t *testing.T, limited context.Context) {
	t.Helper()
	if err := limited.Err(); err != context.DeadlineExceeded {
		t.Errorf("the silent Envoy question ended with context error %v, want deadline exceeded", err)
	}
	if err := d.request.Err(); err != nil {
		t.Errorf("the database request context ended with the Envoy wait: %v", err)
	}
}

func (f *recipientFixture) commentWhile(t *testing.T, body string) model.WriteRecipients {
	t.Helper()
	response := f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": body, "reply_to": f.comment}, false, uuid.NewString(), false, "bob")
	audience := audienceOf(t, response)
	var stored int
	if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1 and body = $2`, f.issue, body).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 1 {
		t.Fatalf("the comment is stored %d times, want once", stored)
	}
	return audience
}

func recipientStates(audience model.WriteRecipients) []string {
	states := make([]string, 0, len(audience.Items))
	for _, item := range audience.Items {
		states = append(states, item.Kind+":"+item.ID+" "+item.State)
	}
	slices.Sort(states)
	return states
}

func TestWriteRecipientsWaitOnceForAListenerThatNeverAnswers(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	deadline := f.observeRecipientDeadline(t)
	f.mu.Lock()
	f.observeInterests = func(ctx context.Context) { deadline.question(t, ctx) }
	f.holdInterests = func(r *http.Request) { silentUntil(r.Context()) }
	f.mu.Unlock()
	audience := f.commentWhile(t, "Sent while the listener is silent.")
	if audience.Known {
		t.Error("the recipients are known, want not known without the listener's answer")
	}
	if got := recipientStates(audience); !slices.Contains(got, "session:recipient routed") {
		t.Errorf("the recipients are %q, want the session of the issue's route among them", got)
	} else if !slices.Contains(got, "person:alice inbox") {
		t.Errorf("the recipients are %q, want alice among them, whose thread it is", got)
	}
}

func TestWriteRecipientsWaitOnceForARolesHolderThatNATSNeverNames(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	if _, err := f.db.Pool.Exec(t.Context(), `update issues set route = 'role:reviewers' where key = $1`, f.issue); err != nil {
		t.Fatal(err)
	}
	deadline := f.observeRecipientDeadline(t)
	silent := silentRoles{wait: func(ctx context.Context) {
		deadline.question(t, ctx)
		silentUntil(ctx)
		deadline.expired(t, ctx)
	}}
	f.mu.Lock()
	f.observeInterests = func(ctx context.Context) { deadline.question(t, ctx) }
	f.claims, f.sessions, f.subjects = silent, silent, nil
	f.mu.Unlock()
	audience := f.commentWhile(t, "Sent while NATS is silent.")
	if audience.Known {
		t.Error("the recipients are known, want not known without the role's holder")
	}
	if got := recipientStates(audience); !slices.Contains(got, "role:reviewers unknown") {
		t.Errorf("the recipients are %q, want the role of the issue's route among them", got)
	} else if !slices.Contains(got, "person:alice inbox") {
		t.Errorf("the recipients are %q, want alice among them, whose thread it is", got)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.subjects) != 0 {
		t.Errorf("the listener was asked for %q after the role's read had used up the wait, want the two to share it", f.subjects)
	}
}

func TestWriteRecipientsAskForTheirSubjectsTogether(t *testing.T) {
	t.Parallel()
	f := newRecipientFixture(t)
	f.write(t, "/api/v1/issues/"+f.issue+"/asks", map[string]any{"question": "Which subject should be read only once?"}, false)
	both := make(chan struct{})
	arrived := map[string]bool{}
	f.mu.Lock()
	f.subjects = nil
	f.interests = map[string][]string{
		"follows-old":     {"notifications.dispatch.issue." + f.issue + ".>"},
		"follows-project": {"notifications.dispatch.issue.RECIP." + f.issue + ".>"},
	}
	f.holdInterests = func(r *http.Request) {
		subject := r.URL.Query().Get("subject")
		f.mu.Lock()
		if !arrived[subject] {
			arrived[subject] = true
			if len(arrived) == 2 {
				close(both)
			}
		}
		f.mu.Unlock()
		select {
		case <-both:
		case <-r.Context().Done():
		}
	}
	f.mu.Unlock()
	audience := audienceOf(t, f.request(t, http.MethodPatch, "/api/v1/issues/"+f.issue, map[string]any{"status": "done"}, false, uuid.NewString(), false))
	want := []string{"session:follows-old subscribed", "session:follows-project subscribed", "session:recipient routed"}
	if got := recipientStates(audience); !audience.Known || !slices.Equal(got, want) {
		t.Errorf("the recipients are %q, known %t, want %q, known", got, audience.Known, want)
	}
	var resolved int
	if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from events where id = any($1::bigint[]) and type = 'ask.resolved'`, audience.EventIDs).Scan(&resolved); err != nil {
		t.Fatal(err)
	}
	if resolved != 2 {
		t.Errorf("the write resolved %d asks, want two events sharing each ask.resolved subject", resolved)
	}
	wantSubjects := []string{
		"notifications.dispatch.issue." + f.issue + ".ask.resolved",
		"notifications.dispatch.issue." + f.issue + ".issue.closed",
		"notifications.dispatch.issue.RECIP." + f.issue + ".ask.resolved",
		"notifications.dispatch.issue.RECIP." + f.issue + ".issue.closed",
	}
	slices.Sort(wantSubjects)
	f.mu.Lock()
	defer f.mu.Unlock()
	gotSubjects := slices.Sorted(slices.Values(f.subjects))
	if !slices.Equal(gotSubjects, wantSubjects) {
		t.Errorf("the listener was asked for %q, want each subject once: %q", gotSubjects, wantSubjects)
	}
}
