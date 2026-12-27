package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/webhooksig"
)

const (
	manifestName   = "manifest.json"
	deliveriesName = "deliveries.jsonl"

	corpusDeliveries = 10_000

	testSecret = "webhook-corpus-test-secret"

	hookID         = "1000001"
	hookTargetType = "integration"
	hookTargetID   = "1000002"
	userAgent      = "GitHub-Hookshot/webhook-corpus"

	slackTimeBase = 1796601600

	padSentinel = "WEBHOOK-CORPUS-PAD-HERE"
)

var largeBodies = []int64{2 << 20, 25 << 20}

const (
	ciLanePhaseName = "ci-lane"
	ciLaneMinutes   = 61
	ciLaneChunk     = 128 << 10
	ciLaneBytes     = int64(59_469_265) * 10 * ciLaneMinutes / 60
	ciLaneBody      = 2 << 20
)

var padFields = map[string]string{
	"check_run":                   "check_run.output.text",
	"check_suite":                 "check_suite.head_commit.message",
	"workflow_run":                "workflow_run.head_commit.message",
	"workflow_job":                "workflow_job.name",
	"pull_request":                "pull_request.body",
	"pull_request_review":         "review.body",
	"pull_request_review_comment": "comment.body",
	"issue_comment":               "comment.body",
	"issues":                      "issue.body",
	"push":                        "repository.description",
	"merge_group":                 "merge_group.head_commit.message",
	"message":                     "event_context",
	"mention":                     "event_context",
}

var padWords = []string{
	"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel", "india", "juliett",
	"kilo", "lima", "mike", "november", "oscar", "papa", "quebec", "romeo", "sierra", "tango",
	"uniform", "victor", "whiskey", "xray", "yankee", "zulu",
}

type manifest struct {
	Generator     string            `json:"generator"`
	OctokitCommit string            `json:"octokit_commit"`
	Mix           manifestMix       `json:"mix"`
	Seed          uint64            `json:"seed"`
	TestSecret    string            `json:"test_secret"`
	Deliveries    int               `json:"deliveries"`
	LargeBodies   []largeBody       `json:"large_bodies"`
	CILanePhase   manifestPhase     `json:"ci_lane_phase"`
	Payloads      []manifestPayload `json:"payloads"`
	Files         []manifestFile    `json:"files"`
}

type manifestMix struct {
	File        string `json:"file"`
	SHA256      string `json:"sha256"`
	Provisional bool   `json:"provisional"`
	Reading     string `json:"reading"`
}

type manifestPayload struct {
	Route      string       `json:"route"`
	Event      string       `json:"event"`
	Action     string       `json:"action"`
	Deliveries int          `json:"deliveries"`
	File       string       `json:"file"`
	SHA256     string       `json:"sha256"`
	Derived    *derivedInfo `json:"derived,omitempty"`
}

type derivedInfo struct {
	From          string   `json:"from"`
	FromSHA256    string   `json:"from_sha256"`
	Schema        string   `json:"schema"`
	FieldsAdded   []string `json:"fields_added"`
	FieldsChanged []string `json:"fields_changed"`
	FieldsRemoved []string `json:"fields_removed"`
}

type largeBody struct {
	Delivery int    `json:"delivery"`
	Event    string `json:"event"`
	Bytes    int64  `json:"bytes"`
	Phase    string `json:"phase"`
	Template bool   `json:"template,omitempty"`
}

type manifestPhase struct {
	Minutes      int    `json:"minutes"`
	BodyBytes    int64  `json:"body_bytes"`
	ChunkBytes   int64  `json:"chunk_bytes"`
	Source       string `json:"source"`
	SourceSHA256 string `json:"source_sha256"`
	PaddingField string `json:"padding_field"`
}

type manifestFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type deliveryLine struct {
	Delivery int               `json:"delivery"`
	Route    string            `json:"route"`
	Event    string            `json:"event"`
	Action   string            `json:"action"`
	Large    bool              `json:"large,omitempty"`
	Phase    string            `json:"phase,omitempty"`
	Template bool              `json:"template,omitempty"`
	Body     string            `json:"body"`
	Bytes    int64             `json:"bytes"`
	Headers  map[string]string `json:"headers"`
}

