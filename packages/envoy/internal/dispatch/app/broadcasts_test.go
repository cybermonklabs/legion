//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/broadcasts"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheBroadcastsAreReadWithTheirOwnTypes calls the two reads of the broadcasts on a composed server
// with the inputs and the outputs that their operations declare.
func TestTheBroadcastsAreReadWithTheirOwnTypes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	served := apptest.New(t, apptest.WithDatabase(database)).Mux
	var older, newer string
	for body, id := range map[string]*string{"The first.": &older, "The second.": &newer} {
		if err := database.Pool.QueryRow(t.Context(), `insert into broadcasts (author, body, delivery, created_at)
			values ('{"kind":"user","id":"alice"}', $1, 'btw', case $1 when 'The first.' then now() - interval '1 hour' else now() end) returning id::text`, body).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	client, address := calledAs(t, "alice", served)

	list, err := apptest.Call(t.Context(), broadcasts.List, client, address, broadcasts.ListInput{TokenPage: resource.TokenPage{Limit: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if page := list.Output.Body; list.Status != http.StatusOK || page.Total != 2 || page.Next == nil ||
		len(page.Items) != 1 || page.Items[0].ID != newer || page.Items[0].Body != "The second." {
		t.Errorf("the list answered %d %+v, want 200, the newer broadcast %s of two and a next page", list.Status, page, newer)
	}

	read, err := apptest.Call(t.Context(), broadcasts.Read, client, address, broadcasts.ReadInput{ID: newer})
	if err != nil {
		t.Fatal(err)
	}
	if broadcast := read.Output.Body; read.Status != http.StatusOK || broadcast.ID != newer || broadcast.Author.ID != "alice" ||
		broadcast.Delivery != "btw" || broadcast.Recipients == nil || len(broadcast.Recipients) != 0 {
		t.Errorf("the read answered %d %+v, want 200 and the broadcast %s to nobody", read.Status, broadcast, newer)
	}

	for _, id := range []string{"00000000-0000-4000-8000-000000000000", "first"} {
		_, err = apptest.Call(t.Context(), broadcasts.Read, client, address, broadcasts.ReadInput{ID: id})
		if problem, refused := errors.AsType[*routing.Problem](err); !refused || problem.Code() != "BROADCAST_NOT_FOUND" {
			t.Errorf("the read of %s answered %v, want BROADCAST_NOT_FOUND", id, err)
		}
	}
}
