package topology_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

// module is the Envoy module's import path, and moduleRoot its directory from this package.
const (
	module     = "github.com/sjawhar/envoy"
	moduleRoot = ".."
)

// goFiles parses the non-test Go files of dir, and of its subdirectories outside testdata when
// recursive, keeping only files whose source holds one of the words.
func goFiles(t *testing.T, dir string, recursive bool, words ...string) []*ast.File {
	t.Helper()
	var files []*ast.File
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != dir && (!recursive || entry.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(words) > 0 && !slices.ContainsFunc(words, func(word string) bool { return bytes.Contains(source, []byte(word)) }) {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, source, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files = append(files, file)
		return nil
	})
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	return files
}

// constants are a package's top-level constant expressions by name, with the files' imports
// (alias to import path) each expression may name.
type constants struct {
	exprs   map[string]ast.Expr
	imports map[string]map[string]string
}

// constantsOf collects files' top-level constants.
func constantsOf(files []*ast.File) constants {
	c := constants{exprs: map[string]ast.Expr{}, imports: map[string]map[string]string{}}
	for _, file := range files {
		aliases := fileImports(file)
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if i < len(value.Values) {
						c.exprs[name.Name] = value.Values[i]
						c.imports[name.Name] = aliases
					}
				}
			}
		}
	}
	return c
}

// evaluator reads string constants across the packages it knows, by import path.
type evaluator map[string]constants

// value is the string a constant expression of package pkg holds: known is false for one it
// cannot read, and text false for one that is no string.
func (e evaluator) value(pkg string, expr ast.Expr, aliases map[string]string, depth int) (value string, text, known bool) {
	if depth > 20 {
		return "", false, false
	}
	switch x := expr.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false, true
		}
		unquoted, err := strconv.Unquote(x.Value)
		return unquoted, err == nil, err == nil
	case *ast.ParenExpr:
		return e.value(pkg, x.X, aliases, depth+1)
	case *ast.Ident:
		return e.named(pkg, x.Name, depth+1)
	case *ast.SelectorExpr:
		root, ok := x.X.(*ast.Ident)
		if !ok {
			return "", false, false
		}
		return e.named(aliases[root.Name], x.Sel.Name, depth+1)
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false, true
		}
		left, leftText, leftKnown := e.value(pkg, x.X, aliases, depth+1)
		right, rightText, rightKnown := e.value(pkg, x.Y, aliases, depth+1)
		if !leftKnown || !rightKnown {
			return "", false, false
		}
		return left + right, leftText && rightText, true
	}
	return "", false, false
}

// named is the value of the constant name of package pkg.
func (e evaluator) named(pkg, name string, depth int) (string, bool, bool) {
	c, ok := e[pkg]
	if !ok {
		return "", false, false
	}
	expr, ok := c.exprs[name]
	if !ok {
		return "", false, false
	}
	return e.value(pkg, expr, c.imports[name], depth)
}

// storeName matches a constant's value that names a store.
var storeName = regexp.MustCompile(`^[A-Za-z0-9-]+(_[A-Za-z0-9-]+)*$`)

// storeNames are the stores the files of package pkg name, each as its backing stream: a
// top-level constant whose name ends in Bucket (a bucket, KV_<value>) or Stream (a stream) and
// whose value names a store, and the Bucket of each nats.KeyValueConfig literal. unread are the
// constants and literals of that shape whose value it cannot read.
func storeNames(e evaluator, pkg string, files []*ast.File, scanKVConfig bool) (names map[string]string, unread []string) {
	names = map[string]string{}
	c := constantsOf(files)
	for name, expr := range c.exprs {
		if !ast.IsExported(name) {
			continue
		}
		bucket, stream := strings.HasSuffix(name, "Bucket"), strings.HasSuffix(name, "Stream")
		if !bucket && !stream {
			continue
		}
		value, text, known := e.value(pkg, expr, c.imports[name], 0)
		switch {
		case !known:
			unread = append(unread, pkg+"."+name)
		case !text || !storeName.MatchString(value):
		case bucket:
			names["KV_"+value] = pkg + "." + name
		default:
			names[value] = pkg + "." + name
		}
	}
	if !scanKVConfig {
		return names, unread
	}
	for _, file := range files {
		aliases := fileImports(file)
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			selector, ok := literal.Type.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "KeyValueConfig" {
				return true
			}
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if key, isIdent := field.Key.(*ast.Ident); !isIdent || key.Name != "Bucket" {
					continue
				}
				if value, text, known := e.value(pkg, field.Value, aliases, 0); known && text {
					names["KV_"+value] = pkg + " KeyValueConfig"
				} else {
					unread = append(unread, pkg+" KeyValueConfig")
				}
			}
			return true
		})
	}
	return names, unread
}

