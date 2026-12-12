package envoyload

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The generator's corpus is the form packages/envoy/loadtest/cmd/webhook-corpus writes: a
// manifest.json of its own and a deliveries.jsonl of one delivery a line, beside the bodies. The
// harness reads that form as the generator writes it (README "The generator's corpus").

const (
	// generatorCorpusSource is the source of a corpus of the generator's form, and the prefix of
	// its name, webhook-corpus-<SHA-256 of manifest.json>.
	generatorCorpusSource = "webhook-corpus"
	// generatorDeliveriesFile is the corpus file that lists the deliveries, one JSON object a line.
	generatorDeliveriesFile = "deliveries.jsonl"
	// reduceKeptFile is the one file envoy-corpus reduce accepts, and keeps, in its output directory.
	reduceKeptFile = "README.md"
)

// generatorRoutes maps the generator's route names to the listener's routes.
var generatorRoutes = map[string]string{"github": "/webhook/github", "slack": "/webhook/slack"}

// generatorManifest is the generator's manifest.json, its fields in the order the generator writes
// them, so that envoy-corpus reduce writes the same form. CILanePhase is a pointer so that a
// manifest an older generator wrote without it is written again without it, never with zeros.
// Reduced is written only by reduce, last.
type generatorManifest struct {
	Generator     string               `json:"generator"`
	OctokitCommit string               `json:"octokit_commit"`
	Mix           generatorMix         `json:"mix"`
	Seed          uint64               `json:"seed"`
	TestSecret    string               `json:"test_secret"`
	Deliveries    int                  `json:"deliveries"`
	LargeBodies   []generatorLargeBody `json:"large_bodies"`
	CILanePhase   *generatorPhase      `json:"ci_lane_phase,omitempty"`
	Payloads      []generatorPayload   `json:"payloads"`
	Files         []generatorFile      `json:"files"`
	Reduced       *generatorReduction  `json:"reduced,omitempty"`
}

type generatorMix struct {
	File        string `json:"file"`
	SHA256      string `json:"sha256"`
	Provisional bool   `json:"provisional"`
	Reading     string `json:"reading"`
}

// generatorLargeBody is one of the supplemental bodies the generator writes beside the deliveries
// at the mix: its phase, and whether it is one of the phase's minute templates.
type generatorLargeBody struct {
	Delivery int    `json:"delivery"`
	Event    string `json:"event"`
	Bytes    int64  `json:"bytes"`
	Phase    string `json:"phase"`
	Template bool   `json:"template,omitempty"`
}

// generatorPhase is the generator's ci_lane_phase: the minutes, body bytes and chunk size of the
// failing-CI-lane phase that its supplemental bodies feed, and the source payload and text field
// those bodies are padded from. The replay schedules no phase; reduce keeps the field as written.
type generatorPhase struct {
	Minutes      int    `json:"minutes"`
	BodyBytes    int64  `json:"body_bytes"`
	ChunkBytes   int64  `json:"chunk_bytes"`
	Source       string `json:"source"`
	SourceSHA256 string `json:"source_sha256"`
	PaddingField string `json:"padding_field"`
}

// generatorPayload is the payload of one route, event and action of the mix. File is a file of the
// corpus only for a derived payload; a recorded payload's file is one of the generator's inputs.
type generatorPayload struct {
	Route      string            `json:"route"`
	Event      string            `json:"event"`
	Action     string            `json:"action"`
	Deliveries int               `json:"deliveries"`
	File       string            `json:"file"`
	SHA256     string            `json:"sha256"`
	Derived    *generatorDerived `json:"derived,omitempty"`
}

type generatorDerived struct {
	From          string   `json:"from"`
	FromSHA256    string   `json:"from_sha256"`
	Schema        string   `json:"schema"`
	FieldsAdded   []string `json:"fields_added"`
	FieldsChanged []string `json:"fields_changed"`
	FieldsRemoved []string `json:"fields_removed"`
}

