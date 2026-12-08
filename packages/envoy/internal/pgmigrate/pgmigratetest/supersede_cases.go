package pgmigratetest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// SupersedeCase is the data a supersede proof prepares and checks a database with, beside the
// pair's migrations, which it never repeats: L's identity, N's text and both versions come from the
// sets pgmigrate.Load reads. A real pair's case is registered as the JSON file
// internal/pgmigrate/pgmigratetest/supersede_cases/<N's version>.json, outside the store's
// migrations directory, whose loader refuses every entry that is no migration
// (SelectSupersedePair reads it); SupersedeRowsCase is the synthetic pair's. Its JSON form:
//
//	{
//	  "seeds": {"before": "<SQL>", "landed": "<SQL>", "new": "<SQL>"},
//	  "assertions": [{"name": "<what it holds>", "query": "<SQL answering one JSON value>", "expected": <JSON>}],
//	  "effects": [{"effect": "<what L creates, changes or writes>", "readers": ["<path> <function>"], "probe": "<probe name>"}],
//	  "consumer_setup": "<SQL; optional>",
//	  "consumer_probes": [{"name": "<probe name>", "path": "/api/<a read>", "expected": <JSON>}]
//	}
//
// A history is prepared (PrepareSuperseded) with its seed, the assertions are read once the head
// has migrated the database, and only then does the consumer setup run and the release holding L
// answer the probes. A failed assertion stops neither: a broken skip must still reach the release
// holding L. PrepareSupersedeWitness, Observe and Finalize run them in that order, and only the
// verdict passes or fails the history.
type SupersedeCase struct {
	// Seeds write the case's rows in each history's form.
	Seeds SupersedeSeeds `json:"seeds"`
	// Assertions check the rows each history leaves in N's form; every history answers each the same.
	Assertions []SupersedeAssertion `json:"assertions"`
	// Effects list what L does, for a review to hold N and the probes to. SupersedeRowsCase lists
	// none.
	Effects []SupersedeEffect `json:"effects,omitempty"`
	// ConsumerSetup writes what the probes' reads need beyond the migrated rows, such as a record
	// in a table L created that a read returns. It runs after the assertions, into the objects the
	// migrations left. It must never create or change an object, since N must keep every effect of
	// L that the release holding L reads, and never write a row the assertions found missing, since
	// a migration that lost the row must fail. The witness refuses a setup that adds, drops or
	// renames a schema, relation, column, function or standalone type, changes a column's type or
	// changes a schema_migrations row (supersedeConsumerSetup); every other rule here only its author
	// and its review hold it to.
	ConsumerSetup string `json:"consumer_setup,omitempty"`
	// ConsumerProbes are the reads of the release holding L that show it still serves on N's
	// schema, each named for the effects that cite it. Every registered case has at least one;
	// SupersedeRowsCase has none, since the synthetic pair's controls are its marker and its skip
	// rows.
	ConsumerProbes []SupersedeProbe `json:"consumer_probes,omitempty"`
	// checksum is Checksum's answer, and text the JSON text it is the sha256 of, which a fixture's
	// manifest carries so that the case's identity survives its transport (SupersedeFixture).
	checksum string
	text     []byte
}

// SupersedeSeeds write a case's rows, as SQL text, in the form each history leaves them.
type SupersedeSeeds struct {
	// Before writes them in the form the base's migrations before L leave, over which the head
	// skips L (history (b)); empty where no object of the case exists before L, as before a first L.
	Before string `json:"before"`
	// Landed writes them in L's form, after L applied (history (a)).
	Landed string `json:"landed"`
	// New writes them in N's form, after the head migrated the empty database (history (c)).
	New string `json:"new"`
}

// SupersedeAssertion is one named check of the migrated rows: Query answers exactly one row of one
// json or jsonb value, which must be the JSON value Expected is (SupersedeJSONEqual: member order
// and white space aside, and each number by its exact decimal value); a second row or column fails
// the assertion. A query that answers SQL NULL answers no JSON value, and fails even an expected
// null: write coalesce where no row is the answer. Expected keeps the case file's own text, so a
// number keeps every digit it was written with.
type SupersedeAssertion struct {
	Name     string          `json:"name"`
	Query    string          `json:"query"`
	Expected json.RawMessage `json:"expected"`
}

// SupersedeEffect is one effect of L: a schema object it creates or changes, or data it writes.
// Readers cite the code of the release holding L that reads the effect, each by its path from the
// module root and its function, as the base holds them; an empty list says none of that code reads
// it, and the list is never left out. Probe names the consumer probe that reads it. N keeps every
// effect that release reads, and its probe checks named data of it; an effect no code of that
// release reads, such as an index, needs no keeping, and its probe reads named rows of the table L
// changed. The list is its author's word, for a review: nothing checks that it holds every effect
// of L, or that the cited code reads what it says.
type SupersedeEffect struct {
	Effect  string   `json:"effect"`
	Readers []string `json:"readers"`
	Probe   string   `json:"probe"`
}