// fileImports are file's imports, alias to path.
func fileImports(file *ast.File) map[string]string {
	aliases := map[string]string{}
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		alias := filepath.Base(path)
		if spec.Name != nil {
			alias = spec.Name.Name
		}
		aliases[alias] = path
	}
	return aliases
}

// Every stream and bucket name constant of internal/bus, natsgrant and legiontasks, and every
// such constant and nats.KeyValueConfig of internal/dispatch and cmd/dispatch, names a store the
// table has a row of, but natsgrant.HoldBarrierStream, which the held operator makes and removes
// inside a writer hold. The control is a source with one more bucket constant, which the check
// names.
func TestTheTopologyDeclaresEveryStoreEnvoyNames(t *testing.T) {
	t.Parallel()
	e := evaluator{
		module + "/topology":   constantsOf(goFiles(t, ".", false)),
		module + "/cievidence": constantsOf(goFiles(t, filepath.Join(moduleRoot, "cievidence"), false)),
	}
	sources := []struct {
		dir       string
		recursive bool
	}{
		{"internal/bus", false}, {"natsgrant", false}, {"legiontasks", false},
		{"internal/dispatch", true}, {"cmd/dispatch", true},
	}
	parsed := map[string][]*ast.File{}
	for _, source := range sources {
		var words []string
		if source.recursive {
			words = []string{"Bucket", "Stream", "KeyValueConfig"}
		}
		files := goFiles(t, filepath.Join(moduleRoot, source.dir), source.recursive, words...)
		parsed[source.dir] = files
		if !source.recursive {
			e[module+"/"+source.dir] = constantsOf(files)
		}
	}
	declared := map[string]bool{}
	for _, store := range topology.Declared() {
		declared[store.Name()] = true
	}
	found := map[string]string{}
	for _, source := range sources {
		names, unread := storeNames(e, module+"/"+source.dir, parsed[source.dir], source.recursive)
		for _, name := range unread {
			t.Errorf("cannot read the store %s names", name)
		}
		for stream, from := range names {
			found[stream] = from
		}
	}
	for _, want := range []string{topology.Stream, "KV_envoy_interests", "KV_legion_tasks", "KV_envoy_webhook_redelivery", "ENVOY_HOLD_BARRIER"} {
		if _, ok := found[want]; !ok {
			t.Fatalf("the scan found no %s, so it read too little: %v", want, found)
		}
	}
	for stream, from := range found {
		if stream != "ENVOY_HOLD_BARRIER" && !declared[stream] {
			t.Errorf("%s names the store %s, which has no row", from, stream)
		}
	}

	control, err := parser.ParseFile(token.NewFileSet(), "control.go", `package control
const OrphanBucket = "envoy_orphan"`, 0)
	if err != nil {
		t.Fatal(err)
	}
	names, _ := storeNames(e, "control", []*ast.File{control}, false)
	if names["KV_envoy_orphan"] == "" || declared["KV_envoy_orphan"] {
		t.Fatalf("control: a constant OrphanBucket is found as %v", names)
	}
}

