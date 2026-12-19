package pgmigratetest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// SupersedeFixtureSchema names the form of a fixture's manifest, SupersedeFixture's JSON.
const SupersedeFixtureSchema = "supersede-fixture/v1"

// The pairs a fixture selects: the synthetic pair, SupersedeRowsFiles at versions above both
// trees' real migrations with SupersedeRowsCase, or a real N of the candidate's with the base's L
// and N's registered case (SelectSupersedePair).
const (
	SupersedeSynthetic = "synthetic"
	SupersedeReal      = "real"
)

// The histories a fixture prepares a database in: before-l, the base's migration-only program
// through the version before L, the seed in that form, then the head's, which skips L (history
// (b)); and from-empty, the head's migration-only program over the empty database, then the seed
// in N's form (history (c)).
const (
	SupersedeBeforeL   = "before-l"
	SupersedeFromEmpty = "from-empty"
)

// The variants of a fixture's builds, each one directory with its build record
// (SupersedeBuildRecordName). The old ones are the base's own code and real migrations:
// old-driver is its migration-only program, landed its server that holds L and not N (the L-only
// release), plain its server that holds neither, the synthetic pair's alone. head-driver is the
// candidate's migration-only program. For the synthetic pair, before is in every build, L in each
// but plain, and N in the head's alone; a real pair's builds hold no synthetic file, and its
// landed is the base's own build. head names the candidate's own application build, which the
// suites compile from the candidate's tree once SupersedeFixture.Files has been staged into it: it
// is staged, never built here.
const (
	SupersedeOldDriver  = "old-driver"
	SupersedeLanded     = "landed"
	SupersedePlain      = "plain"
	SupersedeHeadDriver = "head-driver"
	SupersedeHead       = "head"
)

// SupersedeFixture is one fixture's manifest: what select chose and read, and the identities a
// prepared database, a probe's answer and a build are cached under. Its JSON is the transport
// every caller reads, the Go suites through ReadSupersedeFixture, the browser suite and a fixture
// run's steps through the supersede-fixture command, and a cache key from its id and variants. Only
// NewSupersedeFixture and ReadSupersedeFixture make one whose case can be read (Case): the case's
// checksum is no member of SupersedeCase's JSON, so it travels here, beside the case's own text,
// and is held to that text again on every read.
type SupersedeFixture struct {
	Schema string `json:"schema"`
	// ID is the SHA-256, in hex, of the manifest's JSON with ID empty: any change to what it holds
	// moves it.
	ID string `json:"id"`
	// Pair is SupersedeSynthetic or SupersedeReal.
	Pair string `json:"pair"`
	// Base is the commit the candidate lands onto, whose code is the old side; Candidate is the
	// checkout select ran in, whose code is the head.
	Base      SupersedeSource `json:"base"`
	Candidate SupersedeSource `json:"candidate"`
	// BeforeVersion is the version of the migration before L in the base's set, which history (b)
	// migrates through with the base's runner; zero where L is the base's first.
	BeforeVersion int `json:"before_version"`
	// Landed is L and Superseding is N.
	Landed      SupersedeFile `json:"landed"`
	Superseding SupersedeFile `json:"superseding"`
	// Synthetic is the synthetic pair's three files, before, L and N, each name to its text; empty
	// for a real pair, whose files are the trees' own.
	Synthetic map[string]string `json:"synthetic,omitempty"`
	// CaseFile is the case the pair is prepared and checked with, as it travels; Case answers it read.
	CaseFile SupersedeCaseRecord `json:"case"`
	// SharedDifferences names the candidate's real forward files whose versions the base also holds
	// but whose whole forward text differs, in name order, including renamed files. A fresh head
	// database records the candidate's texts, which the base's reader may refuse for a cause no
	// supersede has, so the from-empty history refuses a fixture holding one.
	SharedDifferences []string `json:"shared_differences"`
	// Variants is the identity of each build the pair has (the variant constants but head): the
	// SHA-256 of what the build is made of, its source's commit, the identity of that source's real
	// migrations where the candidate's, the synthetic files it holds, its driver's source and its
	// commit stamp. A build directory's record carries it (VerifyBuild).
	Variants map[string]string `json:"variants"`

	// c is the case Case holds, read again and held to its checksum.
	c SupersedeCase
}

// SupersedeSource is one side's code: its full commit, the module its go.mod declares, the
// SupersedeMigrationsDigest of its real migrations, and, for the candidate, whether packages/envoy
// differed from its commit when select read it, so that the commit does not name all of its code.
type SupersedeSource struct {
	Commit     string `json:"commit"`
	Module     string `json:"module"`
	Migrations string `json:"migrations"`
	Dirty      bool   `json:"dirty,omitempty"`
}

