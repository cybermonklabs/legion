// Package boardreadpath holds the rule that nothing on the Legion board's read path computes a
// fact: the board's GET reads the facts the consumer stored as rows (legionfacts.ReadOpen and
// ReadShownClosed, internal/dispatch/legionfacts/store.go) and closes each open part of a row at
// the read's own clock (legionfacts.Row.At and metrics.IssueFacts.Grown, CloseFiles), and that
// close is the one computation the read makes.
//
// The read path is every non-test file of packages internal/dispatch/api and
// internal/dispatch/legion, taken whole so a file either gains is read once it exists, and the
// files ReadPathFiles names in legionfacts and legion/metrics. Over it the rule holds three things,
// each read line by line as the file is written:
//
//   - no line calls into the computation of the facts: an exported function of a package named
//     metrics, legionfacts' Compute or ComputeProject, or a bare Compute or ComputeProject
//     (computesAFact);
//   - no line both turns the clock into a length (elapsedTime) and names a stored fact
//     (storedValue) outside CloseFiles, at least one line of CloseFiles makes a length, and
//     legionfacts/store.go closes the rows it reads at the read's clock (`.At(at)`);
//   - no field of api's type server, what the process keeps between requests, holds the facts or
//     the population they are computed from (cachedFacts, read off each field's type as go/types
//     writes it, each package by its name); each field that server's value holds through embedded
//     structs, at any depth, promoted or not, counts as server's own (the process still keeps those
//     fields), named by the first path from server the walk finds.
//
// Each rule is judged in the pass of the package whose files it reads. The close's two files are
// in two packages: legion/metrics gives the pass of legionfacts, which imports it, the count of
// grow.go's lines that make a length as a fact, and that pass reports an absence of any at
// close.go's package clause; a store.go that closes no row is reported at its own package clause,
// and a package api with no fields of server at its type, or at its first file's package clause
// where the type is gone. A file of ReadPathFiles that is gone is reported by this package's
// TestEveryEntryNamesAFileOfTheModule.
package boardreadpath

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports each line of the Legion board's read path that computes a fact or adds elapsed
// time to a stored value outside the close, a close that makes no length or closes no row, and a
// field of api's server that holds the facts between requests.
var Analyzer = &analysis.Analyzer{
	Name:      "boardreadpath",
	Doc:       "reports a line of the Legion board's read path (the non-test files of internal/dispatch/api and internal/dispatch/legion, and boardreadpath.ReadPathFiles) that calls a fact computation or adds elapsed time to a stored fact outside boardreadpath.CloseFiles, a close that makes no length of time, a legionfacts/store.go that closes no row at the read's clock, and a field of api's server whose type holds the facts",
	Run:       run,
	FactTypes: []analysis.Fact{new(closeLengths)},
}

const (
	// module is the prefix of every import path of this module.
	module = report.ModulePath + "/"
	// The packages whose files the rule reads.
	apiPackage         = routes.APIPackage
	legionPackage      = module + "internal/dispatch/legion"
	legionfactsPackage = module + "internal/dispatch/legionfacts"
	metricsPackage     = module + "internal/dispatch/legion/metrics"
	// storeFile holds the board's two reads of the stored rows, which close each row at the read's
	// clock.
	storeFile = "internal/dispatch/legionfacts/store.go"
	// serverType is api's type whose fields are what the process keeps between requests.
	serverType = "server"
)

// ReadPathFiles are the files of the board's read path in packages legionfacts and legion/metrics,
// each from the module: the board's two reads of the stored rows (store.go), the decode of a read
// row's hours and growth (stored_numbers.go), and the close (CloseFiles). The non-test files of
// packages api and legion are read whole.
var ReadPathFiles = []string{
	"internal/dispatch/legionfacts/store.go",
	"internal/dispatch/legionfacts/stored_numbers.go",
	"internal/dispatch/legionfacts/close.go",
	"internal/dispatch/legion/metrics/grow.go",
}

