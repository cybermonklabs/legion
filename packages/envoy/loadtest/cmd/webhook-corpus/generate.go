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
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/verify"
)

const (
	manifestName   = "manifest.json"
	deliveriesName = "deliveries.jsonl"

	// corpusDeliveries are the deliveries at the mix, so that the 1% above a route's 99th
	// percentile holds 100 of them.
	corpusDeliveries = 10_000

	// testSecret signs every delivery. It is a test value, no secret: the manifest names it, and a
	// replay that gives a send a new delivery id or time signs again with it.
	testSecret = "webhook-corpus-test-secret"

	// The hook a GitHub delivery names, in test values of the scrub's form: one App's webhook,
	// the one kind of hook that delivers to the listener in the readings.
	hookID         = "1000001"
	hookTargetType = "integration"
	hookTargetID   = "1000002"
	userAgent      = "GitHub-Hookshot/webhook-corpus"

	// slackTimeBase is the X-Slack-Request-Timestamp of delivery 0, 2026-12-07T00:00:00Z; delivery
	// n is a second after delivery n-1.
	slackTimeBase = 1796601600

	padSentinel = "WEBHOOK-CORPUS-PAD-HERE"
)

// largeBodies are the two check_run templates replayed once per minute beside the mix.
var largeBodies = []int64{2 << 20, 25 << 20}

const (
	ciLanePhaseName = "ci-lane"
	ciLaneMinutes   = 61
	ciLaneChunk     = 128 << 10
	// Ten times the largest hour, scaled to 61 minutes, rounded down to whole bytes.
	ciLaneBytes = int64(59_469_265) * 10 * ciLaneMinutes / 60
	ciLaneBody  = 2 << 20
)

// slackBodies is the published body of each Slack kind the generator makes deliveries of. A kind
// is the listener's: mention for a body whose inner event is app_mention, otherwise message.
// Slack's one published body here has the inner event reaction_added, so it is a message.
var slackBodies = map[string]string{
	"message": "event_callback.json",
}

// padFields are the text field of each event that the generator pads to reach a body size.
var padFields = map[string]string{
	"check_run":                   "check_run.output.text",
	"check_suite":                 "check_suite.head_commit.message",
	"workflow_run":                "workflow_run.head_commit.message",
	"pull_request":                "pull_request.body",
	"pull_request_review":         "review.body",
	"pull_request_review_comment": "comment.body",
	"issue_comment":               "comment.body",
	"issues":                      "issue.body",
	"push":                        "repository.description",
	"merge_group":                 "merge_group.head_commit.message",
	"message":                     "event_context",
}

// padWords are the padding's words: lower-case letters alone, so the padding holds no host, no
// token and no mention.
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

// A manifestPayload is the payload of one pair of the mix: a recorded payload, named by its file
// in its directory, or a derived one, named by its path in the corpus.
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

// A deliveryLine is one line of deliveries.jsonl: one delivery, its body's file and the headers
// it is sent with.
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

// refusal is an input the corpus cannot be made from, each problem a line.
type refusal struct{ problems []string }

func (r *refusal) Error() string { return strings.Join(r.problems, "\n") }

// payload is one pair's body as the corpus writes it: whole, and split around the end of its
// padded text field.
type payload struct {
	key            pairKey
	file, sha256   string
	derived        *derivedInfo
	derivedBody    []byte
	natural        []byte
	prefix, suffix []byte
}

