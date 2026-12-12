package sourcetest

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

//go:embed testdata/rule_project_base.json
var ruleProjectBasePinJSON []byte

//go:embed testdata/rule_project_base_role.sql.txt
var ruleProjectBaseRoleSQL []byte

type ruleProjectMigrationPin struct {
	Commit string `json:"commit"`
	SHA256 string `json:"sha256"`
	Role   struct {
		Base   string `json:"base"`
		Head   string `json:"head"`
		SHA256 string `json:"sha256"`
	} `json:"role"`
	Versions []int `json:"versions"`
}

// RuleProjectMigrationSet holds the pure baseline migrations and every feature boundary of head.
// Base always retains the pinned role setup and excludes every feature migration.
type RuleProjectMigrationSet struct {
	Base         fs.FS
	BaseIdentity string
	Identity     string
	Features     []pgmigrate.Migration

	baseFiles map[string][]byte
	headFiles map[string][]byte
}

// TemplateKey keys a template database by the full migration-set identity and boundary.
func (s *RuleProjectMigrationSet) TemplateKey(boundary string) string {
	return fmt.Sprintf("rule-project:%s:%s:%s", s.BaseIdentity, s.Identity, boundary)
}

// Through returns the explicit migration directory for applying features through version over Base.
// Every pinned baseline file stays in the set so the runner reconciles all recorded baseline rows.
func (s *RuleProjectMigrationSet) Through(version int) (fs.FS, error) {
	if s == nil {
		return nil, fmt.Errorf("rule-project migration set is nil")
	}
	index := slices.IndexFunc(s.Features, func(migration pgmigrate.Migration) bool {
		return migration.Version == version
	})
	if index < 0 {
		return nil, fmt.Errorf("version %d is not one of the head's feature migrations", version)
	}
	files := fstest.MapFS{}
	for name, data := range s.baseFiles {
		files["migrations/"+name] = &fstest.MapFile{Data: data}
	}
	for _, migration := range s.Features[:index+1] {
		files["migrations/"+migration.Name] = &fstest.MapFile{Data: s.headFiles[migration.Name]}
	}
	return files, nil
}

// RuleProjectMigrationSets partitions head's migrations against the locally pinned required base.
func RuleProjectMigrationSets(head fs.FS) (*RuleProjectMigrationSet, error) {
	var pin ruleProjectMigrationPin
	if err := json.Unmarshal(ruleProjectBasePinJSON, &pin); err != nil {
		return nil, fmt.Errorf("parse pinned rule-project baseline metadata: %w", err)
	}
	return partitionRuleProjectMigrations(head, pin, ruleProjectBaseRoleSQL)
}