// generatorFile is the size and SHA-256 of one file of the corpus other than manifest.json.
type generatorFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// generatorReduction names the corpus a reduced corpus was cut from, and the body bound of the cut.
type generatorReduction struct {
	FromManifestSHA256 string `json:"from_manifest_sha256"`
	MaxBodyBytes       int64  `json:"max_body_bytes"`
}

// generatorDelivery is one line of deliveries.jsonl; raw is the line as read, with its newline.
// A supplemental line carries large, phase and, for a minute template, template.
type generatorDelivery struct {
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
	raw      []byte
}

// atMix reports whether d is a delivery at the mix: neither large nor of a phase. Every other line
// is supplemental, which the reader verifies and counts with the rest, and which neither the replay
// nor reduce takes, however small its body.
func (d generatorDelivery) atMix() bool { return !d.Large && d.Phase == "" }

// generatorPair is one route, event and action of the mix.
type generatorPair struct{ route, event, action string }

// generatorCorpus is a corpus of the generator's form that verifyGeneratorCorpus checked: its
// manifest.json as read, its lines in file order, its files entries by path, and the verified
// bytes of every file, manifest.json included.
type generatorCorpus struct {
	raw        []byte
	manifest   generatorManifest
	deliveries []generatorDelivery
	entries    map[string]generatorFile
	files      map[string][]byte
}

// isGeneratorManifest reports whether raw is the generator's manifest.json: a nonempty generator
// string and no schema field. Any other manifest is read as version 1.
func isGeneratorManifest(raw []byte) bool {
	var probe struct {
		Schema    json.RawMessage `json:"schema"`
		Generator json.RawMessage `json:"generator"`
	}
	if json.Unmarshal(raw, &probe) != nil || probe.Schema != nil {
		return false
	}
	var generator string
	return json.Unmarshal(probe.Generator, &generator) == nil && generator != ""
}

func parseGeneratorManifest(raw []byte) (generatorManifest, error) {
	var m generatorManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return generatorManifest{}, fmt.Errorf("corpus manifest.json: %w", err)
	}
	return m, nil
}

// verifyGeneratorCorpus checks every files entry against its file, through root, each derived
// payload's metadata (checkGeneratorDerived), and then every line of deliveries.jsonl against the
// files entries, supplemental lines included, so that nothing is sent, staged or reduced from a
// corpus that differs from its manifest. Only then does a caller leave the supplemental lines out.
// The lines are deliveries plus the large bodies, and of them deliveries are at the mix (atMix) and
// the rest supplemental, one for each large body; each line counts once, as the index holds it.
func verifyGeneratorCorpus(root *os.Root, raw []byte) (generatorCorpus, error) {
	m, err := parseGeneratorManifest(raw)
	if err != nil {
		return generatorCorpus{}, err
	}
	snapshot := newCorpusSnapshot(root, raw)
	entries := make(map[string]generatorFile, len(m.Files))
	for _, file := range m.Files {
		if err := snapshot.verify(file.Path, file.SHA256, &file.Bytes); err != nil {
			return generatorCorpus{}, err
		}
		entries[file.Path] = file
	}
	if _, listed := entries[generatorDeliveriesFile]; !listed {
		return generatorCorpus{}, fmt.Errorf("corpus manifest.json: its files name no %s", generatorDeliveriesFile)
	}
	if err := checkGeneratorDerived(m.Payloads, entries); err != nil {
		return generatorCorpus{}, err
	}
	deliveries, err := parseGeneratorDeliveries(snapshot.files[generatorDeliveriesFile], entries)
	if err != nil {
		return generatorCorpus{}, err
	}
	if want := m.Deliveries + len(m.LargeBodies); len(deliveries) != want {
		return generatorCorpus{}, fmt.Errorf("corpus %s: %d lines, and manifest.json gives %d deliveries and %d large bodies", generatorDeliveriesFile, len(deliveries), m.Deliveries, len(m.LargeBodies))
	}
	mixed := 0
	for _, d := range deliveries {
		if d.atMix() {
			mixed++
		}
	}
	if supplemental := len(deliveries) - mixed; mixed != m.Deliveries || supplemental != len(m.LargeBodies) {
		return generatorCorpus{}, fmt.Errorf("corpus %s: %d lines at the mix (neither large nor of a phase) and %d supplemental, and manifest.json gives %d deliveries and %d large bodies", generatorDeliveriesFile, mixed, supplemental, m.Deliveries, len(m.LargeBodies))
	}
	if mixed == 0 {
		return generatorCorpus{}, fmt.Errorf("corpus %s: no delivery at the mix", generatorDeliveriesFile)
	}
	return generatorCorpus{raw: raw, manifest: m, deliveries: deliveries, entries: entries, files: snapshot.files}, nil
}

