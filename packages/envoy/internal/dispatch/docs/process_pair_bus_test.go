package docs

import (
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func newBusRooms(t *testing.T, url, name string) *envoybus.Rooms {
	t.Helper()
	rooms, err := envoybus.ConnectRooms(t.Name()+"/"+name, []string{url}, func(string) (string, bool) {
		return "", false
	}, natscred.Credential{}, testSigningKey.Derive("dispatch document rooms v1"))
	if err != nil {
		t.Fatalf("connect %s to the room bus: %v", name, err)
	}
	testcleanup.Add(t, func() {
		if err := rooms.Close(); err != nil {
			t.Errorf("close %s's room bus connection: %v", name, err)
		}
	})
	testwait.Eventually(t, name+"'s connection to the room bus", rooms.Connected)
	return rooms
}
