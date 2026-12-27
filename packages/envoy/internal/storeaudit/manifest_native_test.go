package storeaudit_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	audit "github.com/sjawhar/envoy/internal/storeaudit"
)

func nativeReceipts(b audit.Build) []string {
	const (
		nats = `{"importmap":"github.com/nats-io/nats.go","importpath":"github.com/nats-io/nats.go"}`
		nuid = `{"importmap":"github.com/nats-io/nuid","importpath":"github.com/nats-io/nuid"}`
	)
	tags, sources := `[]`, `["nats.go"]`
	if b == audit.Tagged {
		tags, sources = `["storeaudit"]`, `["nats.go","storeaudit_native.go"]`
	}
	mode := `{"gc_goopts":[],"goarch":"amd64","goos":"linux","pure":true,"race":false,"tags":` + tags + `}`
	return []string{
		`{"deps":[` + nuid + `],"embedsrcs":[],"importmap":"github.com/nats-io/nats.go","importpath":"github.com/nats-io/nats.go","mode":` + mode + `,"srcs":` + sources + `}`,
		`{"deps":[` + nats + `,` + nuid + `],"embedsrcs":[],"importmap":"github.com/nats-io/nats.go/jetstream","importpath":"github.com/nats-io/nats.go/jetstream","mode":` + mode +
			`,"srcs":["../nats.go/jetstream/api.go","../nats.go/jetstream/jetstream.go"]}`,
	}
}

func bindNative(inputs *audit.BuildInputs) {
	inputs.Native = []audit.BuildInput{
		{Path: "observed/nats.go", SHA256: strings.Repeat("b", 64)},
		{Path: "observed/storeaudit_native.go", SHA256: strings.Repeat("c", 64)},
		{Path: "original/nats.go", SHA256: strings.Repeat("a", 64)},
	}
	inputs.Tools = []audit.BuildInput{
		{Path: "../nats.go/jetstream/api.go", SHA256: strings.Repeat("d", 64)},
		{Path: "../nats.go/jetstream/jetstream.go", SHA256: strings.Repeat("e", 64)},
		{Path: "instrument", SHA256: strings.Repeat("a", 64)},
	}
	for i := range inputs.Roots {
		inputs.Roots[i].OriginalImporters = nativeReceipts(audit.Untagged)
		inputs.Roots[i].TaggedImporters = nativeReceipts(audit.Tagged)
	}
}

func nativeArchives(b audit.Build) []audit.BuildArchive {
	nats := audit.ArchiveDependency{ImportPath: "github.com/nats-io/nats.go", ArchiveSHA256: strings.Repeat("1", 64), ExportSHA256: strings.Repeat("2", 64)}
	jetstream := audit.ArchiveDependency{ImportPath: "github.com/nats-io/nats.go/jetstream", ArchiveSHA256: strings.Repeat("3", 64), ExportSHA256: strings.Repeat("4", 64)}
	sources := []audit.BuildInput{{Path: "../nats.go/nats.go", SHA256: strings.Repeat("a", 64)}}
	if b == audit.Tagged {
		nats.ArchiveSHA256, nats.ExportSHA256 = strings.Repeat("5", 64), strings.Repeat("6", 64)
		jetstream.ArchiveSHA256, jetstream.ExportSHA256 = strings.Repeat("7", 64), strings.Repeat("8", 64)
		sources = []audit.BuildInput{
			{Path: "listener_storeaudit_generated.native/nats.go", SHA256: strings.Repeat("b", 64)},
			{Path: "listener_storeaudit_generated.native/storeaudit_native.go", SHA256: strings.Repeat("c", 64)},
		}
	}
	archives := []audit.BuildArchive{
		{ImportPath: nats.ImportPath, ImportMap: nats.ImportPath, ArchiveSHA256: nats.ArchiveSHA256, ExportSHA256: nats.ExportSHA256, Sources: sources},
		{ImportPath: jetstream.ImportPath, ImportMap: jetstream.ImportPath, ArchiveSHA256: jetstream.ArchiveSHA256, ExportSHA256: jetstream.ExportSHA256,
			Dependencies: []audit.ArchiveDependency{nats},
			Sources: []audit.BuildInput{
				{Path: "../nats.go/jetstream/api.go", SHA256: strings.Repeat("d", 64)},
				{Path: "../nats.go/jetstream/jetstream.go", SHA256: strings.Repeat("e", 64)},
			}},
	}
	for i, receipt := range nativeReceipts(b) {
		archives[i].CompileSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(receipt)))
	}
	return archives
}