// ownerLiterals are the Owner values of the Store literals of file, and how many Store literals
// name none.
func ownerLiterals(file *ast.File) (owners []string, unnamed int) {
	isStore := func(expr ast.Expr) bool {
		ident, ok := expr.(*ast.Ident)
		return ok && ident.Name == "Store"
	}
	var visit func(literal *ast.CompositeLit, store bool)
	visit = func(literal *ast.CompositeLit, store bool) {
		if array, ok := literal.Type.(*ast.ArrayType); ok && isStore(array.Elt) {
			for _, element := range literal.Elts {
				if row, ok := element.(*ast.CompositeLit); ok {
					visit(row, true)
				}
			}
			return
		}
		if !store && !isStore(literal.Type) {
			return
		}
		for _, element := range literal.Elts {
			field, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Owner" {
				if value, ok := field.Value.(*ast.BasicLit); ok {
					owner, _ := strconv.Unquote(value.Value)
					owners = append(owners, owner)
					return
				}
			}
		}
		unnamed++
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if literal, ok := node.(*ast.CompositeLit); ok {
			visit(literal, false)
			return false
		}
		return true
	})
	return owners, unnamed
}

// ownerFaults names each Store literal of the package's files, by file name, whose Owner is not
// its file's key (rows_<key in lower case>.go), or that sits outside such a file.
func ownerFaults(files map[string]*ast.File) (faults []string, counts map[string]int) {
	counts = map[string]int{}
	for name, file := range files {
		owners, unnamed := ownerLiterals(file)
		key, isRows := strings.CutPrefix(strings.TrimSuffix(name, ".go"), "rows_")
		key = strings.ToUpper(key)
		if unnamed > 0 {
			faults = append(faults, name+" holds a row naming no owner literally")
		}
		for _, owner := range owners {
			switch {
			case !isRows:
				faults = append(faults, name+" holds a row of "+owner+" outside its owner's file")
			case owner != key:
				faults = append(faults, name+" holds a row of "+owner)
			default:
				counts[owner]++
			}
		}
	}
	return faults, counts
}

// Each row sits in its owner's file, rows_<owner key in lower case>.go, with that key as its
// Owner, and every row of the table, each fixed declaration its owner keeps outside the table
// until it supplies the store's capacity (MailboxFixedSettings, TransfersFixedSettings), and each
// row the table does not hold until it refuses an unresolved row (rowsINFRA8632), is one such
// literal. The control moves one row's owner, and the check names its file.
func TestEachRowSitsInItsOwnersFile(t *testing.T) {
	t.Parallel()
	files := map[string]*ast.File{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files[name] = file
	}
	faults, counts := ownerFaults(files)
	if len(faults) > 0 {
		t.Fatalf("rows outside their owners' files: %v", faults)
	}
	declared := map[string]int{}
	outside := append([]topology.Store{topology.MailboxFixedSettings(), topology.TransfersFixedSettings()}, topology.RowsINFRA8632()...)
	for _, store := range append(topology.Declared(), outside...) {
		declared[store.Owner]++
	}
	if len(declared) != len(counts) {
		t.Fatalf("the owners of the table's rows and the fixed declarations %v, the files' %v", declared, counts)
	}
	for owner, n := range declared {
		if counts[owner] != n {
			t.Errorf("the table and the fixed declarations hold %d rows of %s, its file %d literals", n, owner, counts[owner])
		}
	}

	control, err := parser.ParseFile(token.NewFileSet(), "rows_infra-1.go", `package topology
func rows() []Store { return []Store{{Owner: "INFRA-2"}} }`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := ownerFaults(map[string]*ast.File{"rows_infra-1.go": control}); !slices.Equal(got, []string{"rows_infra-1.go holds a row of INFRA-2"}) {
		t.Fatalf("control: a row of INFRA-2 in rows_infra-1.go is named %v", got)
	}
}

// imports are the import paths of the non-test Go files of dir.
func imports(t *testing.T, dir string) []string {
	t.Helper()
	var paths []string
	for _, file := range goFiles(t, dir, false) {
		for _, spec := range file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
		}
	}
	return paths
}