// checkGeneratorDerived refuses a derived payload whose metadata is not the generator's. Its file
// is a files entry of its sha256, whose bytes the caller verified and nothing changes, and it names
// its source and the source's sha256. Its schema follows its route: a GitHub derivation names the
// octokit schema of its event and action (the generator's schemaPath), which the generator checked
// it against; a Slack derivation names the empty schema, since no octokit schema describes a Slack
// body and the generator checks Slack's documented fields instead.
func checkGeneratorDerived(payloads []generatorPayload, entries map[string]generatorFile) error {
	for _, p := range payloads {
		if p.Derived == nil {
			continue
		}
		pair := p.Route + "/" + p.Event + "/" + p.Action
		entry, listed := entries[p.File]
		if !listed {
			return fmt.Errorf("corpus manifest.json: the derived payload of %s, %s, is not among its files", pair, p.File)
		}
		if entry.SHA256 != p.SHA256 {
			return fmt.Errorf("corpus manifest.json: the derived payload of %s gives the SHA-256 %s, and its file %s has %s", pair, p.SHA256, p.File, entry.SHA256)
		}
		if p.Derived.From == "" || p.Derived.FromSHA256 == "" {
			return fmt.Errorf("corpus manifest.json: the derived payload of %s names no source or no source SHA-256", pair)
		}
		switch p.Route {
		case "github":
			action := p.Action
			if action == "none" {
				action = "event"
			}
			if want := p.Event + "/" + action + ".schema.json"; p.Derived.Schema != want {
				return fmt.Errorf("corpus manifest.json: the derived GitHub payload of %s names the schema %q, not its octokit schema %s", pair, p.Derived.Schema, want)
			}
		case "slack":
			if p.Derived.Schema != "" {
				return fmt.Errorf("corpus manifest.json: the derived Slack payload of %s names the schema %q, and no octokit schema describes a Slack body", pair, p.Derived.Schema)
			}
		default:
			return fmt.Errorf("corpus manifest.json: the derived payload of %s: route %q is neither github nor slack", pair, p.Route)
		}
	}
	return nil
}

// parseGeneratorDeliveries reads each line of deliveries.jsonl and refuses one that does not
// decode, names a route other than github or slack, is a GitHub delivery with no event, or names a
// body that is no files entry or whose size differs from that entry's.
func parseGeneratorDeliveries(index []byte, entries map[string]generatorFile) ([]generatorDelivery, error) {
	var deliveries []generatorDelivery
	for n := 1; len(index) > 0; n++ {
		line, rest, _ := bytes.Cut(index, []byte{'\n'})
		raw := index[:len(index)-len(rest)]
		index = rest
		var d generatorDelivery
		if err := json.Unmarshal(line, &d); err != nil {
			return nil, fmt.Errorf("corpus %s line %d: %w", generatorDeliveriesFile, n, err)
		}
		if _, ok := generatorRoutes[d.Route]; !ok {
			return nil, fmt.Errorf("corpus %s line %d: route %q is neither github nor slack", generatorDeliveriesFile, n, d.Route)
		}
		if d.Route == "github" && d.Event == "" {
			return nil, fmt.Errorf("corpus %s line %d: a GitHub delivery with no event", generatorDeliveriesFile, n)
		}
		entry, listed := entries[d.Body]
		if !listed {
			return nil, fmt.Errorf("corpus %s line %d: body %s is not among manifest.json's files", generatorDeliveriesFile, n, d.Body)
		}
		if entry.Bytes != d.Bytes {
			return nil, fmt.Errorf("corpus %s line %d: body %s has %d bytes, and the line gives %d", generatorDeliveriesFile, n, d.Body, entry.Bytes, d.Bytes)
		}
		d.raw = raw
		deliveries = append(deliveries, d)
	}
	return deliveries, nil
}