// SupersedeFile is one migration of the pair: its version, its file's name and checksum, and the
// identity a runner records of it (pgmigrate.Migration.RecordedIdentity), written
// "<name> sha256:<hex>".
type SupersedeFile struct {
	Version  int    `json:"version"`
	Name     string `json:"name"`
	Checksum string `json:"checksum"`
	Recorded string `json:"recorded"`
}

// SupersedeCaseRecord is the case in transport: where it was read, its checksum, and its JSON text,
// the bytes of its file or SupersedeRowsCase's encoding, as a string, which JSON keeps byte for
// byte.
type SupersedeCaseRecord struct {
	Source   string `json:"source"`
	Checksum string `json:"checksum"`
	Text     string `json:"text"`
}

// SupersedeTree is what a selection reads of one side: its source identity (the Commit, the
// Module and Dirty: Migrations is filled from Migrations below), every file of its migrations
// directory by name, and the non-test Go files of its store package by name.
type SupersedeTree struct {
	Source     SupersedeSource
	Migrations map[string][]byte
	Store      map[string][]byte
}

// NewSupersedeFixture selects a fixture of base and candidate, before anything is built or any
// application starts. version nil selects the synthetic pair; any version, 0 among them, selects
// that real N alone (SelectSupersedePair, over cases), and a refusal never falls back to the
// synthetic pair. It refuses, naming the cause, a set pgmigrate.Load refuses, a store whose
// migration-only program cannot be built (checkSupersedeStoreAPI: the base's needs store.Open and
// Store.MigrateThrough, the candidate's those and Store.Migrate), and a set that already holds a
// synthetic file, whose versions then are no real set's: select before staging.
func NewSupersedeFixture(base, candidate SupersedeTree, version *int, cases fs.FS) (SupersedeFixture, error) {
	if err := checkSupersedeStoreAPI(base.Store, false); err != nil {
		return SupersedeFixture{}, fmt.Errorf("the base %s: %w", base.Source.Commit, err)
	}
	if err := checkSupersedeStoreAPI(candidate.Store, true); err != nil {
		return SupersedeFixture{}, fmt.Errorf("the candidate %s: %w", candidate.Source.Commit, err)
	}
	sets := map[string][]pgmigrate.Migration{}
	for _, side := range []struct {
		name string
		tree SupersedeTree
	}{{"base", base}, {"candidate", candidate}} {
		for name := range side.tree.Migrations {
			if isSupersedeRowsFile(name) {
				return SupersedeFixture{}, fmt.Errorf("the %s's migrations already hold %s, a synthetic supersede file: select before staging the fixture", side.name, name)
			}
		}
		set, err := pgmigrate.Load(migrationsFS(side.tree.Migrations), "migrations")
		if err != nil {
			return SupersedeFixture{}, fmt.Errorf("load the %s %s's migrations: %w", side.name, side.tree.Source.Commit, err)
		}
		sets[side.name] = set
	}
	f := SupersedeFixture{
		Schema: SupersedeFixtureSchema, Base: base.Source, Candidate: candidate.Source,
		SharedDifferences: []string{},
	}
	f.Base.Migrations = SupersedeMigrationsDigest(base.Migrations)
	f.Candidate.Migrations = SupersedeMigrationsDigest(candidate.Migrations)
	if differ := SupersedeSharedDifferences(sets["base"], sets["candidate"]); len(differ) > 0 {
		f.SharedDifferences = differ
	}
	if version == nil {
		names, err := SupersedeRowsNames(sets["base"], sets["candidate"])
		if err != nil {
			return SupersedeFixture{}, err
		}
		files := SupersedeRowsFiles(names[0], names[1], names[2])
		fixture, err := pgmigrate.Load(identitySet(files), "migrations")
		if err != nil {
			return SupersedeFixture{}, fmt.Errorf("load the synthetic supersede files: %w", err)
		}
		// The sets the builds embed: the candidate's with before, L and N, and the base's with before
		// and L.
		for _, built := range []struct {
			name  string
			tree  map[string][]byte
			holds []string
		}{{"candidate", candidate.Migrations, names[:]}, {"base", base.Migrations, names[:2]}} {
			withFiles := maps.Clone(built.tree)
			for _, name := range built.holds {
				withFiles[name] = []byte(files[name])
			}
			if _, err := pgmigrate.Load(migrationsFS(withFiles), "migrations"); err != nil {
				return SupersedeFixture{}, fmt.Errorf("load the %s's migrations with the synthetic files %v: %w", built.name, built.holds, err)
			}
		}
		f.Pair, f.Synthetic, f.c = SupersedeSynthetic, files, SupersedeRowsCase()
		f.BeforeVersion, f.Landed, f.Superseding = fixture[0].Version, fileOf(fixture[1]), fileOf(fixture[2])
		f.CaseFile = SupersedeCaseRecord{Source: SupersedeSynthetic, Checksum: f.c.checksum, Text: string(f.c.text)}
	} else {
		pair, err := SelectSupersedePair(sets["base"], sets["candidate"], *version, cases)
		if err != nil {
			return SupersedeFixture{}, err
		}
		f.Pair, f.c = SupersedeReal, pair.Case
		f.BeforeVersion, f.Landed, f.Superseding = pair.Before, fileOf(pair.Landed), fileOf(pair.Superseding)
		f.CaseFile = SupersedeCaseRecord{Source: "supersede_cases/" + supersedeCaseFile(pair.Superseding), Checksum: f.c.checksum, Text: string(f.c.text)}
	}
	f.Variants = f.variantIdentities()
	id, err := f.identity()
	if err != nil {
		return SupersedeFixture{}, err
	}
	f.ID = id
	return f, nil
}

