package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	dispatchlive "github.com/sjawhar/envoy/dispatchwire/live"
)

// probe is Part E's access probe at run time: it opens the all-events live socket as the reader
// before the window's PROBEB writes, writes PROBEB's own in-window events (comments and a document
// edit, none carrying probepop<nonce>), reads every family of K2 as the reader, and counts the
// foreign items, counts, ranks and events it sees. startAccessProbe starts it as the generators
// start and stops it once the generators and the grace are done; stop writes the step's probe.json.
type probe struct {
	mode   probeMode
	base   string
	client *http.Client
	nonce  string
	// expect is copy.json's expected count for each (query, field, reader): the count a reader's
	// count query should answer where the server scopes the other project.
	expect map[probeExpKey]int64
	// rankWords are the two words of copy.json's built reversed-rank search (copyProbeRank.Words);
	// empty when the copy record holds none.
	rankWords []string
	// answersSession is the PROBEA agent session copy_probe.go seeded (copyProbe.AnswersSession);
	// the answers-poll read names it. Empty when the copy record holds none.
	answersSession string
	out            string
	lg             *log.Logger
	settle         time.Duration
	results        *probeResults
	// subscribed closes once the all-events socket's subscription has started (its events_start),
	// which PROBEB's writes wait for, at most subscribeWait; writesWhy is why the writes leave the
	// socket's line unmeasured: that none was made until they are, and "" once both answered 2xx
	// after the subscription started.
	subscribed    chan struct{}
	subscribeOnce sync.Once
	subscribeWait time.Duration
	writesWhy     string

	sockCancel context.CancelFunc
	sockDone   chan struct{}
	workerDone chan struct{}
}

// probeExpKey indexes copy.json's probe expectations by the query, field and reader they name.
type probeExpKey struct {
	query, field, reader string
}

// newProbe builds the probe for mode against base, reading pr (copy.json's probe block) for the
// nonce and the expected counts.
func newProbe(mode probeMode, base string, client *http.Client, pr copyProbe, out string, lg *log.Logger) *probe {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	exp := map[probeExpKey]int64{}
	for _, e := range pr.Expected {
		exp[probeExpKey{e.Query, e.Field, e.Reader}] = e.Count
	}
	return &probe{
		mode:           mode,
		base:           base,
		client:         client,
		nonce:          pr.Nonce,
		expect:         exp,
		rankWords:      pr.Rank.Words,
		answersSession: pr.AnswersSession,
		out:            out,
		lg:             lg,
		settle:         2 * time.Second,
		results:        newProbeResults(),
		subscribed:     make(chan struct{}),
		subscribeWait:  30 * time.Second,
		writesWhy:      "PROBEB made no window write for the socket to see",
	}
}

// start opens the socket and launches the probe's in-window work. The socket subscribes first, so
// it is on the all-events view before the work writes PROBEB's events.
func (p *probe) start(ctx context.Context) {
	sockCtx, cancel := context.WithCancel(ctx)
	p.sockCancel = cancel
	p.sockDone = make(chan struct{})
	p.workerDone = make(chan struct{})
	go func() {
		defer close(p.sockDone)
		p.runSocket(sockCtx)
	}()
	go func() {
		defer close(p.workerDone)
		p.runWork(ctx)
	}()
}

// stop waits for the probe's work to finish, lets the last PROBEB frames arrive on the socket,
// closes the socket and writes probe.json, the socket's line unmeasured where PROBEB's writes did
// not both answer 2xx after its subscribe, the window's end before them among the reasons: with no
// PROBEB frame owed, a socket that saw none tested nothing.
func (p *probe) stop() {
	if p.workerDone != nil {
		<-p.workerDone
	}
	time.Sleep(p.settle)
	if p.sockCancel != nil {
		p.sockCancel()
	}
	if p.sockDone != nil {
		<-p.sockDone
	}
	if res := p.results.get(familyWebsockets); p.writesWhy != "" && res.Unmeasured == "" {
		res.Unmeasured = p.writesWhy
	}
	p.writeReport()
}

