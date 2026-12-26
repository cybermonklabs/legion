package contractstore

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

type sourceFile struct {
	name, text, language, exclusion string
	target                          string
	texts                           []sourceText
	tokens                          []sourceToken
	scripts                         []*shellScript
	independent                     bool
	// foreign marks Go whose statements the search leaves out.
	foreign bool
	// sql says whether the source holds a statement, once that is read.
	sql *bool
	// reader is a source that reads this one, where its bytes are not text, and sealed says that a part
	// of them is packed in a way that the search does not read.
	reader string
	sealed bool
	// other holds the places of the texts that go to another product's database.
	other map[string]bool
}

// sourceTree is every source of one revision.
type sourceTree struct {
	files    map[string]*sourceFile
	names    []string
	failures []string
}

func readTree(repo fs.FS) *sourceTree {
	tree := &sourceTree{files: map[string]*sourceFile{}}
	fail := func(name string, err any) {
		tree.failures = append(tree.failures, fmt.Sprintf("%s: unread source: %v", name, err))
	}
	inspect := func(name, target string) error {
		data, err := fs.ReadFile(repo, target)
		if err != nil {
			fail(name, err)
			return nil
		}
		file := &sourceFile{name: name, target: target, exclusion: sourceExclusion(name)}
		tree.files[name] = file
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			file.language = "binary"
			if file.exclusion == "" && !pictures[path.Ext(name)] {
				file.unpack(data, 0)
			}
			return nil
		}
		file.language = sourceLanguage(name, string(data[:min(len(data), 256)]))
		if file.exclusion == "" {
			file.text = string(data)
		}
		return nil
	}
	err := fs.WalkDir(repo, ".", func(name string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			fail(name, err)
		case entry.IsDir():
			if name != "." && generatedDirectory(path.Base(name)) {
				return fs.SkipDir
			}
		case entry.Type()&fs.ModeSymlink != 0:
			if err := contractsource.WalkSourceLink(repo, name, func(alias, target string) error {
				return inspect(alias, target)
			}); err != nil {
				fail(name, err)
			}
		case !entry.Type().IsRegular():
			fail(name, "not a regular file")
		default:
			return inspect(name, name)
		}
		return nil
	})
	if err != nil {
		fail(".", err)
	}
	for name := range tree.files {
		tree.names = append(tree.names, name)
	}
	slices.Sort(tree.names)
	for _, name := range tree.names {
		if file := tree.files[name]; file.exclusion == "" {
			file.read()
		}
	}
	return tree
}

func generatedDirectory(name string) bool {
	return name == ".git" || name == ".codegraph" || name == "node_modules" || strings.HasPrefix(name, "bazel-")
}

// sourceExclusion says why a source can hold a name that nothing runs: the schema and its records,
// history, and what only a Go test reads.
func sourceExclusion(name string) string {
	switch {
	case schemaInput(name), strings.Contains(name, "/dispatch/tables/records/"), strings.Contains(name, "/dispatch/tables/owners/"), strings.Contains(name, "/dispatch/tables/baseline/"):
		return "schema"
	case recordOfPast(name):
		return "history"
	case contractsource.Excluded(name):
		return "test"
	}
	return ""
}

func sourceLanguage(name, text string) string {
	switch path.Base(name) {
	case "BUILD", "BUILD.bazel":
		return "build"
	}
	if strings.HasPrefix(path.Base(name), "Dockerfile") || strings.HasSuffix(name, ".Dockerfile") {
		return "image"
	}
	switch path.Ext(name) {
	case ".go":
		return "go"
	case ".sql":
		return "sql"
	case ".jq":
		return "jq"
	case ".sh", ".bash":
		return "shell"
	case ".py", ".bzl":
		return "python"
	case ".yaml", ".yml":
		return "yaml"
	case ".md", ".mdx":
		return "document"
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	}
	if first, _, _ := strings.Cut(text, "\n"); strings.HasPrefix(first, "#!") {
		if strings.Contains(first, "python") {
			return "python"
		}
		if strings.Contains(first, "sh") {
			return "shell"
		}
	}
	return "unknown"
}

type documentBlock struct {
	text, language string
	line           int
}

func documentBlocks(text string) []documentBlock {
	var blocks []documentBlock
	var body strings.Builder
	fence, language, line := "", "", 0
	for index, text := range strings.SplitAfter(text, "\n") {
		trimmed := strings.TrimSpace(text)
		if fence == "" {
			if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
				fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, trimmed[:1]))]
				language, line = strings.TrimSpace(trimmed[len(fence):]), index+2
			}
			continue
		}
		if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
			blocks = append(blocks, documentBlock{body.String(), language, line})
			body.Reset()
			fence = ""
			continue
		}
		body.WriteString(text)
	}
	if fence != "" {
		blocks = append(blocks, documentBlock{body.String(), language, line})
	}
	return blocks
}

