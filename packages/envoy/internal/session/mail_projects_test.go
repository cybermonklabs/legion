package session

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOnlyATokenCheckMovesTheMailProjectTime(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := clocktest.New(time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC))
	r := openBindingRegistry(t, client, WithSessionClock(now.Now))
	ctx := testwait.Context(t)
	const sessionID = "ses_mail_project_time"
	checked := now.Now().Add(-time.Minute).UnixMilli()
	if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "listener", BrokerToken: true, Projects: []string{"PRIV"}, ProjectsCheckedAt: checked}, nil); err != nil {
		t.Fatal(err)
	}
	read := func(want int64) {
		t.Helper()
		stored, found, err := r.StoredByWriter(ctx, sessionID)
		if err != nil || !found || stored.ProjectsCheckedAt != want {
			t.Fatalf("stored project time = %d, found %t, %v; want %d", stored.ProjectsCheckedAt, found, err, want)
		}
	}
	read(checked)
	now.Advance(time.Minute)
	_, own, registration, err := r.PutClearingGap(ctx, sessionID, "listener", true)
	if err != nil || !own {
		t.Fatalf("claim refresh: own %t, %v", own, err)
	}
	read(checked)
	if err := r.RenewWithin(ctx, sessionID, func(SessionEntry) bool { return true }, nil); err != nil {
		t.Fatal(err)
	}
	read(checked)
	_, _, registration, err = r.PutClearingGap(ctx, sessionID, "listener", true)
	if err != nil {
		t.Fatal(err)
	}
	later := now.Now().UnixMilli()
	if err := r.ClaimCredentialWithin(ctx, sessionID, registration, []string{"PRIV"}, true, later); err != nil {
		t.Fatal(err)
	}
	read(later)
	if err := r.ClaimCredentialWithin(ctx, sessionID, registration, []string{"PRIV"}, true, checked); err != nil {
		t.Fatal(err)
	}
	read(checked)
}
