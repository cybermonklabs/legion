package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

// A writer that holds the selection store's grant alone (KVRecordStore) writes a session's first
// record through the guard, whose filtered read of the stream the grant holds. The control is the
// same grant without that read: the server refuses the guard's read, and the record is not written.
func TestTheRecordStoreGrantHoldsTheGuardsReadOfAFirstRecord(t *testing.T) {
	stream := "KV_" + consumernames.SessionBucket
	guardRead := "$JS.API.STREAM.INFO." + stream
	store := natsgrant.Permissions{Publish: natsgrant.KVRecordStore(consumernames.SessionBucket), Subscribe: []string{"_INBOX.>"}}
	without := store
	without.Publish = slices.DeleteFunc(slices.Clone(store.Publish), func(entry string) bool { return entry == guardRead })
	for _, tc := range []struct {
		name   string
		grant  natsgrant.Permissions
		writes bool
	}{
		{name: "control: the grant without the guard's read", grant: without, writes: false},
		{name: "KVRecordStore", grant: store, writes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testnats.Context(t)
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(tc.grant)})
			admin := testnats.Connect(t, server.AdminURL)
			t.Cleanup(admin.Close)
			adminStore, err := consumernames.CreateSessionBucket(ctx, admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone})
			require.NoError(t, err)

			conn, err := testnats.ConnectSeed(t, server.URL(), seed)
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			_, err = consumernames.NewKVStore(bus.ConnRequester{Conn: conn}).Write(ctx, "ses-guarded", consumernames.Record{Current: "session~AAAAAAAAAAAAAAAAAAAAAA", Start: 1}, 0)
			_, _, read := adminStore.Read(ctx, "ses-guarded")
			if !tc.writes {
				require.ErrorIs(t, err, bus.ErrPublishDenied, "the first record's guard read under the grant without it")
				require.ErrorIs(t, read, consumernames.ErrNoRecord, "the record the guard refused was written")
				return
			}
			require.NoError(t, err)
			require.NoError(t, read)
		})
	}
}