// SupersedeProbe is one GET request to the release holding L, named for the effects that cite it.
// It reads what an effect of L holds that the release reads, or named rows of the table L changed;
// a health read reads neither and is no probe. Path is the request's path and query on that
// release's address, beginning with one "/". The answer is 200 with a JSON value that matches
// Expected, any JSON value, as SupersedeJSONMatch compares: an object holds each member Expected
// declares, at every depth and in the objects of an ordered array too, with a matching value; a
// member Expected does not declare, such as a time the server writes, is not compared; an array
// has Expected's length and order; and a number, a string, a boolean and null are equal, each
// number by its exact decimal value. An empty object matches only the empty object, and a member
// the answer leaves out is not one it writes null.
type SupersedeProbe struct {
	Name     string          `json:"name"`
	Path     string          `json:"path"`
	Expected json.RawMessage `json:"expected"`
}

// Checksum is the sha256, in lower-case hex, of the JSON text the case was read from: its file's
// bytes, or SupersedeRowsCase's encoding. A prepared database or a probe's answer that a cache
// keeps under a key holding it is not reused once the case's data changes.
func (c SupersedeCase) Checksum() string { return c.checksum }

// SupersedePair is a real superseding migration of a candidate's set and the migration it
// supersedes, as SelectSupersedePair finds them.
type SupersedePair struct {
	// Superseding is N, as the candidate's set holds it.
	Superseding pgmigrate.Migration
	// Landed is L, as the base's set holds it: the file whose identity N's supersedes line names.
	Landed pgmigrate.Migration
	// Before is the version of the migration before L in the base's set, which history (b)
	// migrates through with the base's runner; zero where L is the base's first migration, so that
	// history runs no migration before its seed.
	Before int
	// Case is N's registered case.
	Case SupersedeCase
}

// Histories are the pair's three histories (SupersedeCase.Histories) at the versions the base's set
// gives the migration before L and L.
func (p SupersedePair) Histories() (applied, pending, empty SupersedeHistory) {
	return p.Case.Histories(p.Before, p.Landed.Version)
}

// SelectSupersedePair selects the superseding migration N of version from candidate, the migration
// L it supersedes from base, and N's case from cases: base and candidate are sets as pgmigrate.Load
// returns them, in version order, and cases is the directory supersede_cases, as os.DirFS opens it.
// L is the file N's supersedes line names, and the version before it is read from base, whose
// order may differ from candidate's. It refuses, naming the cause and the file or the version, when
// candidate holds no migration of version, when N supersedes nothing, when base does not hold L's
// exact identity, when base already holds N's version, and when cases registers no case for N or
// one that is no case (readSupersedeCase).
//
// It reads cases alone and builds nothing, so a caller selects before it builds a bundle or starts
// an application, and stops at its error. A caller that names no version uses the synthetic pair
// (SupersedeRowsFiles and SupersedeRowsCase); one that names a version never falls back to it.
func SelectSupersedePair(base, candidate []pgmigrate.Migration, version int, cases fs.FS) (SupersedePair, error) {
	at := slices.IndexFunc(candidate, func(m pgmigrate.Migration) bool { return m.Version == version })
	if at < 0 {
		return SupersedePair{}, fmt.Errorf("select the real superseding migration of version %d: the candidate's set holds no migration of that version", version)
	}
	superseding := candidate[at]
	if superseding.Supersedes == nil {
		return SupersedePair{}, fmt.Errorf("select the real superseding migration of version %d: the candidate's %s supersedes nothing: it holds no -- pgmigrate:supersedes line", version, superseding.Name)
	}
	named := *superseding.Supersedes
	at = slices.IndexFunc(base, func(m pgmigrate.Migration) bool { return m.Name == named.Name })
	if at < 0 {
		return SupersedePair{}, fmt.Errorf("select the real superseding migration of version %d: %s supersedes %s, and the base does not hold that exact identity: it holds no file of that name", version, superseding.Name, named)
	}
	if base[at].Checksum != named.Checksum {
		return SupersedePair{}, fmt.Errorf("select the real superseding migration of version %d: %s supersedes %s, and the base does not hold that exact identity: its %s is sha256:%s", version, superseding.Name, named, named.Name, base[at].Checksum)
	}
	pair := SupersedePair{Superseding: superseding, Landed: base[at]}
	if at > 0 {
		pair.Before = base[at-1].Version
	}
	if held := slices.IndexFunc(base, func(m pgmigrate.Migration) bool { return m.Version == version }); held >= 0 {
		return SupersedePair{}, fmt.Errorf("select the real superseding migration of version %d: the base already holds that version, as %s: a real pair's base holds L and not N", version, base[held].Name)
	}
	c, err := readSupersedeCase(cases, superseding)
	if err != nil {
		return SupersedePair{}, fmt.Errorf("select the real superseding migration of version %d: %w", version, err)
	}
	pair.Case = c
	return pair, nil
}

