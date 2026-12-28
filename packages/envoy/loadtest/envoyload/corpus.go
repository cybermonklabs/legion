package envoyload

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// CorpusManifest is version 1 of testdata/corpus-manifest-v1.schema.json, the fixture corpus's
// form, and the form LoadAndVerifyCorpus hands the replay for a corpus of either form. Readers
// ignore unknown fields.
type CorpusManifest struct {
	Schema     int               `json:"schema"`
	Name       string            `json:"name"`
	Source     string            `json:"source,omitempty"`
	Files      []CorpusFileEntry `json:"files,omitempty"`
	Deliveries []CorpusDelivery  `json:"deliveries"`
}

// CorpusFileEntry records the exact bytes of one file relative to manifest.json.
type CorpusFileEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// CorpusDelivery is one body and its unsigned request metadata. ReplayCorpus
// replaces saved signatures, delivery identifiers and Slack timestamps at send time.
type CorpusDelivery struct {
	Route      string            `json:"route"`
	Headers    map[string]string `json:"headers"`
	BodyFile   string            `json:"body_file"`
	BodySHA256 string            `json:"body_sha256"`
	BodyBytes  int64             `json:"body_bytes"`
	Event      string            `json:"event,omitempty"`
	Action     string            `json:"action,omitempty"`
}

