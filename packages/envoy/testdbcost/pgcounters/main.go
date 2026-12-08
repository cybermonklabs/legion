// Command pg-counters prints the checkpoint counters and the WAL insertion position of each
// Postgres server that the environment variables it is given name, one JSON line per server.
// .github/scripts/go-cpu-exec.py runs it before it starts each test binary whose environment names
// a server and again after the binary ends, so a CI job's record holds the checkpoints and the log
// each binary's run spans, and .github/scripts/pg-service-readings.py runs it before a job's first
// test and after its last, for the job's own service. A job builds it once before its tests:
//
//	go build -o "$RUNNER_TEMP/pg-counters" ./testdbcost/pgcounters
//
// and the wrapper runs
//
//	pg-counters <VAR>...
//
// Each argument is the name of an environment variable, such as LEGION_TEST_PG_DSN, never its
// value, so no URL or password is in any argument: pg-counters reads the variable itself, and
// passes over a name given twice and one whose variable is unset or empty. Variables whose values
// name one host, port and user, whatever database or options they select, are one server, read
// over one connection; two servers whose readings give one instance id are one server too.
//
// It reads every server at once, each within 5 s from the start of its connect: it asks
// testdbcost.ProbeQuery which view holds the counters and testdbcost.IdentityQuery who the server
// is and which build it runs, and reads the counters and the position with the
// testdbcost.CountersQuery the probe chose. A server's line is its reading as testdbcost.Counters
// marshals it, with var, the first variable that names the server, vars, every one in the order
// given, server, its system identifier, as the wrapper's row names a server, and read_s, the
// seconds its reading took:
//
//	{"var":"LEGION_TEST_PG_DSN","vars":["LEGION_TEST_PG_DSN"],"server":"7715423955486015520",
//	"server_version_num":180007,"server_version":"18.7 (Debian 18.7-1.pgdg13+5)",
//	"system_identifier":"7715423955486015520","instance_id":"…","source":"pg_stat_checkpointer",
//	"num_timed":14,"num_requested":0,"num_done":1,"write_time":120361,"sync_time":1,
//	"buffers_written":1195,"stats_reset":"…","wal_insert_lsn":"0/1A6B2C48","read_s":0.012}
//
// A server it could not read gets {"var","vars","unread","read_s"}, unread one of testdbcost's
// fixed reasons: timeout when the 5 s ran out, connect failed when no connection answered the
// probe and the identity (a value that does not parse among them), and no pg_stat_checkpointer
// when the counters query failed. The lines are in the order of each server's first variable.
//
// It prints no URL, host, user or error text, any of which can hold a credential, and exits 0
// whatever it read, since each line says whether its server was read; given no argument it prints
// its usage on standard error and exits 2, and when it cannot write its lines it exits 1.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testdbcost"
)

// readBound is how long one server's reading may take, from the start of its connect.
const readBound = 5 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, readBound, os.Stdout, os.Stderr))
}

// server is one server the variables name: every variable that names it, the connection settings
// of the first (nil when its value does not parse), and what reading it gave.
type server struct {
	vars   []string
	config *pgx.ConnConfig
	read   reading
}

// reading is what one server gave: its counters, or unread, the fixed reason it gave none, and the
// seconds the reading took.
type reading struct {
	counters testdbcost.Counters
	unread   string
	seconds  float64
}

// readLine is the line of a server that was read.
type readLine struct {
	Var    string   `json:"var"`
	Vars   []string `json:"vars"`
	Server string   `json:"server"`
	testdbcost.Counters
	ReadS float64 `json:"read_s"`
}

// unreadLine is the line of a server that was not read.
type unreadLine struct {
	Var    string   `json:"var"`
	Vars   []string `json:"vars"`
	Unread string   `json:"unread"`
	ReadS  float64  `json:"read_s"`
}