type generateConfig struct {
	mixPath, out, payloads, slack, schemas string
	seed                                   uint64
}

type refusal struct{ problems []string }

func (r *refusal) Error() string { return strings.Join(r.problems, "\n") }

type payload struct {
	key            pairKey
	file, sha256   string
	derived        *derivedInfo
	derivedBody    []byte
	natural        []byte
	prefix, suffix []byte
}

func (p *payload) body(target int64, rng *rand.Rand, scratch *[]byte) ([]byte, bool) {
	if target <= int64(len(p.natural)) {
		return p.natural, false
	}
	b := (*scratch)[:0]
	if int64(cap(b)) < target {
		b = make([]byte, 0, target)
	}
	b = append(b, p.prefix...)
	b = appendPad(b, int(target)-len(p.prefix)-len(p.suffix), rng)
	b = append(b, p.suffix...)
	*scratch = b
	return b, true
}

func appendPad(b []byte, n int, rng *rand.Rand) []byte {
	end := len(b) + n
	for len(b) < end {
		b = append(b, ' ')
		word := padWords[rng.IntN(len(padWords))]
		b = append(b, word[:min(len(word), end-len(b))]...)
	}
	return b
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func loadPayload(cfg generateConfig, schemas *schemaSet, key pairKey) (*payload, []string, error) {
	var p *payload
	var doc any
	display := ""
	switch key.Route {
	case "github":
		p = &payload{key: key}
		name := recordedName(key.Event, key.Action)
		b, err := os.ReadFile(filepath.Join(cfg.payloads, name))
		switch {
		case err == nil:
			if doc, err = decodeJSON(b); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			if err := checkRecordedAction(name, key, doc); err != nil {
				return nil, nil, err
			}
			p.file, p.sha256, display = name, sha256Hex(b), name
		case errors.Is(err, fs.ErrNotExist):
			d, ok := findDerivationOf(key.Event, key.Action)
			if !ok {
				return nil, nil, fmt.Errorf("%s: no recorded payload %s in %s, and no derivation of it", key, name, cfg.payloads)
			}
			body, err := derivePayload(d, cfg.payloads, schemas)
			if err != nil {
				return nil, nil, err
			}
			from, err := os.ReadFile(filepath.Join(cfg.payloads, d.From))
			if err != nil {
				return nil, nil, err
			}
			if doc, err = decodeJSON(body); err != nil {
				return nil, nil, err
			}
			p.derivedBody = body
			p.file, p.sha256 = "payloads/derived/"+name, sha256Hex(body)
			p.derived = &derivedInfo{
				From:          d.From,
				FromSHA256:    sha256Hex(from),
				Schema:        schemaPath(key.Event, key.Action),
				FieldsAdded:   fieldPaths(d.Add),
				FieldsChanged: append([]string{"action"}, fieldPaths(d.Set)...),
				FieldsRemoved: append([]string{}, d.Remove...),
			}
			display = fmt.Sprintf("the derived payload %s (from %s)", name, d.From)
		default:
			return nil, nil, err
		}
	case "slack":
		var err error
		p, doc, err = loadSlackPayload(cfg.slack, key)
		if err != nil {
			return nil, nil, err
		}
		display = p.file
	default:
		return nil, nil, fmt.Errorf("%s: no route %s", key, key.Route)
	}
	findings := scan(display, doc)

	padPath, ok := padFields[key.Event]
	if !ok {
		return nil, nil, fmt.Errorf("%s: the generator has no text field of %s to pad", display, key.Event)
	}
	text, ok := lookup(doc, padPath)
	if _, isString := text.(string); !ok || (text != nil && !isString) {
		return nil, nil, fmt.Errorf("%s: %s is no text field (%v)", display, padPath, text)
	}
	p.natural = p.derivedBody
	if p.natural == nil {
		p.natural = compact(doc)
	}
	orig, _ := text.(string)
	if err := setField(doc, padPath, orig+padSentinel); err != nil {
		return nil, nil, err
	}
	marked := compact(doc)
	if bytes.Count(marked, []byte(padSentinel)) != 1 {
		return nil, nil, fmt.Errorf("%s: it holds the padding's mark %s", display, padSentinel)
	}
	i := bytes.Index(marked, []byte(padSentinel))
	p.prefix, p.suffix = marked[:i], marked[i+len(padSentinel):]
	return p, findings, nil
}

func checkRecordedAction(name string, key pairKey, doc any) error {
	got, hasAction := lookup(doc, "action")
	if key.Action == "none" {
		if hasAction {
			return fmt.Errorf("%s: %s requires no action field", name, key)
		}
		return nil
	}
	if got != key.Action {
		return fmt.Errorf("%s: its action is %v, not %s", name, got, key.Action)
	}
	return nil
}

func writeCorpus(cfg generateConfig) (string, error) {
	mixBytes, err := os.ReadFile(cfg.mixPath)
	if err != nil {
		return "", err
	}
	mix, err := parseMix(mixBytes)
	if err != nil {
		return "", err
	}
	schemas, err := loadSchemas(cfg.schemas)
	if err != nil {
		return "", err
	}

	var problems []string
	loaded := map[pairKey]*payload{}
	load := func(key pairKey) {
		if _, ok := loaded[key]; ok {
			return
		}
		p, findings, err := loadPayload(cfg, schemas, key)
		if err != nil {
			problems = append(problems, err.Error())
		}
		problems = append(problems, findings...)
		loaded[key] = p
	}
	for _, p := range mix.Pairs {
		load(pairKey{p.Route, p.Event, p.Action})
	}
	load(pairKey{"github", "check_run", "completed"})
	if len(problems) > 0 {
		return "", &refusal{problems}
	}

	if dir, err := os.Open(cfg.out); err == nil {
		entries, readErr := dir.Readdirnames(1)
		dir.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return "", readErr
		}
		if len(entries) > 0 {
			return "", fmt.Errorf("%s holds files already: a corpus is written into a new or empty directory", cfg.out)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(cfg.out, "bodies"), 0o755); err != nil {
		return "", err
	}

	rng := rand.New(rand.NewPCG(cfg.seed, 0x7765626b))
	counts := mix.allocate(corpusDeliveries)
	var order []*payload
	for i, p := range mix.Pairs {
		for range counts[i] {
			order = append(order, loaded[pairKey{p.Route, p.Event, p.Action}])
		}
	}
	rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })

	targets := make([]int64, len(order))
	for _, route := range mix.Routes {
		var at []int
		for j, p := range order {
			if p.key.Route == route.Route {
				at = append(at, j)
			}
		}
		slices.SortStableFunc(at, func(a, b int) int { return len(order[a].natural) - len(order[b].natural) })
		for k, j := range at {
			targets[j] = int64(route.quantile(targetQuantile(k, len(at))))
		}
	}

	totalDeliveries := len(order) + len(largeBodies) + int((ciLaneBytes+ciLaneBody-1)/ciLaneBody)
	workers := max(1, runtime.GOMAXPROCS(0))
	jobs := make(chan deliveryJob, workers)
	freeBufs := make(chan []byte, workers*2)
	results := make([]deliveryResult, totalDeliveries)
	var failed atomic.Bool
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if !failed.Load() {
					res := runDelivery(cfg.out, job)
					if res.err != nil {
						failed.Store(true)
					}
					results[job.index] = res
				}
				if job.owned && cap(job.body) <= ciLaneBody {
					select {
					case freeBufs <- job.body[:0]:
					default:
					}
				}
			}
		}()
	}

	takeBuf := func() []byte {
		select {
		case b := <-freeBufs:
			return b
		default:
			return nil
		}
	}
	dispatch := func(index, n int, p *payload, target int64, large *largeBody) error {
		var buf []byte
		if target > int64(len(p.natural)) {
			buf = takeBuf()
		}
		body, owned := p.body(target, rng, &buf)
		if large != nil && int64(len(body)) != target {
			return fmt.Errorf("%s: its payload is larger than %d bytes", p.key, target)
		}
		id := ""
		if p.key.Route == "github" {
			id = deliveryID(rng)
		}
		jobs <- deliveryJob{
			index: index, n: n, p: p, body: body, owned: owned,
			large: large, deliveryID: id,
		}
		return nil
	}

	var dispatchErr error
	for j, p := range order {
		if failed.Load() {
			break
		}
		if dispatchErr = dispatch(j, j+1, p, targets[j], nil); dispatchErr != nil {
			break
		}
	}
	var large []largeBody
	phasePayload := loaded[pairKey{"github", "check_run", "completed"}]
	writeLarge := func(size int64, template bool) error {
		index := len(order) + len(large)
		n := index + 1
		entry := largeBody{
			Delivery: n, Event: phasePayload.key.Event, Bytes: size,
			Phase: ciLanePhaseName, Template: template,
		}
		if err := dispatch(index, n, phasePayload, size, &entry); err != nil {
			return err
		}
		large = append(large, entry)
		return nil
	}
	if dispatchErr == nil {
		for _, size := range largeBodies {
			if failed.Load() {
				break
			}
			if dispatchErr = writeLarge(size, true); dispatchErr != nil {
				break
			}
		}
	}
	if dispatchErr == nil && !failed.Load() {
		for remaining := ciLaneBytes; remaining > 0; {
			if failed.Load() {
				break
			}
			size := min(remaining, ciLaneBody)
			if dispatchErr = writeLarge(size, false); dispatchErr != nil {
				break
			}
			remaining -= size
		}
	}
	close(jobs)
	wg.Wait()
	if dispatchErr != nil {
		return "", dispatchErr
	}
	for _, res := range results {
		if res.err != nil {
			return "", res.err
		}
	}

	w := &corpusWriter{dir: cfg.out, files: make([]manifestFile, 0, totalDeliveries+1)}
	if err := w.openIndex(); err != nil {
		return "", err
	}
	for _, res := range results {
		w.files = append(w.files, res.file)
		w.bytes += res.file.Bytes
		if err := w.encoder.Encode(res.line); err != nil {
			_ = w.index.Close()
			return "", err
		}
	}
	if err := w.closeIndex(); err != nil {
		return "", err
	}
	var payloads []manifestPayload
	derivedDirReady := false
	for i, mp := range mix.Pairs {
		p := loaded[pairKey{mp.Route, mp.Event, mp.Action}]
		if p.derived != nil {
			if !derivedDirReady {
				if err := os.MkdirAll(filepath.Join(cfg.out, "payloads", "derived"), 0o755); err != nil {
					return "", err
				}
				derivedDirReady = true
			}
			if err := w.file(p.file, p.derivedBody); err != nil {
				return "", err
			}
		}
		payloads = append(payloads, manifestPayload{
			Route: mp.Route, Event: mp.Event, Action: mp.Action, Deliveries: counts[i],
			File: p.file, SHA256: p.sha256, Derived: p.derived,
		})
	}
	slices.SortFunc(w.files, func(a, b manifestFile) int { return strings.Compare(a.Path, b.Path) })
	m := manifest{
		Generator:     "packages/envoy/loadtest/cmd/webhook-corpus",
		OctokitCommit: octokitCommit,
		Mix: manifestMix{
			File: filepath.Base(cfg.mixPath), SHA256: sha256Hex(mixBytes),
			Provisional: mix.Provisional, Reading: mix.Reading,
		},
		Seed:        cfg.seed,
		TestSecret:  testSecret,
		Deliveries:  len(order),
		LargeBodies: large,
		CILanePhase: manifestPhase{
			Minutes: ciLaneMinutes, BodyBytes: ciLaneBytes, ChunkBytes: ciLaneChunk,
			Source: phasePayload.file, SourceSHA256: phasePayload.sha256,
			PaddingField: padFields[phasePayload.key.Event],
		},
		Payloads: payloads,
		Files:    w.files,
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	b = append(b, '\n')
	if err := os.WriteFile(filepath.Join(cfg.out, manifestName), b, 0o644); err != nil {
		return "", err
	}
	return fmt.Sprintf("wrote %d deliveries at the mix and %d large bodies, %d bytes in %d files and %s, to %s; %s sha256 %s",
		len(order), len(large), w.bytes, len(w.files), manifestName, cfg.out, manifestName, sha256Hex(b)), nil
}