// ReadSupersedeFixture reads a manifest's JSON and holds it to what NewSupersedeFixture made: its
// schema, its id, its case's checksum over the case's text and that text to a case (the synthetic
// case's encoding, or a real case's form, parseSupersedeCase), the synthetic files to
// SupersedeRowsFiles at their own names and to the pair's versions and identities, and each
// variant's identity. A manifest that fails any of them is refused, naming what failed.
func ReadSupersedeFixture(text []byte) (SupersedeFixture, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	var f SupersedeFixture
	if err := decoder.Decode(&f); err != nil {
		return SupersedeFixture{}, fmt.Errorf("the supersede fixture's manifest is no manifest: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return SupersedeFixture{}, fmt.Errorf("the supersede fixture's manifest is no manifest: it holds more than one JSON value")
	}
	if f.Schema != SupersedeFixtureSchema {
		return SupersedeFixture{}, fmt.Errorf("the supersede fixture's manifest is of the schema %q, want %q", f.Schema, SupersedeFixtureSchema)
	}
	if id, err := f.identity(); err != nil || id != f.ID {
		return SupersedeFixture{}, fmt.Errorf("the supersede fixture's manifest names the id %s, and what it holds is %s (%v): it changed after select made it", f.ID, id, err)
	}
	if sum := sum(f.CaseFile.Text); sum != f.CaseFile.Checksum {
		return SupersedeFixture{}, fmt.Errorf("the supersede fixture's case %s names the checksum %s, and its text is %s", f.CaseFile.Source, f.CaseFile.Checksum, sum)
	}
	switch f.Pair {
	case SupersedeSynthetic:
		c := SupersedeRowsCase()
		if f.CaseFile.Source != SupersedeSynthetic || f.CaseFile.Text != string(c.text) {
			return SupersedeFixture{}, fmt.Errorf("the synthetic fixture's case is %s %s, not SupersedeRowsCase's %s", f.CaseFile.Source, f.CaseFile.Checksum, c.checksum)
		}
		f.c = c
		if err := f.checkSyntheticFiles(); err != nil {
			return SupersedeFixture{}, err
		}
	case SupersedeReal:
		if len(f.Synthetic) > 0 {
			return SupersedeFixture{}, fmt.Errorf("the real fixture of %s holds synthetic files", f.Superseding.Name)
		}
		superseding := pgmigrate.Migration{Version: f.Superseding.Version, Name: f.Superseding.Name}
		if want := "supersede_cases/" + supersedeCaseFile(superseding); f.CaseFile.Source != want {
			return SupersedeFixture{}, fmt.Errorf("the real fixture of %s reads its case from %s, want %s", f.Superseding.Name, f.CaseFile.Source, want)
		}
		c, err := parseSupersedeCase(f.CaseFile.Source, superseding, []byte(f.CaseFile.Text))
		if err != nil {
			return SupersedeFixture{}, err
		}
		f.c = c
	default:
		return SupersedeFixture{}, fmt.Errorf("the supersede fixture's pair is %q, want %q or %q", f.Pair, SupersedeSynthetic, SupersedeReal)
	}
	if want := f.variantIdentities(); !maps.Equal(f.Variants, want) {
		return SupersedeFixture{}, fmt.Errorf("the supersede fixture's variants are %v, and what it holds makes %v", f.Variants, want)
	}
	return f, nil
}

// checkSyntheticFiles holds the synthetic files to SupersedeRowsFiles at their own names, in
// version order, and to the pair's versions and identities.
func (f SupersedeFixture) checkSyntheticFiles() error {
	set, err := pgmigrate.LoadBuilt(identitySet(f.Synthetic), "migrations")
	if err != nil {
		return fmt.Errorf("load the synthetic fixture's files: %w", err)
	}
	if len(set) != 3 {
		return fmt.Errorf("the synthetic fixture's %d files %v load as %d forward migrations, want before, L and N", len(f.Synthetic), slices.Sorted(maps.Keys(f.Synthetic)), len(set))
	}
	if want := SupersedeRowsFiles(set[0].Name, set[1].Name, set[2].Name); !maps.Equal(f.Synthetic, want) {
		return fmt.Errorf("the synthetic fixture's files %v are not SupersedeRowsFiles at those names", slices.Sorted(maps.Keys(f.Synthetic)))
	}
	if f.BeforeVersion != set[0].Version || f.Landed != fileOf(set[1]) || f.Superseding != fileOf(set[2]) {
		return fmt.Errorf("the synthetic fixture names before %d, L %+v and N %+v, and its files are %d, %+v and %+v",
			f.BeforeVersion, f.Landed, f.Superseding, set[0].Version, fileOf(set[1]), fileOf(set[2]))
	}
	return nil
}

// identity is the SHA-256 of f's JSON with ID empty.
func (f SupersedeFixture) identity() (string, error) {
	f.ID = ""
	text, err := json.Marshal(f)
	if err != nil {
		return "", fmt.Errorf("encode the supersede fixture: %w", err)
	}
	return pgmigrate.Checksum(text), nil
}

// Encode is the manifest's JSON, one member to a line.
func (f SupersedeFixture) Encode() ([]byte, error) {
	text, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode the supersede fixture: %w", err)
	}
	return append(text, '\n'), nil
}

