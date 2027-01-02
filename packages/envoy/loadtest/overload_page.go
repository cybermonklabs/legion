package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	pageSubNow     = "now"
	pageSubResumed = "resumed"
	pageSubLegion  = "legion"
	pageReader     = "viewer-hold"
	pageWriter     = "writer-hold"
	pageAskers     = 64
	pageFrameWait  = 30 * time.Second
)

// heldPage is a live page whose server cannot use the connections that requests use. It notes when
// each subscription got each of the page's own events.
type heldPage struct {
	conn    *websocket.Conn
	markers []string

	mu     sync.Mutex
	got    map[string]time.Time
	ids    map[string]int64
	ended  []string
	closed time.Time
	why    string
	moved  chan struct{}
}

func (p *heldPage) subscribe(sub string, since int64) error {
	frame := liveSubscribe(since)
	frame["sub"] = sub
	return p.ask(frame)
}

func (p *heldPage) ask(frame map[string]any) error {
	_ = p.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return p.conn.WriteJSON(frame)
}

func (p *heldPage) read() {
	for {
		_, data, err := p.conn.ReadMessage()
		at := time.Now()
		p.mu.Lock()
		if err != nil {
			p.closed, p.why = at, err.Error()
			close(p.moved)
			p.moved = make(chan struct{})
			p.mu.Unlock()
			return
		}
		p.take(data, at)
		close(p.moved)
		p.moved = make(chan struct{})
		p.mu.Unlock()
	}
}

