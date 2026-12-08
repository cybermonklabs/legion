package textcheck

//ci:reads packages/envoy/** databaseWork walks every .go file under packages/envoy (../.., infra included) for TestEveryCreatedDatabaseIsRecorded, TestEveryDroppedDatabaseIsRecorded, TestEveryRenamedDatabaseIsRecorded, TestEveryDatabaseStatementRecordsItsOutcome, TestEveryShippedMigrationATestRunsIsTimed, TestEveryServerATestStartsIsRead and TestEverySharedSeedIsTimed
//ci:reads .github/** variableNamers, which the M2 tests call for each exempt site they judge (TestEveryCreatedDatabaseIsRecorded), walks ../../../../.github and reads every file under it
//ci:reads packages/**/*.sh !**/node_modules/** variableNamers walks ../../.. (TestEveryCreatedDatabaseIsRecorded) and reads every .sh, .py and .ts file and every package.json under it, node_modules and dot directories passed over
//ci:reads packages/**/*.py !**/node_modules/** variableNamers walks ../../.. (TestEveryCreatedDatabaseIsRecorded) and reads every .sh, .py and .ts file and every package.json under it, node_modules and dot directories passed over
//ci:reads packages/**/*.ts !**/node_modules/** variableNamers walks ../../.. (TestEveryCreatedDatabaseIsRecorded) and reads every .sh, .py and .ts file and every package.json under it, node_modules and dot directories passed over
//ci:reads packages/**/package.json !**/node_modules/** variableNamers walks ../../.. (TestEveryCreatedDatabaseIsRecorded) and reads every .sh, .py and .ts file and every package.json under it, node_modules and dot directories passed over

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// The work a test makes on a database is what testdbcost times (packages/envoy/testdbcost): each
// create, drop and rename of a database, each migration and seed, and each reading of a server a
// test starts itself. The four inventories of this file's tests hold the module's Go source to
// that, each failing on a site that does such work and records nothing, with no database needed:
//
//   - M2 (TestEveryCreatedDatabaseIsRecorded, TestEveryDroppedDatabaseIsRecorded,
//     TestEveryRenamedDatabaseIsRecorded): each string literal that opens a create, a drop or a
//     rename of a database is a site, and so is each call of a builder that returns one and each
//     call of a function siteDelegates lists, which runs one for its caller; the function holding
//     it records a testdbcost.Start span of that kind for each site it holds.
//   - M2c (TestEveryShippedMigrationATestRunsIsTimed): test code that runs a migration's
//     statements itself does it inside testdbcost.Migration.
//   - M2d (TestEveryServerATestStartsIsRead): a function that starts a Postgres server reads its
//     counters after the start and before the stop (ServerReading).
//   - M2e (TestEverySharedSeedIsTimed): a shared helper's seed records a seed span.
//
// One walk reads every Go file under packages/envoy for these inventories (databaseWork),
// one directory at a time. The statement inventory keeps that directory's syntax for carrier
// and span bindings; the older inventories use funcFacts. Builders, migration-text readers
// and seed delegates are resolved with the functions of the same directory.

// testdbcostImport is the recorder whose calls the inventories read.
const testdbcostImport = "github.com/sjawhar/envoy/testdbcost"

// testpgImport is the package whose Image a test starts as a container.
const testpgImport = "github.com/sjawhar/envoy/internal/testpg"

// siteKinds are the kinds of database site, in the order the M2 tests report them; each is the
// kind of the span that records it.
var siteKinds = []string{"create", "drop", "rename"}

// siteOpenings are the texts that open a create and a drop, written apart so this file holds no
// opening of its own. A rename is an "alter" + " database" whose concatenation names rename.
var siteOpenings = map[string]string{"create": "create" + " database", "drop": "drop" + " database"}

// alterOpening opens an alter of a database, a rename where its text names rename.
var alterOpening = "alter" + " database"

// textReaders are the calls whose arguments are text the code reads rather than a statement it
// sends: a prefix it matches statements against (teardown_end_test.go's relay) and an error's
// text (testdbcost's own tests). A literal there is no site.
var textReaders = map[string]bool{
	"strings.HasPrefix": true, "strings.TrimPrefix": true, "strings.CutPrefix": true, "strings.Contains": true,
	"bytes.HasPrefix": true, "bytes.TrimPrefix": true, "bytes.CutPrefix": true, "bytes.Contains": true,
	"errors.New": true, "fmt.Errorf": true,
}

// statementParameters are the calls of a statement whose arguments after the statement are its
// parameters: Exec(<ctx>, <statement>, <parameter>...), and Query and QueryRow the same way. A
// literal among the parameters, or a call of a builder there, is no site (testdb_test.go's
// TestOnlyExplicitAdminPoolCallsReuseConnections finds its drop in pg_stat_activity by the text
// dropStatement builds).
var statementParameters = map[string]bool{"Exec": true, "Query": true, "QueryRow": true}

// migrationReaderCalls are the calls that answer shipped migration text: the dispatch store's
// MigrationText and its tests' shippedMigrations, and pgmigrate's LoadBuilt. A reference to a
// package's embedded migrationFiles, and migrations.All, read it too (funcFacts.reads).
var migrationReaderCalls = map[string]bool{"MigrationText": true, "shippedMigrations": true, "LoadBuilt": true}