// topology imports only the standard library, nats.go, cievidence and legiontasks, and neither it
// nor internal/topology reaches, through the Envoy module's packages it imports, any module
// package but topology, internal/topology, cievidence and legiontasks: no serving package
// (internal/bus, natsgrant, internal/streamset, internal/testnats or any other).
func TestTopologyImportsNoServingPackage(t *testing.T) {
	t.Parallel()
	for _, path := range imports(t, ".") {
		first, _, _ := strings.Cut(path, "/")
		if strings.Contains(first, ".") && path != "github.com/nats-io/nats.go" && path != module+"/cievidence" && path != module+"/legiontasks" {
			t.Errorf("topology imports %s", path)
		}
	}
	allowed := []string{module + "/topology", module + "/internal/topology", module + "/cievidence", module + "/legiontasks"}
	queue := []string{module + "/topology", module + "/internal/topology"}
	seen := map[string]bool{}
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]
		if seen[pkg] {
			continue
		}
		seen[pkg] = true
		if !slices.Contains(allowed, pkg) {
			t.Errorf("topology or internal/topology reaches %s", pkg)
			continue
		}
		for _, path := range imports(t, filepath.Join(moduleRoot, strings.TrimPrefix(pkg, module+"/"))) {
			if strings.HasPrefix(path, module+"/") {
				queue = append(queue, path)
			}
		}
	}
	if !seen[module+"/legiontasks"] {
		t.Fatal("the walk never reached legiontasks, so it read too little")
	}
}

// intakeSpec is one row of INFRA-8421's table of stores: the names its Store cell holds, and its
// Kind and settings and Limit cells.
type intakeSpec struct {
	names       []string
	kind, limit string
}

// backticked are the backticked words of text, in order.
var backticked = regexp.MustCompile("`([^`]+)`")

func words(text string) []string {
	var found []string
	for _, match := range backticked.FindAllStringSubmatch(text, -1) {
		found = append(found, match[1])
	}
	return found
}

// intakeSpecs are the rows of testdata/intake-stores.md's table and the spec version its first
// line names.
func intakeSpecs(t *testing.T) (version string, specs []intakeSpec) {
	t.Helper()
	raw, err := os.ReadFile("testdata/intake-stores.md")
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	lines := strings.Split(string(raw), "\n")
	match := regexp.MustCompile(`--version (\d+)`).FindStringSubmatch(lines[0])
	if match == nil {
		t.Fatalf("the fixture's first line names no spec version: %q", lines[0])
	}
	var columns map[string]int
	for _, line := range lines {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		switch {
		case columns == nil:
			columns = map[string]int{}
			for i, cell := range cells {
				columns[cell] = i
			}
			for _, want := range []string{"Store", "Kind and settings", "Limit"} {
				if _, ok := columns[want]; !ok {
					t.Fatalf("the fixture's table has no column %q", want)
				}
			}
		case strings.HasPrefix(cells[0], "---"):
		default:
			specs = append(specs, intakeSpec{names: words(cells[columns["Store"]]), kind: cells[columns["Kind and settings"]], limit: cells[columns["Limit"]]})
		}
	}
	if len(specs) == 0 {
		t.Fatal("the fixture's table holds no row")
	}
	return match[1], specs
}

// number reads the first group of pattern in text as a number with thousands commas, and false
// where text does not match.
func number(pattern, text string) (int64, bool) {
	match := regexp.MustCompile(pattern).FindStringSubmatch(text)
	if match == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(match[1], ",", ""), 10, 64)
	return n, err == nil
}

// sizeLimit is a limit cell's byte limit: "<n> GiB" or "<n> MiB".
func sizeLimit(cell string) (int64, bool) {
	if n, ok := number(`^([\d,]+) GiB`, cell); ok {
		return n << 30, true
	}
	if n, ok := number(`^([\d,]+) MiB`, cell); ok {
		return n << 20, true
	}
	return 0, false
}

// isIntake is whether name, a store's own name, is one of intake's.
func isIntake(name string) bool {
	return strings.HasPrefix(name, "ENVOY_INTAKE_") || strings.HasPrefix(name, "envoy_intake_")
}

// ownName is a row's store name: a stream's, a bucket's or an object store's own.
func ownName(store topology.Store) string {
	switch {
	case store.Bucket != nil:
		return store.Bucket.Bucket
	case store.ObjectStore != nil:
		return store.ObjectStore.Bucket
	default:
		return store.Stream.Name
	}
}

