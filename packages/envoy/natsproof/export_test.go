package natsproof

import (
	"encoding/json"
	"time"
)

// WithoutPause is hub without the pause between two reads of its servers.
func WithoutPause(hub Hub) Hub {
	hub.pause = time.Nanosecond
	return hub
}

// Loaded is what a server that runs file answers of each account.
func Loaded(file []byte) (map[string]json.RawMessage, error) {
	return loadedAccounts(file)
}
