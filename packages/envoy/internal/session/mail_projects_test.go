package session

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	if _, err := r.RenewWithin(ctx, sessionID, func(SessionEntry) bool { return true }, nil); err != nil {
		t.Fatal(err)
	}
	read(checked)
	_, _, registration, err = r.PutClearingGap(ctx, sessionID, "listener", true)
	if err != nil {
		t.Fatal(err)
	}
	later := now.Now().UnixMilli()
	if _, err := r.ClaimCredentialWithin(ctx, sessionID, registration, TokenProjects{Named: []string{"PRIV"}, CheckedAt: later}, true); err != nil {
		t.Fatal(err)
	}
	read(later)
	refused := TokenProjects{Named: []string{"PRIV"}, Refused: []string{"PRIV"}, CheckedAt: later}
	if _, err := r.ClaimCredentialWithin(ctx, sessionID, registration, refused, true); err != nil {
		t.Fatal(err)
	}
	if stored, found, err := r.StoredByWriter(ctx, sessionID); err != nil || !found || !stored.TokenProjects().Same(refused) {
		t.Fatalf("a claim that only adds Dispatch's no stored %+v, found %t, %v; want %+v", stored.TokenProjects(), found, err, refused)
	}
	if _, err := r.ClaimCredentialWithin(ctx, sessionID, registration, TokenProjects{Named: []string{"PRIV"}, CheckedAt: checked}, true); err != nil {
		t.Fatal(err)
	}
	read(checked)
	if stored, found, err := r.StoredByWriter(ctx, sessionID); err != nil || !found || len(stored.RefusedProjects) != 0 {
		t.Fatalf("a claim that Dispatch allows left %v refused, found %t, %v; want none", stored.RefusedProjects, found, err)
	}
}