// readSupersedeCase reads superseding's case from cases, the file named for its version, and holds
// it to a case's form (parseSupersedeCase).
func readSupersedeCase(cases fs.FS, superseding pgmigrate.Migration) (SupersedeCase, error) {
	name := supersedeCaseFile(superseding)
	text, err := fs.ReadFile(cases, name)
	if errors.Is(err, fs.ErrNotExist) {
		return SupersedeCase{}, fmt.Errorf("no case data is registered for %s: add internal/pgmigrate/pgmigratetest/supersede_cases/%s with its seeds, assertions, effects and consumer probes", superseding.Name, name)
	}
	if err != nil {
		return SupersedeCase{}, fmt.Errorf("read the case data of %s: %w", superseding.Name, err)
	}
	return parseSupersedeCase(name, superseding, text)
}

// supersedeCaseFile is the name of superseding's case file in supersede_cases.
func supersedeCaseFile(superseding pgmigrate.Migration) string {
	return strconv.Itoa(superseding.Version) + ".json"
}

// parseSupersedeCase reads text, the case file name of superseding, as one JSON object of
// SupersedeCase's members alone. It holds the case to its shape and its references, and to nothing
// its SQL or its citations say: at least one assertion, each with its name, its query and its
// expected value; at least one effect, each with its text and its readers, empty or not, and naming
// a declared probe; and probes of distinct names, each with its name, a path that begins with one
// "/" and its expected value. A fixture's manifest reads its case again here (ReadSupersedeFixture).
func parseSupersedeCase(name string, superseding pgmigrate.Migration, text []byte) (SupersedeCase, error) {
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	var c SupersedeCase
	if err := decoder.Decode(&c); err != nil {
		return SupersedeCase{}, fmt.Errorf("the case data %s of %s is no case: %w", name, superseding.Name, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return SupersedeCase{}, fmt.Errorf("the case data %s of %s is no case: it holds more than one JSON value", name, superseding.Name)
	}
	var problems []string
	if len(c.Assertions) == 0 {
		problems = append(problems, `"assertions" is empty`)
	}
	for i, assertion := range c.Assertions {
		if assertion.Name == "" || assertion.Query == "" || len(assertion.Expected) == 0 {
			problems = append(problems, fmt.Sprintf(`assertion %d needs "name", "query" and "expected"`, i+1))
		}
	}
	probes := make(map[string]bool, len(c.ConsumerProbes))
	for i, probe := range c.ConsumerProbes {
		if probe.Name == "" || len(probe.Expected) == 0 {
			problems = append(problems, fmt.Sprintf(`consumer probe %d needs "name" and "expected"`, i+1))
		}
		if !strings.HasPrefix(probe.Path, "/") || strings.HasPrefix(probe.Path, "//") {
			problems = append(problems, fmt.Sprintf(`consumer probe %d (%q) needs a "path" that begins with one "/", the path and query of a read on the release's own address`, i+1, probe.Name))
		}
		if probes[probe.Name] {
			problems = append(problems, fmt.Sprintf("consumer probe %q is declared twice", probe.Name))
		}
		probes[probe.Name] = true
	}
	if len(c.Effects) == 0 {
		problems = append(problems, `"effects" is empty`)
	}
	for i, effect := range c.Effects {
		if effect.Effect == "" {
			problems = append(problems, fmt.Sprintf(`effect %d needs "effect"`, i+1))
		}
		if effect.Readers == nil {
			problems = append(problems, fmt.Sprintf(`effect %d (%q) needs "readers", [] where no code of the release holding L reads it`, i+1, effect.Effect))
		}
		if !probes[effect.Probe] {
			problems = append(problems, fmt.Sprintf(`effect %d (%q) names the probe %q, which "consumer_probes" does not declare`, i+1, effect.Effect, effect.Probe))
		}
	}
	if len(problems) > 0 {
		return SupersedeCase{}, fmt.Errorf("the case data %s of %s is no case: %s", name, superseding.Name, strings.Join(problems, "; "))
	}
	c.checksum, c.text = pgmigrate.Checksum(text), slices.Clone(text)
	return c, nil
}