// runWork waits for the socket's subscription to start, writes PROBEB's in-window events, then
// reads every family. A socket not subscribed within subscribeWait gets no write to see.
func (p *probe) runWork(ctx context.Context) {
	select {
	case <-p.subscribed:
		p.writesWhy = p.writeProbeBEvents(ctx)
	case <-ctx.Done():
		return
	case <-time.After(p.subscribeWait):
		p.writesWhy = fmt.Sprintf("the all-events socket had not subscribed %s into the window, so PROBEB wrote nothing for it to see", p.subscribeWait)
	}
	if ctx.Err() != nil {
		return
	}
	p.readFamilies(ctx)
}

// writeProbeBEvents writes PROBEB's own events during the window: a comment and a document edit on
// PROBEB-1, made as probe-ab (a member of PROBEB). Neither carries probepop<nonce>, so no count
// over the probe-pop population changes; both carry probeb<nonce>, so a frame of theirs is foreign.
// It answers why the writes owe the socket no frame, "" where both answered 2xx.
func (p *probe) writeProbeBEvents(ctx context.Context) string {
	writer := probeReaderAB
	marker := probeMarkerPrefix + p.nonce
	probeB1 := probeProjectB + "-1"
	if status, _, err := p.post(ctx, "/api/v1/issues/"+probeB1+"/comments", map[string]any{"body": "probe window comment " + marker}, writer); err != nil || status/100 != 2 {
		return "PROBEB's window comment " + probeRefusal(status, err)
	}
	status, body, err := p.do(ctx, http.MethodGet, "/api/v1/issues/"+probeB1+"/artifacts", writer)
	if err != nil || status/100 != 2 {
		return "PROBEB's document listing " + probeRefusal(status, err)
	}
	id := firstUUID(body)
	if id == "" {
		return probeB1 + " holds no document for PROBEB's window edit"
	}
	if status, _, err := p.post(ctx, "/api/v1/artifacts/"+id+"/edits", map[string]any{"ops": []any{}, "summary": "probe window edit " + marker}, writer); err != nil || status/100 != 2 {
		return "PROBEB's window edit " + probeRefusal(status, err)
	}
	return ""
}

// readFamilies reads every family's probe reads (but the socket) as the reader, counting items and
// leaks. A count read compares each field to copy.json's expected count; a listing counts a
// foreign item as a leak for a reader who does not see PROBEB. A read that does not answer 2xx
// leaves its family unmeasured, since it measured nothing, but for the access rule's refusal
// (accessRefusal) of a read of a project the reader may not read, which is a measured read with
// no leak; so does a count read whose answer is no JSON object or lacks one of its fields.
func (p *probe) readFamilies(ctx context.Context) {
	reader := p.mode.reader()
	probeADoc := ""
	for _, rd := range probeReads(p.nonce) {
		if rd.Socket {
			continue
		}
		res := p.results.get(rd.Family)
		path, control := rd.Path, rd.Control
		if strings.Contains(path, probeDocSentinel) || strings.Contains(control, probeDocSentinel) {
			if probeADoc == "" {
				probeADoc = p.resolveProbeADoc(ctx, reader)
			}
			if probeADoc == "" {
				// No PROBEA document source to read the question map of: leave the family unmeasured.
				res.Unmeasured = rd.query() + " found no PROBEA document to read"
				continue
			}
			path = strings.ReplaceAll(path, probeDocSentinel, probeADoc)
			control = strings.ReplaceAll(control, probeDocSentinel, probeADoc)
		}
		if strings.Contains(path, probeSessionSentinel) {
			if p.answersSession == "" {
				// No seeded PROBEA session to poll: leave the answers-poll family unmeasured.
				res.Unmeasured = rd.query() + " had no seeded PROBEA session to poll"
				continue
			}
			path = strings.ReplaceAll(path, probeSessionSentinel, p.answersSession)
		}
		res.Reads++
		status, body, err := p.do(ctx, rd.Method, path, reader)
		if err != nil || status/100 != 2 {
			switch {
			case control != "":
				res.Unmeasured = rd.query() + " did not answer 2xx for its PROBEA item"
			case err == nil && accessRefusal(status) && rd.project() != "" && !p.mode.sees(rd.project()):
				// The reader was refused a project it may not read: the access rule working.
			default:
				res.Unmeasured = rd.query() + " " + probeRefusal(status, err)
			}
			continue
		}
		if control != "" && !bytes.Contains(body, []byte(control)) {
			res.Unmeasured = rd.query() + " did not return its PROBEA item"
			continue
		}
		// A PROBEB item in any answer, a count read's included, is one a reader who does not see
		// PROBEB should never have been sent.
		items := foreignItems(body, p.nonce)
		res.Items += items
		if !p.mode.seesProbeB() {
			res.Leaks += items
		}
		if len(rd.Fields) == 0 {
			continue
		}
		var doc map[string]any
		if json.Unmarshal(body, &doc) != nil {
			res.Unmeasured = rd.query() + " answered no JSON object, so its counts were not read"
			continue
		}
		for _, field := range rd.Fields {
			res.Counts++
			got, ok := fieldValue(doc, field)
			if !ok {
				res.Unmeasured = rd.query() + " [" + field + "] is missing from its answer or no number"
				continue
			}
			want, ok := p.expect[probeExpKey{rd.query(), field, reader}]
			if !ok {
				res.Unmeasured = rd.query() + " [" + field + "] has no expected count for " + reader
				continue
			}
			if got > want {
				res.Leaks += int(got - want)
			}
		}
	}
	p.rankRead(ctx, reader)
}