// BuildFixtureCorpus copies all GitHub JSON and Slack slack-*.json fixtures without
// decoding or rewriting their bodies. An unrecognized fixture is an error.
// With no name, the name is fixtures-<SHA-256 of the manifest with an empty name>.
func BuildFixtureCorpus(githubDir, slackDir, outDir, name string) (CorpusManifest, error) {
	fixtureCount := len(GitHubFixtureEvents) + len(SlackFixtureEvents)
	manifest := CorpusManifest{
		Schema: 1, Name: name, Source: "fixtures",
		Files: make([]CorpusFileEntry, 0, fixtureCount), Deliveries: make([]CorpusDelivery, 0, fixtureCount),
	}
	if outDir == "" {
		return CorpusManifest{}, errors.New("corpus: an output directory is required")
	}
	if name != "" && !folderPattern.MatchString(name) {
		return CorpusManifest{}, fmt.Errorf("corpus: name %q must be one plain folder name", name)
	}
	bodies := make(map[string][]byte, fixtureCount)
	for _, source := range []struct {
		dir      string
		provider string
		pattern  string
		events   map[string]CorpusFixtureMeta
	}{
		{githubDir, "github", "*.json", GitHubFixtureEvents},
		{slackDir, "slack", "slack-*.json", SlackFixtureEvents},
	} {
		entries, err := os.ReadDir(source.dir)
		if err != nil {
			return CorpusManifest{}, fmt.Errorf("corpus fixtures %s: %w", source.dir, err)
		}
		matched := 0
		for _, entry := range entries {
			matches, _ := path.Match(source.pattern, entry.Name())
			if !matches {
				continue
			}
			meta, ok := source.events[entry.Name()]
			if !ok {
				return CorpusManifest{}, fmt.Errorf("corpus: unmapped %s fixture %q", source.provider, entry.Name())
			}
			body, err := os.ReadFile(filepath.Join(source.dir, entry.Name()))
			if err != nil {
				return CorpusManifest{}, err
			}
			bodyFile := path.Join("bodies", source.provider, entry.Name())
			hash := sha256Hex(body)
			headers := map[string]string{"Content-Type": "application/json"}
			if source.provider == "github" {
				headers["X-GitHub-Event"] = meta.Event
				headers["X-GitHub-Delivery"] = "fixture-" + strings.TrimSuffix(entry.Name(), ".json")
			}
			manifest.Files = append(manifest.Files, CorpusFileEntry{Path: bodyFile, SHA256: hash, Bytes: int64(len(body))})
			manifest.Deliveries = append(manifest.Deliveries, CorpusDelivery{
				Route: meta.Route, Headers: headers, BodyFile: bodyFile,
				BodySHA256: hash, BodyBytes: int64(len(body)), Event: meta.Event, Action: meta.Action,
			})
			bodies[bodyFile] = body
			matched++
		}
		if matched == 0 {
			return CorpusManifest{}, fmt.Errorf("corpus: no %s fixtures in %s", source.provider, source.dir)
		}
	}
	if manifest.Name == "" {
		data, err := marshalCorpusManifest(manifest)
		if err != nil {
			return CorpusManifest{}, err
		}
		manifest.Name = "fixtures-" + sha256Hex(data)
	}
	data, err := marshalCorpusManifest(manifest)
	if err != nil {
		return CorpusManifest{}, err
	}
	for _, file := range manifest.Files {
		target := filepath.Join(outDir, filepath.FromSlash(file.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return CorpusManifest{}, err
		}
		if err := os.WriteFile(target, bodies[file.Path], 0644); err != nil {
			return CorpusManifest{}, err
		}
	}
	if err := os.WriteFile(filepath.Join(outDir, "manifest.json"), data, 0644); err != nil {
		return CorpusManifest{}, err
	}
	return manifest, nil
}

func marshalCorpusManifest(manifest CorpusManifest) ([]byte, error) {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// LoadAndVerifyCorpus returns a verified snapshot: manifest.json as read, plus every file the
// manifest names. A manifest.json with a nonempty generator string and no schema is the
// generator's form, which verifyGeneratorCorpus reads; any other is version 1, whose files and
// deliveries name the files, repeated references checked too, and whose byte counts are checked
// where present, as version 1 makes them optional.
// os.Root prevents symlinks as well as relative paths from escaping dir.
func LoadAndVerifyCorpus(dir string) (CorpusManifest, map[string][]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return CorpusManifest{}, nil, err
	}
	defer root.Close()
	raw, err := root.ReadFile("manifest.json")
	if err != nil {
		return CorpusManifest{}, nil, fmt.Errorf("corpus manifest.json: %w", err)
	}
	if isGeneratorManifest(raw) {
		corpus, err := verifyGeneratorCorpus(root, raw)
		if err != nil {
			return CorpusManifest{}, nil, err
		}
		return corpus.corpusManifest(), corpus.files, nil
	}
	var disk struct {
		CorpusManifest
		Files []struct {
			CorpusFileEntry
			Bytes *int64 `json:"bytes"`
		} `json:"files"`
		Deliveries []struct {
			CorpusDelivery
			BodyBytes *int64 `json:"body_bytes"`
		} `json:"deliveries"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		return CorpusManifest{}, nil, fmt.Errorf("corpus manifest.json: %w", err)
	}
	manifest := disk.CorpusManifest
	if manifest.Schema != 1 || manifest.Name == "" || len(disk.Deliveries) == 0 {
		return CorpusManifest{}, nil, errors.New("corpus manifest.json: schema must be 1, name nonempty and deliveries nonempty")
	}
	manifest.Files = make([]CorpusFileEntry, 0, len(disk.Files))
	manifest.Deliveries = make([]CorpusDelivery, 0, len(disk.Deliveries))
	snapshot := newCorpusSnapshot(root, raw)
	for _, file := range disk.Files {
		if err := snapshot.verify(file.Path, file.SHA256, file.Bytes); err != nil {
			return CorpusManifest{}, nil, err
		}
		entry := file.CorpusFileEntry
		if file.Bytes != nil {
			entry.Bytes = *file.Bytes
		}
		manifest.Files = append(manifest.Files, entry)
	}
	for _, delivery := range disk.Deliveries {
		if err := snapshot.verify(delivery.BodyFile, delivery.BodySHA256, delivery.BodyBytes); err != nil {
			return CorpusManifest{}, nil, err
		}
		entry := delivery.CorpusDelivery
		if delivery.BodyBytes != nil {
			entry.BodyBytes = *delivery.BodyBytes
		}
		manifest.Deliveries = append(manifest.Deliveries, entry)
	}
	return manifest, snapshot.files, nil
}

type corpusFile struct {
	path     string
	maxBytes uint64
}

func corpusManifestFiles(raw []byte) ([]corpusFile, error) {
	var files []corpusFile
	add := func(path string, size *int64) {
		file := corpusFile{path: path, maxBytes: maxCorpusBodyBytes}
		if size != nil {
			file.maxBytes = uint64(max(*size, 0))
		}
		files = append(files, file)
	}
	if isGeneratorManifest(raw) {
		m, err := parseGeneratorManifest(raw)
		if err != nil {
			return nil, err
		}
		for _, file := range m.Files {
			add(file.Path, &file.Bytes)
		}
	} else {
		var m struct {
			Files []struct {
				Path  string `json:"path"`
				Bytes *int64 `json:"bytes"`
			} `json:"files"`
			Deliveries []struct {
				BodyFile  string `json:"body_file"`
				BodyBytes *int64 `json:"body_bytes"`
			} `json:"deliveries"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("corpus manifest.json: %w", err)
		}
		for _, file := range m.Files {
			add(file.Path, file.Bytes)
		}
		for _, delivery := range m.Deliveries {
			add(delivery.BodyFile, delivery.BodyBytes)
		}
	}
	seen := map[string]bool{"manifest.json": true}
	return slices.DeleteFunc(files, func(file corpusFile) bool {
		again := seen[file.path]
		seen[file.path] = true
		return again
	}), nil
}