// CloseFiles are the close of a stored row at the read's own clock (legionfacts.Row.At and
// metrics.IssueFacts.Grown), the one place on the read path a length of time may meet a stored
// fact.
var CloseFiles = []string{
	"internal/dispatch/legionfacts/close.go",
	"internal/dispatch/legion/metrics/grow.go",
}

// The lines the rule reads, as the read path's files write them.
var (
	// computesAFact matches a call into the one computation of the Legion facts: an exported
	// function of the metrics package, or legionfacts' own Compute or ComputeProject.
	computesAFact = regexp.MustCompile(`\bmetrics\.[A-Z]\w*\(|\blegionfacts\.Compute\w*\(|(?:^|[^.\w])Compute(?:Project)?\(`)
	// elapsedTime matches a line that turns the clock into a length: what an open issue's hours
	// are made of.
	elapsedTime = regexp.MustCompile(`time\.Since\(|\.Sub\(|\.Hours\(\)|\.Minutes\(\)|\.Seconds\(\)`)
	// storedValue matches a line that names one of the stored facts, by the wire's name or the
	// computation's. A line that matches both this and elapsedTime adds elapsed time to a stored
	// value.
	storedValue = regexp.MustCompile(`WorkHours|HoursByPhase|PhaseHours|SlotHours|ReviewRounds|TreeDepth|RootKey|work_hours|hours_by_phase|slot_hours`)
	// closesARow matches the close of a read row at the read's clock.
	closesARow = regexp.MustCompile(`\.At\(at\)`)
	// cachedFacts matches a type that holds the stored facts or the population they are computed
	// from.
	cachedFacts = regexp.MustCompile(`legionfacts\.Row|metrics\.Population|\[\]Row\b|map\[string\]Row\b`)
)

// closeLengths is the fact package legion/metrics exports where grow.go, a file of the close,
// makes a length of time: how many of its lines do.
type closeLengths struct {
	Lines int
}

func (*closeLengths) AFact() {}

func (c *closeLengths) String() string {
	return fmt.Sprintf("%d lines of the close make a length", c.Lines)
}

func run(pass *analysis.Pass) (any, error) {
	whole := false
	switch pass.Pkg.Path() {
	case apiPackage, legionPackage:
		whole = true
	case legionfactsPackage, metricsPackage:
	default:
		return nil, nil
	}
	files := map[string]*ast.File{}
	lengths := 0
	closed := false
	for _, file := range pass.Files {
		name := pass.Fset.File(file.Pos()).Name()
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		files[site.Path] = file
		if !whole && !slices.Contains(ReadPathFiles, site.Path) {
			continue
		}
		content, err := pass.ReadFile(name)
		if err != nil {
			return nil, err
		}
		inClose := slices.Contains(CloseFiles, site.Path)
		lines := pass.Fset.File(file.Pos())
		for index, line := range strings.Split(string(content), "\n") {
			at := func(column int) token.Pos { return lines.LineStart(index+1) + token.Pos(column) }
			// Each pattern's every match holds one of the texts its test reads first, so a line
			// without them is not searched.
			if strings.Contains(line, "metrics.") || strings.Contains(line, "Compute") {
				if found := computesAFact.FindStringIndex(line); found != nil {
					// The bare form's match starts at the character before the name.
					start := found[0] + strings.IndexFunc(line[found[0]:found[1]], unicode.IsLetter)
					report.Reportf(pass, at(start), "the board's read path computes a fact (a call of %s): the board reads the facts the consumer stored (legionfacts.ReadOpen, ReadShownClosed) and closes each open part at the read's own clock, and computes none on the request path",
						strings.TrimSuffix(line[start:found[1]], "("))
				}
			}
			if strings.Contains(line, "Since(") || strings.Contains(line, ".Sub(") || strings.Contains(line, "s()") {
				if found := elapsedTime.FindStringIndex(line); found != nil {
					switch {
					case inClose:
						lengths++
					case storedValue.MatchString(line):
						report.Reportf(pass, at(found[0]), "the board's read path adds elapsed time to a stored value outside the close (%s on a line that names %s): only the close of each open part at the read's own clock (%s) makes a length of time of a stored fact",
							line[found[0]:found[1]], storedValue.FindString(line), strings.Join(CloseFiles, ", "))
					}
				}
			}
			if site.Path == storeFile && closesARow.MatchString(line) {
				closed = true
			}
		}
	}
	switch pass.Pkg.Path() {
	case metricsPackage:
		if lengths > 0 {
			pass.ExportPackageFact(&closeLengths{Lines: lengths})
		}
	case legionfactsPackage:
		for _, imported := range pass.Pkg.Imports() {
			var fact closeLengths
			if imported.Path() == metricsPackage && pass.ImportPackageFact(imported, &fact) {
				lengths += fact.Lines
			}
		}
		if lengths == 0 {
			report.Absence(pass, packageClause(files, CloseFiles[0]), "no line of %s makes a length of time, so the close the board's read makes is not where the rule reads it", strings.Join(CloseFiles, " or "))
		}
		if !closed {
			report.Absence(pass, packageClause(files, storeFile), "%s closes no row it reads at the read's clock (Row.At), so the board would serve the rows as stored", storeFile)
		}
	case apiPackage:
		judgeServer(pass)
	}
	return nil, nil
}