// body is the payload at target bytes: as it is when it is that large already, else with its
// text field padded to the byte. Padded bodies borrow scratch until the next call; natural
// bodies never enter scratch.
func (p *payload) body(target int64, rng *rand.Rand, scratch *[]byte) []byte {
	if target <= int64(len(p.natural)) {
		return p.natural
	}
	b := (*scratch)[:0]
	if int64(cap(b)) < target {
		b = make([]byte, 0, target)
	}
	b = append(b, p.prefix...)
	b = appendPad(b, int(target)-len(p.prefix)-len(p.suffix), rng)
	b = append(b, p.suffix...)
	*scratch = b
	return b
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

// loadPayload reads a pair's payload, derives it where the pair has no recorded payload, and
// answers what the scan found in it.
func loadPayload(cfg generateConfig, schemas *schemaSet, key pairKey) (*payload, []string, error) {
	p := &payload{key: key}
	var doc any
	display := ""
	switch key.Route {
	case "github":
		name := recordedName(key.Event, key.Action)
		b, err := os.ReadFile(filepath.Join(cfg.payloads, name))
		switch {
		case err == nil:
			if doc, err = decodeJSON(b); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			if got, _ := lookup(doc, "action"); key.Action != "" && got != key.Action {
				return nil, nil, fmt.Errorf("%s: its action is %v, not %s", name, got, key.Action)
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
		name, ok := slackBodies[key.Event]
		if !ok {
			return nil, nil, fmt.Errorf("%s: no Slack-published body of kind %s", key, key.Event)
		}
		b, err := os.ReadFile(filepath.Join(cfg.slack, name))
		if err != nil {
			return nil, nil, fmt.Errorf("%s: no Slack body: %w", key, err)
		}
		if doc, err = decodeJSON(b); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		inner, _ := lookup(doc, "event.type")
		kind := "message"
		if inner == "app_mention" {
			kind = "mention"
		}
		if got, _ := lookup(doc, "type"); got != "event_callback" || kind != key.Event || key.Action != "" {
			return nil, nil, fmt.Errorf("%s: a body of type %v and inner event %v (kind %s), not %s", name, got, inner, kind, key)
		}
		p.file, p.sha256, display = name, sha256Hex(b), name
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
	p.natural = compact(doc)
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

// writeCorpus writes the corpus of cfg's mix and answers what it wrote.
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

	// The deliveries at the mix, each pair its share of them, in an order the seed shuffles.
	rng := rand.New(rand.NewPCG(cfg.seed, 0x7765626b))
	counts := mix.allocate(corpusDeliveries)
	var order []*payload
	for i, p := range mix.Pairs {
		for range counts[i] {
			order = append(order, loaded[pairKey{p.Route, p.Event, p.Action}])
		}
	}
	rng.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })

	// Each route's body sizes are its histogram's quantiles at even steps, the smallest to the
	// delivery of the smallest payload, so that a size below a payload's own falls to the
	// payloads that can take it and each quantile stays where the histogram puts it.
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
			targets[j] = int64(route.quantile((float64(k) + 0.5) / float64(len(at))))
		}
	}

	w := &corpusWriter{dir: cfg.out}
	if err := w.openIndex(); err != nil {
		return "", err
	}
	var padding []byte
	for j, p := range order {
		if err := w.delivery(j+1, p, p.body(targets[j], rng, &padding), nil, rng); err != nil {
			return "", err
		}
	}
	var large []largeBody
	phasePayload := loaded[pairKey{"github", "check_run", "completed"}]
	writeLarge := func(size int64, template bool) error {
		n := len(order) + len(large) + 1
		body := phasePayload.body(size, rng, &padding)
		if int64(len(body)) != size {
			return fmt.Errorf("%s: its payload is larger than %d bytes", phasePayload.key, size)
		}
		entry := largeBody{
			Delivery: n, Event: phasePayload.key.Event, Bytes: size,
			Phase: ciLanePhaseName, Template: template,
		}
		if err := w.delivery(n, phasePayload, body, &entry, rng); err != nil {
			return err
		}
		large = append(large, entry)
		return nil
	}
	for _, size := range largeBodies {
		if err := writeLarge(size, true); err != nil {
			return "", err
		}
	}
	for remaining := ciLaneBytes; remaining > 0; {
		size := min(remaining, ciLaneBody)
		if err := writeLarge(size, false); err != nil {
			return "", err
		}
		remaining -= size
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

// corpusWriter writes a corpus's files and keeps each one's path, size and sha256.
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

// delivery writes delivery n's body and its line, with the headers its route sends, signed
// with the test secret.
func (w *corpusWriter) delivery(n int, p *payload, body []byte, large *largeBody, rng *rand.Rand) error {
	rel := fmt.Sprintf("bodies/%05d.json", n)
	if err := w.file(rel, body); err != nil {
		return err
	}
	var headers map[string]string
	switch p.key.Route {
	case "github":
		headers = map[string]string{
			"Content-Type":                           "application/json",
			"User-Agent":                             userAgent,
			"X-GitHub-Delivery":                      deliveryID(rng),
			"X-GitHub-Event":                         p.key.Event,
			"X-GitHub-Hook-ID":                       hookID,
			"X-GitHub-Hook-Installation-Target-ID":   hookTargetID,
			"X-GitHub-Hook-Installation-Target-Type": hookTargetType,
			"X-Hub-Signature-256":                    verify.GithubSignature(testSecret, body),
		}
	case "slack":
		ts := strconv.FormatInt(slackTimeBase+int64(n), 10)
		headers = map[string]string{
			"Content-Type":              "application/json",
			"X-Slack-Request-Timestamp": ts,
			"X-Slack-Signature":         verify.SlackSignature(testSecret, ts, body),
		}
	}
	line := deliveryLine{
		Delivery: n, Route: p.key.Route, Event: p.key.Event, Action: p.key.Action, Large: large != nil,
		Body: rel, Bytes: int64(len(body)), Headers: headers,
	}
	if large != nil {
		line.Phase, line.Template = large.Phase, large.Template
	}
	return w.encoder.Encode(line)
}

// deliveryID is a version 4 UUID of the seed's draws, as GitHub's X-GitHub-Delivery is a UUID.
func deliveryID(rng *rand.Rand) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], rng.Uint64())
	binary.BigEndian.PutUint64(b[8:], rng.Uint64())
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// counter counts the bytes written through it.
type counter int64

func (c *counter) Write(b []byte) (int, error) {
	*c += counter(len(b))
	return len(b), nil
}
