package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/reearth/ygo/crdt"
	"golang.org/x/sync/errgroup"
)

type openDocsLookup func(ctx context.Context, host string) ([]string, error)

type openDocsTargets struct {
	urls   []string
	lookup openDocsLookup

	mu        sync.Mutex
	bases     []string
	changed   chan struct{}
	processes map[string]string
}

func newOpenDocsTargets(urls []string) *openDocsTargets {
	return &openDocsTargets{urls: urls, bases: urls, changed: make(chan struct{}), processes: map[string]string{}}
}

func (t *openDocsTargets) at(place int) (base string, changed <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.bases[place%len(t.bases)], t.changed
}

func (t *openDocsTargets) all() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.bases)
}

func (t *openDocsTargets) recordProcess(base, process string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.processes[base] = process
}

func (t *openDocsTargets) process(base string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.processes[base]
}

func (t *openDocsTargets) refresh(ctx context.Context) error {
	var bases []string
	for _, base := range t.urls {
		u, err := url.Parse(base)
		if err != nil {
			return err
		}
		if u.Scheme != "http" {
			bases = append(bases, base)
			continue
		}
		addresses, err := t.lookup(ctx, u.Hostname())
		if err != nil {
			return err
		}
		if len(addresses) == 0 {
			return fmt.Errorf("%s has no address", u.Hostname())
		}
		for _, address := range addresses {
			at := *u
			at.Host = net.JoinHostPort(address, cmp.Or(u.Port(), "80"))
			bases = append(bases, at.String())
		}
	}
	slices.Sort(bases)
	bases = slices.Compact(bases)
	t.mu.Lock()
	defer t.mu.Unlock()
	if !slices.Equal(bases, t.bases) {
		t.bases = bases
		close(t.changed)
		t.changed = make(chan struct{})
	}
	return nil
}

func (dr *openDocsDrive) checkTargets(ctx context.Context) error {
	if err := dr.targets.refresh(ctx); err != nil {
		return fmt.Errorf("look up Dispatch's addresses: %w", err)
	}
	for _, base := range dr.targets.all() {
		if _, err := dr.yjsState(ctx, base, dr.docs[0].id); err != nil {
			return err
		}
	}
	return nil
}

type openDocsMarkers struct {
	nonce int64

	mu   sync.Mutex
	last int64
	docs []openDocsSentMarkers
}

type openDocsSentMarkers struct {
	waiting               map[int64]bool
	acknowledged, refused []int64
	acknowledgedAt        map[int64]string
}

func newOpenDocsMarkers(docs int) *openDocsMarkers {
	m := &openDocsMarkers{nonce: newMarkerNonce(), docs: make([]openDocsSentMarkers, docs)}
	for d := range m.docs {
		m.docs[d].waiting = map[int64]bool{}
		m.docs[d].acknowledgedAt = map[int64]string{}
	}
	return m
}

func (m *openDocsMarkers) next(d int) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.last++
	m.docs[d].waiting[m.last] = true
	return m.last
}

func (m *openDocsMarkers) answer(d int, marker int64, applied bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sent := &m.docs[d]
	delete(sent.waiting, marker)
	if applied {
		sent.acknowledged = append(sent.acknowledged, marker)
		sent.acknowledgedAt[marker] = time.Now().UTC().Format(time.RFC3339Nano)
	} else {
		sent.refused = append(sent.refused, marker)
	}
}

func (m *openDocsMarkers) document(d int, id string) openDocsMarkersDocument {
	m.mu.Lock()
	defer m.mu.Unlock()
	sent := m.docs[d]
	return openDocsMarkersDocument{
		ID: id, Acknowledged: append([]int64{}, sent.acknowledged...), Refused: append([]int64{}, sent.refused...),
		AcknowledgedAt: maps.Clone(sent.acknowledgedAt),
		Unanswered:     slices.AppendSeq([]int64{}, maps.Keys(sent.waiting)),
	}
}