// migrationAppliers are the calls that apply a set of migrations and time each one: through one of
// the points that report it to migrationtime (pgmigrate's Locking.Exec and
// Locking.ExecNonTransactional), a store's Migrate and migrate, the dispatch store's
// applyMigration and pgmigrate's ExecNonTransactional, the package's Exec being one too where it
// is called as pgmigrate.Exec (funcFacts.call); and pgmigratetest's two checks that apply each
// migration of the set they are handed, inside testdbcost.Migration or through
// ExecNonTransactional.
var migrationAppliers = map[string]bool{
	"Migrate": true, "MigrateThrough": true, "migrate": true, "migrateThrough": true,
	"applyMigration": true, "ExecNonTransactional": true,
	"CheckTouchedTablesAgainstLocks": true, "CheckCensusNamesTheMigrationsItReads": true,
}

// statementSenders are the calls that send a statement to a server: a reader that makes none and
// answers a value only hands what it read on (workWalk.judgeMigrations).
var statementSenders = map[string]bool{
	"Exec": true, "Query": true, "QueryRow": true, "SendBatch": true, "CopyFrom": true,
	"Begin": true, "BeginTx": true, "BeginFunc": true,
}

// databaseTypes are the parameter types through which a function writes into a test's database.
var databaseTypes = []string{"store.Pool", "store.Store", "pgxpool.Pool", "pgx.Conn", "pgx.Tx", "sql.DB"}

// seedNames are the names of a shared helper's seed: Seed, Write and Fill, alone or followed by
// what they write (textversionstest's SeedProject).
var seedNames = []string{"Seed", "Write", "Fill"}

// reportPoints are the two files of pgmigrate's Report points, the methods that apply one
// migration's statements and report it (Locking.Exec, Locking.ExecNonTransactional): an Exec of a
// migration's SQL there is the one every store's run passes, timed by the report it makes.
var reportPoints = []string{"internal/pgmigrate/lock.go", "internal/pgmigrate/nontransactional.go"}

// exemptSite is a function whose database sites record no span, with the variable its test
// skips unless set, and why.
type exemptSite struct {
	variable string
	reason   string
}

// workExemptions are the listings each inventory reads, by file relative to the walk's root and
// function name ("<file> <function>"), the functions that run one database site for their callers
// by their package's directory relative to the root and their name ("<dir>.<function>",
// siteDelegates), each with that site's kind, and the Report point files, relative to the root.
type workExemptions struct {
	sites        map[string]exemptSite
	migrations   map[string]string
	preparers    map[string]string
	delegates    map[string]string
	reportPoints []string
}

// workInventory is what the walk found: each inventory's offences, as "<path>:<line> <function>:
// <what>", and the exempt sites each M2 kind used.
type workInventory struct {
	unrecorded        map[string][]string
	exemptUsed        map[string][]string
	untimedMigration  []string
	unreadServers     []string
	untimedSeeds      []string
	statementOffences []string
	statementUses     []statementDelegateUse
	statementDefs     map[string]*statementSource
}

// databaseWork is the walk of every Go file under packages/envoy, made once for the test binary:
// the four inventories read the same 100 MB of source.
var databaseWork = sync.OnceValues(func() (*workInventory, error) {
	return readDatabaseWork("../..", workExemptions{sites: databaseSitesExempt, migrations: migrationReadersExempt, preparers: serverPreparers, delegates: siteDelegates, reportPoints: reportPoints})
})

// readDatabaseWork walks root, passing over node_modules, vendor, testdata and dot directories,
// and judges each directory's Go files (workWalk.directory).
func readDatabaseWork(root string, exempt workExemptions) (*workInventory, error) {
	var dirs []string
	err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			return nil
		}
		if name := entry.Name(); at != root && (name == "node_modules" || name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".")) {
			return filepath.SkipDir
		}
		dirs = append(dirs, at)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	walk := &workWalk{
		root:          root,
		exempt:        exempt,
		inventory:     &workInventory{unrecorded: map[string][]string{}, exemptUsed: map[string][]string{}},
		usedSites:     map[string]bool{},
		usedReaders:   map[string]bool{},
		usedPrep:      map[string]bool{},
		reported:      map[string]bool{},
		declared:      map[string]bool{},
		delegateCalls: map[string]int{},
	}
	for _, dir := range dirs {
		if err := walk.directory(dir); err != nil {
			return nil, err
		}
	}
	walk.finish()
	walk.finishStatements()
	return walk.inventory, nil
}

// workWalk is one walk's state: the listings, which of them a function used, which Report point
// files call their reporting helper, and which listed delegates the walk found declared and how
// often called.
type workWalk struct {
	root           string
	exempt         workExemptions
	inventory      *workInventory
	usedSites      map[string]bool
	usedReaders    map[string]bool
	usedPrep       map[string]bool
	reported       map[string]bool
	declared       map[string]bool
	delegateCalls  map[string]int
	statementRoots map[string]string
}

