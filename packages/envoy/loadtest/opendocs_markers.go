package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

type openDocsLookup func(ctx context.Context, host string) ([]string, error)

type openDocsTargets struct {
	urls   []string
	lookup openDocsLookup

	mu      sync.Mutex
	bases   []string
	changed chan struct{}
	dialled map[string]string
}

func newOpenDocsTargets(urls []string) *openDocsTargets {
	return &openDocsTargets{urls: urls, bases: urls, changed: make(chan struct{}), dialled: map[string]string{}}
}

func (t *openDocsTargets) at(place int) (base string, changed <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.bases[place%len(t.bases)], t.changed
}

func (t *openDocsTargets) recordProcess(base, process string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.dialled[process] = base
}

func (t *openDocsTargets) base(process string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dialled[process]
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
	_, err := dr.stored(ctx, dr.docs[0].id)
	return err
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
	Unread         map[string]string    `json:"unread,omitempty"`
	LeftOut        map[string]string    `json:"left_out,omitempty"`
	Sockets        int                  `json:"sockets"`
	Processes      []string             `json:"processes"`
	Serving        []string             `json:"serving"`
}

type openDocsMarkerCopy struct {
	Source      string            `json:"source"`
	Process     string            `json:"process,omitempty"`
	ReadAt      string            `json:"read_at"`
	StateVector map[string]uint64 `json:"state_vector"`
	Markers     []int64           `json:"markers"`
}

func (c openDocsMarkerCopy) live() bool { return strings.HasPrefix(c.Source, "live ") }

type openDocsStoredText struct {
	ID   string `json:"id"`
	Text string `json:"text"`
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
				stored, err := dr.stored(gctx, doc.ID)
				if err == nil {
					texts[d] = openDocsStoredText{ID: doc.ID, Text: openDocsText(stored)}
					return nil
				}
				if !sleepUntil(gctx, time.Now().Add(openDocsMarkersPoll)) {
					return err
				}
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
		if _, again := texts[text.ID]; again {
			return fmt.Errorf("%s: document %s has two rows", path, text.ID)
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
		text, stored := texts[doc.ID]
		if !stored {
			return fmt.Errorf("%s: document %s has no row", path, doc.ID)
		}
		faults = append(faults, openDocsCountFaults(doc, file.Nonce, "the stored text",
			openDocsMarkersIn(text, file.Nonce), func(int64) bool { return true })...)
		faults = append(faults, openDocsCopyFaults(doc, file.Nonce)...)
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

func openDocsMarkersIn(text string, nonce int64) []int64 {
	markers := []int64{}
	for _, m := range markerPattern.FindAllString(text, -1) {
		if n, ok := parseMarker(m, nonce); ok {
			markers = append(markers, n)
		}
	}
	return markers
}

func openDocsCountFaults(doc openDocsMarkersDocument, nonce int64, where string, found []int64, due func(marker int64) bool) []string {
	var faults []string
	fault := func(format string, args ...any) {
		faults = append(faults, "document "+doc.ID+": "+fmt.Sprintf(format, args...))
	}
	count := map[int64]int{}
	for _, n := range found {
		count[n]++
	}
	for _, n := range doc.Acknowledged {
		if count[n] == 0 && due(n) {
			fault("acknowledged edit %s is not in %s", markerTag(nonce, n), where)
		}
	}
	sent := slices.Concat(doc.Acknowledged, doc.Refused, doc.Unanswered)
	for _, n := range slices.Sorted(maps.Keys(count)) {
		if count[n] > 1 {
			fault("edit %s is in %s %d times", markerTag(nonce, n), where, count[n])
		}
		if !slices.Contains(sent, n) {
			fault("%s is in %s and is no edit of this document", markerTag(nonce, n), where)
		}
	}
	return faults
}