// intakeFaults names each difference between specs, INFRA-8421's table at version, and stores:
// each intake store of the table has a row of its kind with the table's settings and limits, its
// durables on their stream, and its keys in its write rule; each intake row of stores is a store
// of the table, owned by INFRA-7056 and sourced from that spec version; and the kept webhook
// redelivery bucket is INFRA-7056's with its key.
func intakeFaults(version string, specs []intakeSpec, stores []topology.Store) []string {
	var faults []string
	fault := func(name, what string) { faults = append(faults, name+": "+what) }
	row := func(name string) (topology.Store, bool) {
		i := slices.IndexFunc(stores, func(store topology.Store) bool { return ownName(store) == name })
		if i < 0 {
			return topology.Store{}, false
		}
		return stores[i], true
	}
	named := map[string]bool{}
	lastStream := ""
	for _, spec := range specs {
		if len(spec.names) == 0 {
			continue
		}
		name := spec.names[0]
		for _, n := range spec.names {
			named[n] = true
		}
		has := func(phrase string) bool { return strings.Contains(strings.ToLower(spec.kind), phrase) }
		switch {
		case strings.HasPrefix(spec.kind, "Stream."):
			lastStream = name
			store, ok := row(name)
			if !ok || store.Stream == nil {
				fault(name, "no stream row")
				continue
			}
			config := store.Config()
			var subjects []string
			for _, word := range words(spec.kind) {
				if strings.HasPrefix(word, "envoy.intake.") {
					subjects = append(subjects, regexp.MustCompile(`<[^>]+>`).ReplaceAllString(word, "*"))
				}
			}
			if !slices.Equal(config.Subjects, subjects) {
				fault(name, "subjects "+strings.Join(config.Subjects, " ")+", the spec "+strings.Join(subjects, " "))
			}
			if has("interest retention") && config.Retention != nats.InterestPolicy {
				fault(name, "retention")
			}
			if has("no age limit") && config.MaxAge != 0 {
				fault(name, "age")
			}
			if has("discard new") && config.Discard != nats.DiscardNew {
				fault(name, "discard")
			}
			if n, ok := number(`a limit of ([\d,]+) messages`, spec.kind); ok && config.MaxMsgs != n {
				fault(name, "count limit")
			}
			if n, ok := number(`and ([\d,]+) messages`, spec.limit); ok && config.MaxMsgs != n {
				fault(name, "count limit")
			}
			if n, ok := number(`largest message ([\d,]+) MiB`, spec.kind); ok && int64(config.MaxMsgSize) != n<<20 {
				fault(name, "largest message")
			}
			if n, ok := number(`duplicate window ([\d,]+) minutes`, spec.kind); ok && config.Duplicates != time.Duration(n)*time.Minute {
				fault(name, "duplicate window")
			}
			if limit, ok := sizeLimit(spec.limit); !ok || config.MaxBytes != limit {
				fault(name, "byte limit")
			}
		case strings.Contains(spec.kind, "durable consumer"):
			stream := lastStream
			for _, word := range words(spec.kind) {
				if strings.HasPrefix(word, "ENVOY_INTAKE_") {
					stream = word
				}
			}
			var filters []string
			for _, word := range words(spec.kind) {
				if strings.HasSuffix(word, ".>") {
					filters = append(filters, word)
				}
			}
			match := regexp.MustCompile(`at most ([\d,]+) unacknowledged(?: for \w+ and ([\d,]+) for \w+)?`).FindStringSubmatch(spec.kind)
			wait, waitOK := number(`acknowledgement wait of ([\d,]+) seconds`, spec.kind)
			store, ok := row(stream)
			if !ok || match == nil || !waitOK || len(filters) != len(spec.names) {
				fault(name, "durables the check cannot read on "+stream)
				continue
			}
			for i, durable := range spec.names {
				pending, _ := strconv.Atoi(strings.ReplaceAll(match[1+i], ",", ""))
				j := slices.IndexFunc(store.Consumers, func(c topology.Consumer) bool { return c.Config.Durable == durable })
				if j < 0 {
					fault(durable, "no durable on "+stream)
					continue
				}
				c := store.Consumers[j].Config
				if c.FilterSubject != filters[i] || c.MaxAckPending != pending || c.AckWait != time.Duration(wait)*time.Second ||
					c.AckPolicy != nats.AckExplicitPolicy || c.DeliverPolicy != nats.DeliverAllPolicy || c.MaxDeliver > 0 || c.Replicas != 3 {
					fault(durable, "settings")
				}
			}
		case strings.HasPrefix(spec.kind, "Object store"):
			store, ok := row(name)
			if !ok || store.ObjectStore == nil {
				fault(name, "no object store row")
				continue
			}
			if !slices.Contains(words(spec.kind), store.Name()) {
				fault(name, "stream "+store.Name())
			}
			if limit, ok := sizeLimit(spec.limit); !ok || store.Config().MaxBytes != limit || store.ObjectStore.TTL != 0 {
				fault(name, "byte limit or age")
			}
		case strings.HasPrefix(spec.kind, "Key-value bucket"), strings.HasPrefix(spec.kind, "Kept as today"):
			store, ok := row(name)
			if !ok || store.Bucket == nil {
				fault(name, "no bucket row")
				continue
			}
			for _, key := range words(spec.kind) {
				if key != name && !strings.Contains(store.WriteRule, key) {
					fault(name, "write rule without the key "+key)
				}
			}
			if strings.Contains(store.WriteRule, "covered.") {
				fault(name, "a covered key")
			}
			if store.Owner != "INFRA-7056" {
				fault(name, "owner "+store.Owner)
			}
			if strings.HasPrefix(spec.kind, "Kept as today") {
				continue
			}
			if has("history 1") && store.Bucket.History != 1 {
				fault(name, "history")
			}
			if has("no age limit") && store.Bucket.TTL != 0 {
				fault(name, "age")
			}
			if n, ok := number(`largest value ([\d,]+) MiB`, spec.kind); ok && int64(store.Bucket.MaxValueSize) != n<<20 {
				fault(name, "largest value")
			}
			if limit, ok := sizeLimit(spec.limit); !ok || store.Bucket.MaxBytes != limit {
				fault(name, "byte limit")
			}
		}
	}
	for _, store := range stores {
		name := ownName(store)
		if !isIntake(name) {
			continue
		}
		if !named[name] {
			fault(name, "a row of no store of INFRA-8421's table")
		}
		if store.Owner != "INFRA-7056" || !strings.Contains(store.Source, "INFRA-8421") || !strings.Contains(store.Source, "version "+version) {
			fault(name, "owner "+store.Owner+" and source "+store.Source)
		}
		for _, consumer := range store.Consumers {
			if !named[consumer.Config.Durable] {
				fault(consumer.Config.Durable, "a durable of no row of INFRA-8421's table")
			}
		}
	}
	return faults
}

