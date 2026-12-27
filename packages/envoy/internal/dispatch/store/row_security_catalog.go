package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
)

const rowSecurityCatalogFormat = 1
const rowSecurityCatalogSearchPath = "pg_catalog, public"

var rowSecurityCatalogData string

var canonicalRowSecurityCatalog = sync.OnceValues(func() (*rowSecurityCatalog, error) {
	inputs, source, err := rowSecurityCatalogInputs(RowSecurityClasses)
	if err != nil {
		return nil, err
	}
	expected, err := decodeRowSecurityCatalog(rowSecurityCatalogData, source)
	if err != nil {
		return nil, err
	}
	if err := checkRowSecurityCatalogInputs(expected, RowSecurityClasses, inputs); err != nil {
		return nil, err
	}
	return expected, nil
})

type rowSecurityCatalog struct {
	Format        int
	PostgresMajor int
	SearchPath    string
	Source        string
	Fills         []string
	Relations     map[string]rowSecurityExpectedRelation
}

type rowSecurityExpectedRelation struct {
	Kind             string
	PartitionOf      string
	RowSecurity      bool
	ForceRowSecurity bool
	ViewDefinition   string
	ViewOptions      []string
	Columns          map[string]rowSecurityExpectedColumn
	Policies         map[string]keyPolicy
	PolicyTemplates  map[string]keyPolicyTemplate
	CheckName        string
	CheckSource      string
	Check            *keyConstraint
	ForeignKeys      map[string]rowSecurityExpectedForeignKey
}

type rowSecurityExpectedColumn struct {
	TypeSchema   string
	TypeName     string
	TypeModifier int32
}

type rowSecurityExpectedForeignKey struct {
	Metadata        RowSecurityForeignKey
	Original        keyConstraint
	CompositeName   string
	Composite       *keyConstraint
	UniqueIndexName string
	AddSQL          string
}

type rowSecurityCatalogInput struct {
	Metadata    RowSecurityMetadata
	ForeignKeys []RowSecurityForeignKey
	CheckName   string
	CheckSource string
}

type keyPolicyTemplate struct {
	Using []string
	Check []string
}

func bindExpectedPolicies(identifier string, want rowSecurityExpectedRelation) rowSecurityExpectedRelation {
	if len(want.PolicyTemplates) == 0 {
		return want
	}
	policies := maps.Clone(want.Policies)
	for policyName, template := range want.PolicyTemplates {
		policy := policies[policyName]
		if len(template.Using) != 0 {
			policy.Using = strings.Join(template.Using, identifier)
		}
		if len(template.Check) != 0 {
			policy.Check = strings.Join(template.Check, identifier)
		}
		policies[policyName] = policy
	}
	want.Policies = policies
	return want
}

func expectedRowSecurityCatalogRelation(classes RowSecurityList, catalog keyCatalog, name string) (rowSecurityExpectedRelation, error) {
	expected, err := canonicalRowSecurityCatalog()
	if err != nil {
		return rowSecurityExpectedRelation{}, err
	}
	_, classKey, ok := effectiveRowSecurityTable(classes, catalog, name)
	if !ok && name != "events_reader" {
		return rowSecurityExpectedRelation{}, keyNotHeld(name, "relation has no row security class")
	}
	relation, exists := expectedRelationFor(catalog, expected, name, classKey)
	if !exists {
		return rowSecurityExpectedRelation{}, keyNotHeld(name, "generated catalog expectation is absent")
	}
	return relation, nil
}

func expectedRowSecurityRelation(name string) (rowSecurityExpectedRelation, error) {
	expected, err := canonicalRowSecurityCatalog()
	if err != nil {
		return rowSecurityExpectedRelation{}, err
	}
	relation, exists := expected.Relations[name]
	if !exists {
		return rowSecurityExpectedRelation{}, keyNotHeld(name, "generated catalog expectation is absent")
	}
	return relation, nil
}