// corpusManifest is the corpus as the replay reads a version 1 manifest: every files entry, and each
// line at the mix in file order, on the listener's route, with the SHA-256 of its body's files
// entry. A supplemental line was verified with the rest but is no delivery the replay sends: the
// harness schedules no CI-lane phase and repeats no minute template.
func (c generatorCorpus) corpusManifest() CorpusManifest {
	m := CorpusManifest{
		Schema: 1, Name: generatorCorpusSource + "-" + sha256Hex(c.raw), Source: generatorCorpusSource,
		Files:      make([]CorpusFileEntry, 0, len(c.manifest.Files)),
		Deliveries: make([]CorpusDelivery, 0, c.manifest.Deliveries),
	}
	for _, file := range c.manifest.Files {
		m.Files = append(m.Files, CorpusFileEntry{Path: file.Path, SHA256: file.SHA256, Bytes: file.Bytes})
	}
	for _, d := range c.deliveries {
		if !d.atMix() {
			continue
		}
		m.Deliveries = append(m.Deliveries, CorpusDelivery{
			Route: generatorRoutes[d.Route], Headers: d.Headers, BodyFile: d.Body,
			BodySHA256: c.entries[d.Body].SHA256, BodyBytes: d.Bytes, Event: d.Event, Action: d.Action,
		})
	}
	return m
}

// runCorpusReduce is `loadgen envoy-corpus reduce`.
func runCorpusReduce(args []string) error {
	flags := flag.NewFlagSet("envoy-corpus reduce", flag.ContinueOnError)
	in := flags.String("in", "", "the generator's corpus directory (required)")
	out := flags.String("out", "", "the reduced corpus's directory: new, or holding only a README.md, which stays (required)")
	maxBody := flags.Int64("max-body-bytes", 0, "the largest body a kept delivery may have (required, positive)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *in == "" || *out == "" || *maxBody <= 0 {
		return errors.New(corpusUsage)
	}
	sum, kept, err := reduceGeneratorCorpus(*in, *out, *maxBody)
	if err != nil {
		return err
	}
	fmt.Printf("wrote %d deliveries, one per route, event and action, each body at most %d bytes, to %s\n%s  %s\n",
		kept, *maxBody, *out, sum, filepath.Join(*out, "manifest.json"))
	return nil
}

