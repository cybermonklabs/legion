// Package statementprepare checks the analyzer's complete static SQL inventory against PostgreSQL.
package statementprepare

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqllint"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

// Manifest is the whole production census shared by every preparation partition.
type Manifest struct {
	Version int                      `json:"version"`
	Modules []string                 `json:"modules"`
	Files   []string                 `json:"files"`
	Sites   []sqlsites.StatementSite `json:"sites"`
}

// ModuleCount includes modules with no extracted static SQL.
type ModuleCount struct {
	Module      string
	Static      int
	Unresolved  int
	Unsupported int
}

// Partition assigns entire owned modules to one zero-based part of a complete run.
type Partition struct {
	Index int
	Count int
}

// Assignment identifies a module's unique partition and its complete inventory.
type Assignment struct {
	ModuleCount
	Partition int
}

// ManifestOf retains every site from the shared reader, independently of lint violations.
func ManifestOf(census *sqllint.Census) (*Manifest, error) {
	if census == nil || census.Set == nil {
		return nil, errors.New("statement inventory needs a census and its ownership reader")
	}
	manifest := &Manifest{Version: 1, Files: slices.Clone(census.Files), Sites: slices.Clone(census.Inventory)}
	for _, module := range census.Set.Modules {
		manifest.Modules = append(manifest.Modules, module.ID)
	}
	for _, site := range manifest.Sites {
		owner, err := census.Set.ModuleOf(site.Position.Filename)
		if err != nil {
			return nil, err
		}
		if site.Module != owner {
			return nil, fmt.Errorf("%s: file is owned by %s, not %s", SiteID(site), owner, site.Module)
		}
	}
	slices.Sort(manifest.Modules)
	slices.Sort(manifest.Files)
	slices.SortFunc(manifest.Sites, compareSites)
	if err := manifest.validate(); err != nil {
		return nil, err
	}
	return manifest, nil
}

// Encode writes the versioned manifest without changing any SQL or site metadata.
func (m *Manifest) Encode(out io.Writer) error {
	if err := m.validate(); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(m)
}

// Decode refuses inventories with unknown, duplicated or unreported sites.
func Decode(in io.Reader) (*Manifest, error) {
	var manifest Manifest
	decoder := json.NewDecoder(in)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return nil, fmt.Errorf("read statement inventory: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("statement inventory must contain exactly one JSON document: %v", err)
	}
	if err := manifest.validate(); err != nil {
		return nil, err
	}
	return &manifest, nil
}

func (m *Manifest) validate() error {
	if m.Version != 1 {
		return fmt.Errorf("statement inventory version %d is unsupported; want 1", m.Version)
	}
	modules := make(map[string]bool, len(m.Modules))
	for _, module := range m.Modules {
		if module == "" || modules[module] {
			return fmt.Errorf("statement inventory has an empty or duplicate module %q", module)
		}
		modules[module] = true
	}
	files := make(map[string]bool, len(m.Files))
	for _, name := range m.Files {
		if !fs.ValidPath(name) || files[name] {
			return fmt.Errorf("statement inventory has an invalid or duplicate checked file %q", name)
		}
		files[name] = true
	}
	seen := make(map[siteKey]bool, len(m.Sites))
	for _, site := range m.Sites {
		if !modules[site.Module] {
			return fmt.Errorf("%s: unknown module %q", SiteID(site), site.Module)
		}
		if !files[site.Position.Filename] {
			return fmt.Errorf("%s: site is not in the checked file inventory", SiteID(site))
		}
		if !site.Position.IsValid() || site.Position.Column < 1 || site.Position.Offset < 0 {
			return fmt.Errorf("%s: invalid source position", SiteID(site))
		}
		switch site.Kind {
		case "declaration", "inline", "execution":
		default:
			return fmt.Errorf("%s: unknown kind %q", SiteID(site), site.Kind)
		}
		switch site.Status {
		case "static":
		case "unresolved", "unsupported":
			if site.Detail == "" {
				return fmt.Errorf("%s: %s site has no explanation", SiteID(site), site.Status)
			}
		default:
			return fmt.Errorf("%s: unknown status %q", SiteID(site), site.Status)
		}
		key := keyOf(site)
		if seen[key] {
			return fmt.Errorf("duplicate inventory site: %s", SiteID(site))
		}
		seen[key] = true
	}
	return nil
}

// Counts returns a sorted census of every owned module, including empty modules.
func (m *Manifest) Counts() []ModuleCount {
	counts := make(map[string]ModuleCount, len(m.Modules))
	for _, module := range m.Modules {
		counts[module] = ModuleCount{Module: module}
	}
	for _, site := range m.Sites {
		count := counts[site.Module]
		switch site.Status {
		case "static":
			count.Static++
		case "unresolved":
			count.Unresolved++
		case "unsupported":
			count.Unsupported++
		}
		counts[site.Module] = count
	}
	result := make([]ModuleCount, 0, len(counts))
	for _, count := range counts {
		result = append(result, count)
	}
	slices.SortFunc(result, func(a, b ModuleCount) int { return cmp.Compare(a.Module, b.Module) })
	return result
}

// ParsePartition reads a zero-based index/count pair and refuses an incomplete partition.
func ParsePartition(value string) (Partition, error) {
	indexText, countText, found := strings.Cut(value, "/")
	index, indexErr := strconv.Atoi(indexText)
	count, countErr := strconv.Atoi(countText)
	partition := Partition{Index: index, Count: count}
	if !found || indexErr != nil || countErr != nil || !partition.valid() {
		return Partition{}, fmt.Errorf("invalid preparation partition %q; want zero-based index/count with 0 <= index < count", value)
	}
	return partition, nil
}

func (p Partition) valid() bool { return p.Count > 0 && p.Index >= 0 && p.Index < p.Count }

func partitionOf(module string, count int) int {
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(module))
	return int(uint64(hash.Sum32()) % uint64(count))
}

// Assignments reports the entire partition union from the one module inventory.
func (m *Manifest) Assignments(count int) []Assignment {
	if count <= 0 {
		return nil
	}
	counts := m.Counts()
	assignments := make([]Assignment, len(counts))
	for i, module := range counts {
		assignments[i] = Assignment{ModuleCount: module, Partition: partitionOf(module.Module, count)}
	}
	return assignments
}

// Select retains all sites of each module assigned to partition, never a SQL-text subset.
func (m *Manifest) Select(partition Partition) (*Manifest, error) {
	if !partition.valid() {
		return nil, fmt.Errorf("invalid preparation partition %d/%d", partition.Index, partition.Count)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	selected := &Manifest{Version: m.Version, Files: m.Files}
	for _, module := range m.Modules {
		if partitionOf(module, partition.Count) == partition.Index {
			selected.Modules = append(selected.Modules, module)
		}
	}
	for _, site := range m.Sites {
		if partitionOf(site.Module, partition.Count) == partition.Index {
			selected.Sites = append(selected.Sites, site)
		}
	}
	return selected, nil
}