// funcFacts is what one function does that the inventories judge, read from its body.
type funcFacts struct {
	// file is the function's file relative to the walk's root, at its path as walked, and
	// relative the same with forward slashes; name is the function, with its receiver's type for a
	// method, and plain without it, the name its callers call it by.
	file, relative, name, plain string
	line                        int
	test, exported, method      bool
	statement                   *statementSource

	// sites are the lines of the database sites the body holds, by kind (M2). builder is the
	// kind of the one site of a function whose body is one return statement: it builds the
	// statement its callers run, and each call of it is a site of theirs.
	sites   map[string][]int
	builder string
	// spans counts the testdbcost.Start calls of the body by their kind, "" where the kind is no
	// literal.
	spans map[string]int
	// calls counts each name the body calls, by the name a callee is called by, and quoted those
	// of them made where a literal is no site (factWalk.inText): a builder called there builds a
	// value the statement binds, or text the code reads, and no statement the body runs.
	calls, quoted map[string]int
	// delegated are the lines of the body's calls of each function siteDelegates lists, by its
	// entry, each a site of the body's; delegate is the entry that lists this function itself, ""
	// where none does (workWalk.judgeDelegate).
	delegated map[string][]int
	delegate  string

	// reads names how the body reads shipped migration text, with the line (M2c), and readsText
	// whether one of those reads answers a file's text (a ReadFile, MigrationText), which only an
	// Exec of the test's own can run, rather than a set of migrations a runner can apply.
	// readIdents are the names the body hands a ReadFile in a path, which a constant of the
	// package can make a path of a migrations directory.
	reads      []string
	readsText  bool
	readIdents map[string]int
	// aliases maps a name the body declares to the name it ranges over or is assigned, so a
	// ReadFile of each path of a package's list (supertag_nodes_test.go's typeMigrations) reads
	// that list.
	aliases map[string]string
	// migrationSpan is whether the body calls testdbcost.Migration; applies whether it calls a
	// runner that reports (migrationAppliers); and sends whether it sends a statement. returns is
	// whether the function answers a value that can carry migrations (a text, an fs.FS, a
	// pgmigrate.Migration or a slice of them), and returnsText whether that value is a text.
	migrationSpan, applies, sends, returns, returnsText bool
	// untimedSQL are the lines of each Exec(<ctx>, <x>.SQL) of the body outside a
	// testdbcost.Migration.
	untimedSQL []int

	// starts says how the body starts a Postgres server, "" where it starts none (M2d); initdb is
	// whether it runs initdb; phases is the phase of each ServerReading the body calls, "" where
	// it is not a literal.
	starts string
	initdb bool
	phases []string

	// databaseParam is whether a parameter is a database a function writes through (M2e), and
	// seedWrite whether the body calls deliveryseed.Write.
	databaseParam, seedWrite bool
}

// directory parses each Go file of dir, keeps its functions' facts and its package's constants
// that name a migrations directory, and judges them.
func (w *workWalk) directory(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	relativeDir, err := filepath.Rel(w.root, dir)
	if err != nil {
		return err
	}
	relativeDir = filepath.ToSlash(relativeDir)
	var facts []*funcFacts
	constants := map[string][]string{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		at := filepath.Join(dir, entry.Name())
		fileSet := token.NewFileSet()
		file, err := parser.ParseFile(fileSet, at, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		relative := path.Join(relativeDir, entry.Name())
		read := fileReader{
			fileSet: fileSet, at: filepath.ToSlash(at), relative: relative, pkg: file.Name.Name,
			test:   strings.HasSuffix(entry.Name(), "_test.go"),
			dbcost: importNames(file, testdbcostImport), testpg: importNames(file, testpgImport),
			delegates: w.delegateForms(relativeDir, file),
			root:      w.root, syntax: file,
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				f := read.function(decl)
				if f.calls["reportMigration"] > 0 {
					w.reported[relative] = true
				}
				facts = append(facts, f)
			case *ast.GenDecl:
				w.packageLevel(read, decl, constants)
			}
		}
	}
	w.judgeSites(facts)
	w.judgeStatements(facts)
	w.judgeMigrations(relativeDir, facts, migrationConstants(constants))
	w.judgeServers(facts)
	w.judgeSeeds(relativeDir, facts)
	return nil
}

// packageLevel reads a declaration outside every function: a database site there is in no
// function, where no span can time it, and a constant or variable whose value names a migrations
// directory is kept, with the names its value refers to (migrationConstants).
func (w *workWalk) packageLevel(read fileReader, decl *ast.GenDecl, constants map[string][]string) {
	outside := &funcFacts{sites: map[string][]int{}, spans: map[string]int{}, calls: map[string]int{}, quoted: map[string]int{}, delegated: map[string][]int{}, readIdents: map[string]int{}, aliases: map[string]string{}}
	ast.Walk(factWalk{read: read, f: outside}, decl)
	for _, kind := range siteKinds {
		for _, line := range outside.sites[kind] {
			w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], fmt.Sprintf("%s:%d: a %s site outside every function, which no span can time", read.at, line, kind))
		}
	}
	for _, kind := range []string{"create", "drop"} {
		for _, line := range outside.sites[kind] {
			w.inventory.statementOffences = append(w.inventory.statementOffences,
				fmt.Sprintf("%s:%d: %s statement outside every function", read.at, line, kind))
		}
	}
	for entry, lines := range outside.delegated {
		w.delegateCalls[entry] += len(lines)
		kind := w.exempt.delegates[entry]
		for _, line := range lines {
			w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], fmt.Sprintf("%s:%d: a %s site outside every function, a call of %s, which no span can time", read.at, line, kind, entry))
		}
	}
	if decl.Tok != token.CONST && decl.Tok != token.VAR {
		return
	}
	for _, spec := range decl.Specs {
		value, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, name := range value.Names {
			if i >= len(value.Values) {
				continue
			}
			names, idents := pathOf(value.Values[i])
			refs := make([]string, 0, len(idents)+1)
			for ident := range idents {
				refs = append(refs, ident)
			}
			if names {
				refs = append(refs, "")
			}
			constants[name.Name] = refs
		}
	}
}

// migrationConstants are the package's constants and variables whose value names a migrations
// directory, by a literal or through another of them: those whose references hold "" (a literal
// of their own) and, until none is added, those that refer to one already found.
func migrationConstants(constants map[string][]string) map[string]bool {
	found := map[string]bool{}
	for added := true; added; {
		added = false
		for name, refs := range constants {
			if found[name] {
				continue
			}
			for _, ref := range refs {
				if ref == "" || found[ref] {
					found[name] = true
					added = true
					break
				}
			}
		}
	}
	return found
}