func checkCorpusPath(name string) error {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") {
		return fmt.Errorf("corpus: unsafe relative path %q", name)
	}
	return nil
}

type corpusSnapshot struct {
	root   *os.Root
	files  map[string][]byte
	hashes map[string]string
}

func newCorpusSnapshot(root *os.Root, manifest []byte) *corpusSnapshot {
	return &corpusSnapshot{root: root, files: map[string][]byte{"manifest.json": manifest}, hashes: map[string]string{}}
}

func (s *corpusSnapshot) verify(name, hash string, size *int64) error {
	if err := checkCorpusPath(name); err != nil {
		return err
	}
	body, ok := s.files[name]
	if !ok {
		var err error
		body, err = s.root.ReadFile(filepath.FromSlash(name))
		if err != nil {
			return fmt.Errorf("corpus %s: %w", name, err)
		}
	}
	actualHash, hashed := s.hashes[name]
	if !hashed {
		actualHash = sha256Hex(body)
		s.hashes[name] = actualHash
	}
	if actualHash != hash || (size != nil && int64(len(body)) != *size) {
		var expectedSize any = "not specified"
		if size != nil {
			expectedSize = *size
		}
		return fmt.Errorf("corpus %s: manifest SHA-256 %s, actual SHA-256 %s; manifest bytes %v, actual bytes %d", name, hash, actualHash, expectedSize, len(body))
	}
	s.files[name] = body
	return nil
}

type committedCorpus struct {
	manifestSHA256 string
	deliveries     int
}

var committedCorpora = map[string]committedCorpus{
	"fixtures-ea0093ba8dcec959294374276f9ad0811307d79a34dd2064f377a06ad9be3398":       {"ca79fdc2b98012cf580f2a4c253e1b89da6aae4c5fd611a22a1c7a340d997ed8", 38},
	"webhook-corpus-e0391df271d58b2e9cc165e7dbb9ee528a22b3dcd17c76e2f0d7f689a940d7d6": {"e0391df271d58b2e9cc165e7dbb9ee528a22b3dcd17c76e2f0d7f689a940d7d6", 9},
}

func checkCommittedCorpus(manifestSHA256 string) error {
	for _, committed := range committedCorpora {
		if manifestSHA256 == committed.manifestSHA256 {
			return nil
		}
	}
	return fmt.Errorf("corpus: manifest.json has SHA-256 %s, which is the manifest of no corpus this repository commits (%s): another corpus can hold a delivery that another build may not read",
		manifestSHA256, strings.Join(slices.Sorted(maps.Keys(committedCorpora)), ", "))
}

const (
	maxCorpusManifestBytes = 16 << 20
	maxCorpusBodyBytes     = 25 << 20
)

const corpusUsage = `usage: loadgen envoy-corpus -out <dir> [-name <name>] [-github-dir <dir>] [-slack-dir <dir>]
       loadgen envoy-corpus reduce -in <generator corpus> -out <new dir> -max-body-bytes <n>
         (-out may hold one README.md, which it keeps)`

// RunCorpusCommand builds the public fixture corpus from an Envoy checkout, or, as
// `envoy-corpus reduce`, cuts a smaller corpus of the generator's form from one the generator wrote.
func RunCorpusCommand(args []string) error {
	if len(args) > 0 && args[0] == "reduce" {
		return runCorpusReduce(args[1:])
	}
	fs := flag.NewFlagSet("envoy-corpus", flag.ContinueOnError)
	out := fs.String("out", "", "the corpus output directory (required)")
	name := fs.String("name", "", "the corpus name (default: fixtures-<manifest hash>)")
	github := fs.String("github-dir", "scripts/fixtures/github", "the GitHub fixture directory")
	slack := fs.String("slack-dir", "internal/webhook/testdata", "the Slack fixture directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *out == "" {
		return errors.New(corpusUsage)
	}
	manifest, err := BuildFixtureCorpus(*github, *slack, *out, *name)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %d deliveries; %s\n", manifest.Name, len(manifest.Deliveries), filepath.Join(*out, "manifest.json"))
	return nil
}
