package docs

import (
	"context"
	"encoding/base64"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var notifiedChannel = regexp.MustCompile(`pg_notify\s*\(\s*(?:'([^']+)'|\$(\d+))?`)

func channelsTheDatabaseNotifies(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select pg_get_functiondef(oid) from pg_proc
		where pronamespace = 'public'::regnamespace and prokind in ('f', 'p')`)
	if err != nil {
		t.Fatalf("read the database's functions: %v", err)
	}
	definitions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the database's functions: %v", err)
	}
	var channels []string
	for _, definition := range definitions {
		for _, named := range notifiedChannel.FindAllStringSubmatch(definition, -1) {
			if named[1] == "" {
				t.Fatalf("a function of the database notifies a channel that its text does not name, so no test can listen on it:\n%s", definition)
			}
			channels = append(channels, named[1])
		}
	}
	return channels
}

func channelsNotifiedBy(t *testing.T, recorder *roundTripRecorder) []string {
	t.Helper()
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	var channels []string
	for _, trip := range recorder.trips {
		if trip.prepare {
			continue
		}
		for _, sql := range trip.sql {
			for _, named := range notifiedChannel.FindAllStringSubmatch(sql, -1) {
				channel := named[1]
				if at, err := strconv.Atoi(named[2]); err == nil && !trip.batch && at <= len(trip.args) {
					channel, _ = trip.args[at-1].(string)
				}
				if channel == "" {
					t.Fatalf("a process notified a channel that this test cannot read off its statement:\n%s", sql)
				}
				channels = append(channels, channel)
			}
		}
	}
	return channels
}

type listeningLogin struct {
	conn  *pgx.Conn
	heard []*pgconn.Notification
}

func listenWithNoRights(t *testing.T, database *store.Store, channels []string) *listeningLogin {
	t.Helper()
	ctx := testwait.Context(t)
	role, password := "listener_"+strings.ReplaceAll(uuid.NewString(), "-", ""), uuid.NewString()
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login password '"+password+"'"); err != nil {
		t.Fatalf("create the listening login (this test needs a role that may create roles): %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := database.Pool.Exec(context.Background(), "drop role "+role); err != nil {
			t.Errorf("drop the listening login: %v", err)
		}
	})
	reopened := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
		config.MinConns, config.MinIdleConns = 0, 0
	})
	conn, err := reopened.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("connect the listening login: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	for _, channel := range channels {
		if _, err := conn.Exec(ctx, "listen "+pgx.Identifier{channel}.Sanitize()); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return &listeningLogin{conn: conn}
}

func (l *listeningLogin) hearUntil(t *testing.T, what string, last func(*pgconn.Notification) bool) {
	t.Helper()
	for {
		notification, err := l.conn.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("listen until %s: %v", what, err)
		}
		l.heard = append(l.heard, notification)
		if last(notification) {
			return
		}
	}
}

var base64Run = regexp.MustCompile(`[A-Za-z0-9+/]{4,}`)

func readableIn(payload string) string {
	readable := payload
	for _, run := range base64Run.FindAllString(payload, -1) {
		if decoded, err := base64.StdEncoding.DecodeString(run[:len(run)-len(run)%4]); err == nil {
			readable += "\n" + string(decoded)
		}
	}
	return readable
}

func TestALoginHearsNoTypedTextAndNoSessionTitle(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
		t.Fatalf("make the document's project private: %v", err)
	}
	statements := new(roundTripRecorder)
	service, gate := newGatedServiceInstance(t, storetest.TracedStore(t, database, statements))
	server := newTestServer(t, service)
	const marker = "test_login_heard_everything"
	channels := append(channelsTheDatabaseNotifies(t, database), documentAwarenessChannel, marker)
	login := listenWithNoRights(t, database, channels)
	seedServiceText(t, service, artifactID, lostEditDocument)
	runRoomSync(t, newRoomSync(service))

	const title = "Moonlit ledger of Wexcombe"
	session := tokenSession()
	session.Origin = &model.ActorOrigin{Host: "devbox", SessionTitle: title}
	connectWithScope(t, handedCallerServer(t, service, SocketCaller{Actor: session}).URL, artifactID, session.ID, "readonly", lostEditDocument)
	page := connectWithScope(t, server.URL, artifactID, "carol", "read-write", lostEditDocument)
	gate.hold()
	defer gate.release()
	typeOver(t, page, "Alpha paragraph.", "Alpha Quillfeather marmalade.")
	waitFor(t, roomWait(t), "the append of carol's typing to wait at the gate", func() bool { return gate.waiting.Load() == 1 })
	asked, err := pmdoc.Parse(":::ask{#thistledown-gooseberry urgency=\"med\" multiple=\"false\"}\nWhich juniper goes first?\n:::\n")
	if err != nil {
		t.Fatalf("parse the question: %v", err)
	}
	editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, asked.Children...)
		return tree
	})

	setAwareness(t, page, carolClient, cursorOf("carol", 1))
	login.hearUntil(t, "carol's cursor, sent on Postgres by a process whose bus is down", func(notification *pgconn.Notification) bool {
		return notification.Channel == documentAwarenessChannel && strings.Contains(readableIn(notification.Payload), `"carol"`)
	})
	gate.release()
	settleCurrentGeneration(t, service, artifactID)
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "Quillfeather marmalade") || !strings.Contains(stored, "thistledown-gooseberry") {
		t.Fatalf("the store reads %q, want carol's text and question in it", stored)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, marker); err != nil {
		t.Fatalf("send the marker behind every other notification: %v", err)
	}
	login.hearUntil(t, "the marker", func(notification *pgconn.Notification) bool { return notification.Channel == marker })

	for _, notification := range login.heard {
		readable := readableIn(notification.Payload)
		for _, text := range []string{"Quillfeather", "marmalade", "Alpha", "juniper", "thistledown", "gooseberry", title, "Moonlit", "Wexcombe"} {
			if strings.Contains(readable, text) {
				t.Errorf("a login with no right in the database hears %q on %s: %.700q", text, notification.Channel, readable)
			}
		}
	}
	for _, channel := range channelsNotifiedBy(t, statements) {
		if !slices.Contains(channels, channel) {
			t.Errorf("a process notified %s, which the login does not listen on: add it to the login's channels", channel)
		}
	}
}
