package telemetrytest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/testwait"
)

func serviceReplicas(t testing.TB, options Options) []Server {
	t.Helper()
	if options.NATSURL == "" || options.ReaderBinary == "" || os.Getenv("SVCCTL_PORT") == "" {
		t.Fatal("two ClickHouse replicas need a JetStream service, a reader binary and the service controller")
	}
	http1, http2 := os.Getenv("TELEMETRY_REPLICA_HTTP_1"), os.Getenv("TELEMETRY_REPLICA_HTTP_2")
	if http1 == "" || http2 == "" || options.replicaNative[0] == "" || options.replicaNative[1] == "" {
		t.Fatal("both managed ClickHouse replicas need HTTP and native addresses")
	}
	return []Server{
		{Name: "clickhouse-1", URL: http1, Native: options.replicaNative[0]},
		{Name: "clickhouse-2", URL: http2, Native: options.replicaNative[1]},
	}
}

var onCluster = regexp.MustCompile(`\bON CLUSTER\b`)

var parsed sync.Map

// ddlQueue is the Keeper node of ClickHouse's distributed DDL queue, distributed_ddl.path in
// bazel/clickhouse/config.xml: an ON CLUSTER statement's entry is a child of it, and each host of
// the entry records the statement in the entry's finished node.
const ddlQueue = "/clickhouse/task_queue/ddl"

// route is the way a statement takes through the store's own wait.
type route int

const (
	// sentUnchanged is a statement ClickHouse's parser refuses: it goes to ClickHouse unchanged,
	// with ClickHouse's own wait.
	sentUnchanged route = iota
	// awaitedInDatabase is a statement with no ON CLUSTER: the first replica applies it, and the
	// proxy waits for each other replica's events database.
	awaitedInDatabase
	// awaitedOnHosts is an ON CLUSTER statement: ClickHouse queues it with no wait, and the proxy
	// waits for each host of its entry in the distributed DDL queue.
	awaitedOnHosts
)

// replicatedDDL serves the proxy MigrateSchema sends the statements through when the store has its
// own wait. Before the first statement it checks that each other replica holds an events database
// at the first replica's path in Keeper, so that each one is a replica of the database the
// statements go to.
func (s *Store) replicatedDDL(t testing.TB) *eventstoreaccess.Client {
	t.Helper()
	var initiator Server
	var others []Server
	for _, server := range s.servers {
		if initiator.Name == "" && !s.down[server.Name] {
			initiator = server
			continue
		}
		others = append(others, server)
	}
	if initiator.Name == "" || len(others) == 0 {
		t.Fatalf("apply the migrations on the store's replicas %v: no running server to send them to, or no other replica to wait for", s.Servers())
	}
	ctx := testwait.Context(t)
	schema := eventstoreaccess.NewClient(initiator.URL, Schema)
	setting, err := schema.Query(ctx, "SELECT getSetting('distributed_ddl_task_timeout') FORMAT TSVRaw")
	if err != nil {
		t.Fatalf("read the schema login's distributed_ddl_task_timeout: %v", err)
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(setting))
	if err != nil || seconds <= 0 {
		t.Fatalf("the schema login's distributed_ddl_task_timeout is %q, and a two-replica store waits for the other replica only for a positive number of seconds (%v)", setting, err)
	}
	wait := time.Duration(seconds) * time.Second
	admin := eventstoreaccess.NewClient(initiator.URL, Admin)
	path, err := eventsPath(ctx, admin)
	if err != nil {
		t.Fatalf("read where the events database of %s is in Keeper: %v", initiator.Name, err)
	}
	replicas := make([]*eventstoreaccess.Client, len(others))
	for i, other := range others {
		replicas[i] = eventstoreaccess.NewClient(other.URL, Admin)
		got, err := eventsPath(ctx, replicas[i])
		if err != nil {
			t.Fatalf("read where the events database of %s is in Keeper: %v", other.Name, err)
		}
		if got != path {
			t.Fatalf("the events database of %s is %s in Keeper, and the statements go to the events database of %s, %s", other.Name, got, initiator.Name, path)
		}
	}
	latest, err := admin.Query(ctx, "SELECT max(name) FROM system.zookeeper WHERE path = "+quote(ddlQueue)+" FORMAT TSVRaw")
	if err != nil {
		t.Fatalf("read the last entry of the distributed DDL queue %s: %v", ddlQueue, err)
	}
	queue := &ddlEntries{after: strings.TrimSpace(latest)}
	front, stop, err := ProxyStatements(initiator.URL, func(ctx context.Context, statement string, params url.Values) (string, Settle) {
		switch routeOf(ctx, schema, statement) {
		case awaitedInDatabase:
			params.Set("distributed_ddl_task_timeout", "0")
			return statement, func(ctx context.Context, _ http.Header) error {
				for i, replica := range replicas {
					if err := syncReplica(ctx, replica, wait); err != nil {
						return fmt.Errorf("%s applied the statement, and %s did not confirm it: %w", initiator.Name, others[i].Name, err)
					}
				}
				return nil
			}
		case awaitedOnHosts:
			params.Set("distributed_ddl_task_timeout", "0")
			return statement, func(ctx context.Context, answer http.Header) error {
				if err := queue.await(ctx, admin, answer.Get("X-ClickHouse-Query-Id"), wait); err != nil {
					return fmt.Errorf("%s queued the statement for its cluster, and its hosts did not confirm it: %w", initiator.Name, err)
				}
				return nil
			}
		}
		return statement, nil
	})
	if err != nil {
		t.Fatalf("serve the proxy to %s: %v", initiator.Name, err)
	}
	t.Cleanup(stop)
	return eventstoreaccess.NewClient(front, Schema)
}

