package telemetrytest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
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

var literal = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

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

type answer struct {
	status  int
	header  http.Header
	trailer http.Header
	body    []byte
}

func (s *Store) replicatedDDL(t testing.TB) *telemetry.Client {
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
	setting, err := ask(t.Context(), initiator, Schema, "SELECT getSetting('distributed_ddl_task_timeout') FORMAT TSVRaw", nil)
	if err != nil {
		t.Fatalf("read the schema login's distributed_ddl_task_timeout: %v", err)
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(setting))
	if err != nil || seconds <= 0 {
		t.Fatalf("the schema login's distributed_ddl_task_timeout is %q, and a two-replica store waits for the other replica only for a positive number of seconds (%v)", setting, err)
	}
	wait := time.Duration(seconds) * time.Second
	base, err := databaseState(t.Context(), initiator)
	if err != nil {
		t.Fatalf("read where the events database of %s is in Keeper: %v", initiator.Name, err)
	}
	latest, err := ask(t.Context(), initiator, Admin, "SELECT max(name) FROM system.zookeeper WHERE path = '"+ddlQueue+"' FORMAT TSVRaw", nil)
	if err != nil {
		t.Fatalf("read the last entry of the distributed DDL queue %s: %v", ddlQueue, err)
	}
	queue := &ddlEntries{after: strings.TrimSpace(latest)}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		statement, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, fmt.Sprintf("read the statement: %v", err), http.StatusBadGateway)
			return
		}
		way := routeOf(r.Context(), initiator, string(statement))
		params := r.URL.Query()
		if way != sentUnchanged {
			params.Set("distributed_ddl_task_timeout", "0")
		}
		request, err := http.NewRequestWithContext(r.Context(), r.Method, strings.TrimRight(initiator.URL, "/")+r.URL.Path+"?"+params.Encode(), strings.NewReader(string(statement)))
		if err != nil {
			http.Error(w, fmt.Sprintf("send the statement to %s: %v", initiator.Name, err), http.StatusBadGateway)
			return
		}
		copyHeader(request.Header, r.Header)
		got, err := send(request)
		if err != nil {
			http.Error(w, fmt.Sprintf("send the statement to %s: %v", initiator.Name, err), http.StatusBadGateway)
			return
		}
		code, failed := exception(got)
		if failed && got.status == http.StatusOK {
			copyHeader(w.Header(), got.header)
			w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(code))
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write(got.body)
			return
		}
		if !failed && got.status == http.StatusOK {
			switch way {
			case awaitedInDatabase:
				for _, other := range others {
					if err := awaitEntry(r.Context(), other, base.path, wait); err != nil {
						refuse(w, err, fmt.Sprintf("%s applied the statement, and %s did not confirm it: %v", initiator.Name, other.Name, err))
						return
					}
				}
			case awaitedOnHosts:
				if err := queue.await(r.Context(), initiator, got.header.Get("X-ClickHouse-Query-Id"), wait); err != nil {
					refuse(w, err, fmt.Sprintf("%s queued the statement for its cluster, and its hosts did not confirm it: %v", initiator.Name, err))
					return
				}
			}
		}
		copyHeader(w.Header(), got.header)
		w.WriteHeader(got.status)
		_, _ = w.Write(got.body)
	}))
	t.Cleanup(front.Close)
	return telemetry.NewClient(front.URL, Schema)
}

