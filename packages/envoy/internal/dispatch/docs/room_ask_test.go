package docs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func takeQueryOwner(t *testing.T, service *Service, room string) {
	t.Helper()
	if _, err := service.store.Pool.Exec(testwait.Context(t), `update doc_room_state set owner = null, owner_fence = owner_fence + 1 where artifact_id = $1 and owner is distinct from $2::uuid`, room, service.processID); err != nil {
		t.Fatal(err)
	}
	claim, err := service.roomOwners.Judge(testwait.Context(t), service.store.Pool, room)
	if err != nil {
		t.Fatalf("judge the test owner: %v", err)
	}
	if _, err := service.roomOwners.Take(testwait.Context(t), service.store.Pool, claim); err != nil {
		t.Fatalf("take the test ownership: %v", err)
	}
}
