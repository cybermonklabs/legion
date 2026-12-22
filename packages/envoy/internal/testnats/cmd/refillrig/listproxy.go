package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/bus"
)

// consumerListSubject is the subject a client asks the stream's consumer list on, a page at a time
// ({"offset":N}): the one subject the list proxy reads.
const consumerListSubject = "$JS.API.CONSUMER.LIST." + bus.Stream

// injectedLabel marks every proxy log entry whose answer the proxy changed: what the listener read
// there is input the rig wrote, shaped as the server shapes it, and no cluster was down.
const injectedLabel = "controlled protocol input, not a real cluster outage"

// listRules is the rules file the proxy reads again at each list request, so the script sets the
// rules for a listener run by moving a new file into place before it starts that listener. A page
// asked at an offset in RefuseOffsets is answered with the error page nats-server sends while its
// cluster has no meta leader. Otherwise each answered record named in Missing is taken out of the
// page and its name added to the page's missing names, and each named in Standin is replaced by
// the record nats-server writes for a consumer all of whose peers are offline, its name added to
// the missing names too. Target and ExpectedOffsets are what listjudge holds the case to; the
// proxy reads neither.
type listRules struct {
	Case            string   `json:"case"`
	Missing         []string `json:"missing,omitempty"`
	Standin         []string `json:"standin,omitempty"`
	RefuseOffsets   []int    `json:"refuse_offsets,omitempty"`
	Target          string   `json:"target,omitempty"`
	ExpectedOffsets []int    `json:"expected_offsets,omitempty"`
	// missing and standin are Missing and Standin as sets, filled where the proxy reads the rules
	// (readRules), so each record's name is looked up in them rather than searched for.
	missing, standin map[string]bool
}

// listEntry is one line of the proxy's log: one list request, the rules' case in force when it was
// sent, what the proxy did to its answer (rewritten: none, missing, standin or refused; standin
// where the page got a stand-in, whose name is among the missing names too), the server's own
// answer and the answer the client was handed, and the server answer's total. Unanswered marks a
// request whose connection closed before its answer came; Note says why a page was passed on as
// it was (a rules file that could not be read, an answer that could not be decoded).
type listEntry struct {
	Time       string `json:"time"`
	Conn       int64  `json:"conn"`
	Reply      string `json:"reply"`
	Offset     int    `json:"offset"`
	Case       string `json:"case"`
	Rewritten  string `json:"rewritten"`
	Label      string `json:"label,omitempty"`
	Total      int    `json:"total"`
	Server     string `json:"server_answer"`
	Delivered  string `json:"delivered_answer"`
	Unanswered bool   `json:"unanswered,omitempty"`
	Note       string `json:"note,omitempty"`
}

// What the proxy did to a list request's answer, as its log names it (listEntry's rewritten).
const (
	rewroteNone    = "none"
	rewroteMissing = "missing"
	rewroteStandin = "standin"
	rewroteRefused = "refused"
)

// listPage mirrors nats-server v2.15.1's JSApiConsumerListResponse (server/jetstream_api.go:905-911,
// its embedded ApiResponse and ApiPaged flattened in their order), with each record kept as the
// bytes the server wrote, so a page the proxy changes is written in the server's field order with
// every record it did not touch exactly as the server wrote it.
type listPage struct {
	Type      string               `json:"type"`
	Error     *natsserver.ApiError `json:"error,omitempty"`
	Total     int                  `json:"total"`
	Offset    int                  `json:"offset"`
	Limit     int                  `json:"limit"`
	Consumers []json.RawMessage    `json:"consumers"`
	Missing   []string             `json:"missing,omitempty"`
	Offline   map[string]string    `json:"offline,omitempty"`
}

// listProxy relays NATS connections to one server and rewrites the answers to the stream's
// consumer list requests by its rules (listRules), logging each such request (listEntry).
type listProxy struct {
	target    string
	rulesPath string
	// standinCluster is the cluster of the captured stand-in record, which every stand-in the
	// proxy writes carries.
	standinCluster *natsserver.ClusterInfo
	logMu          sync.Mutex
	log            *os.File
	conns          atomic.Int64
}

