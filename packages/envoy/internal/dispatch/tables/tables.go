// Package tables reads Dispatch's table owners and the architecture notes that claim their code.
package tables

import (
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed records/*.yaml owners/*.yaml
var embedded embed.FS

// Record describes one table in the Dispatch schema.
type Record struct {
	Table           string    `yaml:"table"`
	Owner           string    `yaml:"owner"`
	Class           string    `yaml:"class"`
	Lifecycle       string    `yaml:"lifecycle"`
	Retire          string    `yaml:"retire,omitempty"`
	LifecycleReason string    `yaml:"lifecycle_reason,omitempty"`
	AsOf            string    `yaml:"as_of"`
	Triggers        []Trigger `yaml:"triggers,omitempty"`
	Functions       []string  `yaml:"functions,omitempty"`
	WrittenBy       []string  `yaml:"written_by,omitempty"`
	Readers         []Reader  `yaml:"readers,omitempty"`
	OverCensusLimit bool      `yaml:"over_census_limit,omitempty"`
	Measured        *Measured `yaml:"measured,omitempty"`
}

// Trigger describes the owning function and its effects, including effects through calls.
type Trigger struct {
	Name     string   `yaml:"name"`
	Function string   `yaml:"function"`
	Owner    string   `yaml:"owner"`
	Writes   []string `yaml:"writes,omitempty"`
	Notifies []string `yaml:"notifies,omitempty"`
}

type Reader struct {
	Package string `yaml:"package"`
	Reason  string `yaml:"reason"`
}

type Measured struct {
	Date   string `yaml:"date"`
	Source string `yaml:"source"`
}

type Owner struct {
	Owner     string   `yaml:"owner"`
	Functions []string `yaml:"functions,omitempty"`
	Views     []string `yaml:"views,omitempty"`
	Sequences []string `yaml:"sequences,omitempty"`
	Types     []string `yaml:"types,omitempty"`
}

// Set indexes table records, owner files, and the owners of each listed schema object.
// Modules are in note ID order.
type Set struct {
	Records        map[string]Record
	Owners         map[string]Owner
	FunctionOwners map[string]string
	ViewOwners     map[string]string
	SequenceOwners map[string]string
	TypeOwners     map[string]string
	Modules        []Module

	claims []claim
	stores func() map[string][]string
}

// FunctionWrites lists the tables each owned function can write, in table-name
// order. Owned functions with no writes are present with a nil slice.
func (s *Set) FunctionWrites() map[string][]string {
	functions := make(map[string][]string, len(s.FunctionOwners))
	for name := range s.FunctionOwners {
		functions[name] = nil
	}
	for table, record := range s.Records {
		for _, name := range record.WrittenBy {
			functions[name] = append(functions[name], table)
		}
	}
	for _, writes := range functions {
		slices.Sort(writes)
	}
	return functions
}

// Load reads the embedded records and owner files and the architecture notes in repo.
func Load(repo fs.FS) (*Set, error) {
	records, err := fs.Sub(embedded, "records")
	if err != nil {
		return nil, err
	}
	owners, err := fs.Sub(embedded, "owners")
	if err != nil {
		return nil, err
	}
	return LoadFS(repo, records, owners)
}

// LoadFS reads the notes from repo and the YAML files directly under records and owners.
func LoadFS(repo, records, owners fs.FS) (*Set, error) {
	set, err := LoadRecords(records, owners)
	if err != nil {
		return nil, err
	}
	if err := set.readModules(repo); err != nil {
		return nil, err
	}
	return set, nil
}

// LoadRecords reads table and schema-object owners without loading module notes.
func LoadRecords(records, owners fs.FS) (*Set, error) {
	set, err := loadOwners(owners)
	if err != nil {
		return nil, err
	}
	set.Records = map[string]Record{}
	if err := readYAMLFiles(records, "records", func(name string, record Record) error {
		if strings.TrimSpace(record.Table) == "" || name != record.Table+".yaml" {
			return fmt.Errorf("file name must be <table>.yaml for table %q", record.Table)
		}
		if err := record.validate(set.Owners); err != nil {
			return err
		}
		for _, name := range record.WrittenBy {
			if _, ok := set.FunctionOwners[name]; !ok {
				return fmt.Errorf("written_by function %q has no owner", name)
			}
		}
		set.Records[record.Table] = record
		return nil
	}); err != nil {
		return nil, err
	}
	return set, nil
}

// ReadFunctionOwners reads the function owner assignments without loading table records or notes.
func ReadFunctionOwners(owners fs.FS) (map[string]string, error) {
	set, err := loadOwners(owners)
	if err != nil {
		return nil, err
	}
	return set.FunctionOwners, nil
}

func loadOwners(owners fs.FS) (*Set, error) {
	set := &Set{
		Owners: map[string]Owner{}, FunctionOwners: map[string]string{}, ViewOwners: map[string]string{},
		SequenceOwners: map[string]string{}, TypeOwners: map[string]string{},
	}
	if err := readYAMLFiles(owners, "owners", func(name string, owner Owner) error {
		if strings.TrimSpace(owner.Owner) == "" || owner.Owner == "TODO" {
			return fmt.Errorf("invalid owner %q", owner.Owner)
		}
		if _, ok := set.Owners[owner.Owner]; ok {
			return fmt.Errorf("duplicate owner %q", owner.Owner)
		}
		if name != owner.Owner+".yaml" {
			return fmt.Errorf("file name must be %s.yaml", owner.Owner)
		}
		for _, list := range [...]struct {
			kind   string
			names  []string
			owners map[string]string
		}{
			{"function", owner.Functions, set.FunctionOwners},
			{"view", owner.Views, set.ViewOwners},
			{"sequence", owner.Sequences, set.SequenceOwners},
			{"type", owner.Types, set.TypeOwners},
		} {
			for _, object := range list.names {
				if previous, ok := list.owners[object]; ok {
					return fmt.Errorf("%s %q is already named in owners/%s.yaml", list.kind, object, previous)
				}
				list.owners[object] = owner.Owner
			}
		}
		set.Owners[owner.Owner] = owner
		return nil
	}); err != nil {
		return nil, err
	}
	return set, nil
}

func (r Record) validate(owners map[string]Owner) error {
	if r.Owner == "TODO" {
		return errors.New("owner is TODO")
	}
	if _, ok := owners[r.Owner]; !ok {
		return fmt.Errorf("owner %q has no owner file", r.Owner)
	}
	switch r.Class {
	case "entity", "log", "projection", "queue", "cursor", "backfill", "cache", "settings", "machinery":
	default:
		return fmt.Errorf("invalid class %q", r.Class)
	}
	switch r.Lifecycle {
	case "lasting":
	case "one-time":
		if strings.TrimSpace(r.Retire) == "" {
			return errors.New("one-time lifecycle needs a retire condition")
		}
	default:
		return fmt.Errorf("invalid lifecycle %q", r.Lifecycle)
	}
	if (r.Class == "backfill" || r.Class == "cursor") && strings.TrimSpace(r.LifecycleReason) == "" {
		return fmt.Errorf("class %q needs a lifecycle_reason", r.Class)
	}
	switch r.AsOf {
	case "shadowed", "machinery", "cut-read", "refused-under-cut":
	default:
		return fmt.Errorf("invalid as_of %q", r.AsOf)
	}
	for i, reader := range r.Readers {
		if strings.TrimSpace(reader.Package) == "" {
			return fmt.Errorf("readers entry %d needs a package", i+1)
		}
	}
	return nil
}

func readYAMLFiles[T any](dir fs.FS, label string, keep func(name string, value T) error) error {
	entries, err := fs.ReadDir(dir, ".")
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		value, err := decodeYAML[T](dir, name)
		if err == nil {
			err = keep(name, value)
		}
		if err != nil {
			return fmt.Errorf("%s/%s: %w", label, name, err)
		}
	}
	return nil
}

func decodeYAML[T any](dir fs.FS, name string) (T, error) {
	var value T
	file, err := dir.Open(name)
	if err != nil {
		return value, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&value); err != nil {
		return value, err
	}
	var extra yaml.Node
	switch err := decoder.Decode(&extra); {
	case err == nil:
		return value, errors.New("expected one YAML document")
	case errors.Is(err, io.EOF):
		return value, nil
	default:
		return value, err
	}
}
