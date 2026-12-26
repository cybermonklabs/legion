package pmdoc

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
)

var createStaged atomic.Bool

func CreateStagedForTest() (restore func()) {
	previous := createStaged.Swap(true)
	return func() { createStaged.Store(previous) }
}

func UseManifestForTest(manifest []byte) (restore func(), err error) {
	compiled, err := compileManifest(manifest)
	if err != nil {
		return nil, err
	}
	previous := active.Load()
	compiled.json = previous.json
	compiled.install()
	return previous.install, nil
}

func ManifestAsOfForTest(version int) ([]byte, error) {
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		return nil, fmt.Errorf("decode the manifest SchemaJSON serves: %w", err)
	}
	later := func(since int) bool { return since > version }
	value.Version = version
	value.Nodes = slices.DeleteFunc(value.Nodes, func(node BlockSchemaElement) bool { return later(node.Since) })
	value.Marks = slices.DeleteFunc(value.Marks, func(mark BlockSchemaElement) bool { return later(mark.Since) })
	value.Types = slices.DeleteFunc(value.Types, func(typ BlockTypeSchema) bool { return later(typ.Since) })
	for index := range value.Types {
		typ := &value.Types[index]
		typ.Attributes = slices.DeleteFunc(typ.Attributes, func(attr BlockAttribute) bool { return later(attr.Since) })
		for attrIndex := range typ.Attributes {
			attr := &typ.Attributes[attrIndex]
			attr.Choices = slices.DeleteFunc(slices.Clone(attr.Choices), func(choice string) bool {
				return later(attr.ChoiceVersions[choice].Since)
			})
			attr.ChoiceVersions = maps.Clone(attr.ChoiceVersions)
			maps.DeleteFunc(attr.ChoiceVersions, func(choice string, _ BlockElementVersions) bool {
				return !slices.Contains(attr.Choices, choice)
			})
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode the manifest as of version %d: %w", version, err)
	}
	return encoded, nil
}

func WaitingCopySchemaForTest(name string) (BlockSchema, error) {
	var value BlockSchema
	if err := json.Unmarshal(SchemaJSON(), &value); err != nil {
		return BlockSchema{}, fmt.Errorf("decode the manifest SchemaJSON serves: %w", err)
	}
	waiting := WaitingTypes()
	if len(waiting) != 1 {
		return BlockSchema{}, fmt.Errorf("the installed manifest makes %d types wait on a person, want exactly one", len(waiting))
	}
	at := slices.IndexFunc(value.Types, func(typ BlockTypeSchema) bool { return typ.Name == waiting[0] })
	if at < 0 {
		return BlockSchema{}, fmt.Errorf("the manifest SchemaJSON serves declares no type %q, which the installed manifest makes wait on a person", waiting[0])
	}
	copied := value.Types[at]
	copied.Name, copied.WaitsOnPerson = name, true
	value.Types[at].WaitsOnPerson = false
	for index := range value.Types {
		if value.Types[index].Name == readingType {
			value.Types[index].Parents = append(value.Types[index].Parents, name)
		}
	}
	value.Types = append(value.Types, copied)
	return value, nil
}

func BothWaitingSchemaForTest(name string) (BlockSchema, error) {
	waiting := WaitingTypes()
	value, err := WaitingCopySchemaForTest(name)
	if err != nil {
		return BlockSchema{}, err
	}
	at := slices.IndexFunc(value.Types, func(typ BlockTypeSchema) bool { return typ.Name == waiting[0] })
	value.Types[at].WaitsOnPerson = true
	return value, nil
}

func SetBlockSchemaForTest(value BlockSchema) (restore func(), err error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode test block schema: %w", err)
	}
	compiled, err := compileManifest(encoded)
	if err != nil {
		return nil, fmt.Errorf("test block schema: %w", err)
	}
	previous := active.Load()
	compiled.install()
	return previous.install, nil
}

func UseStagedBlockForTest(name string, creatable bool) (restore func(), err error) {
	var manifest map[string]any
	if err := json.Unmarshal(SchemaJSON(), &manifest); err != nil {
		return nil, fmt.Errorf("decode the embedded manifest: %w", err)
	}
	version, ok := manifest["version"].(float64)
	if !ok {
		return nil, errors.New("the embedded manifest declares no version")
	}
	types, ok := manifest["types"].([]any)
	if !ok {
		return nil, errors.New("the embedded manifest declares no types array")
	}
	staged := int(version) + 1
	creatableSince := staged + 1
	if creatable {
		creatableSince = staged
	}
	manifest["version"] = staged
	manifest["types"] = append(types, map[string]any{
		"name": name, "content": "block+", "render": "host", "attributes": map[string]any{},
		"since": staged, "creatable_since": creatableSince,
	})
	encoded, err := json.Marshal(manifest)
	if err != nil {
		return nil, fmt.Errorf("encode the manifest staging the typed block %q: %w", name, err)
	}
	return UseManifestForTest(encoded)
}
