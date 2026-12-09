package storetest

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sendRequestKeyColumnKey is the key of the template OpenAtSendRequestKeyColumn clones.
const sendRequestKeyColumnKey = "this tree's runner with the first text of 20261204090404 (storetest.OpenAtSendRequestKeyColumn)"

// sendRequestKeyColumnFile is the file of migration 20261204090404, and sendRequestKeyColumnText
// its first text, which added messages.send_request_key. The runner accepts the row a database
// records of that text only while this tree's file of the version names the text's sha256 in its
// replaces line, so the Migrate a test calls over the clone proves these bytes: one changed here
// fails it.
const (
	sendRequestKeyColumnFile = "20261204090404_message_send_request_key.up.sql"
	sendRequestKeyColumnText = "-- A browser Send stores its request key with the message for the author's transcript.\n" +
		"-- Existing messages and other writers leave it null.\n" +
		"alter table messages add column send_request_key text;\n"
)

// SendRequestKeyColumnInsert is the insert of a message that createStoredMessage ran in a release
// that ran the first text of 20261204090404: its eleven columns in that order, the Send's request
// key last, in send_request_key. A test writes a Send as that release stored it through it, on a
// store OpenAtSendRequestKeyColumn returns.
const SendRequestKeyColumnInsert = `
	insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at, send_request_key)
	values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`

// sendRequestKeysTablePrefixes begins the name of each file of the migrations that need
// message_send_request_keys and that no release that ran the first text of 20261204090404 had:
// 20261206082611, which carries the keys of that column into the table, and 20261206113030, which
// gives the table its row security (class MC of store.RowSecurityClasses) and fails on a database
// that has no such table. Each is two files, its forward migration and its census.
var sendRequestKeysTablePrefixes = []string{
	"20261206082611_message_send_request_keys_carry.",
	"20261206113030_row_security_message_send_request_keys.",
}

// OpenAtSendRequestKeyColumn returns a store on a new database as a release that ran the first
// text of 20261204090404 left it: messages has send_request_key, and there is no
// message_send_request_keys. A test writes the rows that release wrote, then calls Migrate, as the
// next release's boot does. Each call clones a template made once (OpenFrom), which the runner
// migrates over every embedded migration but the files of 20261206082611 and 20261206113030
// (sendRequestKeysTablePrefixes), with the text of 20261204090404 in place of this tree's
// (sendRequestKeyColumnText), and on which it then runs each of templateSteps, as on Open's
// (migrateWith). It skips t when DISPATCH_TEST_DATABASE_URL is unset.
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

// sendRequestKeyColumnSet is the migration set of OpenAtSendRequestKeyColumn's template, laid out
// as the embedded one (store.Migrations). It refuses an embedded set in which it finds no file of
// 20261204090404 to replace or not the two files of each migration of sendRequestKeysTablePrefixes
// to leave out, since a set made from it would not be the one that release ran.
func sendRequestKeyColumnSet() (fs.FS, error) {
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		return nil, fmt.Errorf("list the embedded migrations: %w", err)
	}
	set := fstest.MapFS{}
	replaced := false
	leftOut := make(map[string]int, len(sendRequestKeysTablePrefixes))
	for _, entry := range entries {
		name := entry.Name()
		prefix, needsTheTable := tablePrefixOf(name)
		switch {
		case needsTheTable:
			leftOut[prefix]++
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
	for _, prefix := range sendRequestKeysTablePrefixes {
		if leftOut[prefix] != 2 {
			return nil, fmt.Errorf("the embedded migrations hold %d files named %s*, want the two of that migration to leave out", leftOut[prefix], prefix)
		}
	}
	return set, nil
}

// tablePrefixOf is the prefix of sendRequestKeysTablePrefixes that name begins with, and whether
// one does.
func tablePrefixOf(name string) (string, bool) {
	for _, prefix := range sendRequestKeysTablePrefixes {
		if strings.HasPrefix(name, prefix) {
			return prefix, true
		}
	}
	return "", false
}