// reduceGeneratorCorpus writes into out a smaller corpus of the generator's form, cut from the
// corpus in in once verifyGeneratorCorpus checked it, supplemental lines included: of each route,
// event and action, the one delivery at the mix whose body is the smallest of at most maxBodyBytes
// (the lowest delivery number among equals), never a supplemental line, however small. Each kept
// body, line of deliveries.jsonl and derived payload is copied byte for byte, and manifest.json is
// written last, with ci_lane_phase as the input gives it. It returns the new manifest.json's
// SHA-256 and the deliveries kept.
func reduceGeneratorCorpus(in, out string, maxBodyBytes int64) (string, int, error) {
	if maxBodyBytes <= 0 {
		return "", 0, errors.New("corpus reduce: the body bound must be positive")
	}
	source, err := os.OpenRoot(in)
	if err != nil {
		return "", 0, err
	}
	defer source.Close()
	raw, err := source.ReadFile("manifest.json")
	if err != nil {
		return "", 0, fmt.Errorf("corpus manifest.json: %w", err)
	}
	if !isGeneratorManifest(raw) {
		return "", 0, fmt.Errorf("corpus reduce: %s/manifest.json is not the generator's: it has no generator string, or it has a schema", in)
	}
	corpus, err := verifyGeneratorCorpus(source, raw)
	if err != nil {
		return "", 0, err
	}

	best := map[generatorPair]int{}
	for i, d := range corpus.deliveries {
		if !d.atMix() || d.Bytes > maxBodyBytes {
			continue
		}
		key := generatorPair{d.Route, d.Event, d.Action}
		if j, chosen := best[key]; chosen {
			if b := corpus.deliveries[j]; b.Bytes < d.Bytes || (b.Bytes == d.Bytes && b.Delivery <= d.Delivery) {
				continue
			}
		}
		best[key] = i
	}
	if len(best) == 0 {
		return "", 0, fmt.Errorf("corpus reduce: no delivery of %s at the mix has a body of at most %d bytes", in, maxBodyBytes)
	}
	kept := make([]int, 0, len(best))
	for _, i := range best {
		kept = append(kept, i)
	}
	slices.Sort(kept)

	written := make(map[string][]byte, 2*len(kept)+1)
	var index []byte
	for _, i := range kept {
		d := corpus.deliveries[i]
		index = append(index, d.raw...)
		written[d.Body] = corpus.files[d.Body]
	}
	m := corpus.manifest
	m.Deliveries, m.LargeBodies = len(kept), []generatorLargeBody{}
	m.Payloads = make([]generatorPayload, 0, len(best))
	for _, p := range corpus.manifest.Payloads {
		if _, chosen := best[generatorPair{p.Route, p.Event, p.Action}]; !chosen {
			continue
		}
		p.Deliveries = 1
		m.Payloads = append(m.Payloads, p)
		if _, listed := corpus.entries[p.File]; listed {
			written[p.File] = corpus.files[p.File]
		}
	}
	// Set last, so that no other entry can stand in for the new list of deliveries.
	written[generatorDeliveriesFile] = index
	m.Files = make([]generatorFile, 0, len(written))
	for name := range written {
		entry := corpus.entries[name]
		if name == generatorDeliveriesFile {
			entry = generatorFile{Path: name, Bytes: int64(len(index)), SHA256: sha256Hex(index)}
		}
		m.Files = append(m.Files, entry)
	}
	slices.SortFunc(m.Files, func(a, b generatorFile) int { return strings.Compare(a.Path, b.Path) })
	m.Reduced = &generatorReduction{FromManifestSHA256: sha256Hex(raw), MaxBodyBytes: maxBodyBytes}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", 0, err
	}
	data = append(data, '\n')

	if err := prepareReduceOutput(out); err != nil {
		return "", 0, err
	}
	dest, err := os.OpenRoot(out)
	if err != nil {
		return "", 0, err
	}
	defer dest.Close()
	for _, file := range m.Files {
		local := filepath.FromSlash(file.Path)
		if err := dest.MkdirAll(filepath.Dir(local), 0o755); err != nil {
			return "", 0, err
		}
		if err := dest.WriteFile(local, written[file.Path], 0o644); err != nil {
			return "", 0, err
		}
	}
	if err := dest.WriteFile("manifest.json", data, 0o644); err != nil {
		return "", 0, err
	}
	return sha256Hex(data), len(kept), nil
}

// prepareReduceOutput makes out, or accepts it where it holds nothing but one README.md file, which
// stays: the committed reduction keeps its README beside the files reduce writes.
func prepareReduceOutput(out string) error {
	entries, err := os.ReadDir(out)
	if errors.Is(err, fs.ErrNotExist) {
		return os.MkdirAll(out, 0o755)
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() != reduceKeptFile || !entry.Type().IsRegular() {
			return fmt.Errorf("corpus reduce: %s holds %s already: a reduced corpus is written into a new directory, or one that holds only a %s", out, entry.Name(), reduceKeptFile)
		}
	}
	return nil
}
