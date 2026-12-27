package contractstore

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
)

type sourceParts struct {
	text, language string
	texts          []sourceText
	tokens         []sourceToken
	scripts        []*shellScript
	sealed         bool
	unread         []int
	header         *goHeader
}

type sourceFile struct {
	sourceParts
	name, target, exclusion string
	independent, foreign    bool
	sql                     *bool
	reader                  string
	other                   map[string]bool
}

// Sources searches the trees of one comparison. It parses a file that several trees hold once.
type Sources struct{ parsed sync.Map }

type parsedKey struct {
	name   string
	digest [sha256.Size]byte
}

type parsedParts struct {
	once  sync.Once
	parts sourceParts
}

type sourceTree struct {
	files    map[string]*sourceFile
	names    []string
	failures []string
}

func (s *Sources) read(repo fs.FS) *sourceTree {
	tree := &sourceTree{files: map[string]*sourceFile{}}
	fail := func(name string, err any) {
		tree.failures = append(tree.failures, fmt.Sprintf("%s: unread source: %v", name, err))
	}
	add := func(name, target string) error {
		tree.files[name] = &sourceFile{name: name, target: target, exclusion: sourceExclusion(name)}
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
			if err := contractsource.WalkSourceLink(repo, name, add); err != nil {
				fail(name, err)
			}
		case !entry.Type().IsRegular():
			fail(name, "not a regular file")
		default:
			return add(name, name)
		}
		return nil
	})
	if err != nil {
		fail(".", err)
	}
	tree.names = slices.Sorted(maps.Keys(tree.files))
	unread := make([]error, len(tree.names))
	inParallel(len(tree.names), func(index int) { unread[index] = s.load(repo, tree.files[tree.names[index]]) })
	for index, err := range unread {
		if err != nil {
			fail(tree.names[index], err)
		}
	}
	tree.leaveMigrations()
	return tree
}

func inParallel(count int, do func(index int)) {
	var next atomic.Int64
	var workers sync.WaitGroup
	for range min(count, runtime.GOMAXPROCS(0)) {
		workers.Go(func() {
			for index := int(next.Add(1)) - 1; index < count; index = int(next.Add(1)) - 1 {
				do(index)
			}
		})
	}
	workers.Wait()
}

func (s *Sources) load(repo fs.FS, file *sourceFile) error {
	data, err := fs.ReadFile(repo, file.target)
	if err != nil {
		return err
	}
	if file.exclusion != "" {
		file.parse(data)
		return nil
	}
	held, _ := s.parsed.LoadOrStore(parsedKey{file.name, sha256.Sum256(data)}, &parsedParts{})
	parsed := held.(*parsedParts)
	parsed.once.Do(func() {
		one := sourceFile{name: file.name}
		one.parse(data)
		parsed.parts = one.sourceParts
	})
	file.sourceParts = parsed.parts
	return nil
}

func (f *sourceFile) parse(data []byte) {
	binary := !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0
	f.language = "binary"
	if !binary {
		f.language = sourceLanguage(f.name, string(data[:min(len(data), 256)]))
	}
	if f.exclusion != "" {
		return
	}
	if !binary {
		f.text = string(data)
	} else if !pictures[path.Ext(f.name)] {
		f.unpack(data, 0)
	}
	f.read()
}

func generatedDirectory(name string) bool {
	return name == ".git" || name == ".codegraph" || name == "node_modules" || strings.HasPrefix(name, "bazel-")
}

var (
	tableRecord   = regexp.MustCompile(`/dispatch/tables/(?:(?:records|owners)/[^/]+\.yaml|baseline/.+\.txt)$`)
	migrationName = regexp.MustCompile(`/[0-9]+_[^/]+\.up\.sql$`)
)

func (t *sourceTree) leaveMigrations() {
	migrations := slices.DeleteFunc(slices.Clone(t.names), func(name string) bool { return !migrationName.MatchString(name) })
	var held [][]string
	for _, name := range t.names {
		if file := t.files[name]; file.language == "go" && file.exclusion == "" {
			for _, patterns := range embeds(file) {
				if slices.ContainsFunc(migrations, func(name string) bool { return embedsFile(patterns, name) }) {
					held = append(held, patterns)
				}
			}
		}
	}
	for _, name := range t.names {
		if path.Ext(name) != ".sql" {
			continue
		}
		up := name
		if stem, down := strings.CutSuffix(name, ".down.sql"); down {
			up = stem + ".up.sql"
		}
		if path.Dir(name) == MigrationDir || slices.ContainsFunc(held, func(patterns []string) bool { return embedsFile(patterns, up) }) {
			t.files[name].exclusion = "schema"
		}
	}
}