// routeOf finds the way statement takes. A statement in which the word CLUSTER does not appear,
// in any case, holds no ON CLUSTER clause, so it is awaited in the database without a parse.
// Otherwise ClickHouse's own parser, through formatQuerySingleLine, decides whether it holds one.
func routeOf(ctx context.Context, schema *eventstoreaccess.Client, statement string) route {
	if strings.HasPrefix(statement, "CREATE OR REPLACE VIEW events.public_session_keys\n") {
		return sentUnchanged
	}
	if !strings.Contains(strings.ToLower(statement), "cluster") {
		return awaitedInDatabase
	}
	if known, ok := parsed.Load(statement); ok {
		return known.(route)
	}
	formatted, err := schema.Query(ctx, "SELECT formatQuerySingleLine("+quote(statement)+") FORMAT TSVRaw")
	if err != nil {
		return sentUnchanged
	}
	way := awaitedInDatabase
	if onCluster.MatchString(formatted) {
		way = awaitedOnHosts
	}
	parsed.Store(statement, way)
	return way
}

// eventsPath reads the path in Keeper of the server's events database, which it reports only when
// the database is attached and Replicated.
func eventsPath(ctx context.Context, admin *eventstoreaccess.Client) (string, error) {
	answer, err := admin.Query(ctx, "SELECT zookeeper_path FROM system.database_replicas WHERE database = 'events' FORMAT TSVRaw")
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(answer, "\n")
	if path == "" || strings.Contains(path, "\n") {
		return "", fmt.Errorf("system.database_replicas holds %q for the database events, which is no one Replicated database", answer)
	}
	return path, nil
}

// syncReplica waits until the replica's events database has applied the last entry of the
// database's log, within wait, the schema login's distributed_ddl_task_timeout, as ClickHouse's own
// wait does. The first replica made that entry for the statement before it answered, and SYSTEM
// SYNC DATABASE REPLICA returns once the replica's log pointer reaches it. A replica that fails an
// entry does not move its pointer past it: a Replicated database records no failed status for the
// entry and tries the entry again. So SYNC does not return, and the statement fails when wait ends.
func syncReplica(ctx context.Context, replica *eventstoreaccess.Client, wait time.Duration) error {
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := replica.Exec(bounded, "SYSTEM SYNC DATABASE REPLICA events"); err != nil {
		return fmt.Errorf("SYSTEM SYNC DATABASE REPLICA events, within %s, the schema login's distributed_ddl_task_timeout: %w", wait, err)
	}
	return nil
}

// ddlEntries follows the distributed DDL queue for one migration's ON CLUSTER statements: after is
// the last entry of the queue the proxy has seen, so a statement's entry is looked for among the
// newer ones only.
type ddlEntries struct {
	mu    sync.Mutex
	after string
}

// hostsRecord is one read of an entry of the distributed DDL queue: the entry and the hosts it
// names, read once, and each host that wrote its finished node, with the status and text in it.
type hostsRecord struct {
	Entry  string   `json:"entry"`
	Hosts  []string `json:"hosts"`
	Done   []string `json:"done"`
	Status []string `json:"status"`
	Text   []string `json:"text"`
}

