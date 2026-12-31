//go:build unix

package privateprojects

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

type fakeReplica struct {
	replicaShows
	err error
}

func fakeEventStore(replicas map[string]fakeReplica, addresses ...string) *EventStore {
	return &EventStore{
		addresses: func(context.Context) ([]string, error) { return addresses, nil },
		query: func(_ context.Context, address, _ string) (string, error) {
			replica := replicas[address]
			if replica.err != nil || replica.Replica == "" {
				return "", replica.err
			}
			body, err := json.Marshal(replica.replicaShows)
			return string(body) + "\n", err
		},
	}
}

func TestTheEventStoreHidesAProjectOnlyWhereEachReplicaDoes(t *testing.T) {
	t.Parallel()
	both := []string{"r1", "r2"}
	hides := func(name string) fakeReplica {
		return fakeReplica{replicaShows: replicaShows{Replica: name, Registered: both, Public: []string{"PUB"}}}
	}
	shows := hides("r2")
	shows.Public = []string{"ONE", "PUB"}
	unregistered := hides("r1")
	unregistered.Registered = nil
	for _, row := range []struct {
		name      string
		replicas  map[string]fakeReplica
		addresses []string
		public    []string
		failure   string
	}{
		{"each replica hides it", map[string]fakeReplica{"a": hides("r1"), "b": hides("r2")}, []string{"a", "b"}, []string{"PUB", "PUB"}, ""},
		{"one of two replicas still shows it", map[string]fakeReplica{"a": hides("r1"), "b": shows}, []string{"a", "b"}, []string{"PUB", "ONE", "PUB"}, ""},
		{"one of two replicas does not answer", map[string]fakeReplica{"a": hides("r1"), "b": {err: errNoAnswer}}, []string{"a", "b"}, nil, "replica at b"},
		{"one of two replicas has no address", map[string]fakeReplica{"a": hides("r1")}, []string{"a"}, nil, "its replica r2"},
		{"two addresses reach one replica", map[string]fakeReplica{"a": hides("r1"), "b": hides("r1")}, []string{"a", "b"}, nil, "its replica r2"},
		{"a replica without the table", map[string]fakeReplica{"a": {}}, []string{"a"}, nil, "read its one row"},
		{"a replica that names none", map[string]fakeReplica{"a": unregistered}, []string{"a"}, nil, "names no replica"},
		{"no address", nil, nil, nil, "names no replica"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			public, err := fakeEventStore(row.replicas, row.addresses...).Public(t.Context())
			if row.failure != "" {
				require.ErrorContains(t, err, row.failure)
				require.Empty(t, public)
				return
			}
			require.NoError(t, err)
			require.Equal(t, row.public, public)
		})
	}
}

func TestAReplicaThatHangsIsLeftAfterFiveSeconds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := fakeEventStore(nil, "a")
		store.query = func(ctx context.Context, _, _ string) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}
		began := time.Now()
		_, err := store.Public(t.Context())
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 5*time.Second, time.Since(began))
	})
}

func TestTheEventStoreIsReadOverHTTPAsItsLogin(t *testing.T) {
	t.Parallel()
	type request struct{ user, password, statement string }
	requests := make(chan request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		statement, _ := io.ReadAll(r.Body)
		requests <- request{r.Header.Get("X-ClickHouse-User"), r.Header.Get("X-ClickHouse-Key"), string(statement)}
		_ = json.NewEncoder(w).Encode(replicaShows{Replica: "r1", Registered: []string{"r1"}, Public: []string{"PUB"}})
	}))
	t.Cleanup(server.Close)
	store, err := NewEventStore(server.URL, telemetry.Login{User: "reader", Password: "example"})
	require.NoError(t, err)
	public, err := store.Public(t.Context())
	require.NoError(t, err)
	require.Equal(t, []string{"PUB"}, public)
	require.Equal(t, request{"reader", "example", publicProjects}, <-requests)
}

func TestAnEventStoreNeedsAHost(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"", "http://", "/events", "http://%zz"} {
		_, err := NewEventStore(base, telemetry.Login{})
		require.Error(t, err, base)
	}
}