func partitionRuleProjectMigrations(head fs.FS, pin ruleProjectMigrationPin, roleBytes []byte) (*RuleProjectMigrationSet, error) {
	if len(pin.Versions) == 0 {
		return nil, fmt.Errorf("pinned rule-project baseline %s lists no baseline migrations", pin.Commit)
	}
	if pin.Role.Base == "" || pin.Role.Head == "" || pin.Role.SHA256 == "" {
		return nil, fmt.Errorf("pinned rule-project baseline %s lacks an explicit role mapping", pin.Commit)
	}
	migrations, err := pgmigrate.LoadBuilt(head, "migrations")
	if err != nil {
		return nil, fmt.Errorf("load head migrations: %w", err)
	}
	headByVersion := make(map[int]pgmigrate.Migration, len(migrations))
	headFiles := make(map[string][]byte, len(migrations))
	for _, migration := range migrations {
		headByVersion[migration.Version] = migration
		data, err := fs.ReadFile(head, "migrations/"+migration.Name)
		if err != nil {
			return nil, fmt.Errorf("read head migration %s: %w", migration.Name, err)
		}
		headFiles[migration.Name] = data
	}

	roleVersion, err := migrationFileVersion(pin.Role.Base)
	if err != nil {
		return nil, fmt.Errorf("parse pinned base role %s: %w", pin.Role.Base, err)
	}
	pinned := make(map[int]bool, len(pin.Versions))
	for _, version := range pin.Versions {
		if pinned[version] {
			return nil, fmt.Errorf("pinned rule-project baseline %s has duplicate baseline version %d", pin.Commit, version)
		}
		pinned[version] = true
	}
	if !pinned[roleVersion] {
		return nil, fmt.Errorf("pinned rule-project baseline %s omits base role version %d", pin.Commit, roleVersion)
	}

	headRoleVersion, err := migrationFileVersion(pin.Role.Head)
	if err != nil {
		return nil, fmt.Errorf("parse mapped role %s: %w", pin.Role.Head, err)
	}
	if pin.Role.Head != pin.Role.Base && pinned[headRoleVersion] {
		return nil, fmt.Errorf("mapped role %s collides with pinned baseline version %d", pin.Role.Head, headRoleVersion)
	}
	headRole, ok := headByVersion[headRoleVersion]
	if !ok || headRole.Name != pin.Role.Head || headRole.Checksum != pin.Role.SHA256 {
		return nil, fmt.Errorf("head does not hold the mapped role %s sha256:%s", pin.Role.Head, pin.Role.SHA256)
	}
	if pin.Role.Head == pin.Role.Base && pgmigrate.Checksum(roleBytes) != pin.Role.SHA256 {
		return nil, fmt.Errorf("local baseline role fixture does not match unmoved mapped role %s", pin.Role.Base)
	}

	baseFS := fstest.MapFS{}
	baseFiles := make(map[string][]byte, len(pin.Versions))
	baseNames := make([]string, 0, len(pin.Versions))
	baseChecksums := make(map[string]string, len(pin.Versions))
	for _, version := range pin.Versions {
		if version == roleVersion && pin.Role.Head != pin.Role.Base {
			if _, collision := headByVersion[version]; collision {
				return nil, fmt.Errorf("head still carries moved baseline role version %d alongside mapped role %s", version, pin.Role.Head)
			}
			baseFS["migrations/"+pin.Role.Base] = &fstest.MapFile{Data: roleBytes}
			baseFiles[pin.Role.Base] = roleBytes
			baseNames = append(baseNames, pin.Role.Base)
			baseChecksums[pin.Role.Base] = pgmigrate.Checksum(roleBytes)
			continue
		}
		migration, ok := headByVersion[version]
		if !ok {
			return nil, fmt.Errorf("head is missing pinned baseline version %d (%s)", version, pin.Commit)
		}
		data := headFiles[migration.Name]
		baseFS["migrations/"+migration.Name] = &fstest.MapFile{Data: data}
		baseFiles[migration.Name] = data
		baseNames = append(baseNames, migration.Name)
		baseChecksums[migration.Name] = migration.Checksum
	}
	slices.Sort(baseNames)
	baseSum := sha256.New()
	for _, name := range baseNames {
		baseSum.Write([]byte(name))
		baseSum.Write([]byte{0})
		baseSum.Write([]byte(baseChecksums[name]))
		baseSum.Write([]byte{'\n'})
	}
	baseIdentity := fmt.Sprintf("%x", baseSum.Sum(nil))
	if baseIdentity != pin.SHA256 {
		return nil, fmt.Errorf("head baseline identity %s does not match pinned %s (%s)", baseIdentity, pin.SHA256, pin.Commit)
	}

	var features []pgmigrate.Migration
	headSum := sha256.New()
	headSum.Write([]byte(baseIdentity))
	headSum.Write([]byte{'\n'})
	for _, migration := range migrations {
		if !pinned[migration.Version] {
			features = append(features, migration)
		}
		headSum.Write([]byte(migration.Name))
		headSum.Write([]byte{0})
		headSum.Write([]byte(migration.Checksum))
		headSum.Write([]byte{'\n'})
	}
	if len(features) == 0 {
		return nil, fmt.Errorf("head adds no feature migrations beyond pinned baseline %s", pin.Commit)
	}
	return &RuleProjectMigrationSet{
		Base:         baseFS,
		BaseIdentity: baseIdentity,
		Identity:     fmt.Sprintf("%x", headSum.Sum(nil)),
		Features:     features,
		baseFiles:    baseFiles,
		headFiles:    headFiles,
	}, nil
}

func migrationFileVersion(name string) (int, error) {
	digits, _, found := strings.Cut(name, "_")
	if !found || digits == "" {
		return 0, fmt.Errorf("migration file %q lacks a version prefix", name)
	}
	version, err := strconv.Atoi(digits)
	if err != nil || version <= 0 {
		return 0, fmt.Errorf("migration file %q has an invalid version prefix", name)
	}
	return version, nil
}