// Case is the fixture's case, with its checksum. It is the zero case unless NewSupersedeFixture or
// ReadSupersedeFixture made f.
func (f SupersedeFixture) Case() SupersedeCase { return f.c }

// History is the history name selects, SupersedeBeforeL or SupersedeFromEmpty, of the fixture's
// case at the base's versions before L and of L. The from-empty history refuses a fixture whose
// shared real versions have different forward text, naming the candidate's files: there the
// base's reader may refuse that text for a cause no supersede has.
func (f SupersedeFixture) History(name string) (SupersedeHistory, error) {
	if f.c.checksum == "" {
		return SupersedeHistory{}, errors.New("the supersede fixture was not read with NewSupersedeFixture or ReadSupersedeFixture")
	}
	_, pending, empty := f.c.Histories(f.BeforeVersion, f.Landed.Version)
	switch name {
	case SupersedeBeforeL:
		return pending, nil
	case SupersedeFromEmpty:
		if len(f.SharedDifferences) > 0 {
			return SupersedeHistory{}, fmt.Errorf("the history %s: the candidate's real forward migration files %v have different text at versions the base %s and the candidate %s share: a fresh head database records the candidate's texts of them, which the base's reader may refuse for a cause no supersede has",
				name, f.SharedDifferences, f.Base.Commit, f.Candidate.Commit)
		}
		return empty, nil
	default:
		return SupersedeHistory{}, fmt.Errorf("the history %q is none of %s and %s", name, SupersedeBeforeL, SupersedeFromEmpty)
	}
}

// BuiltVariants are the variants the pair of f builds, in the order a build of them all makes
// them: every variant but head, and plain for the synthetic pair alone, since a real pair's base
// holds L and no release without L of it exists.
func (f SupersedeFixture) BuiltVariants() []string {
	if f.Pair == SupersedeSynthetic {
		return []string{SupersedeOldDriver, SupersedeHeadDriver, SupersedeLanded, SupersedePlain}
	}
	return []string{SupersedeOldDriver, SupersedeHeadDriver, SupersedeLanded}
}

// Holds are the names of the synthetic files variant holds, in version order: none for a real
// pair. It refuses a variant no pair of f's kind has.
func (f SupersedeFixture) Holds(variant string) ([]string, error) {
	if variants := f.BuiltVariants(); !slices.Contains(variants, variant) && variant != SupersedeHead {
		return nil, fmt.Errorf("the %s fixture has no variant %q: it has %s and %s", f.Pair, variant, strings.Join(variants, ", "), SupersedeHead)
	}
	if f.Pair == SupersedeReal {
		return nil, nil
	}
	names := []string{f.syntheticName(f.BeforeVersion), f.Landed.Name, f.Superseding.Name}
	switch variant {
	case SupersedePlain:
		return names[:1], nil
	case SupersedeOldDriver, SupersedeLanded:
		return names[:2], nil
	default:
		return names, nil
	}
}

// Files are the synthetic files variant holds, each name to its text (Holds), as a build's overlay
// or an explicit staging adds them to a migrations directory.
func (f SupersedeFixture) Files(variant string) (map[string]string, error) {
	names, err := f.Holds(variant)
	if err != nil {
		return nil, err
	}
	files := make(map[string]string, len(names))
	for _, name := range names {
		files[name] = f.Synthetic[name]
	}
	return files, nil
}