type openDocsMarkersFile struct {
	Nonce     int64                     `json:"nonce"`
	Documents []openDocsMarkersDocument `json:"documents"`
	Handover  *openDocsHandover         `json:"handover,omitempty"`
}

type openDocsMarkersDocument struct {
	ID             string               `json:"id"`
	Acknowledged   []int64              `json:"acknowledged"`
	AcknowledgedAt map[int64]string     `json:"acknowledged_at,omitempty"`
	Refused        []int64              `json:"refused"`
	Unanswered     []int64              `json:"unanswered"`
	Copies         []openDocsMarkerCopy `json:"copies"`
	Sockets        int                  `json:"sockets"`
	Processes      []string             `json:"processes"`
	Serving        []string             `json:"serving"`
}

type openDocsMarkerCopy struct {
	Source      string            `json:"source"`
	Process     string            `json:"process,omitempty"`
	StateVector map[string]uint64 `json:"state_vector"`
}

type openDocsStoredText struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type openDocsYjsState struct {
	Live   []byte `json:"live"`
	Stored []byte `json:"stored"`
}

func (dr *openDocsDrive) yjsState(ctx context.Context, base, id string) (openDocsYjsState, error) {
	var state openDocsYjsState
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/artifacts/"+url.PathEscape(id)+"/_test/yjs-state", nil)
	if err != nil {
		return state, err
	}
	req.Header.Set("Authorization", "Bearer "+dr.api.token)
	resp, err := dr.api.client.Do(req)
	if err != nil {
		return state, fmt.Errorf("read document %s's state: %w", id, err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return state, fmt.Errorf("read document %s's state: %w", id, err)
	}
	if resp.StatusCode != http.StatusOK {
		return state, fmt.Errorf("read document %s's state at %s, which needs DISPATCH_TEST_HOOKS=1: status %d: %s", id, base, resp.StatusCode, trunc(body))
	}
	if err := json.Unmarshal(body, &state); err != nil {
		return state, fmt.Errorf("decode document %s's state: %w", id, err)
	}
	return state, nil
}

func (dr *openDocsDrive) collectMarkers(ctx context.Context, sockets []*openDocsDriveSocket) (openDocsMarkersFile, error) {
	deadline := time.Now().Add(openDocsMarkersDeadline)
	openDocsAwaitAnswers(ctx, deadline, func() bool {
		return slices.ContainsFunc(sockets, (*openDocsDriveSocket).awaitsAnswers)
	})
	file := openDocsMarkersFile{Nonce: dr.markers.nonce, Documents: make([]openDocsMarkersDocument, len(dr.docs))}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(openDocsSeedWorkers)
	for d, doc := range dr.docs {
		g.Go(func() error {
			for {
				document := openDocsMarkersDocument{ID: doc.id, Sockets: doc.sockets, Serving: openDocsServing(d, sockets)}
				var err error
				document.Copies, err = dr.copies(gctx, d, sockets)
				if err != nil || len(document.Copies) < 2 || len(openDocsDiffering(document.Copies)) > 0 || len(openDocsLiveFaults(document)) > 0 {
					if time.Now().Before(deadline) && sleepUntil(gctx, time.Now().Add(openDocsMarkersPoll)) {
						continue
					}
				}
				file.Documents[d] = document
				return err
			}
		})
	}
	if err := errors.Join(g.Wait(), ctx.Err()); err != nil {
		return file, fmt.Errorf("the run ended before its markers were counted: %w", err)
	}
	return file, nil
}

func openDocsServing(d int, sockets []*openDocsDriveSocket) []string {
	serving := []string{}
	for _, s := range sockets {
		if c := s.current.Load(); s.doc == d && c != nil && c.synced.Load() {
			serving = append(serving, c.process)
		}
	}
	slices.Sort(serving)
	return slices.Compact(serving)
}

func openDocsLiveFaults(doc openDocsMarkersDocument) []string {
	if doc.Sockets < 2 {
		return nil
	}
	if len(doc.Serving) == 0 {
		return []string{"document " + doc.ID + ": no process serves its sockets"}
	}
	var faults []string
	for _, process := range doc.Serving {
		if !slices.ContainsFunc(doc.Copies, func(c openDocsMarkerCopy) bool {
			return strings.HasPrefix(c.Source, "live ") && c.Process == process
		}) {
			faults = append(faults, fmt.Sprintf("document %s: process %s has no live copy", doc.ID, process))
		}
	}
	return faults
}

func (dr *openDocsDrive) finishMarkers(ctx context.Context, file openDocsMarkersFile) error {
	ctx, cancel := context.WithTimeout(ctx, openDocsMarkersDeadline)
	defer cancel()
	texts := make([]openDocsStoredText, len(file.Documents))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(openDocsSeedWorkers)
	for d := range file.Documents {
		g.Go(func() error {
			doc := &file.Documents[d]
			final := dr.markers.document(d, doc.ID)
			doc.Acknowledged, doc.Refused, doc.Unanswered = final.Acknowledged, final.Refused, final.Unanswered
			doc.AcknowledgedAt = final.AcknowledgedAt
			for {
				state, err := dr.yjsState(gctx, dr.api.base, doc.ID)
				if err != nil {
					if sleepUntil(gctx, time.Now().Add(openDocsMarkersPoll)) {
						continue
					}
					return err
				}
				stored, err := openDocsDecodeState(state.Stored)
				if err != nil {
					return fmt.Errorf("decode document %s's stored state: %w", doc.ID, err)
				}
				texts[d] = openDocsStoredText{ID: doc.ID, Text: stored.GetXmlFragment(proofFragment).ToXML()}
				return nil
			}
		})
	}
	if err := g.Wait(); err != nil {
		return fmt.Errorf("the run ended before its markers were counted: %w", err)
	}
	if err := openDocsWriteJSON(filepath.Join(dr.out, openDocsMarkersName), file); err != nil {
		return err
	}
	var stored strings.Builder
	lines := json.NewEncoder(&stored)
	lines.SetEscapeHTML(false)
	for _, text := range texts {
		if err := lines.Encode(text); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(dr.out, openDocsStoredTextName), []byte(stored.String()), 0o644); err != nil {
		return err
	}
	return openDocsCheckMarkers(dr.out, dr.stdout)
}

func openDocsAwaitAnswers(ctx context.Context, until time.Time, awaited func() bool) {
	for awaited() && time.Now().Before(until) {
		if !sleepUntil(ctx, time.Now().Add(openDocsHoldPoll)) {
			return
		}
	}
}

func (dr *openDocsDrive) copies(ctx context.Context, d int, sockets []*openDocsDriveSocket) ([]openDocsMarkerCopy, error) {
	id := dr.docs[d].id
	var stored []byte
	var live []openDocsMarkerCopy
	for _, base := range dr.targets.all() {
		state, err := dr.yjsState(ctx, base, id)
		if err != nil {
			return nil, err
		}
		stored = state.Stored
		if state.Live != nil {
			doc, err := openDocsDecodeState(state.Live)
			if err != nil {
				return nil, fmt.Errorf("decode document %s's live state at %s: %w", id, base, err)
			}
			live = append(live, openDocsMarkerCopy{Source: "live " + base, Process: dr.targets.process(base), StateVector: openDocsStateVector(doc)})
		}
	}
	doc, err := openDocsDecodeState(stored)
	if err != nil {
		return nil, fmt.Errorf("decode document %s's stored state: %w", id, err)
	}
	copies := append([]openDocsMarkerCopy{{Source: "stored", StateVector: openDocsStateVector(doc)}}, live...)
	for _, s := range sockets {
		if c := s.current.Load(); s.doc == d && c != nil && c.synced.Load() && !c.refused.Load() && !c.awaitsAnswer() {
			copies = append(copies, openDocsMarkerCopy{Source: "socket " + s.login, Process: c.process, StateVector: openDocsStateVector(c.ydoc)})
		}
	}
	return copies, nil
}

func openDocsDecodeState(update []byte) (*crdt.Doc, error) {
	doc := crdt.New()
	if update == nil {
		return doc, nil
	}
	return doc, crdt.ApplyUpdateV1(doc, update, nil)
}

func openDocsStateVector(doc *crdt.Doc) map[string]uint64 {
	vector := map[string]uint64{}
	for client, clock := range doc.StateVector() {
		if clock > 0 {
			vector[strconv.FormatUint(uint64(client), 10)] = clock
		}
	}
	return vector
}

func openDocsDiffering(copies []openDocsMarkerCopy) []string {
	var sources []string
	for _, c := range copies {
		if !maps.Equal(c.StateVector, copies[0].StateVector) {
			sources = append(sources, c.Source)
		}
	}
	return sources
}

func openDocsCheckMarkers(dir string, stdout io.Writer) error {
	var file openDocsMarkersFile
	if err := readJSONFile(filepath.Join(dir, openDocsMarkersName), &file); err != nil {
		return err
	}
	path := filepath.Join(dir, openDocsStoredTextName)
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	texts := map[string]string{}
	for line := range strings.Lines(string(b)) {
		var text openDocsStoredText
		if err := json.Unmarshal([]byte(line), &text); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		texts[text.ID] = text.Text
	}
	faults := openDocsHandoverFaults(file)
	if file.Handover == nil {
		fmt.Fprintln(stdout, "open-docs: handover not judged")
	}
	acknowledged, refused, unanswered := 0, 0, 0
	for _, doc := range file.Documents {
		acknowledged += len(doc.Acknowledged)
		refused += len(doc.Refused)
		unanswered += len(doc.Unanswered)
		fault := func(format string, args ...any) {
			faults = append(faults, "document "+doc.ID+": "+fmt.Sprintf(format, args...))
		}
		stored := map[int64]int{}
		for _, m := range markerPattern.FindAllString(texts[doc.ID], -1) {
			if n, ok := parseMarker(m, file.Nonce); ok {
				stored[n]++
			}
		}
		for _, n := range doc.Acknowledged {
			if stored[n] == 0 {
				fault("acknowledged edit %s is not stored", markerTag(file.Nonce, n))
			}
		}
		sent := slices.Concat(doc.Acknowledged, doc.Refused, doc.Unanswered)
		for _, n := range slices.Sorted(maps.Keys(stored)) {
			if stored[n] > 1 {
				fault("edit %s is stored %d times", markerTag(file.Nonce, n), stored[n])
			}
			if !slices.Contains(sent, n) {
				fault("%s is stored and is no edit of this document", markerTag(file.Nonce, n))
			}
		}
		faults = append(faults, openDocsLiveFaults(doc)...)
		if len(doc.Copies) < 2 {
			fault("%d copies, so nothing to compare", len(doc.Copies))
		} else if sources := openDocsDiffering(doc.Copies); len(sources) > 0 {
			fault("the state vectors of %s differ from that of %s", strings.Join(sources, ", "), doc.Copies[0].Source)
		}
	}
	if acknowledged == 0 {
		faults = append(faults, "no edit was acknowledged")
	}
	fmt.Fprintf(stdout, "open-docs: markers: %d documents, %d edits acknowledged, %d refused, %d unanswered, %d faults\n",
		len(file.Documents), acknowledged, refused, unanswered, len(faults))
	if len(faults) == 0 {
		return nil
	}
	if more := len(faults) - openDocsMarkerFaultsNamed; more > 0 {
		faults = append(faults[:openDocsMarkerFaultsNamed], fmt.Sprintf("and %d more", more))
	}
	return fmt.Errorf("markers: %s", strings.Join(faults, "; "))
}