// pendingList is a list request the proxy passed to the server and whose answer it waits for, with
// the rules read when the request was sent.
type pendingList struct {
	at     time.Time
	offset int
	rules  listRules
	note   string
}

// proxyLink is one client connection and its server connection: the list requests the client sent
// on it whose answers have not come yet, by reply subject.
type proxyLink struct {
	number  int64
	mu      sync.Mutex
	pending map[string]pendingList
}

// runListProxy relays NATS connections from -listen to the server at -target until it is signalled,
// as a TCP relay that reads the NATS text protocol a message at a time (as
// internal/testnats.UnansweredRelay does). Every byte either side sends is passed on unchanged but
// the answers to the stream's consumer list requests ($JS.API.CONSUMER.LIST.<stream>), which it
// rewrites by the rules file it reads again at each such request (listRules). It prints
// `listproxy listening on <host:port>` once it listens. A client reaches the server only through
// it where the server announces no other address: a single nats-server sends no connect_urls.
//
// The stand-in record it writes is built as nats-server v2.15.1 builds one for a consumer all of
// whose peers are offline (server/jetstream_cluster.go:12091-12100), with the cluster of the
// unnamed record in the captured page -standin holds
// (internal/bus/testdata/consumer-list/all-offline.json). It refuses to start when a stand-in built
// that way does not carry exactly the captured record's fields.
func runListProxy(args []string) error {
	flags := flag.NewFlagSet("listproxy", flag.ContinueOnError)
	listen := flags.String("listen", "", "address to listen on, host:port (port 0 for a free one)")
	target := flags.String("target", "", "the NATS server's URL, nats://host:port")
	rulesPath := flags.String("rules", "", "rules file, read again at each consumer list request")
	standin := flags.String("standin", "", "captured consumer list fixture whose answer holds an unnamed stand-in record")
	logPath := flags.String("log", "", "file to append one JSON line per consumer list request to")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *listen == "" || *target == "" || *rulesPath == "" || *standin == "" || *logPath == "" {
		return errors.New("-listen, -target, -rules, -standin and -log are all required")
	}
	server, err := url.Parse(*target)
	if err != nil || server.Host == "" {
		return fmt.Errorf("-target %q: want nats://host:port", *target)
	}
	cluster, err := capturedStandinCluster(*standin)
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(*logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	proxy := &listProxy{target: server.Host, rulesPath: *rulesPath, standinCluster: cluster, log: logFile}
	fmt.Printf("listproxy listening on %s\n", listener.Addr())
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()
	for {
		client, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go proxy.join(client)
	}
}

// capturedStandinCluster reads the captured page's unnamed record and returns its cluster, once a
// stand-in built from that record as the server builds one (standinRecord) marshals with exactly
// the record's JSON keys.
func capturedStandinCluster(path string) (*natsserver.ClusterInfo, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fixture struct {
		Answer string `json:"answer"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var page listPage
	if err := json.Unmarshal([]byte(fixture.Answer), &page); err != nil {
		return nil, fmt.Errorf("%s: its answer: %w", path, err)
	}
	for _, raw := range page.Consumers {
		var captured natsserver.ConsumerInfo
		if err := json.Unmarshal(raw, &captured); err != nil {
			return nil, fmt.Errorf("%s: a record of its answer: %w", path, err)
		}
		if captured.Name != "" {
			continue
		}
		built, err := json.Marshal(standinRecord(&captured, captured.Cluster))
		if err != nil {
			return nil, err
		}
		want, err := jsonKeys(raw)
		if err != nil {
			return nil, err
		}
		got, err := jsonKeys(built)
		if err != nil {
			return nil, err
		}
		if !slices.Equal(want, got) {
			return nil, fmt.Errorf("%s: a stand-in built as nats-server builds one carries the keys %v, the captured stand-in %v", path, got, want)
		}
		return captured.Cluster, nil
	}
	return nil, fmt.Errorf("%s: its answer holds no record with an empty name", path)
}

// standinRecord is the record nats-server v2.15.1 puts in a list page for a consumer all of whose
// peers are offline (server/jetstream_cluster.go:12091-12100): the consumer's config and created
// time, the cluster, and the time, with no name and no stream name.
func standinRecord(answered *natsserver.ConsumerInfo, cluster *natsserver.ClusterInfo) *natsserver.ConsumerInfo {
	return &natsserver.ConsumerInfo{
		Config:    answered.Config,
		Created:   answered.Created,
		Cluster:   cluster,
		TimeStamp: time.Now().UTC(),
	}
}

// jsonKeys returns the sorted keys of the JSON object data.
func jsonKeys(data []byte) ([]string, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(object)), nil
}

// join relays one client connection to a connection of its own to the server.
func (p *listProxy) join(client net.Conn) {
	server, err := net.Dial("tcp", p.target)
	if err != nil {
		_ = client.Close()
		return
	}
	link := &proxyLink{number: p.conns.Add(1), pending: map[string]pendingList{}}
	go p.toServer(link, server, client)
	go p.toClient(link, client, server)
}

// toServer relays what the client sends to the server, a protocol message at a time, every byte
// as it came. A client sends only CONNECT, SUB, UNSUB, PING, PONG and publishes: every line that
// is not a publish is passed on as it is, and a publish with the payload its line counts. A
// publish on the consumer list subject with a reply subject is recorded (pendingList) before it is
// passed on, so its answer cannot reach toClient first.
func (p *listProxy) toServer(link *proxyLink, server, client net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		// `PUB <subject> [reply] <bytes>` and `HPUB <subject> [reply] <header bytes> <bytes>` are
		// each followed by that many bytes and a CRLF. A line with fewer than three fields is
		// neither, whatever its first word says.
		isPub := len(fields) >= 3 && strings.EqualFold(fields[0], "PUB")
		isHPub := len(fields) >= 4 && strings.EqualFold(fields[0], "HPUB")
		if !isPub && !isHPub {
			if _, err := io.WriteString(server, line); err != nil {
				return
			}
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil || size < 0 {
			return
		}
		payload := make([]byte, size+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return
		}
		hasReply := (isPub && len(fields) == 4) || (isHPub && len(fields) == 5)
		if fields[1] == consumerListSubject && hasReply {
			body := payload[:size]
			if isHPub {
				header, err := strconv.Atoi(fields[len(fields)-2])
				if err != nil || header < 0 || header > size {
					return
				}
				body = payload[header:size]
			}
			p.remember(link, fields[2], body)
		}
		if _, err := io.WriteString(server, line); err != nil {
			return
		}
		if _, err := server.Write(payload); err != nil {
			return
		}
	}
}

// remember records a list request sent with reply subject reply and body body, with the rules
// read now.
func (p *listProxy) remember(link *proxyLink, reply string, body []byte) {
	request := pendingList{at: time.Now()}
	var asked struct {
		Offset int `json:"offset"`
	}
	if len(body) > 0 {
		if err := json.Unmarshal(body, &asked); err != nil {
			request.note = "the request body could not be read: " + err.Error()
		}
	}
	request.offset = asked.Offset
	rules, err := p.readRules()
	if err != nil {
		request.note = joinNote(request.note, "the rules could not be read: "+err.Error())
	}
	request.rules = rules
	link.mu.Lock()
	link.pending[reply] = request
	link.mu.Unlock()
}

func (p *listProxy) readRules() (listRules, error) {
	var rules listRules
	data, err := os.ReadFile(p.rulesPath)
	if err != nil {
		return listRules{}, err
	}
	if err := json.Unmarshal(data, &rules); err != nil {
		return listRules{}, err
	}
	rules.missing, rules.standin = nameSet(rules.Missing), nameSet(rules.Standin)
	return rules, nil
}

// nameSet is names as a set.
func nameSet(names []string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// joinNote is note with more added, after a "; " when note already says something.
func joinNote(note, more string) string {
	if note == "" {
		return more
	}
	return note + "; " + more
}

// toClient relays what the server sends to the client, a protocol message at a time. A message the
// server delivers, `MSG <subject> <sid> [reply] <bytes>` or
// `HMSG <subject> <sid> [reply] <header bytes> <bytes>`, is passed on with the payload its line
// counts, so no payload is read as a protocol line; every other line is passed on as it is. A
// message on the reply subject of a list request this link recorded is the answer to it: it is
// passed on as the rules make it (answer), with its sizes counting the payload passed on, the
// header unchanged.
func (p *listProxy) toClient(link *proxyLink, client, server net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
		p.unanswered(link)
	}()
	reader := bufio.NewReader(server)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		isMsg := len(fields) >= 4 && strings.EqualFold(fields[0], "MSG")
		isHMsg := len(fields) >= 5 && strings.EqualFold(fields[0], "HMSG")
		if !isMsg && !isHMsg {
			if _, err := io.WriteString(client, line); err != nil {
				return
			}
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil || size < 0 {
			return
		}
		payload := make([]byte, size+2)
		if _, err := io.ReadFull(reader, payload); err != nil {
			return
		}
		link.mu.Lock()
		request, asked := link.pending[fields[1]]
		delete(link.pending, fields[1])
		link.mu.Unlock()
		if asked {
			header := 0
			if isHMsg {
				header, err = strconv.Atoi(fields[len(fields)-2])
				if err != nil || header < 0 || header > size {
					return
				}
			}
			if delivered, changed := p.answer(link, fields[1], request, payload[header:size]); changed {
				fields[len(fields)-1] = strconv.Itoa(header + len(delivered))
				out := make([]byte, 0, len(line)+header+len(delivered)+8)
				out = append(out, strings.Join(fields, " ")...)
				out = append(out, "\r\n"...)
				out = append(out, payload[:header]...)
				out = append(out, delivered...)
				out = append(out, "\r\n"...)
				if _, err := client.Write(out); err != nil {
					return
				}
				continue
			}
		}
		if _, err := io.WriteString(client, line); err != nil {
			return
		}
		if _, err := client.Write(payload); err != nil {
			return
		}
	}
}

// answer applies request's rules to the server's answer and logs the request, and returns the
// answer the client is to be handed and whether it differs from the server's.
func (p *listProxy) answer(link *proxyLink, reply string, request pendingList, server []byte) ([]byte, bool) {
	entry := listEntry{
		Time:      request.at.UTC().Format(time.RFC3339Nano),
		Conn:      link.number,
		Reply:     reply,
		Offset:    request.offset,
		Case:      request.rules.Case,
		Rewritten: rewroteNone,
		Server:    string(server),
		Note:      request.note,
	}
	delivered, rewritten, total, err := p.rewrite(request, server)
	entry.Total = total
	if err != nil {
		entry.Note = joinNote(entry.Note, err.Error())
	}
	if rewritten != rewroteNone {
		entry.Rewritten = rewritten
		entry.Label = injectedLabel
	} else {
		delivered = server
	}
	entry.Delivered = string(delivered)
	p.write(entry)
	return delivered, rewritten != rewroteNone
}

// rewrite applies request's rules to the server's answer: it returns the answer to deliver, what
// was done to it (rewroteNone for nothing) and the server answer's total. A page asked at a
// refused offset is the error page nats-server v2.15.1 answers while its cluster has no meta
// leader (jsConsumerListRequest's isLeaderless branch, server/jetstream_api.go:5459-5463). A page
// the rules name no record of is left as the server wrote it.
func (p *listProxy) rewrite(request pendingList, server []byte) ([]byte, string, int, error) {
	var page listPage
	if err := json.Unmarshal(server, &page); err != nil {
		return nil, rewroteNone, 0, fmt.Errorf("the server's answer could not be read: %w", err)
	}
	if request.note != "" {
		// A request whose body or rules could not be read is answered as the server answered it.
		return nil, rewroteNone, page.Total, nil
	}
	if slices.Contains(request.rules.RefuseOffsets, request.offset) {
		refused, err := json.Marshal(natsserver.JSApiConsumerListResponse{
			ApiResponse: natsserver.ApiResponse{Type: natsserver.JSApiConsumerListResponseType, Error: natsserver.NewJSClusterNotAvailError()},
			Consumers:   []*natsserver.ConsumerInfo{},
		})
		if err != nil {
			return nil, rewroteNone, page.Total, err
		}
		return refused, rewroteRefused, page.Total, nil
	}
	if len(request.rules.Missing) == 0 && len(request.rules.Standin) == 0 {
		return nil, rewroteNone, page.Total, nil
	}
	// The clustered server sorts a page's records by name (server/jetstream_cluster.go:12139-12142),
	// so a stand-in, whose name is empty, comes first; the records keep that order here.
	type record struct {
		name string
		raw  json.RawMessage
	}
	kept := make([]record, 0, len(page.Consumers))
	removed, standins := 0, 0
	for _, raw := range page.Consumers {
		var named struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &named); err != nil {
			return nil, rewroteNone, page.Total, fmt.Errorf("a record of the server's answer could not be read: %w", err)
		}
		switch {
		case named.Name != "" && request.rules.missing[named.Name]:
			page.Missing = append(page.Missing, named.Name)
			removed++
		case named.Name != "" && request.rules.standin[named.Name]:
			var answered natsserver.ConsumerInfo
			if err := json.Unmarshal(raw, &answered); err != nil {
				return nil, rewroteNone, page.Total, fmt.Errorf("the record of %s could not be read: %w", named.Name, err)
			}
			standin, err := json.Marshal(standinRecord(&answered, p.standinCluster))
			if err != nil {
				return nil, rewroteNone, page.Total, err
			}
			kept = append(kept, record{raw: standin})
			page.Missing = append(page.Missing, named.Name)
			standins++
		default:
			kept = append(kept, record{name: named.Name, raw: raw})
		}
	}
	if removed == 0 && standins == 0 {
		return nil, rewroteNone, page.Total, nil
	}
	slices.SortStableFunc(kept, func(a, b record) int { return strings.Compare(a.name, b.name) })
	page.Consumers = make([]json.RawMessage, 0, len(kept))
	for _, r := range kept {
		page.Consumers = append(page.Consumers, r.raw)
	}
	rewritten, err := json.Marshal(page)
	if err != nil {
		return nil, rewroteNone, page.Total, err
	}
	if standins > 0 {
		return rewritten, rewroteStandin, page.Total, nil
	}
	return rewritten, rewroteMissing, page.Total, nil
}

// unanswered logs each list request of link whose answer never came, once its connection closed.
func (p *listProxy) unanswered(link *proxyLink) {
	link.mu.Lock()
	pending := link.pending
	link.pending = map[string]pendingList{}
	link.mu.Unlock()
	for reply, request := range pending {
		p.write(listEntry{
			Time:       request.at.UTC().Format(time.RFC3339Nano),
			Conn:       link.number,
			Reply:      reply,
			Offset:     request.offset,
			Case:       request.rules.Case,
			Rewritten:  rewroteNone,
			Unanswered: true,
			Note:       request.note,
		})
	}
}

// write appends entry to the log as one line. A line that cannot be written is reported on
// stderr: the relay goes on, and the judge reads the log as it is.
func (p *listProxy) write(entry listEntry) {
	line, err := json.Marshal(entry)
	if err == nil {
		p.logMu.Lock()
		_, err = p.log.Write(append(line, '\n'))
		p.logMu.Unlock()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "listproxy: log the request at offset %d: %v\n", entry.Offset, err)
	}
}