// fileReader is what reading one file's functions needs: where it is, its package, the names
// it imports testdbcost and testpg under, and the entry of each function siteDelegates lists by
// the form a call of it takes in the file (workWalk.delegateForms).
type fileReader struct {
	fileSet        *token.FileSet
	at, relative   string
	pkg            string
	test           bool
	dbcost, testpg map[string]bool
	delegates      map[string]string
	root           string
	syntax         *ast.File
}

// delegateForms is how a call in file, of the directory dir, reaches each function siteDelegates
// lists, mapped to its entry: "<name>.<function>" for each name the file imports the function's
// package under (the package's path is its directory under envoyModule), and ".<function>" for a
// bare call, inside that package itself (not its external tests') or under a dot import.
func (w *workWalk) delegateForms(dir string, file *ast.File) map[string]string {
	forms := map[string]string{}
	for entry := range w.exempt.delegates {
		pkgDir, name := delegateName(entry)
		names := importNames(file, envoyModule+"/"+pkgDir)
		if dir == pkgDir && !strings.HasSuffix(file.Name.Name, "_test") {
			names[""] = true
		}
		for qualifier := range names {
			forms[strings.TrimPrefix(qualifier, ".")+"."+name] = entry
		}
	}
	return forms
}

// delegateName splits an entry of siteDelegates into its package's directory and its function's
// name; an entry with no "." names no function.
func delegateName(entry string) (dir, name string) {
	at := strings.LastIndex(entry, ".")
	if at < 0 {
		return entry, ""
	}
	return entry[:at], entry[at+1:]
}

// function reads decl's facts.
func (r fileReader) function(decl *ast.FuncDecl) *funcFacts {
	f := &funcFacts{
		file: r.at, relative: r.relative, plain: decl.Name.Name, name: decl.Name.Name,
		line: r.fileSet.Position(decl.Pos()).Line, test: r.test,
		exported: ast.IsExported(decl.Name.Name), method: decl.Recv != nil,
		sites: map[string][]int{}, spans: map[string]int{}, calls: map[string]int{}, quoted: map[string]int{}, delegated: map[string][]int{}, readIdents: map[string]int{}, aliases: map[string]string{},
		statement: newStatementSource(r, decl),
	}
	if entry, ok := r.delegates["."+decl.Name.Name]; ok && decl.Recv == nil {
		if dir, _ := delegateName(entry); dir == path.Dir(r.relative) {
			f.delegate = entry
		}
	}
	if decl.Recv != nil && len(decl.Recv.List) > 0 {
		f.name = receiverName(decl.Recv.List[0].Type) + "." + decl.Name.Name
	}
	if decl.Type.Results != nil {
		for _, result := range decl.Type.Results.List {
			written := types.ExprString(result.Type)
			switch {
			case written == "string" || written == "[]string" || written == "[]byte":
				f.returns, f.returnsText = true, true
			case strings.Contains(written, "FS") || strings.Contains(written, "Migration"):
				f.returns = true
			}
		}
	}
	for _, param := range decl.Type.Params.List {
		written := types.ExprString(param.Type)
		for _, database := range databaseTypes {
			f.databaseParam = f.databaseParam || strings.Contains(written, database)
		}
	}
	ast.Walk(factWalk{read: r, f: f}, decl.Body)
	if len(decl.Body.List) == 1 {
		if _, ok := decl.Body.List[0].(*ast.ReturnStmt); !ok {
			return f
		}
		for _, kind := range siteKinds {
			if len(f.sites[kind]) > 0 {
				f.builder = kind
			}
		}
	}
	return f
}

// receiverName is the name of a method's receiver type, its pointer and type arguments left out.
func receiverName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return receiverName(expr.X)
	case *ast.IndexExpr:
		return receiverName(expr.X)
	case *ast.IndexListExpr:
		return receiverName(expr.X)
	case *ast.Ident:
		return expr.Name
	}
	return types.ExprString(expr)
}

// factWalk visits one function's body (or a declaration outside every function), keeping what
// the inventories judge in f. Its flags hold for the node it visits and those below: inText under
// a textReaders call and among a statement's parameters (statementParameters), whose literals,
// and calls of builders, are no site; inConcat under a + concatenation, which is judged as a
// rename once, at its top; inMigration under a testdbcost.Migration call.
type factWalk struct {
	read                          fileReader
	f                             *funcFacts
	inText, inConcat, inMigration bool
}