// imageCopies are the lines of an image that name another image or a file.
var imageCopies = regexp.MustCompile(`(?m)^(?:FROM|COPY|ADD)\s.*$`)

// clientCommand finds a database client where a text can start it as a command.
var clientCommand = regexp.MustCompile(`(^|[\s;&|("'/` + "`" + `])(psql|pg_dump|pg_dumpall|pg_restore|pgbench)(\s|$)`)

func (f *sourceFile) read() {
	switch f.language {
	case "shell":
		if !f.script(sourceText{text: f.text, line: 1}) {
			f.texts = append(f.texts, plainText(f.text, 1))
		}
	case "python", "javascript":
		program := programTexts(f.text, 1, f.language == "python")
		f.texts, f.tokens = program.texts, program.tokens
		if program.broken {
			f.texts = append(f.texts, plainText(f.text, 1))
		}
		f.formats()
	case "go":
		f.texts, f.tokens = goTexts(f.text)
	case "jq":
		f.texts = jqTexts(f.text)
	case "build":
		for _, text := range programTexts(f.text, 1, true).texts {
			if strings.ContainsAny(text.text, " \t\n") {
				f.texts = append(f.texts, text)
			}
		}
	case "yaml":
		f.blocks()
	case "image":
		f.texts = []sourceText{plainText(imageCopies.ReplaceAllString(f.text, ""), 1)}
	case "document":
		fenced := map[int]bool{}
		for _, block := range documentBlocks(f.text) {
			for index := range strings.Count(block.text, "\n") + 2 {
				fenced[block.line+index-1] = true
			}
			switch block.language {
			case "", "sh", "bash", "shell", "console":
				if !f.script(sourceText{text: strings.TrimPrefix(block.text, "$ "), line: block.line}) {
					f.texts = append(f.texts, plainText(block.text, block.line))
				}
			default:
				f.texts = append(f.texts, plainText(block.text, block.line))
			}
		}
		for index, line := range strings.Split(f.text, "\n") {
			if !fenced[index+1] {
				for _, code := range documentCode.FindAllString(line, -1) {
					f.texts = append(f.texts, plainText(strings.Trim(code, "`"), index+1))
				}
			}
		}
	case "binary":
	default:
		f.texts = []sourceText{plainText(f.text, 1)}
	}
	for index := range f.texts {
		if f.language == "shell" || f.language == "yaml" || f.language == "javascript" {
			f.texts[index].openFormats()
		}
		for at := range f.texts[index].holes {
			if f.texts[index].holes[at].script == nil {
				f.texts[index].holes[at].program = f
			}
		}
	}
	for index, part := range f.tokens {
		if part.string {
			for at := range f.texts[part.text].holes {
				f.texts[part.text].holes[at].at = index
			}
		}
	}
	for _, call := range f.lists() {
		script := &shellScript{source: f.name, values: map[string][]shellBinding{}, functions: map[string][]*shellCall{}, calls: []*shellCall{call}}
		f.scripts = append(f.scripts, script)
	}
	for _, text := range f.texts {
		if f.language != "unknown" && f.language != "yaml" && (strings.Contains(text.text, "psql") || strings.Contains(text.text, "pg")) && strings.ContainsAny(strings.TrimSpace(text.text), " \n") && clientCommand.MatchString(text.text) {
			f.script(text)
		}
	}
}

// script reads a text as a shell script, and answers whether all of it is one. What the parser read
// before it stopped stays, since the rest of the text is searched as plain text.
func (f *sourceFile) script(text sourceText) bool {
	script := readShell(f.name, text)
	whole := len(script.broken) == 0
	if whole || f.language == "shell" && len(f.scripts) == 0 {
		f.scripts = append(f.scripts, script)
		f.texts = append(f.texts, script.texts...)
	}
	return whole
}

// SourceUses reports what a revision's sources still use of what each change takes away. It searches
// every source that is not proved independent for the name, and refuses where a name or a statement
// can come from elsewhere. The Go reader judges the statements that Go runs.
func SourceUses(repo fs.FS, judged Judged, changes []Change) ([]Use, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	tree := readTree(repo)
	tree.classify(judged)
	var failures []error
	for _, failure := range tree.failures {
		failures = append(failures, errors.New(failure))
	}
	gaps := tree.gaps(judged)
	for _, change := range changes {
		for _, gap := range gaps {
			if gap.reaches(change) {
				failures = append(failures, fmt.Errorf("cannot verify %s: %s:%d: %s", change.Target(), gap.source, gap.line, gap.reason))
			}
		}
	}
	uses := tree.uses(judged.Texts, changes)
	sortUses(uses)
	return slices.Compact(uses), errors.Join(failures...)
}

