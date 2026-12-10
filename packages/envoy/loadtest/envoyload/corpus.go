package envoyload

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// CorpusManifest is version 1 of testdata/corpus-manifest-v1.schema.json.
// Readers ignore unknown fields so generated corpora can add metadata.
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

// LoadAndVerifyCorpus returns a verified snapshot: manifest.json as read, plus
// every file named by files or deliveries. It checks repeated references too.
// Byte counts are checked when present, as version 1 makes them optional.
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
	files := map[string][]byte{"manifest.json": raw}
	hashes := make(map[string]string, len(disk.Files))
	verify := func(name, hash string, size *int64) error {
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") {
			return fmt.Errorf("corpus: unsafe relative path %q", name)
		}
		body, ok := files[name]
		if !ok {
			body, err = root.ReadFile(filepath.FromSlash(name))
			if err != nil {
				return fmt.Errorf("corpus %s: %w", name, err)
			}
		}
		actualHash, hashed := hashes[name]
		if !hashed {
			actualHash = sha256Hex(body)
			hashes[name] = actualHash
		}
		if actualHash != hash || (size != nil && int64(len(body)) != *size) {
			var expectedSize any = "not specified"
			if size != nil {
				expectedSize = *size
			}
			return fmt.Errorf("corpus %s: manifest SHA-256 %s, actual SHA-256 %s; manifest bytes %v, actual bytes %d", name, hash, actualHash, expectedSize, len(body))
		}
		files[name] = body
		return nil
	}
	for _, file := range disk.Files {
		if err := verify(file.Path, file.SHA256, file.Bytes); err != nil {
			return CorpusManifest{}, nil, err
		}
		entry := file.CorpusFileEntry
		if file.Bytes != nil {
			entry.Bytes = *file.Bytes
		}
		manifest.Files = append(manifest.Files, entry)
	}
	for _, delivery := range disk.Deliveries {
		if err := verify(delivery.BodyFile, delivery.BodySHA256, delivery.BodyBytes); err != nil {
			return CorpusManifest{}, nil, err
		}
		entry := delivery.CorpusDelivery
		if delivery.BodyBytes != nil {
			entry.BodyBytes = *delivery.BodyBytes
		}
		manifest.Deliveries = append(manifest.Deliveries, entry)
	}
	return manifest, files, nil
}

// RunCorpusCommand builds the public fixture corpus from an Envoy checkout.
func RunCorpusCommand(args []string) error {
	fs := flag.NewFlagSet("envoy-corpus", flag.ContinueOnError)
	out := fs.String("out", "", "the corpus output directory (required)")
	name := fs.String("name", "", "the corpus name (default: fixtures-<manifest hash>)")
	github := fs.String("github-dir", "scripts/fixtures/github", "the GitHub fixture directory")
	slack := fs.String("slack-dir", "internal/webhook/testdata", "the Slack fixture directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *out == "" {
		return errors.New("usage: loadgen envoy-corpus -out <dir> [-name <name>] [-github-dir <dir>] [-slack-dir <dir>]")
	}
	manifest, err := BuildFixtureCorpus(*github, *slack, *out, *name)
	if err != nil {
		return err
	}
	fmt.Printf("%s: %d deliveries; %s\n", manifest.Name, len(manifest.Deliveries), filepath.Join(*out, "manifest.json"))
	return nil
}