func (w factWalk) Visit(node ast.Node) ast.Visitor {
	switch node := node.(type) {
	case nil:
		return nil
	case *ast.BasicLit:
		if node.Kind != token.STRING || w.inText {
			break
		}
		text := literalText(node)
		for kind, opening := range siteOpenings {
			if opens(text, opening) {
				w.f.sites[kind] = append(w.f.sites[kind], w.line(node))
				w.f.keepStatementSite(node, kind)
			}
		}
		if !w.inConcat && opens(text, alterOpening) && strings.Contains(text, "rename") {
			w.f.sites["rename"] = append(w.f.sites["rename"], w.line(node))
		}
	case *ast.BinaryExpr:
		if node.Op != token.ADD || w.inConcat {
			break
		}
		if !w.inText && concatenatedRename(node) {
			w.f.sites["rename"] = append(w.f.sites["rename"], w.line(node))
		}
		w.inConcat = true
	case *ast.CallExpr:
		return w.call(node)
	case *ast.Ident:
		if node.Name == "migrationFiles" {
			w.f.reads = append(w.f.reads, fmt.Sprintf("migrationFiles at line %d", w.line(node)))
		}
	case *ast.SelectorExpr:
		if x, ok := node.X.(*ast.Ident); ok && x.Name == "migrations" && node.Sel.Name == "All" {
			w.f.reads = append(w.f.reads, fmt.Sprintf("migrations.All at line %d", w.line(node)))
		}
	case *ast.RangeStmt:
		if over, ok := node.X.(*ast.Ident); ok {
			for _, each := range []ast.Expr{node.Key, node.Value} {
				if name, ok := each.(*ast.Ident); ok && name.Name != "_" {
					w.f.aliases[name.Name] = over.Name
				}
			}
		}
	case *ast.AssignStmt:
		if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
			name, named := node.Lhs[0].(*ast.Ident)
			value, valued := node.Rhs[0].(*ast.Ident)
			if named && valued {
				w.f.aliases[name.Name] = value.Name
			}
		}
	case *ast.KeyValueExpr:
		// A container request's Image: testpg's own Image in package testpg, testpg.Image elsewhere.
		key, ok := node.Key.(*ast.Ident)
		if !ok || key.Name != "Image" {
			break
		}
		switch value := node.Value.(type) {
		case *ast.Ident:
			if value.Name == "Image" && w.read.pkg == "testpg" {
				w.f.starts = "starts a container of testpg.Image"
			}
		case *ast.SelectorExpr:
			if x, ok := value.X.(*ast.Ident); ok && w.read.testpg[x.Name] && value.Sel.Name == "Image" {
				w.f.starts = "starts a container of testpg.Image"
			}
		}
	}
	return w
}

// call keeps what a call says, and answers the walk of its function and arguments.
func (w factWalk) call(call *ast.CallExpr) ast.Visitor {
	w.inConcat = false
	name, qualifier := callee(call.Fun)
	if name == "" {
		return w
	}
	f := w.f
	if !w.inText {
		f.keepStatementCall(call, name)
	}
	f.calls[name]++
	if w.inText {
		f.quoted[name]++
	}
	// A listed function runs its site wherever its value goes, a text reader's argument included.
	if qualifier != "" || bareName(call.Fun) {
		if entry, ok := w.read.delegates[qualifier+"."+name]; ok {
			f.delegated[entry] = append(f.delegated[entry], w.line(call))
			f.keepStatementSite(call, w.read.delegates[qualifier+"."+name])
		}
	}
	switch {
	case w.read.dbcost[qualifier] && name == "Start":
		if len(call.Args) >= 2 {
			kind, _ := stringLiteral(call.Args[1])
			f.spans[kind]++
		}
	case w.read.dbcost[qualifier] && name == "Migration":
		f.migrationSpan = true
		w.inMigration = true
	case name == "ServerReading":
		phase := ""
		if len(call.Args) >= 3 {
			phase, _ = stringLiteral(call.Args[2])
		}
		f.phases = append(f.phases, phase)
	case qualifier == "deliveryseed" && name == "Write":
		f.seedWrite = true
	case qualifier == "pgmigrate" && name == "Exec":
		f.applies = true
	}
	f.applies = f.applies || migrationAppliers[name]
	f.sends = f.sends || statementSenders[name]
	if migrationReaderCalls[name] {
		f.reads = append(f.reads, fmt.Sprintf("%s at line %d", name, w.line(call)))
		f.readsText = f.readsText || name == "MigrationText"
	}
	if name == "ReadFile" {
		// os.ReadFile(name), a ReadFile method (an embed.FS's) and fs.ReadFile(fsys, name).
		at := 0
		if qualifier == "fs" {
			at = 1
		}
		if at < len(call.Args) {
			names, idents := pathOf(call.Args[at])
			if names {
				f.reads = append(f.reads, fmt.Sprintf("a ReadFile of a migrations directory at line %d", w.line(call)))
				f.readsText = true
			}
			for ident := range idents {
				f.readIdents[ident] = w.line(call)
			}
		}
	}
	if name == "Exec" && len(call.Args) == 2 && !w.inMigration {
		if field, ok := call.Args[1].(*ast.SelectorExpr); ok && field.Sel.Name == "SQL" {
			f.untimedSQL = append(f.untimedSQL, w.line(call))
		}
	}
	if name == "Command" || name == "CommandContext" {
		w.program(call, name)
	}
	if textReaders[qualifier+"."+name] {
		w.inText = true
	}
	if statementParameters[name] && len(call.Args) > 2 {
		// The arguments after the statement are its parameters, values the server binds and
		// never runs: a literal there is text the code looks a statement up by, no site.
		ast.Walk(w, call.Fun)
		for i, arg := range call.Args {
			parameter := w
			parameter.inText = w.inText || i >= 2
			ast.Walk(parameter, arg)
		}
		return nil
	}
	return w
}

// program reads the program an exec.Command or exec.CommandContext runs: postgres, by a literal
// path or a variable whose name holds it (ownServer's ownServerPostgres, serverPrograms' postgres),
// starts a server, as pg_ctl does with start; initdb prepares a data directory and starts none.
func (w factWalk) program(call *ast.CallExpr, name string) {
	args := call.Args
	if name == "CommandContext" && len(args) > 0 {
		args = args[1:]
	}
	if len(args) == 0 {
		return
	}
	var program string
	switch arg := args[0].(type) {
	case *ast.BasicLit:
		if text, ok := stringLiteral(arg); ok {
			program = path.Base(text)
		}
	case *ast.Ident:
		program = arg.Name
	case *ast.SelectorExpr:
		program = arg.Sel.Name
	}
	program = strings.ToLower(program)
	switch {
	case strings.Contains(program, "postgres"):
		w.f.starts = "runs postgres"
	case strings.Contains(program, "pg_ctl") || strings.Contains(program, "pgctl"):
		for _, arg := range args[1:] {
			if text, ok := stringLiteral(arg); ok && text == "start" {
				w.f.starts = "runs pg_ctl start"
			}
		}
	case strings.Contains(program, "initdb"):
		w.f.initdb = true
	}
}