type corpusWriter struct {
	dir       string
	files     []manifestFile
	bytes     int64
	index     *os.File
	indexBuf  *bufio.Writer
	indexHash hash.Hash
	indexSize int64
	encoder   *json.Encoder
}

func (w *corpusWriter) file(rel string, b []byte) error {
	path := filepath.Join(w.dir, filepath.FromSlash(rel))
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	w.files = append(w.files, manifestFile{Path: rel, Bytes: int64(len(b)), SHA256: sha256Hex(b)})
	w.bytes += int64(len(b))
	return nil
}

func (w *corpusWriter) openIndex() error {
	f, err := os.Create(filepath.Join(w.dir, deliveriesName))
	if err != nil {
		return err
	}
	w.index, w.indexHash = f, sha256.New()
	w.indexBuf = bufio.NewWriter(io.MultiWriter(f, w.indexHash, (*counter)(&w.indexSize)))
	w.encoder = json.NewEncoder(w.indexBuf)
	return nil
}

func (w *corpusWriter) closeIndex() error {
	if err := w.indexBuf.Flush(); err != nil {
		return err
	}
	if err := w.index.Close(); err != nil {
		return err
	}
	w.files = append(w.files, manifestFile{Path: deliveriesName, Bytes: w.indexSize, SHA256: hex.EncodeToString(w.indexHash.Sum(nil))})
	w.bytes += w.indexSize
	return nil
}