func rowSecurityCatalogInputs(classes RowSecurityList) (map[string]rowSecurityCatalogInput, string, error) {
	inputs := make(map[string]rowSecurityCatalogInput, len(classes))
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		input, err := rowSecurityCatalogInputFor(classes, name)
		if err != nil {
			return nil, "", err
		}
		inputs[name] = input
	}
	type sourceInput struct {
		Format     int
		Classes    RowSecurityList
		Inputs     map[string]rowSecurityCatalogInput
		Fills      []string
		ReaderSQL  string
		ReaderMask string
	}
	fills, err := rowSecurityCatalogFills(classes, rowSecurityKeyFills())
	if err != nil {
		return nil, "", err
	}
	readerSQL, err := readLoginSQL(classes, nil)
	if err != nil {
		return nil, "", fmt.Errorf("%w: canonical reader DDL is unavailable: %v", ErrKeysNotHeld, err)
	}
	readerMask, err := readerMaskDefinition(classes)
	if err != nil {
		return nil, "", fmt.Errorf("%w: canonical reader mask is unavailable: %v", ErrKeysNotHeld, err)
	}
	data, err := json.Marshal(sourceInput{rowSecurityCatalogFormat, classes, inputs, fills, readerSQL, readerMask})
	if err != nil {
		return nil, "", fmt.Errorf("encode row security catalog source: %w", err)
	}
	sum := sha256.Sum256(data)
	return inputs, hex.EncodeToString(sum[:]), nil
}

func rowSecurityCatalogInputFor(classes RowSecurityList, name string) (rowSecurityCatalogInput, error) {
	metadata, err := RowSecurityMetadataFor(classes, name)
	if err != nil {
		return rowSecurityCatalogInput{}, keyNotHeld(name, "canonical metadata is unavailable: "+err.Error())
	}
	if !slices.Equal(metadata.Columns, RowSecurityColumns(classes, name)) {
		return rowSecurityCatalogInput{}, keyNotHeld(name, "canonical metadata and protection columns disagree")
	}
	foreignKeys, err := RowSecurityForeignKeys(classes, name)
	if err != nil {
		return rowSecurityCatalogInput{}, keyNotHeld(name, "canonical foreign key metadata is unavailable: "+err.Error())
	}
	slices.SortFunc(foreignKeys, func(a, b RowSecurityForeignKey) int { return strings.Compare(a.Name, b.Name) })
	input := rowSecurityCatalogInput{Metadata: metadata, ForeignKeys: foreignKeys}
	table := classes[name]
	if table.Unkeyed {
		return rowSecurityCatalogInput{}, keyNotHeld(name, "key expansion is absent")
	}
	if table.Keyed() && !table.View {
		checkName, checkSource, ok := RowSecurityKeyCheck(classes, name)
		if !ok {
			checkName, checkSource = name+"_row_security_key_check", metadata.Complete
		}
		if table.PartitionOf == "" {
			input.CheckName = checkName
		}
		input.CheckSource = checkSource
		if strings.TrimSpace(metadata.Complete) == "" {
			return rowSecurityCatalogInput{}, keyNotHeld(name, "canonical diagnostic completeness source is absent")
		}
		if strings.TrimSpace(input.CheckSource) == "" {
			return rowSecurityCatalogInput{}, keyNotHeld(name, "canonical completeness CHECK source is absent")
		}
		if len(metadata.Columns) == 0 || len(metadata.Policies) == 0 {
			return rowSecurityCatalogInput{}, keyNotHeld(name, "canonical protection columns or request policies are absent")
		}
	}
	return input, nil
}

func rowSecurityCatalogFills(classes RowSecurityList, keyFills []keyFill) ([]string, error) {
	fills := make([]string, len(keyFills))
	filledTables := make(map[string]bool, len(keyFills))
	for i, fill := range keyFills {
		fills[i] = fill.table
		if fill.progress != "" {
			fills[i] = fill.progress
		}
		table, exists := classes[fill.table]
		if !exists || table.Unkeyed || table.View || table.PartitionOf != "" || table.Surface != "" && !table.Activated {
			return nil, keyNotHeld(fill.table, "key-fill inventory does not name an installed canonical base table")
		}
		if table.Keyed() {
			filledTables[fill.table] = true
		} else {
			if table.Class != RowSecurityServer || fill.progress == "" || fill.over == "" || fill.run == nil && strings.TrimSpace(fill.statement) == "" {
				return nil, keyNotHeld(fill.table, "source-capture fill lacks server metadata, progress, scan relation or work")
			}
			source, exists := classes[fill.over]
			if !exists || !source.Keyed() || source.Unkeyed || source.View || source.PartitionOf != "" || source.Surface != "" && !source.Activated {
				return nil, keyNotHeld(fill.table, "source-capture scan relation is not an installed canonical keyed base table")
			}
		}
	}
	slices.Sort(fills)
	if len(fills) == 0 || len(slices.Compact(slices.Clone(fills))) != len(fills) {
		return nil, fmt.Errorf("%w: canonical key-fill inventory is absent or repeats a relation", ErrKeysNotHeld)
	}
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if table.Keyed() && !table.View && table.PartitionOf == "" && !filledTables[name] {
			return nil, keyNotHeld(name, "keyed relation is absent from the canonical key-fill inventory")
		}
	}
	return fills, nil
}