// run is the program: it reads the servers the variables names name, through getenv, each within
// bound, and writes one line for each to stdout. It returns the exit status.
func run(names []string, getenv func(string) string, bound time.Duration, stdout, stderr io.Writer) int {
	if len(names) == 0 {
		fmt.Fprintln(stderr, "usage: pg-counters <VAR>...: each VAR the name of an environment variable that holds a Postgres URL or DSN, never the value")
		return 2
	}
	servers := serversOf(names, getenv)
	var wg sync.WaitGroup
	for i := range servers {
		wg.Go(func() { servers[i].read = read(servers[i].config, bound) })
	}
	wg.Wait()
	var out bytes.Buffer
	for _, s := range oneLinePerInstance(servers) {
		line, err := s.line()
		if err != nil {
			fmt.Fprintln(stderr, "pg-counters: a line does not marshal:", err)
			return 1
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	if _, err := stdout.Write(out.Bytes()); err != nil {
		fmt.Fprintln(stderr, "pg-counters: the lines were not written:", err)
		return 1
	}
	return 0
}

// serversOf groups the variables names name by the server their values name, in the order of
// each server's first variable. Its key is the host, the port and the user pgx reads from the
// value; a value that does not parse is a server of its own, never read.
func serversOf(names []string, getenv func(string) string) []server {
	var servers []server
	at := map[string]int{}
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			continue
		}
		seen[name] = true
		value := getenv(name)
		if value == "" {
			continue
		}
		// The parse error is never printed: it quotes the value.
		config, err := pgx.ParseConfig(value)
		key := "unparsed\x00" + name
		if err == nil {
			// One round trip for each query, none to prepare it: no query takes an argument.
			config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
			key = "server\x00" + config.Host + "\x00" + strconv.Itoa(int(config.Port)) + "\x00" + config.User
		} else {
			config = nil
		}
		if i, ok := at[key]; ok {
			servers[i].vars = append(servers[i].vars, name)
			continue
		}
		at[key] = len(servers)
		servers = append(servers, server{vars: []string{name}, config: config})
	}
	return servers
}

// oneLinePerInstance joins the servers whose readings give one instance id, two addresses of one
// server, into the first of them, which takes the others' variables.
func oneLinePerInstance(servers []server) []server {
	var joined []server
	at := map[string]int{}
	for _, s := range servers {
		if s.read.unread == "" {
			id := s.read.counters.InstanceID
			if i, ok := at[id]; ok {
				joined[i].vars = append(joined[i].vars, s.vars...)
				continue
			}
			at[id] = len(joined)
		}
		joined = append(joined, s)
	}
	return joined
}

// line is the server's line, without its newline.
func (s server) line() ([]byte, error) {
	if s.read.unread != "" {
		return json.Marshal(unreadLine{Var: s.vars[0], Vars: s.vars, Unread: s.read.unread, ReadS: s.read.seconds})
	}
	return json.Marshal(readLine{Var: s.vars[0], Vars: s.vars, Server: s.read.counters.SystemIdentifier,
		Counters: s.read.counters, ReadS: s.read.seconds})
}

// read reads one server within bound and times the reading, to the microsecond.
func read(config *pgx.ConnConfig, bound time.Duration) reading {
	start := time.Now()
	r := readCounters(config, bound)
	r.seconds = math.Round(time.Since(start).Seconds()*1e6) / 1e6
	return r
}

// readCounters connects to the server config names and reads its counters, or says why it could
// not: timeout whenever bound ran out before the reading ended, whatever step it was at.
func readCounters(config *pgx.ConnConfig, bound time.Duration) reading {
	if config == nil {
		return reading{unread: testdbcost.UnreadConnectFailed}
	}
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	failed := func(reason string) reading {
		if ctx.Err() != nil {
			reason = testdbcost.UnreadTimeout
		}
		return reading{unread: reason}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return failed(testdbcost.UnreadConnectFailed)
	}
	// Close sends the server its goodbye within what is left of the bound, and closes the socket
	// whether or not that is sent.
	defer conn.Close(ctx)
	var c testdbcost.Counters
	var hasCheckpointer, hasNumDone bool
	if err := conn.QueryRow(ctx, testdbcost.ProbeQuery).Scan(&c.ServerVersionNum, &hasCheckpointer, &hasNumDone); err != nil {
		return failed(testdbcost.UnreadConnectFailed)
	}
	var postmasterStart, dataDir string
	if err := conn.QueryRow(ctx, testdbcost.IdentityQuery).Scan(&c.SystemIdentifier, &postmasterStart, &dataDir, &c.ServerVersion); err != nil {
		return failed(testdbcost.UnreadConnectFailed)
	}
	c.InstanceID = testdbcost.InstanceID(c.SystemIdentifier, postmasterStart, dataDir)
	c.Source = testdbcost.SourceBgwriter
	if hasCheckpointer {
		c.Source = testdbcost.SourceCheckpointer
	}
	if err := conn.QueryRow(ctx, testdbcost.CountersQuery(hasCheckpointer, hasNumDone)).Scan(&c.NumTimed, &c.NumRequested,
		&c.NumDone, &c.WriteTime, &c.SyncTime, &c.BuffersWritten, &c.StatsReset, &c.WALInsertLSN); err != nil {
		return failed(testdbcost.UnreadNoCheckpointer)
	}
	return reading{counters: c}
}