// SupersedeFileState is what a migrations directory holds of one synthetic file of a fixture,
// against the files one variant holds (SupersedeFixture.StagedFiles).
type SupersedeFileState int

// The states of a synthetic file in a migrations directory.
const (
	// SupersedeFileAbsent is a file the variant holds and the directory does not.
	SupersedeFileAbsent SupersedeFileState = iota + 1
	// SupersedeFilePresent is a file the variant holds and the directory holds with the
	// fixture's text.
	SupersedeFilePresent
	// SupersedeFileOtherText is a file the variant holds and the directory holds with other text.
	SupersedeFileOtherText
	// SupersedeFileNotHeld is a file the variant does not hold and the directory holds, with any
	// text.
	SupersedeFileNotHeld
)

// SupersedeStagedFile is one synthetic file of a fixture as a migrations directory holds it: its
// name, the fixture's text of it and its state.
type SupersedeStagedFile struct {
	Name  string
	Text  string
	State SupersedeFileState
}

// StagedFiles classifies each synthetic file of f, in name order, against held, the files one
// variant holds (Files), and files, a migrations directory's files by name
// (SupersedeMigrationFiles). A synthetic file that neither holds is left out, as is every real
// migration. It reads no directory and writes, adds or refuses nothing: what each state calls for
// is the caller's, as stage writes an absent file, Build adds it to its overlay and the two-build
// suite refuses it.
func (f SupersedeFixture) StagedFiles(held map[string]string, files map[string][]byte) []SupersedeStagedFile {
	var staged []SupersedeStagedFile
	for _, name := range slices.Sorted(maps.Keys(f.Synthetic)) {
		text, there := files[name]
		want, holds := held[name]
		file := SupersedeStagedFile{Name: name, Text: f.Synthetic[name]}
		switch {
		case !holds && !there:
			continue
		case !holds:
			file.State = SupersedeFileNotHeld
		case !there:
			file.State = SupersedeFileAbsent
		case string(text) != want:
			file.State = SupersedeFileOtherText
		default:
			file.State = SupersedeFilePresent
		}
		staged = append(staged, file)
	}
	return staged
}

// Source is the side whose code variant is built from: the base for the old variants, the
// candidate for head-driver and head.
func (f SupersedeFixture) Source(variant string) SupersedeSource {
	if variant == SupersedeHeadDriver || variant == SupersedeHead {
		return f.Candidate
	}
	return f.Base
}

func (f SupersedeFixture) syntheticName(version int) string {
	for name := range f.Synthetic {
		if strings.HasPrefix(name, fmt.Sprint(version)+"_") {
			return name
		}
	}
	return ""
}

// variantIdentities are the identities Variants holds, made from what f holds. The source-identity
// scheme is part of each key, so a cached build whose stamp came from the expected commit cannot
// stand in for one whose stamp comes from its source.
func (f SupersedeFixture) variantIdentities() map[string]string {
	identities := map[string]string{}
	for _, variant := range f.BuiltVariants() {
		source := f.Source(variant)
		var parts strings.Builder
		fmt.Fprintf(&parts, "supersede-fixture source-identity archive-or-checkout/v1\nvariant %s\nsource %s\n", variant, source.Commit)
		if variant == SupersedeHeadDriver {
			fmt.Fprintf(&parts, "migrations %s\n", source.Migrations)
		}
		holds, _ := f.Holds(variant)
		for _, name := range holds {
			fmt.Fprintf(&parts, "holds %s sha256:%s\n", name, sum(f.Synthetic[name]))
		}
		switch variant {
		case SupersedeOldDriver, SupersedeHeadDriver:
			fmt.Fprintf(&parts, "driver sha256:%s\n", sum(supersedeDriverSource(source.Module, variant == SupersedeHeadDriver)))
		default:
			fmt.Fprintf(&parts, "stamp %s\n", source.Commit)
		}
		identities[variant] = sum(parts.String())
	}
	return identities
}

// SupersedeBuild is how one variant's go build runs: in Dir, of Target, with Flags before the
// target and Env as the go command's whole environment, writing Binary into the variant's
// directory. Commit is the identity read from that source, not the fixture's expected commit.
// A Go test hands the build to cmdtest.BuildCommand; the supersede-fixture command runs go build
// -o itself and records Commit beside its output.
type SupersedeBuild struct {
	Dir    string
	Target string
	Flags  []string
	Env    []string
	Binary string
	Commit string
}