func (w factWalk) line(node ast.Node) int { return w.read.fileSet.Position(node.Pos()).Line }

// callee is the name a call calls by, and the name of the package or value it is selected from
// ("" for a plain name, or one selected from no name).
func callee(fun ast.Expr) (name, qualifier string) {
	switch fun := fun.(type) {
	case *ast.Ident:
		return fun.Name, ""
	case *ast.SelectorExpr:
		if x, ok := fun.X.(*ast.Ident); ok {
			return fun.Sel.Name, x.Name
		}
		return fun.Sel.Name, ""
	case *ast.IndexExpr:
		return callee(fun.X)
	case *ast.IndexListExpr:
		return callee(fun.X)
	}
	return "", ""
}

// bareName is whether fun is a plain name, with or without type arguments, rather than one
// selected from another.
func bareName(fun ast.Expr) bool {
	switch fun := fun.(type) {
	case *ast.Ident:
		return true
	case *ast.IndexExpr:
		return bareName(fun.X)
	case *ast.IndexListExpr:
		return bareName(fun.X)
	}
	return false
}

// literalText is a string literal's text, lower-cased.
func literalText(lit *ast.BasicLit) string {
	text, err := strconv.Unquote(lit.Value)
	if err != nil {
		text = lit.Value
	}
	return strings.ToLower(text)
}

// stringLiteral is expr's text where it is a string literal.
func stringLiteral(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(lit.Value)
	return text, err == nil
}

// opens is whether text, lower-cased, begins with opening once its leading blanks are cut.
func opens(text, opening string) bool {
	return strings.HasPrefix(strings.TrimLeft(text, " \t\r\n"), opening)
}

// concatenatedRename is whether the concatenation expr is a rename: its first operand a literal
// that opens an alter of a database, and one of its literals naming rename.
func concatenatedRename(expr *ast.BinaryExpr) bool {
	operands := concatenated(expr, nil)
	first, ok := operands[0].(*ast.BasicLit)
	if !ok || first.Kind != token.STRING || !opens(literalText(first), alterOpening) {
		return false
	}
	for _, operand := range operands {
		if lit, ok := operand.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(literalText(lit), "rename") {
			return true
		}
	}
	return false
}

// concatenated is the operands of the + concatenation expr, in order.
func concatenated(expr ast.Expr, operands []ast.Expr) []ast.Expr {
	switch e := expr.(type) {
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return concatenated(e.Y, concatenated(e.X, operands))
		}
	case *ast.ParenExpr:
		return concatenated(e.X, operands)
	}
	return append(operands, expr)
}

// pathOf reads a path a ReadFile is handed, or a constant's value: whether a literal of it names a
// migrations directory (an element "migrations" of a slash-separated literal, a filepath.Join's
// element or a + operand), and the names it refers to, which a constant of the package can make
// such a path.
func pathOf(expr ast.Expr) (names bool, idents map[string]bool) {
	idents = map[string]bool{}
	ast.Inspect(expr, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.BasicLit:
			if text, ok := stringLiteral(node); ok && slices.Contains(strings.Split(text, "/"), "migrations") {
				names = true
			}
		case *ast.Ident:
			idents[node.Name] = true
		case *ast.SelectorExpr:
			// A field, or a package's member (filepath.Join, os.Args), is no constant of this
			// package's.
			return false
		}
		return true
	})
	return names, idents
}

// byPlainName indexes a directory's functions by the name their callers call them by.
func byPlainName(facts []*funcFacts) map[string][]*funcFacts {
	index := map[string][]*funcFacts{}
	for _, f := range facts {
		index[f.plain] = append(index[f.plain], f)
	}
	return index
}

// closure is the functions of a directory for which holds is true, or which call one of the
// directory's functions for which it is: a helper's timing reaches each function that calls it.
func closure(facts []*funcFacts, holds func(*funcFacts) bool) map[*funcFacts]bool {
	index := byPlainName(facts)
	found := map[*funcFacts]bool{}
	for _, f := range facts {
		found[f] = holds(f)
	}
	for added := true; added; {
		added = false
		for _, f := range facts {
			if found[f] {
				continue
			}
			for name := range f.calls {
				if slices.ContainsFunc(index[name], func(g *funcFacts) bool { return g != f && found[g] }) {
					found[f] = true
					added = true
					break
				}
			}
		}
	}
	return found
}

// key is how a listing names f: its file relative to the walk's root and its name.
func (f *funcFacts) key() string { return f.relative + " " + f.name }

// at is how an offence names f: its path as walked, its line and its name.
func (f *funcFacts) at(line int) string { return fmt.Sprintf("%s:%d %s", f.file, line, f.name) }