// Every intake row is a store of INFRA-8421's spec, as testdata/intake-stores.md captures its
// table, with the table's settings and limits, and every intake store of that table has a row;
// the shared evidence bucket is INFRA-8727's to provision. The controls: a row the table does not
// hold, and a delivery stream below the table's limit, each named.
func TestEveryRowOfIntakeIsAStoreOfINFRA8421sSpec(t *testing.T) {
	t.Parallel()
	version, specs := intakeSpecs(t)
	if found := intakeFaults(version, specs, topology.Declared()); len(found) > 0 {
		t.Fatalf("the intake rows differ from INFRA-8421's spec version %s: %v", version, found)
	}
	extra := append(topology.Declared(), topology.Store{
		Bucket:   &nats.KeyValueConfig{Bucket: "envoy_intake_extra", History: 1},
		Owner:    "INFRA-7056",
		Source:   "INFRA-8421 version " + version,
		Writer:   "none",
		BackedUp: false,
	})
	if got := intakeFaults(version, specs, extra); !slices.Equal(got, []string{"envoy_intake_extra: a row of no store of INFRA-8421's table"}) {
		t.Fatalf("control: an extra intake row is named %v", got)
	}
	lowered := topology.Declared()
	for i := range lowered {
		if lowered[i].Name() == topology.IntakeDeliveriesStream {
			stream := *lowered[i].Stream
			stream.MaxBytes /= 2
			lowered[i].Stream = &stream
		}
	}
	if got := intakeFaults(version, specs, lowered); !slices.Equal(got, []string{topology.IntakeDeliveriesStream + ": byte limit"}) {
		t.Fatalf("control: a halved delivery stream limit is named %v", got)
	}
}
