package textcheck

import (
	"strings"
	"testing"
)

// serverPreparers names the functions that run initdb and start no server on what it made, by
// file and function, each with why: a data directory no server runs on has no counters to read.
var serverPreparers = map[string]string{
	"internal/cipher/store/storetest/main_test.go makePristineData": "it has initdb make the one untouched data directory ownServer " +
		"copies, and no server ever starts on it: ownServer starts one on each copy and reads that server itself",
}

// Every Postgres server a test starts itself is read: its checkpoint counters once after it starts
// and once before it stops (testdbcost.ServerReading, phase "before" and then "after"), so the
// reader puts a test's checkpoints on the server the test ran them on, never on the CI service a
// job's variables name. A function starts a server where it runs postgres, by a literal path or a
// variable whose name holds it (ownServer's ownServerPostgres), or pg_ctl with start, or starts a
// container of testpg.Image; it records two ServerReading calls, with both phases. A function that
// only runs initdb is a preparer, listed in serverPreparers.
func TestEveryServerATestStartsIsRead(t *testing.T) {
	t.Parallel()
	inventory, err := databaseWork()
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	if offences := inventory.unreadServers; len(offences) > 0 {
		t.Fatalf("%d functions start a Postgres server and do not read it:\n\t%s\n"+
			"read its counters with testdb.ServerReading(t, url, \"before\") once it takes a connection and with \"after\" before it stops (packages/envoy/testdbcost)",
			len(offences), strings.Join(offences, "\n\t"))
	}
}