// judgeSites holds each function of a directory to M2: for each kind, the sites it holds, its
// literals, its calls of the directory's builders of that kind outside a text position (a
// statement's parameters, a textReaders call) and its calls of the functions siteDelegates lists
// for that kind, are no more than the spans of that kind it records. A listed function is held to
// its listing instead (judgeDelegate).
func (w *workWalk) judgeSites(facts []*funcFacts) {
	builders := map[string]string{}
	for _, f := range facts {
		if f.builder != "" && f.delegate == "" {
			builders[f.plain] = f.builder
		}
	}
	for _, f := range facts {
		for entry, lines := range f.delegated {
			w.delegateCalls[entry] += len(lines)
		}
		if f.delegate != "" {
			w.judgeDelegate(f, builders)
			continue
		}
		if f.builder != "" {
			continue
		}
		for _, kind := range siteKinds {
			lines := slices.Clone(f.sites[kind])
			built, delegated := w.sitesOf(f, builders, kind)
			n := len(lines) + built + len(delegated)
			if n == 0 {
				continue
			}
			if _, ok := w.exempt.sites[f.key()]; ok {
				w.usedSites[f.key()] = true
				if !slices.Contains(w.inventory.exemptUsed[kind], f.key()) {
					w.inventory.exemptUsed[kind] = append(w.inventory.exemptUsed[kind], f.key())
				}
				continue
			}
			if f.spans[kind] >= n {
				continue
			}
			line := f.line
			switch {
			case len(lines) > 0:
				line = lines[0]
			case len(delegated) > 0:
				line = slices.Min(delegated)
			}
			w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], fmt.Sprintf(
				"%s: %d %s site(s) (%d literal, %d built by a call of a builder, %d run by a call of a listed function) and %d testdbcost.Start span(s) of kind %q",
				f.at(line), n, kind, len(lines), built, len(delegated), f.spans[kind], kind))
		}
	}
}

// sitesOf is what f holds of kind beside its literals: its calls of the directory's builders of
// that kind outside a text position, and the lines of its calls of the functions siteDelegates
// lists for that kind.
func (w *workWalk) sitesOf(f *funcFacts, builders map[string]string, kind string) (built int, delegated []int) {
	for name, builderKind := range builders {
		if builderKind == kind {
			built += f.calls[name] - f.quoted[name]
		}
	}
	for entry, lines := range f.delegated {
		if w.exempt.delegates[entry] == kind {
			delegated = append(delegated, lines...)
		}
	}
	return built, delegated
}

// judgeDelegate holds a function siteDelegates lists to its listing: it holds exactly one
// database site, of the kind listed, since each of its callers counts each call of it as one, and
// it starts no span, since those callers time it.
func (w *workWalk) judgeDelegate(f *funcFacts, builders map[string]string) {
	w.declared[f.delegate] = true
	kind := w.exempt.delegates[f.delegate]
	held, listed := 0, 0
	for _, each := range siteKinds {
		built, delegated := w.sitesOf(f, builders, each)
		n := len(f.sites[each]) + built + len(delegated)
		held += n
		if each == kind {
			listed = n
		}
	}
	if held != 1 || listed != 1 {
		w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], fmt.Sprintf(
			"%s: listed in siteDelegates as running one %s site for its callers, each of whose calls of it is that site, but it holds %d database site(s), %d of kind %q",
			f.at(f.line), kind, held, listed, kind))
	}
	spans := 0
	for _, n := range f.spans {
		spans += n
	}
	if spans > 0 {
		w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], fmt.Sprintf(
			"%s: listed in siteDelegates, whose callers time each call of it, but it starts %d testdbcost.Start span(s) of its own, which would time its site twice",
			f.at(f.line), spans))
	}
	if f.migrationSpan {
		w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], fmt.Sprintf(
			"%s: listed in siteDelegates, whose callers time each call of it, but it calls testdbcost.Migration, which starts a span of its own",
			f.at(f.line)))
	}
}

// judgeMigrations holds a directory to M2c: an Exec of a migration's SQL outside the Report
// points runs in testdbcost.Migration, and each function of test code that reads shipped
// migration text times it, hands it to a runner that reports it, answers it to callers that are
// judged in turn, or is listed as reading it without running it.
func (w *workWalk) judgeMigrations(dir string, facts []*funcFacts, constants map[string]bool) {
	for _, f := range facts {
		if slices.Contains(w.exempt.reportPoints, f.relative) {
			continue
		}
		for _, line := range f.untimedSQL {
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, f.at(line)+
				": runs a migration's SQL outside testdbcost.Migration, which times it as the migration it is")
		}
	}
	testCode := slices.ContainsFunc(strings.Split(dir, "/"), func(element string) bool { return strings.HasSuffix(element, "test") })
	timed := closure(facts, func(f *funcFacts) bool { return f.migrationSpan })
	applies := closure(facts, func(f *funcFacts) bool { return f.applies })
	sends := closure(facts, func(f *funcFacts) bool { return f.sends })
	reads := map[*funcFacts][]string{}
	text := map[*funcFacts]bool{}
	for _, f := range facts {
		what := slices.Clone(f.reads)
		text[f] = f.readsText
		for ident, line := range f.readIdents {
			if constants[ident] || constants[f.aliases[ident]] {
				what = append(what, fmt.Sprintf("a ReadFile of %s, a migrations directory's path, at line %d", ident, line))
				text[f] = true
			}
		}
		if len(what) > 0 {
			reads[f] = what
		}
	}
	// A reader that sends no statement and answers a value hands what it read to its callers,
	// which read it in turn: a file's text where it read one.
	index := byPlainName(facts)
	returner := map[*funcFacts]bool{}
	for added := true; added; {
		added = false
		for _, f := range facts {
			if reads[f] != nil && !returner[f] && !timed[f] && !applies[f] && !sends[f] && f.returns {
				returner[f] = true
				added = true
			}
		}
		for _, f := range facts {
			for name := range f.calls {
				for _, g := range index[name] {
					if g == f || !returner[g] {
						continue
					}
					if what := "what " + g.plain + " answers"; !slices.Contains(reads[f], what) {
						reads[f] = append(reads[f], what)
						added = true
					}
					if text[g] && g.returnsText && !text[f] {
						text[f] = true
						added = true
					}
				}
			}
		}
	}
	for _, f := range facts {
		if reads[f] == nil || !(f.test || testCode) {
			continue
		}
		_, listed := w.exempt.migrations[f.key()]
		// A file's text runs only through an Exec of the test's own, which a runner the test also
		// calls does not time; a set of migrations can go to a runner that reports each.
		judged := timed[f] || returner[f] || (!text[f] && applies[f])
		switch {
		case judged && listed:
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, f.key()+
				": listed as reading shipped migration text without running it, but it times or applies what it reads, or answers it; take it out of the listing")
			w.usedReaders[f.key()] = true
		case judged:
		case listed:
			w.usedReaders[f.key()] = true
		case text[f]:
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, fmt.Sprintf(
				"%s: reads a shipped migration's text (%s) and runs none of it inside testdbcost.Migration",
				f.at(f.line), strings.Join(reads[f], ", ")))
		default:
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, fmt.Sprintf(
				"%s: reads shipped migrations (%s) and neither runs them inside testdbcost.Migration nor hands them to a runner that reports each (a store's Migrate, applyMigration, pgmigrate.Exec or ExecNonTransactional)",
				f.at(f.line), strings.Join(reads[f], ", ")))
		}
	}
}

