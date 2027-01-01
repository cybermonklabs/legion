package peoplestore

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldRevoker struct{ asked chan struct{} }

func (r heldRevoker) Revoke(ctx context.Context, _ string) error {
	close(r.asked)
	<-ctx.Done()
	return ctx.Err()
}

//nolint:paralleltest // it swaps the default logger (captureLogs, logtest.SetDefault).
func TestASignInWhoseClientLeavesDuringARevocationReplacesNoTokenAndLogsNoError(t *testing.T) {
	database := storetest.Open(t)
	const email = "plain@d.example"
	storePlainRefreshToken(t, database, email, "plain-token")
	revoker := heldRevoker{make(chan struct{})}
	people := NewPgPeopleStore(database.Pool, testSigningKey(), revoker)
	logs := captureLogs(t)
	request := aborttest.Serve(t, func(ctx context.Context) error {
		return people.SignIn(ctx, email, "next-token", "")
	})
	testwait.Receive(t, "the revocation to begin", revoker.asked)
	request.End()
	if err := request.Answer(t, "the sign-in whose client left"); !errors.Is(err, context.Canceled) {
		t.Errorf("the sign-in answered %v, want its cancellation", err)
	}
	if kept := storedRefreshToken(t, database, email); kept == nil || *kept != "plain-token" {
		t.Errorf("the row holds %v, want the token that the sign-in did not replace", kept)
	}
	if lines := logs.Lines("level=ERROR"); lines != "" {
		t.Errorf("a sign-in that replaced nothing logged\n%s\nwant no ERROR line", lines)
	}
}