func rowSecurityForeignKeyMetadataMatches(a, b RowSecurityForeignKey) bool {
	return a.Table == b.Table && a.Name == b.Name && a.Parent == b.Parent &&
		slices.Equal(a.Columns, b.Columns) && slices.Equal(a.ParentColumns, b.ParentColumns) &&
		a.OnUpdate == b.OnUpdate && a.OnDelete == b.OnDelete && a.Match == b.Match &&
		a.Deferrable == b.Deferrable && a.InitiallyDeferred == b.InitiallyDeferred && a.Validated == b.Validated &&
		slices.Equal(a.ProtectionColumns, b.ProtectionColumns) && slices.Equal(a.ParentProtectionColumns, b.ParentProtectionColumns) &&
		a.Eligible == b.Eligible && a.Reason == b.Reason
}

func checkRowSecurityCatalogInputs(expected *rowSecurityCatalog, classes RowSecurityList, inputs map[string]rowSecurityCatalogInput) error {
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		relation, exists := expected.Relations[name]
		if !exists {
			return keyNotHeld(name, "generated catalog expectation is absent")
		}
		table := classes[name]
		if relation.PartitionOf != table.PartitionOf || table.View != (relation.Kind == "v") {
			return keyNotHeld(name, "generated catalog relation kind or partition differs from canonical source")
		}
		if table.View {
			continue
		}
		input := inputs[name]
		if table.Keyed() {
			if len(relation.Columns) != len(input.Metadata.Columns) || relation.Check == nil {
				return keyNotHeld(name, "generated protection-column or CHECK expectation is incomplete")
			}
			for _, column := range input.Metadata.Columns {
				if _, exists := relation.Columns[column.Name]; !exists {
					return keyNotHeld(name, "generated protection column "+column.Name+" is absent")
				}
			}
			if table.PartitionOf == "" && (relation.CheckName != input.CheckName || relation.CheckSource != input.CheckSource) {
				return keyNotHeld(name, "generated completeness CHECK differs from canonical source")
			}
		}
		for _, policy := range input.Metadata.Policies {
			if _, exists := relation.Policies[policy.Name]; !exists {
				return keyNotHeld(name, "generated canonical policy "+policy.Name+" is absent")
			}
		}
		if table.PartitionOf == "" {
			if len(relation.ForeignKeys) != len(input.ForeignKeys) {
				return keyNotHeld(name, "generated original foreign-key inventory is incomplete")
			}
			for _, fk := range input.ForeignKeys {
				held, exists := relation.ForeignKeys[fk.Name]
				if !exists || !rowSecurityForeignKeyMetadataMatches(held.Metadata, fk) {
					return keyNotHeld(name, "generated original foreign key "+fk.Name+" is absent or differs from canonical metadata")
				}
			}
		}
	}
	if _, exists := expected.Relations["events_reader"]; !exists {
		return keyNotHeld("events_reader", "generated approved mask expectation is absent")
	}
	for name := range expected.Relations {
		if _, exists := classes[name]; !exists && name != "events_reader" {
			return keyNotHeld(name, "generated catalog contains an unclassed relation")
		}
	}
	keyFills := rowSecurityKeyFills()
	fills := make([]string, len(keyFills))
	for i, fill := range keyFills {
		fills[i] = fill.table
		if fill.progress != "" {
			fills[i] = fill.progress
		}
	}
	slices.Sort(fills)
	if !slices.Equal(expected.Fills, fills) {
		return fmt.Errorf("%w: generated key-fill inventory differs from canonical source", ErrKeysNotHeld)
	}
	return nil
}

func decodeRowSecurityCatalog(data, source string) (*rowSecurityCatalog, error) {
	if strings.TrimSpace(data) == "" {
		return nil, fmt.Errorf("%w: generated PostgreSQL 18 row security catalog is absent", ErrKeysNotHeld)
	}
	var expected rowSecurityCatalog
	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&expected); err != nil {
		return nil, fmt.Errorf("%w: decode generated row security catalog: %v", ErrKeysNotHeld, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("%w: generated row security catalog has trailing data", ErrKeysNotHeld)
	}
	if expected.Format != rowSecurityCatalogFormat || expected.PostgresMajor != 18 || expected.SearchPath != rowSecurityCatalogSearchPath || expected.Source == "" || expected.Source != source || len(expected.Relations) == 0 {
		return nil, fmt.Errorf("%w: generated row security catalog does not match this source version", ErrKeysNotHeld)
	}
	return &expected, nil
}
