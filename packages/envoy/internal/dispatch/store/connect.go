package store

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/pgdsn"
)

const maxSessionName = 63

// SessionName is the application_name of a session of the process that identity names: as much of
// the end of name as fits, and then the identity. PostgreSQL cuts a longer name at its end, and
// writes each byte outside printable ASCII as several, so either would lose the identity. A name
// that already ends with the identity stays as it is, and so does each name under uuid.Nil.
func SessionName(name string, identity uuid.UUID) string {
	id := identity.String()
	if identity == uuid.Nil || strings.HasSuffix(name, id) {
		return name
	}
	printable := []byte(name)
	for i, b := range printable {
		if b < ' ' || b > '~' {
			printable[i] = '?'
		}
	}
	kept := string(printable[max(0, len(printable)+1+len(id)-maxSessionName):])
	return strings.TrimSpace(strings.TrimSpace(kept) + " " + id)
}

func Connect(ctx context.Context, databaseURL, applicationName string) (*pgx.Conn, error) {
	if err := pgdsn.Refusal(DSNSetting, databaseURL); err != nil {
		return nil, err
	}
	config, err := ConnConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	config.RuntimeParams["application_name"] = applicationName
	advisorystore.TraceConn(config)
	advisorystore.RefreshLiftedPrepares(config)
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, pgdsn.ConnectError(DSNSetting, databaseURL, err)
	}
	return conn, nil
}