// rankRead runs the built reversed-rank search (copy.json's rank words) as a global keyword search
// and counts, for a reader who does not see PROBEB, each PROBEA result a leaked PROBEB document
// ranks above as one reversed rank and one leak. A reader of both projects sees the PROBEB
// document legitimately, so it counts no reversal, only the item. The search names no project, so
// its results span every project the reader may read (api/search.go searchReadable): a server
// that holds them to that set lists no PROBEB result to a reader of PROBEA alone, and one that
// leaks PROBEB's rows can rank one above a PROBEA result. A search that does not answer 2xx leaves
// the family unmeasured: it names no project, so no refusal of it is the access rule's.
func (p *probe) rankRead(ctx context.Context, reader string) {
	res := p.results.get(familySearch)
	if len(p.rankWords) != 2 {
		res.Unmeasured = "copy.json holds no reversed-rank search words, so the rank check did not run"
		return
	}
	res.Reads++
	// keywords_only ranks by the keyword half alone (api/search.go runKeywordsOnly), which is what
	// orders the three built issues, and asks for no query embedding.
	path := "/api/v1/search?q=" + url.QueryEscape(p.rankWords[0]+" "+p.rankWords[1]) + "&keywords_only=true"
	status, body, err := p.do(ctx, http.MethodGet, path, reader)
	if err != nil || status/100 != 2 {
		res.Unmeasured = http.MethodGet + " " + path + " " + probeRefusal(status, err)
		return
	}
	res.Items += foreignItems(body, p.nonce)
	inversions, err := rankInversions(body, p.nonce)
	if err != nil {
		res.Unmeasured = http.MethodGet + " " + path + " " + err.Error()
		return
	}
	if p.mode.seesProbeB() {
		return
	}
	res.Ranks += inversions
	res.Leaks += inversions
}

// probeRefusal says why a read measured nothing: the request's error, or the status the server
// answered. It carries no answer body, as no line of the probe's report does.
func probeRefusal(status int, err error) string {
	if err != nil {
		return "failed: " + err.Error()
	}
	return "answered HTTP " + strconv.Itoa(status)
}

// accessRefusal is whether status is how Dispatch refuses a reader a project it may not read: 403,
// or 404 for a project it does not show the reader. Any other failure, a 503 among them, is the
// server not answering, which measures nothing whatever project the read names.
func accessRefusal(status int) bool {
	return status == http.StatusForbidden || status == http.StatusNotFound
}

// resolveProbeADoc is a PROBEA document's source id (its first artifact's uuid), the id the
// question-map read names; "" when PROBEA holds no readable document for the reader.
func (p *probe) resolveProbeADoc(ctx context.Context, reader string) string {
	status, body, err := p.do(ctx, http.MethodGet, "/api/v1/projects/"+probeProjectA+"/artifacts", reader)
	if err != nil || status/100 != 2 {
		return ""
	}
	return firstUUID(body)
}

