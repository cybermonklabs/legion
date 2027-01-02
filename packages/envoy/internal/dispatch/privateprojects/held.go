package privateprojects

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionDatabases is the privacy store that closes a private project's session database to everybody outside the
// project. A switch to private waits for its acknowledgement where DISPATCH_PRIVATE_SWITCH_CONFIRMED_BY or
// DISPATCH_PRIVACY_STORES names it, and for no other store's.
const SessionDatabases = "session-databases"

var errNotHeld = errors.New("the project's session database has not confirmed its newest switch to private in time")

// AwaitHeld waits until SessionDatabases has acknowledged project's newest switch to private, and says what the
// project is then: model.ProjectPrivate with the revision of that switch, or model.ProjectPublic at once where the
// database says so. It reads the database again each second, so the newest switch counts at each look: one that a
// repair makes, or somebody else. It waits for nothing where the project's Legion daemon never signed in, since such
// a project has no session database that could be acknowledged. Its error is that of a project that is private with
// no such acknowledgement by until, or of a database that does not answer within a second after it.
func AwaitHeld(ctx context.Context, db *store.Pool, project string, until time.Time) (visibility string, revision int64, err error) {
	ctx, cancel := context.WithDeadline(ctx, until.Add(readAgain))
	defer cancel()
	for {
		newest, private, held, err := access.ReadPrivacyHeld(ctx, db, project, SessionDatabases)
		left := time.Until(until)
		switch {
		case err != nil:
			return model.ProjectPrivate, 0, err
		case !private:
			return model.ProjectPublic, 0, nil
		case held:
			return model.ProjectPrivate, newest, nil
		case left <= 0:
			return model.ProjectPrivate, 0, errNotHeld
		}
		select {
		case <-clock.Real().After(min(readAgain, left)):
		case <-ctx.Done():
			return model.ProjectPrivate, 0, ctx.Err()
		}
	}
}
