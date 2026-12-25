package testdb

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/pgdsn"
)

// serverSetting is what a refusal or a connect error of CreateScratch and Scratch.Drop names the
// server's URL by: their callers take it under names of their own.
const serverSetting = "the server's URL"

// scratchDropTimeout bounds Scratch.Drop's attempts (Drop), which a client that keeps reconnecting
// would otherwise hold forever.
const scratchDropTimeout = 2 * time.Minute

// ServerOf is the server serverURL names, which a scratch database's own URL is built from
// (DatabaseURL), flag naming where serverURL came from. It refuses, before anything connects, a
// URL pgdsn refuses (one a driver would print part of the credential of) and one that is no
// postgres:// or postgresql:// URL. No refusal quotes the URL: url.Parse's error does, so it is not
// printed.
func ServerOf(flag, serverURL string) (url.URL, error) {
	if err := pgdsn.Refusal(flag, serverURL); err != nil {
		return url.URL{}, err
	}
	server, err := url.Parse(serverURL)
	if err != nil || (server.Scheme != "postgres" && server.Scheme != "postgresql") {
		return url.URL{}, fmt.Errorf("%s is no postgres:// or postgresql:// URL", flag)
	}
	return *server, nil
}

// Connect opens a connection to the database databaseURL names, flag naming where databaseURL came
// from. The connect waits NoDeadlineConnectTimeout at most, since pgx.Connect gives a URL that
// names no connect_timeout no bound at all. A failed connect names the server's address and never
// the URL (pgdsn.ConnectError).
func Connect(ctx context.Context, flag, databaseURL string) (*pgx.Conn, error) {
	connectCtx, cancel := context.WithTimeout(ctx, NoDeadlineConnectTimeout)
	defer cancel()
	conn, err := pgx.Connect(connectCtx, databaseURL)
	if err != nil {
		return nil, pgdsn.ConnectError(flag, databaseURL, err)
	}
	return conn, nil
}

// Scratch is a database CreateScratch made: by its name, and by the URL that names it, which
// carries the server's password, so neither %v nor %#v prints it.
type Scratch struct {
	Name string
	url  string
}

// URL is the scratch database's URL: the server's, its path naming the database (DatabaseURL).
func (s Scratch) URL() string { return s.url }

// String is the scratch database's name alone, which %v prints.
func (s Scratch) String() string { return s.Name }

// GoString is the scratch database's name alone, which %#v prints.
func (s Scratch) GoString() string { return s.Name }

// CreateScratch makes a database of its own on the server serverURL names, which may name any
// database of that server: a copy of template's files, or of template1's where template is ""
// (createStatement, as DatabaseOn makes its databases), with JIT off (WithoutJIT), as each template
// the store's tests migrate is made (docs/testing/a-database-a-go-test-creates.md), so a migration
// on it runs as theirs does. Its name is prefix and random hex (NewDatabaseName). A database it
// made and could not turn JIT off on, it drops again. The caller drops it with Drop.
func CreateScratch(ctx context.Context, serverURL, template, prefix string) (Scratch, error) {
	server, err := ServerOf(serverSetting, serverURL)
	if err != nil {
		return Scratch{}, err
	}
	name, err := NewDatabaseName(prefix)
	if err != nil {
		return Scratch{}, err
	}
	conn, err := Connect(ctx, serverSetting, serverURL)
	if err != nil {
		return Scratch{}, fmt.Errorf("create the database %s: %w", name, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, createStatement(name, template)); err != nil {
		return Scratch{}, fmt.Errorf("create the database %s: %w", name, err)
	}
	scratch := Scratch{Name: name, url: DatabaseURL(server, name)}
	if _, err := conn.Exec(ctx, WithoutJIT(name)); err != nil {
		if dropErr := scratch.Drop(ctx, serverURL); dropErr != nil {
			return Scratch{}, fmt.Errorf("turn JIT off on the database %s: %w; and %w", name, err, dropErr)
		}
		return Scratch{}, fmt.Errorf("turn JIT off on the database %s: %w", name, err)
	}
	return scratch, nil
}

// Drop drops the scratch database from the server serverURL names, on a connection of its own
// (Drop, which ends the database's client sessions first). Its attempts end scratchDropTimeout
// after the call and not with ctx, so a caller whose context has ended still drops what it made.
// Its error says to drop the database by hand.
func (s Scratch) Drop(ctx context.Context, serverURL string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scratchDropTimeout)
	defer cancel()
	conn, err := Connect(ctx, serverSetting, serverURL)
	if err != nil {
		return fmt.Errorf("drop the database %s: %w; drop it by hand", s.Name, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if err := Drop(ctx, conn, s.Name); err != nil {
		return fmt.Errorf("drop the database %s: %w; drop it by hand", s.Name, err)
	}
	return nil
}
