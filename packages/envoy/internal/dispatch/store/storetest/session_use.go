package storetest

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// UseSession records a use of session by person, with a credential that names projects, as a server without a secrets
// broker records it. What a session writes or gets waits until a use of it is on record. A row of the session that a
// test inserted before counts as a use from before the records, which leaves the session's uses unknown for good.
func UseSession(ctx context.Context, database *store.Store, session, person string, projects ...string) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		named := append([]string{}, projects...)
		if _, _, err := store.RecordOwnSessionUse(ctx, tx, oauthwire.OwnSessionUse{
			Kind: oauthwire.OwnUseRecord, Session: session, Person: &person, Projects: &named, TranscriptSources: json.RawMessage("null"),
		}, "", false); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update public.session_use_state set broker_configured = false where broker_configured is null`)
		return err
	})
}
