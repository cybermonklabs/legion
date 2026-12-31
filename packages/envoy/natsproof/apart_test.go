package natsproof_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsproof"
)

// A count for the last key writes it only while nothing has happened since it began that could let a client
// into the global account.
func TestAccountGateKindsWriteTheLastKeyForTheCountThatBeganLast(t *testing.T) {
	t.Parallel()
	digest, another := strings.Repeat("0a", 32), strings.Repeat("0b", 32)
	stays := func(map[string]string) error { return nil }
	for name, tc := range map[string]struct {
		meanwhile func(t *testing.T, held *proofs)
		digest    string
		holds     func(data map[string]string) error
		refusal   string
	}{
		"nothing since": {nil, digest, stays, ""},
		"another count": {func(t *testing.T, held *proofs) {
			_, err := natsproof.BeginApart(t.Context(), held)
			require.NoError(t, err)
		}, digest, stays, "another count has begun since"},
		"a kind that goes back": {func(_ *testing.T, held *proofs) { held.data = natsproof.WithoutApart(held.data) }, digest, stays, "another count has begun since"},
		"a hub that is deployed": {func(t *testing.T, held *proofs) {
			require.NoError(t, natsproof.Withdraw(t.Context(), held))
			held.data[natsproof.LayoutKey] = digest
		}, digest, stays, "another count has begun since"},
		"a hub without its proof": {func(_ *testing.T, held *proofs) { delete(held.data, natsproof.LayoutKey) }, digest, stays, "not the hash of the hub's file any more"},
		"another file":            {nil, another, stays, "not the hash of the hub's file any more"},
		"what no digest is":       {func(_ *testing.T, held *proofs) { held.data[natsproof.LayoutKey] = "" }, "", stays, "not the hash of the hub's file any more"},
		"a record that says no": {nil, digest, func(data map[string]string) error {
			require.Equal(t, "kept", data["other"])
			return errors.New("example: a kind may come back")
		}, "example: a kind may come back"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			held := &proofs{data: map[string]string{natsproof.LayoutKey: digest, natsproof.ApartKey: digest, "other": "kept"}}
			mark, err := natsproof.BeginApart(t.Context(), held)
			require.NoError(t, err)
			require.NotContains(t, held.data, natsproof.ApartKey)
			require.Equal(t, digest, held.data[natsproof.LayoutKey])
			if tc.meanwhile != nil {
				tc.meanwhile(t, held)
			}
			err = natsproof.WriteApart(t.Context(), held, mark, tc.digest, tc.holds)
			require.Equal(t, "kept", held.data["other"])
			if tc.refusal != "" {
				require.ErrorContains(t, err, tc.refusal)
				require.NotContains(t, held.data, natsproof.ApartKey)
				return
			}
			require.NoError(t, err)
			require.Equal(t, digest, held.data[natsproof.ApartKey])
			require.Equal(t, digest, held.data[natsproof.LayoutKey])
		})
	}
	require.ErrorContains(t, natsproof.WriteApart(t.Context(), &proofs{data: map[string]string{natsproof.LayoutKey: digest}}, "", digest, stays), "another count has begun since")
}

// Data in which no count ever began stays as it is, so an update that lets a kind go back writes nothing then.
func TestAccountGateKindsLeaveAConfigMapWithoutACountAlone(t *testing.T) {
	t.Parallel()
	for _, data := range []map[string]string{nil, {"other": "kept", natsproof.LayoutKey: "example"}} {
		require.Equal(t, data, natsproof.WithoutApart(data))
	}
	for _, data := range []map[string]string{{natsproof.ApartKey: "example"}, {natsproof.ApartRunKey: "example"}, {natsproof.ApartKey: "example", natsproof.ApartRunKey: "example"}} {
		before := maps.Clone(data)
		without := natsproof.WithoutApart(data)
		require.NotContains(t, without, natsproof.ApartKey)
		require.NotEqual(t, before[natsproof.ApartRunKey], without[natsproof.ApartRunKey])
		require.Equal(t, before, data)
	}
}