func (t *sourceTree) classify(judged Judged) {
	graph := newSourceGraph(t.files)
	scopes := graph.membership()
	for name, file := range t.files {
		if file.independent = scopes[name].kind == testScope || evaluations[name] != ""; file.independent && file.language != "javascript" && file.language != "python" {
			file.text, file.texts, file.tokens, file.scripts = "", nil, nil, nil
		}
	}
	t.foreign(judged)
	for name, file := range t.files {
		if file.language != "binary" || file.independent || pictures[path.Ext(name)] {
			continue
		}
		for _, edge := range graph.in[name] {
			if from := t.files[edge.from]; from != nil && !from.independent && from.language != "document" && from.language != "build" {
				file.reader = edge.from
			}
		}
	}
}

// evaluations are the sources that serve tests and measurements although a document starts them, with
// the reason. The rule covers what they start, and not their own statements.
var evaluations = map[string]string{
	"packages/dispatch/e2e/reset.ts":                   "empties its whole database, and has to name every table",
	"packages/envoy/scripts/capture-stored-formats.sh": "works on a database that it makes",
	"packages/envoy/scripts/corpus-copy.sh":            "works on a copy that it makes",
	"packages/envoy/scripts/corpus-copy-tables.txt":    "is the list of the tables of that copy",
	"scripts/e2e/answers-cursor.sh":                    "works on a database that it makes",
	"scripts/e2e/answers-cursor.ts":                    "works on a database that it makes",
	"scripts/search-measure/copy_run.py":               "works on a copy that it makes",
	"scripts/search-measure/copy_run_job.py":           "works on a copy that it makes",
}

// pictures are the files that no program reads a name from.
var pictures = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".ico": true, ".icns": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".pdf": true, ".mp4": true, ".webm": true, ".mp3": true}

// read lists the sources that the search covers.
func (t *sourceTree) searched() []*sourceFile {
	var files []*sourceFile
	for _, name := range t.names {
		if file := t.files[name]; file.exclusion == "" && !file.independent {
			files = append(files, file)
		}
	}
	return files
}

// uses lists where a source writes what a change takes away.
func (t *sourceTree) uses(judged string, changes []Change) []Use {
	var uses []Use
	names := make([]writtenName, len(changes))
	for index, change := range changes {
		names[index] = nameOf(change)
	}
	for _, file := range t.searched() {
		if file.foreign {
			continue
		}
		for _, text := range file.texts {
			if text.part || len(file.other) != 0 && file.other[text.place()] {
				continue
			}
			lower := strings.ToLower(text.text)
			for index, change := range changes {
				name := names[index]
				at := strings.Index(lower, name.text)
				whole := at < 0 && name.takesRow(lower)
				if at < 0 && !whole || text.reads(change) || file.language == "go" && text.judged(judged) {
					continue
				}
				source := fmt.Sprintf("%s:%d", file.name, text.line+strings.Count(lower[:max(at, 0)], "\n"))
				if whole {
					source += " (a whole row)"
				}
				uses = append(uses, Use{Source: source, Change: change, Written: true})
			}
		}
		if file.language != "javascript" {
			continue
		}
		lower := strings.ToLower(file.text)
		for index, change := range changes {
			if line := file.key(lower, names[index].text, change.Column != ""); line != 0 {
				uses = append(uses, Use{Source: fmt.Sprintf("%s:%d (a key)", file.name, line), Change: change, Written: true})
			}
		}
	}
	return uses
}

// writtenName is how a source writes what a change takes away.
type writtenName struct {
	text string
	// table finds a statement that reads the table of a column, and whole one that takes its rows by
	// the table's name alone.
	table, whole *regexp.Regexp
	relation     string
}

func nameOf(change Change) writtenName {
	table := strings.ToLower(change.Table)
	if change.Column == "" {
		return writtenName{text: table}
	}
	place := `["\\(]*(?:public["\\]*\s*\.\s*["\\]*)?` + regexp.QuoteMeta(table) + `\b`
	return writtenName{
		text: strings.ToLower(change.Column), relation: table,
		table: regexp.MustCompile(`(?:\b(?:from|join|update|into|only|using)\s|,)\s*` + place),
		whole: regexp.MustCompile(`\binto\s+` + place + `["\\]*\s+(?:values|select|default|overriding)\b|\bcopy\s+` + place + `["\\]*\s+(?:from|to)\b|\btable\s+` + place + `["\\]*\s*(?:;|$)`),
	}
}

