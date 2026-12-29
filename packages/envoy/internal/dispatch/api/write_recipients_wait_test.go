package api_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

const (
	envoySilence   = 10 * time.Second
	answeredWithin = 5 * time.Second
)

func silentUntil(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(envoySilence):
	}
}

type silentRoles struct{ roles.Windows }

func (silentRoles) RoleClaim(ctx context.Context, _ string) (store.RoleClaim, error) {
	silentUntil(ctx)
	return store.RoleClaim{}, context.DeadlineExceeded
}

func (silentRoles) Holder(context.Context, string) (session.SessionEntry, error) {
	return session.SessionEntry{}, context.DeadlineExceeded
}

func (silentRoles) LastSeen(string) int64 { return 0 }

func (f *recipientFixture) commentWhile(t *testing.T, body string) (audience model.WriteRecipients, took time.Duration) {
	t.Helper()
	began := time.Now()
	response := f.request(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": body, "reply_to": f.comment}, false, uuid.NewString(), false, "bob")
	took = time.Since(began)
	audience = audienceOf(t, response)
	var stored int
	if err := f.db.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key = $1 and body = $2`, f.issue, body).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 1 {
		t.Fatalf("the comment is stored %d times, want once", stored)
	}
	return audience, took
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
	f.mu.Lock()
	f.holdInterests = func(r *http.Request) { silentUntil(r.Context()) }
	f.mu.Unlock()
	audience, took := f.commentWhile(t, "Sent while the listener is silent.")
	if took > answeredWithin {
		t.Errorf("the write was answered after %s, want one second and the time of its own work", took)
	}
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
	f.mu.Lock()
	f.claims, f.sessions, f.subjects = silentRoles{}, silentRoles{}, nil
	f.mu.Unlock()
	audience, took := f.commentWhile(t, "Sent while NATS is silent.")
	if took > answeredWithin {
		t.Errorf("the write was answered after %s, want one second and the time of its own work", took)
	}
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
	both := make(chan struct{})
	arrived := make(chan struct{}, 2)
	go func() {
		<-arrived
		<-arrived
		close(both)
	}()
	f.mu.Lock()
	f.interests = map[string][]string{
		"follows-old":     {"notifications.dispatch.issue." + f.issue + ".>"},
		"follows-project": {"notifications.dispatch.issue.RECIP." + f.issue + ".>"},
	}
	f.holdInterests = func(r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-both:
		case <-r.Context().Done():
		}
	}
	f.mu.Unlock()
	audience, _ := f.commentWhile(t, "Sent while the listener answers.")
	want := []string{"person:alice inbox", "session:follows-old subscribed", "session:follows-project subscribed", "session:recipient routed"}
	if got := recipientStates(audience); !audience.Known || !slices.Equal(got, want) {
		t.Errorf("the recipients are %q, known %t, want %q, known", got, audience.Known, want)
	}
}