// Build answers variant's build over tree, the packages/envoy of the variant's source (Source: an
// extracted base, ExtractSupersedeSource, or the candidate's checkout), with scratch, an empty
// directory of the caller's own, holding its overlay. It refuses a tree whose go.mod declares
// another module than select read, whose real migrations are not the ones select read, or whose
// store cannot build the driver; a synthetic file the variant does not hold that the tree holds;
// and one it holds that the tree holds with other text. A file the variant holds that the tree
// already holds with the same text, as after an explicit staging, is read from the tree; every
// other one, and the driver's source, the overlay adds (WriteSupersedeOverlay). A server is stamped
// with the source tree's own commit, from the extracted archive's COMMIT or the checkout's HEAD,
// not Source's expected commit. A real pair's landed is the base's own build, which no fixture
// build makes again: Build refuses it.
func (f SupersedeFixture) Build(variant, tree, scratch string) (SupersedeBuild, error) {
	held, err := f.Files(variant)
	if err != nil {
		return SupersedeBuild{}, err
	}
	if variant == SupersedeHead {
		return SupersedeBuild{}, fmt.Errorf("the %s variant is the candidate's own application build: stage its files and build it as the suite does", SupersedeHead)
	}
	if f.Pair == SupersedeReal && variant == SupersedeLanded {
		return SupersedeBuild{}, fmt.Errorf("a real pair's %s release is the base %s's own ordinary build, unchanged", SupersedeLanded, f.Base.Commit)
	}
	tree, err = filepath.Abs(tree)
	if err != nil {
		return SupersedeBuild{}, err
	}
	source := f.Source(variant)
	goMod, err := os.ReadFile(filepath.Join(tree, "go.mod"))
	if err != nil {
		return SupersedeBuild{}, fmt.Errorf("read the %s tree's go.mod: %w", variant, err)
	}
	if module, err := SupersedeModulePath(goMod); err != nil || module != source.Module {
		return SupersedeBuild{}, fmt.Errorf("the %s tree %s declares the module %q (%v), and select read %q from %s", variant, tree, module, err, source.Module, source.Commit)
	}
	migrations := filepath.Join(tree, filepath.FromSlash(SupersedeStoreMigrations))
	files, err := SupersedeMigrationFiles(os.DirFS(migrations), ".")
	if err != nil {
		return SupersedeBuild{}, fmt.Errorf("read the %s tree's migrations: %w", variant, err)
	}
	add := map[string]string{}
	for _, file := range f.StagedFiles(held, files) {
		switch file.State {
		case SupersedeFileNotHeld:
			return SupersedeBuild{}, fmt.Errorf("the %s tree holds the synthetic file %s, which the %s build does not hold", variant, file.Name, variant)
		case SupersedeFileOtherText:
			return SupersedeBuild{}, fmt.Errorf("the %s tree holds %s with other text than the fixture's", variant, file.Name)
		case SupersedeFileAbsent:
			add[filepath.Join(migrations, file.Name)] = file.Text
		}
	}
	for name := range f.Synthetic {
		delete(files, name)
	}
	if digest := SupersedeMigrationsDigest(files); digest != source.Migrations {
		return SupersedeBuild{}, fmt.Errorf("the %s tree's real migrations digest to %s, and select read %s at %s: build from the tree select read", variant, digest, source.Migrations, source.Commit)
	}
	commit, err := supersedeSourceCommit(tree)
	if err != nil {
		return SupersedeBuild{}, fmt.Errorf("the %s build: %w", variant, err)
	}
	head := variant == SupersedeHeadDriver
	build := SupersedeBuild{Dir: tree, Target: "./cmd/dispatch", Binary: "envoy-dispatch", Commit: commit}
	switch variant {
	case SupersedeOldDriver, SupersedeHeadDriver:
		store, err := SupersedeStoreFiles(tree)
		if err != nil {
			return SupersedeBuild{}, fmt.Errorf("the %s tree: %w", variant, err)
		}
		if err := checkSupersedeStoreAPI(store, head); err != nil {
			return SupersedeBuild{}, fmt.Errorf("the %s tree: %w", variant, err)
		}
		pkg := supersedeOldDriverPackage
		if head {
			pkg = supersedeHeadDriverPackage
		}
		add[filepath.Join(tree, filepath.FromSlash(pkg), "main.go")] = supersedeDriverSource(source.Module, head)
		build.Target, build.Binary = "./"+pkg, SupersedeDriverBinary
	default:
		build.Flags = []string{"-ldflags", "-X main.buildCommit=" + build.Commit}
	}
	if len(add) > 0 {
		writeOverlay := WriteSupersedeOverlay
		if head {
			writeOverlay = WriteSupersedeCandidateOverlay
		}
		overlay, err := writeOverlay(scratch, add)
		if err != nil {
			return SupersedeBuild{}, fmt.Errorf("the %s build: %w", variant, err)
		}
		build.Flags = append([]string{"-overlay", overlay}, build.Flags...)
	}
	build.Env, err = supersedeTreeEnv(tree, os.Environ())
	if err != nil {
		return SupersedeBuild{}, fmt.Errorf("the %s build: %w", variant, err)
	}
	return build, nil
}