// routeOf finds the way statement takes. A statement in which the word CLUSTER does not appear,
// in any case, holds no ON CLUSTER clause, so it is awaited in the database without a parse.
// Otherwise ClickHouse's own parser, through formatQuerySingleLine, decides whether it holds one.
func routeOf(ctx context.Context, initiator Server, statement string) route {
	if !strings.Contains(strings.ToLower(statement), "cluster") {
		return awaitedInDatabase
	}
	if known, ok := parsed.Load(statement); ok {
		return known.(route)
	}
	formatted, err := ask(ctx, initiator, Schema, "SELECT formatQuerySingleLine('"+literal.Replace(statement)+"') FORMAT TSVRaw", nil)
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

var errNoDatabase = errors.New("it has no events database")

// databaseReplica is what a replica reports of its own events database: the database's path in
// Keeper, the replica's own name in that database (shard|replica), the last entry of the log it
// has applied, and the log's last entry; and, read in the same answer, what the replica wrote for
// that last entry in the node ClickHouse's own wait reads, <database>/log/query-<entry>/finished/
// <shard>|<replica>: whether the node is there, the status in it and its whole text.
type databaseReplica struct {
	path     string
	replica  string
	applied  int
	last     int
	recorded int
	status   string
	text     string
}

// stateQuery reads the replica's events database once, as the scalar state, and the finished
// node of that state's last entry in the same answer.
const stateQuery = `WITH (SELECT tuple(zookeeper_path, concat(shard_name, '|', replica_name), log_ptr, max_log_ptr, is_session_expired, empty(zookeeper_exception)) FROM system.database_replicas WHERE database = 'events') AS state ` +
	`SELECT state.1, state.2, state.3, state.4, state.5, state.6, count(), any(splitByChar('\n', value)[1]), any(replaceRegexpAll(value, '[\n\t]+', ' ')) ` +
	`FROM system.zookeeper WHERE path IN (SELECT concat(state.1, '/log/query-', leftPad(toString(state.4), 10, '0'), '/finished')) AND name = state.2 FORMAT TSV`

// databaseState reads what server reports of its events database. It takes the state only when
// ClickHouse read it from Keeper in this answer: exactly one row, a live session and a Keeper read
// without an error.
func databaseState(ctx context.Context, server Server) (databaseReplica, error) {
	row, err := ask(ctx, server, Admin, stateQuery, nil)
	if err != nil {
		return databaseReplica{}, fmt.Errorf("the state of its events database could not be read: %w", err)
	}
	line := strings.TrimSuffix(row, "\n")
	fields := strings.Split(line, "\t")
	if len(fields) != 9 || strings.Contains(line, "\n") {
		return databaseReplica{}, fmt.Errorf("the state of its events database read %q", row)
	}
	if fields[0] == `\N` {
		return databaseReplica{}, errNoDatabase
	}
	state := databaseReplica{path: fields[0], replica: fields[1], status: fields[7], text: fields[8]}
	var expired, read int
	for i, into := range []*int{&state.applied, &state.last, &expired, &read, &state.recorded} {
		number, err := strconv.Atoi(fields[i+2])
		if err != nil {
			return databaseReplica{}, fmt.Errorf("the state of its events database read %q", row)
		}
		*into = number
	}
	if expired != 0 || read != 1 || state.path == "" {
		return databaseReplica{}, fmt.Errorf("the state of its events database read %q, which is no state ClickHouse read from Keeper in that answer", row)
	}
	return state, nil
}

// awaitEntry waits until server's events database has applied the log's last entry, which is the
// entry the initiator made for the statement, and has recorded that entry as applied, within wait.
// It runs SYSTEM SYNC DATABASE REPLICA events, which returns at once when the replica is level and
// otherwise wakes when its log pointer moves, and then reads the replica's own state. The replica
// holds the database the statement went to only when it reports path, the initiator's database in
// Keeper, as its own.
func awaitEntry(ctx context.Context, server Server, path string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	bounded, cancel := context.WithDeadline(ctx, deadline.Add(5*time.Second))
	defer cancel()
	state := "the state of its events database was not read"
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("%s after %s, the schema login's distributed_ddl_task_timeout", state, wait)
		}
		if _, err := ask(bounded, server, Admin, "SYSTEM SYNC DATABASE REPLICA events", url.Values{"receive_timeout": {strconv.Itoa(int(math.Ceil(remaining.Seconds())))}}); err != nil {
			return fmt.Errorf("SYSTEM SYNC DATABASE REPLICA events, with %s left of the schema login's distributed_ddl_task_timeout (%s): %w", remaining.Round(time.Millisecond), wait, err)
		}
		got, err := databaseState(bounded, server)
		if errors.Is(err, errNoDatabase) {
			return err
		} else if err != nil {
			return fmt.Errorf("whether it applied the statement is unknown: %w", err)
		}
		if got.path != path {
			return fmt.Errorf("its events database is %s in Keeper, and the statement went to the database %s", got.path, path)
		}
		if got.last <= 0 {
			return fmt.Errorf("whether it applied the statement is unknown: the log of the events database %s has no entry", path)
		}
		state = fmt.Sprintf("its events database was at entry %d of %d", got.applied, got.last)
		if got.applied >= got.last {
			if time.Now().After(deadline) {
				return fmt.Errorf("its events database reached entry %d of %d only after %s, the schema login's distributed_ddl_task_timeout", got.applied, got.last, wait)
			}
			return got.confirmed()
		}
		select {
		case <-bounded.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// confirmed reports what the replica wrote for the log's last entry, in the state's own answer. A
// status of 0 is the one a replica writes for a statement it applied.
func (state databaseReplica) confirmed() error {
	node := fmt.Sprintf("%s/log/query-%010d/finished", state.path, state.last)
	switch {
	case state.recorded != 1:
		return fmt.Errorf("it did not record the statement as applied: %s/%s is not in Keeper", node, state.replica)
	case state.status != "0":
		return fmt.Errorf("it recorded the statement as failed, with the status %s it wrote in %s/%s: %s", state.status, node, state.replica, state.text)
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
func (entries *ddlEntries) await(ctx context.Context, server Server, queryID string, wait time.Duration) error {
	if queryID == "" {
		return errors.New("its answer names no query id, so its entry in the distributed DDL queue is unknown")
	}
	entries.mu.Lock()
	defer entries.mu.Unlock()
	deadline := time.Now().Add(wait)
	bounded, cancel := context.WithDeadline(ctx, deadline.Add(5*time.Second))
	defer cancel()
	finished := `groupArray(name) AS done, groupArray(splitByChar('\n', value)[1]) AS status, groupArray(replaceRegexpAll(value, '[\n\t]+', ' ')) AS text FROM system.zookeeper WHERE path `
	read := `WITH (SELECT tuple(name, CAST(extract(value, '\nhosts: ([^\n]*)\n'), 'Array(String)')) FROM system.zookeeper WHERE path = '` + ddlQueue + `' AND name > '` + literal.Replace(entries.after) +
		`' AND extract(value, '\ninitial_query_id: ([^\n]*)') = '` + literal.Replace(queryID) + `') AS task SELECT task.1 AS entry, task.2 AS hosts, ` +
		finished + `IN (SELECT concat('` + ddlQueue + `/', task.1, '/finished')) FORMAT JSONEachRow`
	var entry string
	var hosts []string
	for {
		row, err := ask(bounded, server, Admin, read, nil)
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
			read = `SELECT ` + finished + `= '` + literal.Replace(ddlQueue+"/"+entry+"/finished") + `' FORMAT JSONEachRow`
		}
		if len(got.Status) != len(got.Done) || len(got.Text) != len(got.Done) {
			return fmt.Errorf("whether its hosts applied the statement is unknown: %s/%s/finished read %q", ddlQueue, entry, row)
		}
		for i, host := range got.Done {
			if got.Status[i] != "0" {
				code, _ := strconv.Atoi(got.Status[i])
				return fmt.Errorf("%s recorded the statement as failed, with the status %s it wrote in %s/%s/finished/%s: %w", host, got.Status[i], ddlQueue, entry, host, &telemetry.Error{Status: http.StatusInternalServerError, Code: code, Detail: got.Text[i]})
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

func ask(ctx context.Context, server Server, login telemetry.Login, statement string, params url.Values) (string, error) {
	if params == nil {
		params = url.Values{}
	}
	params.Set("wait_end_of_query", "1")
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(server.URL, "/")+"/?"+params.Encode(), strings.NewReader(statement))
	if err != nil {
		return "", err
	}
	request.Header.Set("X-ClickHouse-User", login.User)
	if login.Password != "" {
		request.Header.Set("X-ClickHouse-Key", login.Password)
	}
	got, err := send(request)
	if err != nil {
		return "", err
	}
	if code, failed := exception(got); failed || got.status != http.StatusOK {
		return "", &telemetry.Error{Status: got.status, Code: code, Detail: strings.TrimSpace(string(got.body))}
	}
	return string(got.body), nil
}

func send(request *http.Request) (answer, error) {
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return answer{}, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return answer{}, fmt.Errorf("read the answer: %w", err)
	}
	return answer{status: response.StatusCode, header: response.Header, trailer: response.Trailer, body: body}, nil
}

// exception reports the code of the ClickHouse exception an answer carries, in its header or,
// for an answer ClickHouse did not buffer, in its trailer.
func exception(got answer) (int, bool) {
	text := got.header.Get("X-ClickHouse-Exception-Code")
	if text == "" {
		text = got.trailer.Get("X-ClickHouse-Exception-Code")
	}
	if text == "" {
		return 0, false
	}
	code, _ := strconv.Atoi(text)
	return code, true
}

func refuse(w http.ResponseWriter, err error, message string) {
	var refused *telemetry.Error
	if errors.As(err, &refused) {
		w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(refused.Code))
	}
	http.Error(w, message, http.StatusInternalServerError)
}

// copyHeader copies every header of a message that is the message's own, which are all but the
// hop-by-hop headers: the ones RFC 9110 names, the ones the message's own Connection header
// names, and the ones that describe this connection's body.
func copyHeader(to, from http.Header) {
	drop := map[string]bool{
		"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true,
		"Proxy-Authorization": true, "Proxy-Connection": true, "Te": true, "Trailer": true,
		"Transfer-Encoding": true, "Upgrade": true, "Content-Length": true, "Accept-Encoding": true,
	}
	for _, value := range from.Values("Connection") {
		for _, named := range strings.Split(value, ",") {
			if named = strings.TrimSpace(named); named != "" {
				drop[http.CanonicalHeaderKey(named)] = true
			}
		}
	}
	for key, values := range from {
		if !drop[http.CanonicalHeaderKey(key)] {
			to[key] = values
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