// wholeRow finds a statement that takes each column of a row without naming it.
var wholeRow = regexp.MustCompile(`\bselect\s+(?:all\s+|distinct\s+(?:on\s*\([^)]*\)\s*)?)?\*|[a-z0-9_"]\.\*\s*(?:[,)\x00]|::|\bfrom\b|\binto\b|$)|,\s*\*\s*(?:,|\bfrom\b)|\breturning\s+\*|\b(?:to_jsonb?|row_to_json|jsonb?_agg|array_agg|hstore)\(\s*(?:distinct\s+)?[a-z_"]+\s*(?:[,)]|\border\b)|\bnatural\s+(?:[a-z]+\s+)*join\b`)

// takesRow reports a text with a statement that takes whole rows of the table.
func (n writtenName) takesRow(lower string) bool {
	if n.table == nil || !strings.Contains(lower, n.relation) {
		return false
	}
	for statement := range strings.SplitSeq(lower, ";") {
		if n.whole.MatchString(statement) || wholeRow.MatchString(statement) && n.table.MatchString(statement) {
			return true
		}
	}
	return false
}

// key answers the line of an object of JavaScript that has the name as a bare key, or 0. Any program
// can list the keys of an object of tables. A column is a key of most records, so there the source
// itself has to list keys.
func (f *sourceFile) key(lower, name string, column bool) int {
	if !strings.Contains(lower, name) || column && !listsKeys.MatchString(f.text) {
		return 0
	}
	for index := 1; index+1 < len(f.tokens); index++ {
		part, before, after := f.tokens[index], f.tokens[index-1], f.tokens[index+1]
		if !part.string && !before.string && !after.string && after.value == ":" && (before.value == "{" || before.value == "," || before.value == "\n") && strings.EqualFold(part.value, name) {
			return part.line
		}
	}
	return 0
}

var listsKeys = regexp.MustCompile(`\bObject\s*\.\s*(?:keys|entries)\s*\(|\bfor\s*\(\s*(?:const|let|var)\s+\w+\s+in\b`)

// reads reports a text whose every statement that writes the name reads exactly, and uses nothing
// that the change takes away.
func (text sourceText) reads(change Change) bool {
	name := strings.ToLower(change.Table)
	if change.Column != "" {
		name = strings.ToLower(change.Column)
	}
	for _, statement := range statements(text.text) {
		if !strings.Contains(strings.ToLower(statement), name) && (change.Column == "" || !strings.Contains(strings.ToLower(statement), strings.ToLower(change.Table))) {
			continue
		}
		used, err := Uses(filled(statement), change)
		if err != nil || used {
			return false
		}
	}
	return !text.open
}

// filled puts a value in each gap: a gap in quotes is a part of a value, and any other is a parameter.
func filled(statement string) string {
	var written strings.Builder
	quoted := false
	for index := range len(statement) {
		switch char := statement[index]; {
		case char == hole && quoted:
			written.WriteByte('x')
		case char == hole:
			written.WriteString("$1")
		default:
			if char == '\'' {
				quoted = !quoted
			}
			written.WriteByte(char)
		}
	}
	return written.String()
}

// statements cuts a text at each semicolon that no quote holds, and drops the commands of psql.
func statements(text string) []string {
	var parts []string
	var written strings.Builder
	quote := ""
	for index := 0; index < len(text); index++ {
		rest := text[index:]
		switch {
		case quote != "":
			if strings.HasPrefix(rest, quote) {
				written.WriteString(quote)
				index += len(quote) - 1
				quote = ""
				continue
			}
		case rest[0] == '\'' || rest[0] == '"':
			quote = rest[:1]
		case rest[0] == '$':
			if tag := dollarQuote.FindString(rest); tag != "" {
				written.WriteString(tag)
				index += len(tag) - 1
				quote = tag
				continue
			}
		case strings.HasPrefix(rest, "--"):
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				end = len(rest)
			}
			index += end - 1
			continue
		case rest[0] == '\\' && (index == 0 || text[index-1] == '\n' || text[index-1] == ' '):
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				end = len(rest)
			}
			index += end - 1
			parts = append(parts, written.String())
			written.Reset()
			continue
		case rest[0] == ';':
			parts = append(parts, written.String())
			written.Reset()
			continue
		}
		written.WriteByte(rest[0])
	}
	return append(parts, written.String())
}

var dollarQuote = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)?\$`)

func schemaInput(name string) bool {
	for _, segment := range strings.Split(name, "/") {
		if segment == "migrations" || segment == "schema" {
			return true
		}
	}
	return strings.HasSuffix(name, ".up.sql") || strings.HasSuffix(name, ".down.sql")
}