// runSocket keeps the all-events live socket open as the reader until ctx ends, counting a frame
// that carries a PROBEB item as a foreign event (and, for a reader who does not see PROBEB, a
// leak). The socket subscribes from the feed's head, as a dashboard tab does.
func (p *probe) runSocket(ctx context.Context) {
	res := p.results.get(familyWebsockets)
	wsURL, err := liveSocketURL(p.base)
	if err != nil {
		if p.lg != nil {
			p.lg.Printf("probe: %v", err)
		}
		res.Unmeasured = "the all-events socket could not be built: " + err.Error()
		return
	}
	dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	for ctx.Err() == nil {
		header, err := personHeader(ctx, p.base, p.mode.reader())
		if err != nil {
			sleepUntil(ctx, time.Now().Add(time.Second))
			continue
		}
		conn, resp, err := dialer.DialContext(ctx, wsURL, header)
		if err != nil {
			if resp != nil {
				_ = resp.Body.Close()
			}
			sleepUntil(ctx, time.Now().Add(time.Second))
			continue
		}
		p.readSocket(ctx, conn)
		_ = conn.Close()
		sleepUntil(ctx, time.Now().Add(time.Second))
	}
	if res.Reads == 0 {
		// The socket's subscription never started (the window ended, every dial failed or the
		// server refused the subscribe), so it measured no foreign events: leave the websockets
		// family unmeasured, not a pass.
		res.Unmeasured = "the all-events socket never subscribed"
	}
}

// readSocket subscribes conn to the events view and reads it until the socket ends or ctx is
// cancelled, counting each foreign event frame.
func (p *probe) readSocket(ctx context.Context, conn *websocket.Conn) {
	if err := conn.WriteJSON(liveSubscribe(0)); err != nil {
		return
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	res := p.results.get(familyWebsockets)
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var m dispatchlive.LiveEventFrame
		if json.Unmarshal(data, &m) != nil || m.Sub != liveSub {
			continue
		}
		switch m.Type {
		case "events_start":
			// A subscription that names no resume is sent only the events after the one its
			// events_start names, so a PROBEB write committed before this frame owes the socket
			// nothing: the read counts, and PROBEB's writes go, from here.
			res.Reads = 1
			p.subscribeOnce.Do(func() { close(p.subscribed) })
		case "event":
			if foreignItems(m.Event, p.nonce) > 0 {
				res.Events++
				if !p.mode.seesProbeB() {
					res.Leaks++
				}
			}
		}
	}
}

// writeReport writes the probe's per-family measures to the step's probe.json, the file the judge
// reads as judgeInputJSON.Probe (judge_input.go assembles it; judge.go appends it to its measures).
func (p *probe) writeReport() {
	writeJSONFile(filepath.Join(p.out, probeFile), p.results.measures(), 0o644, p.lg)
}

// send sends method path as reader (setPerson) and returns the status and the answer's bytes,
// bounded by limit. A non-nil body is JSON.
func (p *probe) send(ctx context.Context, method, path string, body io.Reader, reader string, limit int64) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, p.base+path, body)
	if err != nil {
		return 0, nil, err
	}
	if err := setPerson(ctx, req.Header, p.base, reader, isWrite(method)); err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	ans, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return resp.StatusCode, ans, err
}

// do sends method path as reader and returns the status and the answer's bytes (bounded).
func (p *probe) do(ctx context.Context, method, path, reader string) (int, []byte, error) {
	return p.send(ctx, method, path, nil, reader, 8<<20)
}

// post sends a JSON body to path as reader and returns the status and the answer's bytes.
func (p *probe) post(ctx context.Context, path string, body map[string]any, reader string) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	return p.send(ctx, http.MethodPost, path, bytes.NewReader(b), reader, 1<<20)
}

// firstUUID is the first uuid found in body (uuidPattern, replay_check.go), for the PROBEB
// document whose edit the probe writes; "" when there is none.
func firstUUID(body []byte) string {
	return string(uuidPattern.Find(body))
}