func (p *heldPage) take(data []byte, at time.Time) {
	var m struct {
		Type    string `json:"type"`
		Sub     string `json:"sub"`
		ID      string `json:"id"`
		Reason  string `json:"reason"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	note := func(key string) {
		if _, seen := p.got[key]; !seen {
			p.got[key] = at
		}
	}
	switch m.Type {
	case "events_start":
		note(m.Sub + " started")
	case "snapshot":
		note(m.Sub + " shown")
	case "ended", "error":
		p.ended = append(p.ended, strings.TrimSpace(m.Type+" "+m.Sub+" "+m.Reason+" "+m.Code+" "+m.Message))
	case "event":
		for _, marker := range p.markers {
			if bytes.Contains(data, []byte(marker)) {
				note(m.Sub + " " + marker)
				p.ids[marker] = parseLiveID(m.ID)
			}
		}
	}
}

func (p *heldPage) when(key string) (time.Time, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	at, ok := p.got[key]
	return at, ok
}

func (p *heldPage) wait(ctx context.Context, key string) error {
	ctx, cancel := context.WithTimeout(ctx, pageFrameWait)
	defer cancel()
	for {
		p.mu.Lock()
		_, ok := p.got[key]
		moved, closed, why, ended := p.moved, p.closed, p.why, slices.Clone(p.ended)
		p.mu.Unlock()
		switch {
		case ok:
			return nil
		case !closed.IsZero():
			return fmt.Errorf("the page's socket closed: %s", why)
		}
		select {
		case <-moved:
		case <-ctx.Done():
			return fmt.Errorf("the page got no %q in time; its subscriptions said %q", key, ended)
		}
	}
}

// pageReading is what one hold showed. The times of the page's events count from the moment at which
// it asked for the old one and the other server began to store the new one.
type pageReading struct {
	From, Thaw       time.Time
	Asked, Written   time.Time
	Resumed, New     time.Time
	Legion           time.Time
	Closed           time.Time
	Why              string
	Ended            []string
	Late             time.Duration
	Requests         int
	Answers          map[string]int
	AnsweredFromPool []string
	// Document is the document whose socket was open beside the page, and is empty where none was.
	Document       string
	DocumentClosed time.Time
	DocumentWhy    string
	// Another is what a second page got that opened its socket in the hold.
	Another string
}

func (r pageReading) lines() []overloadLine {
	span := r.Thaw.Sub(r.From).Round(time.Second)
	var answers []string
	for _, k := range sortedKeys(r.Answers) {
		answers = append(answers, fmt.Sprintf("%s %d", k, r.Answers[k]))
	}
	held := overloadLine{Line: "held", Step: "the pools that requests use", Pass: r.Requests > 0 && len(r.AnsweredFromPool) == 0, Named: r.AnsweredFromPool,
		Says: fmt.Sprintf("the person sent %d requests in %s, and %d were answered from the database: %s", r.Requests, span, len(r.AnsweredFromPool), strings.Join(answers, ", "))}
	reached := func(step string, from, at time.Time) overloadLine {
		l := overloadLine{Line: "live", Step: step, Pass: !at.IsZero() && at.Before(r.Thaw)}
		switch {
		case l.Pass:
			l.Says = fmt.Sprintf("it reached the page after %s, while the pools were held", at.Sub(from).Round(time.Millisecond))
		case at.IsZero():
			l.Says = fmt.Sprintf("it did not reach the page, also not in the %s after the hold", r.Late)
		default:
			l.Says = fmt.Sprintf("it reached the page %s after the hold ended", at.Sub(r.Thaw).Round(time.Millisecond))
		}
		return l
	}
	stayed := func(step string, closed time.Time, why string) overloadLine {
		l := overloadLine{Line: "live", Step: step, Pass: closed.IsZero() || closed.After(r.Thaw), Says: fmt.Sprintf("it stayed open for the %s of the hold", span)}
		if !l.Pass {
			l.Says = fmt.Sprintf("it closed %s into the hold: %s", closed.Sub(r.From).Round(time.Millisecond), why)
		} else if !closed.IsZero() {
			l.Says += fmt.Sprintf(", and closed %s later: %s", closed.Sub(r.Thaw).Round(time.Millisecond), why)
		}
		return l
	}
	open := stayed("the socket", r.Closed, r.Why)
	open.Named = r.Ended
	if len(r.Ended) > 0 {
		open.Says += "; its subscriptions said " + strings.Join(r.Ended, "; ")
	}
	lines := []overloadLine{held, reached("the earlier event, resumed", r.Asked, r.Resumed), reached("the new event", r.Written, r.New),
		reached("the Legion view, asked for in the hold", r.Asked, r.Legion), open}
	if r.Document != "" {
		lines = append(lines, stayed("a document's socket", r.DocumentClosed, r.DocumentWhy))
	}
	return lines
}

type pageHold struct {
	page, write, control, token, issue, document, out string
	pools                                             []string
	// span is the length of the hold. The page asks for its events after askAfter, and one that is
	// missing at the end has late to come.
	span, askAfter, late time.Duration
}

func (h pageHold) run(ctx context.Context) (pageReading, error) {
	r := pageReading{Answers: map[string]int{}, Late: h.late}
	nonce := formatNonce(time.Now().UnixNano() % 1e9)
	first, second, third := "held-"+nonce+"-first", "held-"+nonce+"-second", "held-"+nonce+"-third"
	writer := newAPI(h.write, h.token, 4)
	comment := func(marker string) error {
		res := writer.call(ctx, http.MethodPost, "/api/v1/issues/"+h.issue+"/comments", who{person: pageWriter}, map[string]any{"body": marker + " a comment for a page whose pools are held"})
		if res.err != nil || res.status/100 != 2 {
			return fmt.Errorf("the comment %s got HTTP %d %s: %w", marker, res.status, res.code, cmp.Or(res.err, errors.New(string(res.body[:min(len(res.body), 300)]))))
		}
		return nil
	}
	url, err := liveSocketURL(h.page)
	if err != nil {
		return r, err
	}
	header, err := personHeader(ctx, h.page, pageReader)
	if err != nil {
		return r, err
	}
	dialer := &websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, resp, err := dialer.DialContext(ctx, url, header)
	if err != nil {
		if resp != nil {
			return r, fmt.Errorf("open the live page: %s: %w", resp.Status, err)
		}
		return r, fmt.Errorf("open the live page: %w", err)
	}
	p := &heldPage{conn: conn, markers: []string{first, second, third}, got: map[string]time.Time{}, ids: map[string]int64{}, moved: make(chan struct{})}
	var reading sync.WaitGroup
	reading.Go(p.read)
	defer reading.Wait()
	defer conn.Close()
	if err := p.subscribe(pageSubNow, 0); err != nil {
		return r, err
	}
	if err := p.wait(ctx, pageSubNow+" started"); err != nil {
		return r, err
	}
	for _, marker := range []string{first, second} {
		if err := comment(marker); err != nil {
			return r, err
		}
		if err := p.wait(ctx, pageSubNow+" "+marker); err != nil {
			return r, err
		}
	}

	document, err := h.openDocument(ctx)
	if err != nil {
		return r, err
	}
	if document != nil {
		r.Document = h.document
		defer document.close()
	}

	hold := heldPools(h.control, h.pools, h.span)
	if err := hold.begin(ctx); err != nil {
		return r, err
	}
	r.From = time.Now()
	until := r.From.Add(h.span)
	asking, stop := context.WithDeadline(ctx, until)
	defer stop()
	var mu sync.Mutex
	var askers sync.WaitGroup
	reader := newAPI(h.page, h.token, pageAskers)
	paths := []string{"/api/v1/issues/" + h.issue, "/api/v1/issues/" + h.issue + "/comments", "/auth/whoami"}
	for i := range pageAskers {
		askers.Go(func() {
			for n := i; asking.Err() == nil; n++ {
				path := paths[n%len(paths)]
				res := reader.call(ctx, http.MethodGet, path, who{person: pageReader}, nil)
				name := fmt.Sprintf("HTTP %d", res.status)
				if res.code != "" {
					name += " " + res.code
				}
				if res.err != nil {
					name = "no answer"
				}
				during := time.Now().Before(until)
				if !during {
					name += " after the hold"
				}
				mu.Lock()
				r.Requests++
				r.Answers[name]++
				if during && res.err == nil && res.status/100 == 2 && path != "/auth/whoami" {
					r.AnsweredFromPool = append(r.AnsweredFromPool, path)
				}
				mu.Unlock()
				if res.err == nil {
					sleepUntil(asking, time.Now().Add(100*time.Millisecond))
				}
			}
		})
	}
	sleepUntil(ctx, r.From.Add(h.askAfter))
	r.Asked = time.Now()
	p.mu.Lock()
	since := p.ids[first]
	p.mu.Unlock()
	asked := errors.Join(p.subscribe(pageSubResumed, since),
		p.ask(map[string]any{"type": "subscribe", "sub": pageSubLegion, "view": map[string]string{"kind": "legion_issue", "issue": h.issue}}))
	another := make(chan string, 1)
	go func() {
		began := time.Now()
		second, resp, err := dialer.DialContext(ctx, url, header)
		took := time.Since(began).Round(time.Millisecond)
		switch {
		case err == nil:
			_ = second.Close()
			another <- fmt.Sprintf("an open socket after %s", took)
		case resp != nil:
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
			another <- fmt.Sprintf("%s after %s: %s", resp.Status, took, strings.TrimSpace(string(body)))
		default:
			another <- fmt.Sprintf("no answer after %s: %v", took, err)
		}
	}()
	r.Written = time.Now()
	written := comment(third)
	sleepUntil(ctx, until)
	r.Thaw = time.Now()
	thawed := hold.end(context.WithoutCancel(ctx))
	r.Another = <-another
	askers.Wait()
	resumed, fresh, legion := pageSubResumed+" "+second, pageSubNow+" "+third, pageSubLegion+" shown"
	late, done := context.WithDeadline(ctx, r.Thaw.Add(h.late))
	defer done()
	_ = errors.Join(p.wait(late, resumed), p.wait(late, fresh), p.wait(late, legion))
	if document != nil {
		r.DocumentClosed, r.DocumentWhy = document.closed()
	}
	p.mu.Lock()
	r.Closed, r.Why, r.Ended = p.closed, p.why, slices.Clone(p.ended)
	p.mu.Unlock()
	r.Resumed, _ = p.when(resumed)
	r.New, _ = p.when(fresh)
	r.Legion, _ = p.when(legion)
	if r.Closed.IsZero() {
		written = errors.Join(written, asked)
	}
	return r, errors.Join(written, thawed)
}

// heldDocument is a document's open socket beside the page.
type heldDocument struct {
	conn  *editorConn
	stats *editorStats
	at    time.Time
	noted chan struct{}
}

func (h pageHold) openDocument(ctx context.Context) (*heldDocument, error) {
	if h.document == "" {
		return nil, nil
	}
	stats := newEditorStats()
	url := "ws" + strings.TrimPrefix(h.page, "http") + "/ws/doc/" + h.document + "?" + schemapage.Query()
	conn, err := dialEditor(ctx, url, pageReader, strconv.Itoa(pmdoc.SchemaVersion()), &editorDoc{key: h.issue, artifactID: h.document, editors: 1}, stats)
	if err != nil {
		return nil, fmt.Errorf("open the socket of document %s: %w", h.document, err)
	}
	d := &heldDocument{conn: conn, stats: stats, noted: make(chan struct{})}
	go func() {
		<-conn.ended
		d.at = time.Now()
		close(d.noted)
	}()
	for until := time.Now().Add(pageFrameWait); !conn.synced.Load(); sleepUntil(ctx, time.Now().Add(20*time.Millisecond)) {
		if at, why := d.closed(); !at.IsZero() || !time.Now().Before(until) || ctx.Err() != nil {
			d.close()
			return nil, fmt.Errorf("document %s was not loaded in time: %s", h.document, cmp.Or(why, "its socket is open"))
		}
	}
	return d, nil
}

func (d *heldDocument) closed() (at time.Time, why string) {
	select {
	case <-d.noted:
	default:
		return time.Time{}, ""
	}
	d.stats.mu.Lock()
	defer d.stats.mu.Unlock()
	return d.at, strings.Join(sortedKeys(d.stats.closes), ", ")
}

func (d *heldDocument) close() { d.conn.close() }

func runOverloadPage(args []string) error {
	fs := newCommandFlagSet("overload-page", "-page-url <url> -write-url <url> -proxy-control <url> -issue <key> -token-file <file> -out <dir>",
		"Opens a live page and holds the connection pools that requests use on its server for -hold. Meanwhile the page's person sends requests, the page resumes from an earlier event,\n"+
			"and another server stores a new event. Both events and the issue's Legion view have to reach the page during the hold. Its socket, and the one of -document, have to stay open.\nExit 0: each line holds. Exit 3: a line fails. Exit 4: the pools were not held.")
	h := pageHold{askAfter: 2 * time.Second, late: 15 * time.Second}
	fs.StringVar(&h.page, "page-url", "", "the server of the live page, whose database traffic passes the proxy of -proxy-control (required)")
	fs.StringVar(&h.write, "write-url", "", "another server on the same database, which that proxy does not reach (required)")
	fs.StringVar(&h.control, "proxy-control", "", "the control address of the page server's loadgen proxy (required)")
	fs.StringVar(&h.issue, "issue", "", "the issue that gets the comments (required)")
	fs.StringVar(&h.document, "document", "", "a document of that issue, whose socket is open beside the page")
	fs.StringVar(&h.out, "out", "", "directory for the verdict (required)")
	tokenFile := fs.String("token-file", "", "file with the servers' API token (required)")
	pools := fs.String("pools", poolShared+",dispatch-horizon", "the pools to hold, by the application_name of their connections, "+poolShared+" for those without one")
	fs.DurationVar(&h.span, "hold", 20*time.Second, "how long the pools are held")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	h.pools = splitList(*pools)
	if slices.Contains([]string{h.page, h.write, h.control, h.issue, h.out, *tokenFile}, "") || len(h.pools) == 0 || h.span <= h.askAfter || fs.NArg() > 0 {
		return errors.New("-page-url, -write-url, -proxy-control, -issue, -token-file and -out are required, and -hold is above " + h.askAfter.String())
	}
	raw, err := os.ReadFile(*tokenFile)
	if err != nil {
		return err
	}
	h.token = strings.TrimSpace(string(raw))
	r, err := h.run(context.Background())
	if err != nil {
		return err
	}
	v := struct {
		Run   string         `json:"run"`
		Pass  bool           `json:"pass"`
		Void  []string       `json:"void"`
		Lines []overloadLine `json:"lines"`
	}{Run: filepath.Base(filepath.Clean(h.out)), Pass: true, Lines: r.lines()}
	text := "# " + v.Run + ": "
	for _, l := range v.Lines {
		if l.Line == "held" && !l.Pass {
			v.Void = append(v.Void, "the pools were not held: "+l.Says)
		}
		v.Pass = v.Pass && l.Pass
	}
	text += map[bool]string{true: "PASS", false: "FAIL"}[v.Pass] + "\n\n| Line | Step | Holds | What it read |\n| --- | --- | --- | --- |\n"
	for _, l := range v.Lines {
		text += fmt.Sprintf("| (%s) | %s | %s | %s |\n", l.Line, l.Step, map[bool]string{true: "yes", false: "no"}[l.Pass], strings.ReplaceAll(l.Says, "|", `\|`))
	}
	text += fmt.Sprintf("\nHeld on the page's server: %s. A second page that opened its socket in the hold got %s.\n", strings.Join(h.pools, ", "), r.Another)
	answer, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	for name, content := range map[string][]byte{overloadAnswerFilePart + ".json": append(answer, '\n'), overloadAnswerFilePart + ".md": []byte(text)} {
		if err := os.WriteFile(filepath.Join(h.out, name), content, 0o644); err != nil {
			return err
		}
	}
	fmt.Print(text)
	switch {
	case len(v.Void) > 0:
		return exitStatusError{4, fmt.Errorf("%s is void", v.Run)}
	case !v.Pass:
		return exitStatusError{3, fmt.Errorf("%s fails", v.Run)}
	}
	return nil
}