func leaveOutTaggedImporter(t *testing.T, m *audit.BuildManifest) {
	t.Helper()
	m.Inputs.Roots[0].TaggedImporters = m.Inputs.Roots[0].TaggedImporters[:1]
	m.Roots[0].TaggedArchives = m.Roots[0].TaggedArchives[:1]
	prelink, err := audit.PrelinkIdentity(m.Inputs)
	if err != nil {
		t.Fatal(err)
	}
	m.Prelink = prelink
	if err := m.Validate(); err != nil {
		t.Fatalf("the rebound manifest is incoherent: %v", err)
	}
}

func nativeImportersBindTheirOwnBuild(t *testing.T, files audit.AttributionFiles, load func(audit.AttributionFiles) error) {
	changed := func(t *testing.T, change func(*testing.T, *audit.BuildManifest)) error {
		t.Helper()
		manifest, err := audit.ReadBuildManifest(files.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		change(t, manifest)
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		tampered := files
		tampered.Manifest = filepath.Join(t.TempDir(), "manifest.json")
		if err := os.WriteFile(tampered.Manifest, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return load(tampered)
	}
	if err := changed(t, func(*testing.T, *audit.BuildManifest) {}); err != nil {
		t.Fatalf("the unchanged manifest is refused: %v", err)
	}
	for _, row := range []struct {
		name   string
		change func(*testing.T, *audit.BuildManifest)
	}{
		{"the tagged build lacks its importer", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].TaggedArchives = m.Roots[0].TaggedArchives[:1]
		}},
		{"the original build lacks its importer", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].OriginalArchives = m.Roots[0].OriginalArchives[:1]
		}},
		{"the tagged build selects the original importer", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].TaggedArchives[1] = m.Roots[0].OriginalArchives[1]
		}},
		{"the original build selects the tagged importer", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].OriginalArchives[1] = m.Roots[0].TaggedArchives[1]
		}},
		{"the tagged importer has the original compile receipt", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].TaggedArchives[1].CompileSHA256 = m.Roots[0].OriginalArchives[1].CompileSHA256
		}},
		{"the tagged importer compiled against the original NATS archive", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].TaggedArchives[1].Dependencies[0].ArchiveSHA256 = m.Roots[0].OriginalArchives[0].ArchiveSHA256
		}},
		{"the tagged importer compiled against the original NATS export data", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].TaggedArchives[1].Dependencies[0].ExportSHA256 = m.Roots[0].OriginalArchives[0].ExportSHA256
		}},
		{"the tagged importer names no native dependency", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].TaggedArchives[1].Dependencies = nil
		}},
		{"the tagged importer omits a source", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].TaggedArchives[1].Sources = m.Roots[0].TaggedArchives[1].Sources[:1]
		}},
		{"the tagged importer has a generated source", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].TaggedArchives[1].Sources[1].Path = "generated/jetstream.go"
		}},
		{"the tagged importer has other source bytes", func(_ *testing.T, m *audit.BuildManifest) {
			m.Roots[0].TaggedArchives[1].Sources[1].SHA256 = strings.Repeat("9", 64)
		}},
		{"a rebound manifest leaves out the tagged importer", leaveOutTaggedImporter},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := changed(t, row.change); err == nil {
				t.Error("the manifest is accepted")
			}
		})
	}
	t.Run("the tagged build expects the original compile receipt", func(t *testing.T) {
		manifest, err := audit.ReadBuildManifest(files.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		manifest.Inputs.Roots[0].TaggedImporters[1] = manifest.Inputs.Roots[0].OriginalImporters[1]
		if _, err := audit.PrelinkIdentity(manifest.Inputs); err == nil {
			t.Error("the inputs have a pre-link identity")
		}
	})
}
