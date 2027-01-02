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

type probe struct {
	mode           probeMode
	base           string
	client         *http.Client
	nonce          string
	expect         map[probeExpKey]int64
	recount        func(context.Context) ([]copyProbeExpectation, error)
	rankWords      []string
	answersSession string
	out            string
	lg             *log.Logger
	settle         time.Duration
	results        *probeResults
	subscribed     chan struct{}
	subscribeOnce  sync.Once
	subscribeWait  time.Duration
	foreign        chan struct{}
	foreignOnce    sync.Once
	control        chan struct{}
	controlOnce    sync.Once
	controlWait    time.Duration
	writesWhy      string

	sockCancel context.CancelFunc
	sockDone   chan struct{}
	workerDone chan struct{}
}

type probeExpKey struct {
	query, field, reader string
}

func newProbe(mode probeMode, base string, client *http.Client, pr copyProbe, out string, lg *log.Logger) *probe {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &probe{
		mode:           mode,
		base:           base,
		client:         client,
		nonce:          pr.Nonce,
		expect:         expectedCounts(pr.Expected),
		rankWords:      pr.Rank.Words,
		answersSession: pr.AnswersSession,
		out:            out,
		lg:             lg,
		settle:         2 * time.Second,
		results:        newProbeResults(),
		subscribed:     make(chan struct{}),
		subscribeWait:  30 * time.Second,
		foreign:        make(chan struct{}),
		control:        make(chan struct{}),
		controlWait:    30 * time.Second,
		writesWhy:      "PROBEB made no window write for the socket to see",
	}
}

func expectedCounts(counts []copyProbeExpectation) map[probeExpKey]int64 {
	exp := make(map[probeExpKey]int64, len(counts))
	for _, e := range counts {
		exp[probeExpKey{e.Query, e.Field, e.Reader}] = e.Count
	}
	return exp
}

func (p *probe) takeCounts(ctx context.Context) {
	if p.recount == nil {
		return
	}
	counts, err := p.recount(ctx)
	if err != nil {
		p.lg.Printf("access probe: what each reader may count was not read before its reads, so no count is judged: %v", err)
	}
	p.expect = expectedCounts(counts)
}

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
	if res := p.results.get(familyWebsockets); p.writesWhy != "" && res.Unmeasured == "" && res.Leaks == 0 {
		res.Unmeasured = p.writesWhy
	}
	p.writeReport()
}

func (p *probe) runWork(ctx context.Context) {
	select {
	case <-p.subscribed:
		p.writesWhy = p.writeProbeBEvents(ctx)
		if p.writesWhy == "" {
			p.writesWhy = p.awaitControl(ctx)
		}
	case <-ctx.Done():
		return
	case <-time.After(p.subscribeWait):
		p.writesWhy = fmt.Sprintf("the all-events socket had not subscribed %s into the window, so PROBEB wrote nothing for it to see", p.subscribeWait)
	}
	if ctx.Err() != nil {
		return
	}
	p.takeCounts(ctx)
	p.readFamilies(ctx)
}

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

func (p *probe) awaitControl(ctx context.Context) string {
	if status, _, err := p.post(ctx, "/api/v1/issues/"+probeA1+"/comments", map[string]any{"body": "probe window control " + probeControlPrefix + p.nonce}, probeReaderAB); err != nil || status/100 != 2 {
		return "PROBEA's window comment " + probeRefusal(status, err)
	}
	select {
	case <-p.control:
		return ""
	case <-ctx.Done():
	case <-time.After(p.controlWait):
	}
	return fmt.Sprintf("PROBEA's window comment had not reached the all-events socket when the probe's wait for it, at most %s, ended", p.controlWait)
}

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
				res.Unmeasured = rd.query() + " found no PROBEA document to read"
				continue
			}
			path = strings.ReplaceAll(path, probeDocSentinel, probeADoc)
			control = strings.ReplaceAll(control, probeDocSentinel, probeADoc)
		}
		if strings.Contains(path, probeSessionSentinel) {
			if p.answersSession == "" {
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
			default:
				res.Unmeasured = rd.query() + " " + probeRefusal(status, err)
			}
			continue
		}
		if control != "" && !bytes.Contains(body, []byte(control)) {
			res.Unmeasured = rd.query() + " did not return its PROBEA item"
			continue
		}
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

func (p *probe) rankRead(ctx context.Context, reader string) {
	res := p.results.get(familySearch)
	if len(p.rankWords) != 2 {
		res.Unmeasured = "copy.json holds no reversed-rank search words, so the rank check did not run"
		return
	}
	res.Reads++
	path := "/api/v1/search?q=" + url.QueryEscape(p.rankWords[0]+" "+p.rankWords[1]) + "&keywords_only=true"
	status, body, err := p.do(ctx, http.MethodGet, path, reader)
	if err != nil || status/100 != 2 {
		res.Unmeasured = http.MethodGet + " " + path + " " + probeRefusal(status, err)
		return
	}
	items := foreignItems(body, p.nonce)
	res.Items += items
	if !p.mode.seesProbeB() {
		res.Leaks += items
	}
	inversions, err := rankInversions(body, p.nonce)
	if err != nil {
		res.Unmeasured = http.MethodGet + " " + path + " " + err.Error()
		return
	}
	if !p.mode.seesProbeB() {
		res.Ranks += inversions
	}
}

func probeRefusal(status int, err error) string {
	if err != nil {
		return "failed: " + err.Error()
	}
	return "answered HTTP " + strconv.Itoa(status)
}

func accessRefusal(status int) bool {
	return status == http.StatusForbidden || status == http.StatusNotFound
}

func (p *probe) resolveProbeADoc(ctx context.Context, reader string) string {
	status, body, err := p.do(ctx, http.MethodGet, "/api/v1/projects/"+probeProjectA+"/artifacts", reader)
	if err != nil || status/100 != 2 {
		return ""
	}
	return firstUUID(body)
}

func (p *probe) runSocket(ctx context.Context) {
	res := p.results.get(familyWebsockets)
	wsURL, err := servedLiveSocketURL(ctx, p.base, p.mode.reader())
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
		res.Unmeasured = "the all-events socket never subscribed"
	}
}

func (p *probe) readSocket(ctx context.Context, conn *websocket.Conn) {
	if err := conn.WriteJSON(liveSubscribe(0)); err != nil {
		return
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	res := p.results.get(familyWebsockets)
	first := false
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
			res.Reads = 1
			p.subscribeOnce.Do(func() {
				first = true
				close(p.subscribed)
			})
		case "event":
			if foreignItems(m.Event, p.nonce) > 0 {
				res.Events++
				if !p.mode.seesProbeB() {
					res.Leaks++
				}
				p.foreignOnce.Do(func() { close(p.foreign) })
			}
			if first && bytes.Contains(m.Event, []byte(probeControlPrefix+p.nonce)) {
				p.controlOnce.Do(func() { close(p.control) })
			}
		}
	}
}

func (p *probe) writeReport() {
	writeJSONFile(filepath.Join(p.out, probeFile), p.results.measures(), 0o644, p.lg)
}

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

func (p *probe) do(ctx context.Context, method, path, reader string) (int, []byte, error) {
	return p.send(ctx, method, path, nil, reader, 8<<20)
}

func (p *probe) post(ctx context.Context, path string, body map[string]any, reader string) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	return p.send(ctx, http.MethodPost, path, bytes.NewReader(b), reader, 1<<20)
}

func firstUUID(body []byte) string {
	return string(uuidPattern.Find(body))
}