func sourceExclusion(name string) string {
	switch {
	case tableRecord.MatchString(name):
		return "schema"
	case pageOfPast.MatchString(name):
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

var documentQuote = regexp.MustCompile(`^[ \t]*(?:>[ \t]?)+`)

func documentBlocks(text string) []documentBlock {
	var blocks []documentBlock
	var body strings.Builder
	fence, language, line := "", "", 0
	quoted := false
	for index, text := range strings.SplitAfter(text, "\n") {
		quote := documentQuote.FindString(text)
		if fence == "" {
			quoted = quote != ""
		}
		if quoted {
			text = text[len(quote):]
		}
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

var imageCopies = regexp.MustCompile(`(?m)^(?:FROM|COPY|ADD)\s.*$`)

var clientCommand = regexp.MustCompile(`(^|[\s;&|("'/` + "`" + `])(psql|pg_dump|pg_dumpall|pg_restore|pgbench|vacuumdb|reindexdb|clusterdb)(\s|$)`)

func (f *sourceFile) read() {
	switch f.language {
	case "shell":
		if !f.runs(sourceText{text: f.text, line: 1}) {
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
		f.header = readHeader(f.name, f.text)
	case "jq":
		f.texts = jqTexts(f.text)
	case "build":
		program := programTexts(f.text, 1, true)
		passed := passedWords(program.tokens)
		for index, text := range program.texts {
			if passed[index] || strings.ContainsAny(text.text, " \t\n") {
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
			case "sh", "bash", "shell":
				if !f.runs(sourceText{text: strings.TrimPrefix(block.text, "$ "), line: block.line}) {
					f.texts = append(f.texts, plainText(block.text, block.line))
				}
			case "", "console":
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
		for index, line := range strings.Split(f.text, "\n") {
			if clientCommand.MatchString(line) {
				f.script(sourceText{text: strings.TrimSuffix(strings.TrimSpace(line), ","), line: index + 1})
			}
		}
		f.inner()
		f.texts = append(f.texts, plainText(f.text, 1))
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
	if f.language != "unknown" && f.language != "yaml" {
		f.inner()
	}
}

func (f *sourceFile) inner() {
	for _, text := range f.texts {
		if (strings.Contains(text.text, "psql") || strings.Contains(text.text, "pg")) && strings.ContainsAny(strings.TrimSpace(text.text), " \n") && clientCommand.MatchString(text.text) {
			f.script(text.shell())
		}
	}
}

func passedWords(tokens []sourceToken) map[int]bool {
	passed := map[int]bool{}
	for index, part := range tokens {
		if part.string || part.value == "name" || index+1 >= len(tokens) || tokens[index+1].value != "=" {
			continue
		}
		words := slices.Contains([]string{"args", "cmd", "env"}, part.value)
		for _, word := range tokens[index+2 : argumentEnd(tokens, index+2)] {
			if word.string && (words || !strings.ContainsAny(word.value, "./:")) {
				passed[word.text] = true
			}
		}
	}
	return passed
}

func (f *sourceFile) runs(text sourceText) bool {
	whole := f.script(text)
	if !whole && clientCommand.MatchString(text.text) {
		f.unread = append(f.unread, text.line)
	}
	return whole
}

func (f *sourceFile) script(text sourceText) bool {
	script := readShell(f.name, text)
	whole := len(script.broken) == 0
	if whole || f.language == "shell" && len(f.scripts) == 0 {
		f.scripts = append(f.scripts, script)
		f.texts = append(f.texts, script.texts...)
	}
	return whole
}

// Uses reports what a revision's sources still use of what each change takes away. It searches
// every source that is not proved independent for the name, and refuses where a name or a statement
// can come from elsewhere. The Go reader judges the statements that Go runs.
func (s *Sources) Uses(repo fs.FS, judged Judged, changes []Change) ([]Use, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	tree := s.read(repo)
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
	independent := graph.independent()
	for name, file := range t.files {
		if file.independent = independent[name] || evaluations[name] != ""; file.independent && file.language != "javascript" && file.language != "python" {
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

var pictures = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".ico": true, ".icns": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true, ".pdf": true, ".mp4": true, ".webm": true, ".mp3": true}

func (t *sourceTree) searched() []*sourceFile {
	var files []*sourceFile
	for _, name := range t.names {
		if file := t.files[name]; file.exclusion == "" && !file.independent {
			files = append(files, file)
		}
	}
	return files
}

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
				if at < 0 && (name.relation == "" || !strings.Contains(lower, name.relation)) || !text.takes(change, name, at >= 0) || file.language == "go" && text.judged(judged) {
					continue
				}
				source := fmt.Sprintf("%s:%d", file.name, text.lineAfter(lower[:max(at, 0)]))
				if at < 0 {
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

type writtenName struct {
	text         string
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

var wholeRow = regexp.MustCompile(`\bselect\s+(?:all\s+|distinct\s+(?:on\s*\([^)]*\)\s*)?)?\*|[a-z0-9_"]\.\*\s*(?:[,)\x00]|::|\bfrom\b|\binto\b|$)|,\s*\*\s*(?:,|\bfrom\b)|\breturning\s+\*|\b(?:to_jsonb?|row_to_json|jsonb?_agg|array_agg|hstore)\(\s*(?:distinct\s+)?[a-z_"]+\s*(?:[,)]|\border\b)|\bnatural\s+(?:[a-z]+\s+)*join\b`)

func (n writtenName) takesRow(lower string) bool {
	for statement := range strings.SplitSeq(lower, ";") {
		if strings.Contains(statement, n.relation) && (n.whole.MatchString(statement) || wholeRow.MatchString(statement) && n.table.MatchString(statement)) {
			return true
		}
	}
	return false
}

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

var listsKeys = regexp.MustCompile(`\bObject\s*\.\s*(?:keys|entries)\s*\(|\bfor\s*\(\s*(?:const|let|var)\s+\w+\s+in\b|\$\{\s*sql\s*\(`)

var rowless = regexp.MustCompile(`^\s*(?:truncate|lock|alter|drop)\s`)

func (text sourceText) takes(change Change, name writtenName, written bool) bool {
	for _, statement := range statements(text.text) {
		lower := strings.ToLower(statement)
		if !strings.Contains(lower, name.text) && (name.relation == "" || !strings.Contains(lower, name.relation) || rowless.MatchString(lower)) {
			continue
		}
		if used, err := Uses(filled(statement), change); used || err != nil && (written || name.takesRow(lower)) {
			return true
		}
	}
	return false
}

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
			if option := longOption.FindString(rest); option != "" {
				index += len(option) - 1
				continue
			}
			line, _, _ := strings.Cut(rest, "\n")
			index += len(line) - 1
			continue
		case strings.HasPrefix(rest, `\;`):
			index++
			parts = append(parts, written.String())
			written.Reset()
			continue
		case rest[0] == '\\' && (index == 0 || strings.IndexByte(" \t\n", text[index-1]) >= 0):
			line, _, _ := strings.Cut(rest, "\n")
			index += len(line) - 1
			parts = append(parts, written.String(), clientStatement(line))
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

var (
	dollarQuote = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)?\$`)
	longOption  = regexp.MustCompile(`^--[a-z][a-z-]*=`)
	describes   = regexp.MustCompile(`^\\(?:d[A-Za-z]*|sf|sv|z|echo|qecho|warn)\+?(?:\s|$)`)
	copiedFile  = regexp.MustCompile(`(?i)^((?:[^']|'[^']*')*\b(?:from|to)\s+)(?:program\s+)?(?:'[^']*'|\S+)`)
)

func clientStatement(line string) string {
	if describes.MatchString(line) {
		return ""
	}
	if copied, ok := strings.CutPrefix(line, `\copy`); ok {
		return "copy" + copiedFile.ReplaceAllString(copied, "${1}stdin")
	}
	return line
}