// judgeServers holds a directory to M2d: a function that starts a Postgres server reads its
// counters twice, once after the start and once before the stop, and one that only runs initdb is
// a listed preparer.
func (w *workWalk) judgeServers(facts []*funcFacts) {
	for _, f := range facts {
		_, listed := w.exempt.preparers[f.key()]
		if listed {
			w.usedPrep[f.key()] = true
		}
		switch {
		case f.starts != "":
			if listed {
				w.inventory.unreadServers = append(w.inventory.unreadServers, f.key()+
					": listed as a preparer that starts no server, but it "+f.starts)
			}
			if len(f.phases) < 2 || !slices.Contains(f.phases, "before") || !slices.Contains(f.phases, "after") {
				w.inventory.unreadServers = append(w.inventory.unreadServers, fmt.Sprintf(
					"%s: %s and records %d ServerReading call(s) with phases %q; it reads the server's counters once after the start (\"before\") and once before the stop (\"after\")",
					f.at(f.line), f.starts, len(f.phases), f.phases))
			}
		case f.initdb && !listed:
			w.inventory.unreadServers = append(w.inventory.unreadServers, f.at(f.line)+
				": runs initdb and starts no server; list it among the preparers, which need no reading, or read the server it starts")
		case listed && !f.initdb:
			w.inventory.unreadServers = append(w.inventory.unreadServers, f.key()+
				": listed as a preparer, but it runs no initdb any more; take it out of the listing")
		}
	}
}

// judgeSeeds holds a test helper package to M2e: each exported function that writes a test's
// rows through a database it is handed, named for a seed, or that calls deliveryseed.Write,
// records a seed span or calls a function of its package that does.
func (w *workWalk) judgeSeeds(dir string, facts []*funcFacts) {
	if !strings.HasSuffix(path.Base(dir), "test") {
		return
	}
	timed := closure(facts, func(f *funcFacts) bool { return f.spans["seed"] > 0 })
	for _, f := range facts {
		if f.test || f.method || !f.exported {
			continue
		}
		if !f.seedWrite && !(f.databaseParam && seedName(f.plain)) {
			continue
		}
		if timed[f] {
			continue
		}
		w.inventory.untimedSeeds = append(w.inventory.untimedSeeds, f.at(f.line)+
			": writes a test's rows as a shared seed and records no testdbcost.Start span of kind \"seed\", nor calls a function of its package that does")
	}
}

// seedName is whether name is a seed's: Seed, Write or Fill, alone or followed by a capital.
func seedName(name string) bool {
	for _, seed := range seedNames {
		rest, ok := strings.CutPrefix(name, seed)
		if !ok {
			continue
		}
		if first, _ := utf8.DecodeRuneInString(rest); rest == "" || unicode.IsUpper(first) {
			return true
		}
	}
	return false
}

// finish adds each listing no function used, each listed delegate the walk found no declaration
// or call of, and each Report point that reports nothing, then sorts every list.
func (w *workWalk) finish() {
	for key := range w.exempt.sites {
		if !w.usedSites[key] {
			for _, kind := range siteKinds {
				w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], key+": exempt, but it holds no database site any more; take it out of the exemptions")
			}
		}
	}
	for entry, kind := range w.exempt.delegates {
		switch {
		case !w.declared[entry]:
			w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], entry+": listed in siteDelegates, but no function of the module has that name; take it out of the listing")
		case w.delegateCalls[entry] == 0:
			w.inventory.unrecorded[kind] = append(w.inventory.unrecorded[kind], entry+": listed in siteDelegates, but no Go file of the module calls it any more; take it out of the listing")
		}
	}
	for key := range w.exempt.migrations {
		if !w.usedReaders[key] {
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, key+": listed as reading shipped migration text, but no such function reads it any more; take it out of the listing")
		}
	}
	for key := range w.exempt.preparers {
		if !w.usedPrep[key] {
			w.inventory.unreadServers = append(w.inventory.unreadServers, key+": listed as a preparer, but no such function is there any more; take it out of the listing")
		}
	}
	for _, point := range w.exempt.reportPoints {
		if !w.reported[point] {
			w.inventory.untimedMigration = append(w.inventory.untimedMigration, point+": a Report point, whose Exec of a migration's SQL needs no testdbcost.Migration, but it calls no reportMigration")
		}
	}
	for _, kind := range siteKinds {
		slices.Sort(w.inventory.unrecorded[kind])
	}
	slices.Sort(w.inventory.untimedMigration)
	slices.Sort(w.inventory.unreadServers)
	slices.Sort(w.inventory.untimedSeeds)
}