type deliveryJob struct {
	index      int
	n          int
	p          *payload
	body       []byte
	owned      bool
	large      *largeBody
	deliveryID string
}

type deliveryResult struct {
	file manifestFile
	line deliveryLine
	err  error
}

func runDelivery(dir string, job deliveryJob) deliveryResult {
	rel := fmt.Sprintf("bodies/%05d.json", job.n)
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.WriteFile(path, job.body, 0o644); err != nil {
		return deliveryResult{err: err}
	}
	file := manifestFile{Path: rel, Bytes: int64(len(job.body)), SHA256: sha256Hex(job.body)}
	var headers map[string]string
	switch job.p.key.Route {
	case "github":
		headers = map[string]string{
			"Content-Type":                           "application/json",
			"User-Agent":                             userAgent,
			"X-GitHub-Delivery":                      job.deliveryID,
			"X-GitHub-Event":                         job.p.key.Event,
			"X-GitHub-Hook-ID":                       hookID,
			"X-GitHub-Hook-Installation-Target-ID":   hookTargetID,
			"X-GitHub-Hook-Installation-Target-Type": hookTargetType,
			"X-Hub-Signature-256":                    webhooksig.GithubSignature(testSecret, job.body),
		}
	case "slack":
		ts := strconv.FormatInt(slackTimeBase+int64(job.n), 10)
		headers = map[string]string{
			"Content-Type":              "application/json",
			"X-Slack-Request-Timestamp": ts,
			"X-Slack-Signature":         webhooksig.SlackSignature(testSecret, ts, job.body),
		}
	}
	line := deliveryLine{
		Delivery: job.n, Route: job.p.key.Route, Event: job.p.key.Event, Action: job.p.key.Action,
		Large: job.large != nil, Body: rel, Bytes: int64(len(job.body)), Headers: headers,
	}
	if job.large != nil {
		line.Phase, line.Template = job.large.Phase, job.large.Template
	}
	return deliveryResult{file: file, line: line}
}

func deliveryID(rng *rand.Rand) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], rng.Uint64())
	binary.BigEndian.PutUint64(b[8:], rng.Uint64())
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type counter int64

func (c *counter) Write(b []byte) (int, error) {
	*c += counter(len(b))
	return len(b), nil
}