// await waits until each host named by the queue's entry for the statement with queryID has
// recorded the statement as applied, in the node ClickHouse's own wait reads,
// <queue>/<entry>/finished/<host>, within wait, as ClickHouse's own wait does. The entry is the
// one, newer than the last seen, whose initial_query_id is queryID; ClickHouse makes it before it
// answers, so a statement it answered with no entry fails. A host that wrote a status other than
// 0 failed the statement.
func (entries *ddlEntries) await(ctx context.Context, admin *eventstoreaccess.Client, queryID string, wait time.Duration) error {
	if queryID == "" {
		return errors.New("its answer names no query id, so its entry in the distributed DDL queue is unknown")
	}
	entries.mu.Lock()
	defer entries.mu.Unlock()
	deadline := time.Now().Add(wait)
	bounded, cancel := context.WithDeadline(ctx, deadline.Add(5*time.Second))
	defer cancel()
	finished := `groupArray(name) AS done, groupArray(splitByChar('\n', value)[1]) AS status, groupArray(replaceRegexpAll(value, '[\n\t]+', ' ')) AS text FROM system.zookeeper WHERE path `
	read := `WITH (SELECT tuple(name, CAST(extract(value, '\nhosts: ([^\n]*)\n'), 'Array(String)')) FROM system.zookeeper WHERE path = ` + quote(ddlQueue) + ` AND name > ` + quote(entries.after) +
		` AND extract(value, '\ninitial_query_id: ([^\n]*)') = ` + quote(queryID) + `) AS task SELECT task.1 AS entry, task.2 AS hosts, ` +
		finished + `IN (SELECT concat(` + quote(ddlQueue+"/") + `, task.1, '/finished')) FORMAT JSONEachRow`
	var entry string
	var hosts []string
	for {
		row, err := admin.Query(bounded, read)
		if err != nil {
			return fmt.Errorf("whether its hosts applied the statement is unknown: %w", err)
		}
		var got hostsRecord
		if err := json.Unmarshal([]byte(row), &got); err != nil {
			return fmt.Errorf("whether its hosts applied the statement is unknown: the queue read %q: %w", row, err)
		}
		if entry == "" {
			if got.Entry == "" || len(got.Hosts) == 0 {
				return fmt.Errorf("whether its hosts applied the statement is unknown: no entry of %s newer than %q has the initial_query_id %s and names its hosts", ddlQueue, entries.after, queryID)
			}
			entry, hosts = got.Entry, got.Hosts
			read = `SELECT ` + finished + `= ` + quote(ddlQueue+"/"+entry+"/finished") + ` FORMAT JSONEachRow`
		}
		if len(got.Status) != len(got.Done) || len(got.Text) != len(got.Done) {
			return fmt.Errorf("whether its hosts applied the statement is unknown: %s/%s/finished read %q", ddlQueue, entry, row)
		}
		for i, host := range got.Done {
			if got.Status[i] != "0" {
				code, _ := strconv.Atoi(got.Status[i])
				return fmt.Errorf("%s recorded the statement as failed, with the status %s it wrote in %s/%s/finished/%s: %w", host, got.Status[i], ddlQueue, entry, host, &eventstoreaccess.Error{Status: http.StatusInternalServerError, Code: code, Detail: got.Text[i]})
			}
		}
		var left []string
		for _, host := range hosts {
			if !slices.Contains(got.Done, host) {
				left = append(left, host)
			}
		}
		if len(left) == 0 {
			entries.after = entry
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%v did not record the entry %s/%s as applied within %s, the schema login's distributed_ddl_task_timeout", left, ddlQueue, entry, wait)
		}
		select {
		case <-bounded.Done():
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func serviceReplicaRequest(t testing.TB, name, action, signal string) {
	t.Helper()
	var service string
	switch name {
	case "clickhouse-1":
		service = "@@//bazel/clickhouse:replica_1"
	case "clickhouse-2":
		service = "@@//bazel/clickhouse:replica_2"
	default:
		t.Fatalf("no managed ClickHouse replica named %q", name)
	}
	params := url.Values{"service": {service}}
	if signal != "" {
		params.Set("signal", signal)
	}
	endpoint := "http://127.0.0.1:" + os.Getenv("SVCCTL_PORT") + "/v0/" + action + "?" + params.Encode()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := serviceRequest(ctx, endpoint); err != nil {
		t.Fatalf("service controller %s %s: %v", action, service, err)
	}
}

func awaitServiceReplica(t testing.TB, server Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	err := testwait.Until(t, server.Name+" to answer /ping after restart", func() (error, bool) {
		probe, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		err := serviceRequest(probe, server.URL+"/ping")
		return err, err == nil || ctx.Err() != nil
	})
	if err != nil {
		t.Fatalf("restart %s: %v", server.Name, err)
	}
}

func serviceRequest(ctx context.Context, endpoint string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", resp.Status, body)
	}
	return nil
}