// packageClause is the package clause of the file of the pass at file, a path from the module, or
// token.NoPos where the pass holds no such file.
func packageClause(files map[string]*ast.File, file string) token.Pos {
	if found, ok := files[file]; ok {
		return found.Package
	}
	return token.NoPos
}

// judgeServer reports each field of api's type server whose type holds the facts or their
// population, and a server with no field to read. Each field that server's value holds through
// embedded structs, at any depth, promoted or not, counts as server's own (the process still keeps
// those fields) and is named by the first path from server the walk finds, the embedded fields'
// names joined by dots. A field whose type holds the facts is reported and not read into; each
// embedded struct of any package is read once, so a cycle of embedded structs ends.
func judgeServer(pass *analysis.Pass) {
	named, _ := pass.Pkg.Scope().Lookup(serverType).(*types.TypeName)
	var fields *types.Struct
	if named != nil {
		fields, _ = named.Type().Underlying().(*types.Struct)
	}
	if fields == nil || fields.NumFields() == 0 {
		at := token.NoPos
		if named != nil {
			at = named.Pos()
		}
		report.Absence(pass, at, "package api declares no type %s struct with a field, so the rule reads nothing the process keeps between requests", serverType)
		return
	}
	qualifier := func(other *types.Package) string {
		if other == pass.Pkg {
			return ""
		}
		return other.Name()
	}
	walked := map[*types.Named]bool{}
	if self, ok := types.Unalias(named.Type()).(*types.Named); ok {
		walked[self] = true
	}
	var judge func(fields *types.Struct, path string)
	judge = func(fields *types.Struct, path string) {
		for field := range fields.Fields() {
			name := path + field.Name()
			written := types.TypeString(field.Type(), qualifier)
			if cachedFacts.MatchString(written) {
				report.Reportf(pass, field.Pos(), "the server holds the facts between requests: its field %s is a %s, and the board reads the facts per request, so a process keeps no population of them",
					name, written)
				continue
			}
			if !field.Embedded() {
				continue
			}
			embedded := types.Unalias(field.Type())
			if pointer, ok := embedded.(*types.Pointer); ok {
				embedded = types.Unalias(pointer.Elem())
			}
			declared, ok := embedded.(*types.Named)
			if !ok || walked[declared] {
				continue
			}
			if inner, ok := declared.Underlying().(*types.Struct); ok {
				walked[declared] = true
				judge(inner, name+".")
			}
		}
	}
	judge(fields, "")
}
