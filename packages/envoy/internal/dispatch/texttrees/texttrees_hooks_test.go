//go:build testhooks

package texttrees_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestATreeStoredAtOneVersionIsNotReadAtAnother(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
	const text = "A tree the version before this one stored."
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at this version: %v", err)
	}
	restore := pmdoc.SetDisplayTreeVersionForTest(pmdoc.DisplayTreeVersion + 1)
	defer restore()
	stored, err := table.ReadKeys(ctx, []texttrees.Key{keyOf(text, pmdoc.DisplayLatest)})
	if err != nil {
		t.Fatalf("read at the next version: %v", err)
	}
	if len(stored) != 0 {
		t.Fatalf("the read at version %d answered the tree stored at %d",
			pmdoc.DisplayTreeVersionNow(), pmdoc.DisplayTreeVersion)
	}
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at the next version: %v", err)
	}
	if stored, err = table.ReadKeys(ctx, []texttrees.Key{keyOf(text, pmdoc.DisplayLatest)}); err != nil {
		t.Fatalf("read the next version's row: %v", err)
	}
	if len(stored) != 1 {
		t.Errorf("the read at version %d answered %d rows, want its own", pmdoc.DisplayTreeVersionNow(), len(stored))
	}
	restore()
	if stored, err = table.ReadKeys(ctx, []texttrees.Key{keyOf(text, pmdoc.DisplayLatest)}); err != nil {
		t.Fatalf("read this version's row again: %v", err)
	}
	if len(stored) != 1 {
		t.Errorf("the row stored at version %d is gone after the next version stored its own", pmdoc.DisplayTreeVersion)
	}
}

func TestATreeStoredBeforeALinkAddressEndedAtItsParenthesisIsReadAgain(t *testing.T) {
	ctx := context.Background()
	table := texttrees.New(storetest.Open(t).Pool)
	const text = `Mail \[w](dispatch://ACME-1)me@example.com now.`
	key := keyOf(text, pmdoc.DisplayLatest)
	old := json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[` +
		`{"type":"text","text":"Mail [w](dispatch://ACME-1)me@example.com now."}]}]}`)
	restore := pmdoc.SetDisplayTreeVersionForTest(4)
	err := table.StoreModeTrees(ctx, []texttrees.ModeTree{{Key: key, Tree: old}})
	restore()
	if err != nil {
		t.Fatalf("store the tree version 4 read: %v", err)
	}
	stored, err := table.ReadKeys(ctx, []texttrees.Key{key})
	if err != nil {
		t.Fatalf("read at version %d: %v", pmdoc.DisplayTreeVersion, err)
	}
	if len(stored) != 0 {
		t.Fatalf("the read at version %d answered the tree stored at version 4: %s", pmdoc.DisplayTreeVersion, stored[key])
	}
	reading := pmdoc.DisplayJSONWithout(text, pmdoc.DisplayLatest, nil)
	if !bytes.Contains(reading, []byte(`"href":"mailto:me@example.com"`)) {
		t.Fatalf("this build reads %q as\n\t%s\nwhich links no email", text, reading)
	}
	if err := table.Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at version %d: %v", pmdoc.DisplayTreeVersion, err)
	}
	if stored, err = table.ReadKeys(ctx, []texttrees.Key{key}); err != nil {
		t.Fatalf("read this version's row: %v", err)
	}
	if got := stored[key]; !bytes.Equal(got, reading) {
		t.Errorf("the tree stored at version %d is\n\t%s\nwant\n\t%s", pmdoc.DisplayTreeVersion, got, reading)
	}
}

func TestAStoreAtAVersionWithNoPartitionMakesItAndLandsThere(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersion + 5
	restore := pmdoc.SetDisplayTreeVersionForTest(version)
	defer restore()
	const text = "A text read at a version nothing has stored yet."
	if err := texttrees.New(database.Pool).Store(ctx, pmdoc.DisplayLatest, text); err != nil {
		t.Fatalf("store at version %d: %v", version, err)
	}
	if table, held := partitionOf(t, database, text, pmdoc.DisplayLatest, version); !held || table != fmt.Sprintf("text_trees_v%d", version) {
		t.Errorf("the row landed in %q (held %t), want text_trees_v%d", table, held, version)
	}
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestTreesThatCouldNotBeReadAreBuiltAndWarnOnlyWhileTheClientWaits(t *testing.T) {
	database := storetest.Open(t)
	later := func(context.Context, func(context.Context, texttrees.Table) error, ...any) {}
	onItsOwnConnection := func(reader *texttrees.Reader, _ pgx.Tx) { reader.Resolve() }
	inTheCallersSnapshot := func(reader *texttrees.Reader, tx pgx.Tx) { reader.ResolveInSnapshot(tx) }
	for _, row := range []struct {
		name      string
		leaves    bool
		resolve   func(*texttrees.Reader, pgx.Tx)
		wantWarns int
	}{
		{"the client left during a read on its own connection", true, onItsOwnConnection, 0},
		{"the client left during a read in the caller's snapshot", true, inTheCallersSnapshot, 0},
		{"the read was refused its connection", false, onItsOwnConnection, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &logtest.Recorder{}
			logtest.SetDefault(t, logs)
			client, leave := context.WithCancel(testwait.Context(t))
			defer leave()
			var tree json.RawMessage
			handle := func(_ http.ResponseWriter, r *http.Request) {
				ctx := r.Context()
				var snapshot pgx.Tx
				if row.leaves {
					var err error
					if snapshot, err = database.Pool.Snapshot(poolguard.WithTransactionTracking(context.Background())); err != nil {
						t.Errorf("open the caller's snapshot: %v", err)
						return
					}
					defer func() { _ = snapshot.Rollback(context.Background()) }()
					leave()
				} else {
					ctx, _ = connwait.RefuseWait(ctx, 1)
				}
				reader := texttrees.NewReader(ctx, pmdoc.DisplayLatest, true, database, later)
				reader.Into(pmdoc.DisplayLatest, func(read json.RawMessage) { tree = read }, "A text of: "+row.name)
				row.resolve(reader, snapshot)
				if row.leaves {
					return
				}
				if _, err := database.Pool.Exec(ctx, `select 1`); err != nil {
					t.Errorf("a read after the trees' wait was refused: %v, want it answered", err)
				}
			}
			request := httptest.NewRequestWithContext(client, http.MethodGet, "/r", nil)
			accesslog.HandlerOn("/r", http.HandlerFunc(handle), nil, nil, nil).ServeHTTP(httptest.NewRecorder(), request)
			if len(tree) == 0 {
				t.Error("the request has no tree, want the one that it builds itself")
			}
			warns := 0
			for _, record := range logs.Records() {
				if strings.HasPrefix(record.Message, "dispatch: read display trees") {
					warns++
				}
			}
			if warns != row.wantWarns {
				t.Errorf("the unread trees were logged %d times, want %d", warns, row.wantWarns)
			}
		})
	}
}