// SupersedeBuildRecordName is the file a variant's directory holds its build record in, written
// last, so a directory that holds it is complete. An ordinary build's directory holds none: a
// COMMIT alone is never a fixture's build.
const SupersedeBuildRecordName = "SUPERSEDE_FIXTURE.json"

// supersedeBuildSchema names the form of a build record.
const supersedeBuildSchema = "supersede-fixture-build/v1"

// SupersedeBuildRecord says what one variant's directory holds: the variant and its identity
// (SupersedeFixture.Variants), the commit its code is, the synthetic files it holds, the fixture
// whose select made it, when its build started and how long it took, and the SHA-256 of every
// other file the directory holds, by its slash-separated path. VerifyBuild holds a directory to it.
type SupersedeBuildRecord struct {
	Schema   string            `json:"schema"`
	Variant  string            `json:"variant"`
	Identity string            `json:"identity"`
	Commit   string            `json:"commit"`
	Holds    []string          `json:"holds"`
	Fixture  string            `json:"fixture"`
	Started  time.Time         `json:"started"`
	Seconds  float64           `json:"seconds"`
	Files    map[string]string `json:"files"`
}

// NewBuildRecord is the record of variant's build, begun at started, before its files are hashed.
// commit is the observed source identity (Build's Commit, or an ordinary build's own COMMIT),
// which VerifyBuild compares with the fixture's expected identity.
func (f SupersedeFixture) NewBuildRecord(variant, commit string, started time.Time) (SupersedeBuildRecord, error) {
	holds, err := f.Holds(variant)
	if err != nil {
		return SupersedeBuildRecord{}, err
	}
	identity, ok := f.Variants[variant]
	if !ok {
		return SupersedeBuildRecord{}, fmt.Errorf("the %s fixture builds no variant %q", f.Pair, variant)
	}
	if holds == nil {
		holds = []string{}
	}
	return SupersedeBuildRecord{
		Schema: supersedeBuildSchema, Variant: variant, Identity: identity, Commit: commit,
		Holds: holds, Fixture: f.ID, Started: started.UTC(), Seconds: time.Since(started).Seconds(),
	}, nil
}

// WriteSupersedeBuildRecord hashes every file of dir into record and writes it, last, as dir's
// SupersedeBuildRecordName, through a file of its own renamed into place, so no reader sees part of
// it. It refuses a directory that holds anything but regular files and directories.
func WriteSupersedeBuildRecord(dir string, record SupersedeBuildRecord) error {
	files, err := hashBuildFiles(dir)
	if err != nil {
		return err
	}
	record.Files = files
	text, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the %s build record: %w", record.Variant, err)
	}
	part := filepath.Join(dir, SupersedeBuildRecordName+".part")
	if err := os.WriteFile(part, append(text, '\n'), 0o644); err != nil {
		return fmt.Errorf("write the %s build record: %w", record.Variant, err)
	}
	return os.Rename(part, filepath.Join(dir, SupersedeBuildRecordName))
}

