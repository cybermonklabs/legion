package storetest

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const sendRequestKeyColumnKey = "this tree's runner with the first text of 20261204090404 (storetest.OpenAtSendRequestKeyColumn)"

const (
	sendRequestKeyColumnFile = "20261204090404_message_send_request_key.up.sql"
	sendRequestKeyColumnText = "-- A browser Send stores its request key with the message for the author's transcript.\n" +
		"-- Existing messages and other writers leave it null.\n" +
		"alter table messages add column send_request_key text;\n"
)

const SendRequestKeyColumnInsert = `
	insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at, send_request_key)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`

const sendRequestKeysCarryPrefix = "20261206082611_message_send_request_keys_carry."

func OpenAtSendRequestKeyColumn(t testing.TB) *store.Store {
	t.Helper()
	return OpenFrom(t, sendRequestKeyColumnKey, func(databaseURL string) error {
		set, err := sendRequestKeyColumnSet()
		if err != nil {
			return err
		}
		return migrateWith(databaseURL, set)
	})
}

func sendRequestKeyColumnSet() (fs.FS, error) {
	embedded := pgmigrate.WithoutBaselines(store.Migrations(), "migrations")
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	replaced, leftOut := false, 0
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case strings.HasPrefix(name, sendRequestKeysCarryPrefix):
			leftOut++
		case name == sendRequestKeyColumnFile:
			set["migrations/"+name] = &fstest.MapFile{Data: []byte(sendRequestKeyColumnText)}
			replaced = true
		default:
			data, err := fs.ReadFile(embedded, "migrations/"+name)
			if err != nil {
				return nil, fmt.Errorf("read the embedded migration %s: %w", name, err)
			}
			set["migrations/"+name] = &fstest.MapFile{Data: data}
		}
	}
	if !replaced {
		return nil, fmt.Errorf("the embedded migrations hold no %s to replace with its first text", sendRequestKeyColumnFile)
	}
	if leftOut != 1 {
		return nil, fmt.Errorf("the embedded migrations hold %d files named %s*, want the one file of 20261206082611, its .up.sql, to leave out", leftOut, sendRequestKeysCarryPrefix)
	}
	return set, nil
}