// VerifyBuild holds dir, one variant's directory, to its record and the record to f: the variant,
// its identity, its commit and the synthetic files it holds are f's, every file of dir but the
// record is one the record names, with its SHA-256, and no file it names is missing; and dir holds
// what a suite runs of the variant (requireBuildParts). It answers the record. A directory with no
// record, as an ordinary build's is, is refused.
func (f SupersedeFixture) VerifyBuild(dir, variant string) (SupersedeBuildRecord, error) {
	text, err := os.ReadFile(filepath.Join(dir, SupersedeBuildRecordName))
	if errors.Is(err, fs.ErrNotExist) {
		return SupersedeBuildRecord{}, fmt.Errorf("%s holds no %s: it is no complete %s build of a supersede fixture, whatever its COMMIT says", dir, SupersedeBuildRecordName, variant)
	}
	if err != nil {
		return SupersedeBuildRecord{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	var record SupersedeBuildRecord
	if err := decoder.Decode(&record); err != nil {
		return SupersedeBuildRecord{}, fmt.Errorf("%s's build record is no record: %w", dir, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return SupersedeBuildRecord{}, fmt.Errorf("%s's build record holds more than one JSON value or trailing invalid data (%v)", dir, err)
	}
	want, err := f.NewBuildRecord(variant, f.Source(variant).Commit, record.Started)
	if err != nil {
		return SupersedeBuildRecord{}, err
	}
	if record.Schema != want.Schema || record.Variant != want.Variant || record.Identity != want.Identity || record.Commit != want.Commit || !slices.Equal(record.Holds, want.Holds) {
		return SupersedeBuildRecord{}, fmt.Errorf("%s is the %s build %s of commit %s holding %v, and the fixture %s wants the %s build %s of commit %s holding %v",
			dir, record.Variant, record.Identity, record.Commit, record.Holds, f.ID, want.Variant, want.Identity, want.Commit, want.Holds)
	}
	files, err := hashBuildFiles(dir)
	if err != nil {
		return SupersedeBuildRecord{}, err
	}
	if !maps.Equal(files, record.Files) {
		var changed []string
		for name := range files {
			if record.Files[name] != files[name] {
				changed = append(changed, name)
			}
		}
		for name := range record.Files {
			if _, ok := files[name]; !ok {
				changed = append(changed, name+" (missing)")
			}
		}
		slices.Sort(changed)
		return SupersedeBuildRecord{}, fmt.Errorf("%s's files differ from its build record: %s", dir, strings.Join(changed, ", "))
	}
	if err := f.requireBuildParts(dir, variant, files); err != nil {
		return SupersedeBuildRecord{}, err
	}
	return record, nil
}

// SupersedeServerParts are what a server variant's directory holds that a two-build suite reads,
// laid out as the ordinary build lays them out (build-dispatch-build.sh): each a file, or, with a
// trailing "/", a directory that holds at least one. The two-build harness holds every previous
// build to the same list (openBuild in cmd/dispatch/twobuild_harness_test.go).
var SupersedeServerParts = []string{
	"COMMIT", "envoy-dispatch", "dispatch.js", "web/index.html", "pmdoc/testdata/corpus/", "pmdoc/schema/blocks.json",
	"text/testdata/dispatch-text-references.json", "text/testdata/dispatch-href-references.json",
}

// requireBuildParts holds dir, whose files by path are files, to what a suite runs of variant: a
// driver's executable supersede-migrate; a server's executable envoy-dispatch, every one of
// SupersedeServerParts, and a COMMIT naming the base. A record that names none of them, as an empty
// directory's would, is no build.
func (f SupersedeFixture) requireBuildParts(dir, variant string, files map[string]string) error {
	binary, parts := SupersedeDriverBinary, []string{SupersedeDriverBinary}
	server := variant == SupersedeLanded || variant == SupersedePlain
	if server {
		binary, parts = "envoy-dispatch", SupersedeServerParts
	}
	var missing []string
	for _, part := range parts {
		if prefix, isDir := strings.CutSuffix(part, "/"); isDir {
			held := false
			for name := range files {
				held = held || strings.HasPrefix(name, prefix+"/")
			}
			if !held {
				missing = append(missing, part)
			}
		} else if _, held := files[part]; !held {
			missing = append(missing, part)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%s is no complete %s build: it holds no %s", dir, variant, strings.Join(missing, ", "))
	}
	info, err := os.Stat(filepath.Join(dir, binary))
	if err != nil {
		return err
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is no complete %s build: its %s is not executable", dir, variant, binary)
	}
	if server {
		commit, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
		if err != nil {
			return err
		}
		if got := strings.TrimSpace(string(commit)); got != f.Base.Commit {
			return fmt.Errorf("%s is no complete %s build: its COMMIT names %s, not the base %s", dir, variant, got, f.Base.Commit)
		}
	}
	return nil
}

// hashBuildFiles is the SHA-256 of every regular file under dir but its build record and that
// record's part, by slash-separated path.
func hashBuildFiles(dir string) (map[string]string, error) {
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(dir, at)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if relative == SupersedeBuildRecordName || relative == SupersedeBuildRecordName+".part" {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s is no regular file: a build's directory holds files and directories alone", at)
		}
		file, err := os.Open(at)
		if err != nil {
			return err
		}
		defer file.Close()
		h := sha256.New()
		if _, err := io.Copy(h, file); err != nil {
			return fmt.Errorf("hash %s: %w", at, err)
		}
		files[relative] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("hash the build's files: %w", err)
	}
	return files, nil
}

// fileOf is m as a fixture records it.
func fileOf(m pgmigrate.Migration) SupersedeFile {
	return SupersedeFile{Version: m.Version, Name: m.Name, Checksum: m.Checksum, Recorded: m.RecordedIdentity().String()}
}

// migrationsFS is a migrations directory holding files, each name to its bytes.
func migrationsFS(files map[string][]byte) fstest.MapFS {
	set := fstest.MapFS{}
	for name, text := range files {
		set["migrations/"+name] = &fstest.MapFile{Data: text}
	}
	return set
}
