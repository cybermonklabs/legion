package contractstore

import (
	"bytes"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	pgquery "github.com/wasilibs/go-pgquery"
)

// ProducerSite records a candidate, unresolved semantics and the evidence for any exclusion.
type ProducerSite struct {
	Source     string
	Line       int
	Kind       string
	Membership string
	Evidence   []string
	Exclusion  string
	Unknown    []string
	SQL        string
}

// ProducerInventory retains every discovered site and unread source diagnostic.
// MembershipUnknown contains caller-inventory gaps that prevent test-only exclusions.
type ProducerInventory struct {
	Sites             []ProducerSite
	Diagnostics       []string
	MembershipUnknown []string
}

type producerFile struct {
	name, text, language, exclusion string
	target, linkEvidence            string
	tokens                          []producerToken
	shell                           producerShell
}

type producerToken struct {
	value            string
	line             int
	literal, dynamic bool
}

// EnumerateProducers reads non-Go candidates and the caller evidence used to classify them.
// Unsupported caller semantics never prove test isolation.
func EnumerateProducers(repo fs.FS) ProducerInventory {
	var inventory ProducerInventory
	files := map[string]*producerFile{}
	inspect := func(name, target, evidence string) error {
		if files[name] != nil {
			return fmt.Errorf("duplicate resolved producer source %q -> %q", name, target)
		}
		data, err := fs.ReadFile(repo, target)
		if err != nil {
			inventory.Diagnostics = append(inventory.Diagnostics, fmt.Sprintf("%s -> %s: unread producer/client input: %v", name, target, err))
			return nil
		}
		file := &producerFile{name: name, target: target, exclusion: producerSourceExclusion(name), linkEvidence: evidence}
		files[name] = file
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			file.language = "binary"
			for _, client := range []string{"psql", "pg_dump", "psycopg", "asyncpg", "pg8000", "load-card-corpus"} {
				if bytes.Contains(data, []byte(client)) {
					inventory.Diagnostics = append(inventory.Diagnostics, fmt.Sprintf("%s: unread binary producer/client semantics naming %s", name, client))
				}
			}
			return nil
		}
		file.text = string(data)
		file.language = producerLanguage(name, file.text)
		if file.language == "go" || file.language == "build" {
			return nil
		}
		if file.language == "sql" {
			inventory.Sites = append(inventory.Sites, producerSQLSites(name, file.text)...)
			return nil
		}
		var sites []ProducerSite
		var failures []producerToken
		if file.language == "shell" {
			file.shell, failures = producerShellSource(file.text, 1)
			sites = producerShellSites(file)
		} else {
			file.tokens, failures = producerTokens(file.text)
			sites = producerScriptSites(file)
		}
		inventory.Sites = append(inventory.Sites, sites...)
		if file.language == "shell" || file.language == "python" || len(sites) != 0 {
			for _, failure := range failures {
				inventory.Sites = append(inventory.Sites, ProducerSite{Source: name, Line: failure.line, Kind: "parse-error", Unknown: []string{failure.value}})
			}
		}
		return nil
	}
	err := fs.WalkDir(repo, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			inventory.Diagnostics = append(inventory.Diagnostics, fmt.Sprintf("%s: unread producer/client input: %v", name, walkErr))
			return nil
		}
		if entry.IsDir() {
			if name != "." && producerGeneratedDirectory(path.Base(name)) {
				inventory.Sites = append(inventory.Sites, ProducerSite{Source: name, Kind: "excluded-tree", Exclusion: "generated or installed source tree", Evidence: []string{name + ": source inventory exclusion"}})
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			if contractsource.Excluded(name) {
				inventory.Sites = append(inventory.Sites, ProducerSite{Source: name, Kind: "excluded-link", Exclusion: "source inventory exclusion", Evidence: []string{name + ": source inventory exclusion"}})
				return nil
			}
			err := contractsource.WalkSourceLink(repo, name, func(alias, target string) error {
				return inspect(alias, target, fmt.Sprintf("%s: source link %s resolves to bound canonical source %s", alias, name, target))
			})
			if err != nil {
				inventory.Diagnostics = append(inventory.Diagnostics, fmt.Sprintf("%s: unread producer/client input: %v", name, err))
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			inventory.Diagnostics = append(inventory.Diagnostics, fmt.Sprintf("%s: unread producer/client input: non-regular source needs bound target contents", name))
			return nil
		}
		return inspect(name, name, "")
	})
	if err != nil {
		inventory.Diagnostics = append(inventory.Diagnostics, fmt.Sprintf("source inventory: %v", err))
	}
	membership, gaps := producerMembership(files, inventory.Sites, inventory.Diagnostics)
	inventory.MembershipUnknown = gaps
	for i := range inventory.Sites {
		site := &inventory.Sites[i]
		file := files[site.Source]
		if file == nil {
			continue
		}
		if file.exclusion != "" {
			site.Exclusion = file.exclusion
			site.Evidence = []string{site.Source + ": " + file.exclusion}
			site.Membership = "excluded"
		} else {
			result := membership[site.Source]
			site.Membership, site.Evidence = result.kind, slices.Clone(result.evidence)
			if result.kind == "test-only" {
				site.Exclusion = "all callers terminate at explicit test targets in a completely resolved caller inventory"
			}
		}
		if file.linkEvidence != "" {
			site.Evidence = append(site.Evidence, file.linkEvidence)
		}
	}
	slices.SortFunc(inventory.Sites, func(a, b ProducerSite) int {
		if n := strings.Compare(a.Source, b.Source); n != 0 {
			return n
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return inventory
}

func producerGeneratedDirectory(name string) bool {
	return name == ".git" || name == ".codegraph" || name == "node_modules" || strings.HasPrefix(name, "bazel-")
}

func producerSourceExclusion(name string) string {
	if schemaInput(name) {
		return "installed schema or migration input is checked by the schema reader"
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == "testdata" {
			return "testdata input excluded by the source inventory"
		}
	}
	if strings.HasSuffix(name, "_test.go") {
		return "Go test source excluded by the execution inventory"
	}
	return ""
}

func producerLanguage(name, text string) string {
	switch path.Base(name) {
	case "BUILD", "BUILD.bazel":
		return "build"
	}
	switch path.Ext(name) {
	case ".go":
		return "go"
	case ".sql":
		return "sql"
	case ".sh", ".bash":
		return "shell"
	case ".py":
		return "python"
	}
	if strings.HasPrefix(text, "#!") {
		first, _, _ := strings.Cut(text, "\n")
		if strings.Contains(first, "python") {
			return "python"
		}
		if strings.Contains(first, "sh") {
			return "shell"
		}
	}
	return "unknown"
}

func producerSQLSites(name, text string) []ProducerSite {
	text = psqlParameter.ReplaceAllString(text, "'contract_value'")
	parsed, err := pgquery.Parse(text)
	if err != nil {
		return []ProducerSite{{Source: name, Line: 1, Kind: "sql", SQL: text, Unknown: []string{"SQL parse failure: " + err.Error()}}}
	}
	var sites []ProducerSite
	for _, statement := range parsed.Stmts {
		start, end := int(statement.StmtLocation), len(text)
		if start > len(text) {
			start = 0
		}
		if statement.StmtLen > 0 && start+int(statement.StmtLen) <= len(text) {
			end = start + int(statement.StmtLen)
		}
		site := ProducerSite{Source: name, Line: 1 + strings.Count(text[:start], "\n"), Kind: "sql", SQL: text[start:end]}
		if _, err := Uses(site.SQL, Change{}); err != nil {
			site.Unknown = append(site.Unknown, "SQL dependency parse failure: "+err.Error())
		}
		sites = append(sites, site)
	}
	return sites
}

func producerTokens(text string) ([]producerToken, []producerToken) {
	var tokens, failures []producerToken
	line := 1
	for offset := 0; offset < len(text); {
		start, siteLine := offset, line
		switch text[offset] {
		case ' ', '\t', '\r':
			offset++
			continue
		case '#':
			for offset < len(text) && text[offset] != '\n' {
				offset++
			}
			continue
		case '\\':
			if offset+1 < len(text) && text[offset+1] == '\n' {
				line++
				offset += 2
				continue
			}
		case '\n':
			line++
		}
		if strings.ContainsRune("\n;|&(){}<>=,[]`", rune(text[offset])) {
			tokens = append(tokens, producerToken{value: text[offset : offset+1], line: siteLine})
			offset++
			continue
		}
		if text[offset] == '\'' || text[offset] == '"' {
			quote, width := text[offset], 1
			if offset+2 < len(text) && text[offset+1] == quote && text[offset+2] == quote {
				width = 3
			}
			offset += width
			body := offset
			closed := false
			for offset < len(text) {
				if text[offset] == quote && (width == 1 || offset+2 < len(text) && text[offset+1] == quote && text[offset+2] == quote) {
					closed = true
					break
				}
				if text[offset] == '\\' && offset+1 < len(text) {
					if text[offset+1] == '\n' {
						line++
					}
					offset += 2
					continue
				}
				if text[offset] == '\n' {
					line++
				}
				offset++
			}
			value := text[body:offset]
			if closed {
				offset += width
			} else {
				failures = append(failures, producerToken{value: "unterminated quoted producer/client source", line: siteLine})
			}
			tokens = append(tokens, producerToken{value: value, line: siteLine, literal: true})
			continue
		}
		for offset < len(text) && !strings.ContainsRune(" \t\r\n;|&(){}<>=,[]`'\"", rune(text[offset])) {
			offset++
		}
		if start == offset {
			offset++
		}
		tokens = append(tokens, producerToken{value: text[start:offset], line: siteLine})
	}
	return tokens, failures
}

func producerScriptSites(file *producerFile) []ProducerSite {
	var sites []ProducerSite
	command, previous := "", ""
	for _, token := range file.tokens {
		if !token.literal && strings.ContainsAny(token.value, "\n;|&(){}<>`") {
			command, previous = "", ""
			continue
		}
		if token.value == "=" {
			command, previous = "", "="
			continue
		}
		if command == "" {
			command = token.value
		}
		kind := ""
		if token.literal && sqlProducerText(token.value) {
			kind = "sql-generation"
		}
		if !token.literal && databaseProducer.MatchString(token.value) {
			kind = "postgres-driver"
		}
		if file.language == "python" && !token.literal && (token.value == "subprocess" || strings.HasPrefix(token.value, "subprocess.") || token.value == "os.system" || token.value == "os.popen" || strings.HasPrefix(token.value, "os.exec") || strings.HasPrefix(token.value, "os.spawn")) {
			kind = "process-input"
		}
		var quoted []ProducerSite
		if command != "echo" && command != "printf" && command != "for" && !(command == "command" && previous == "-v") {
			if client := producerClient(token.value); client != "" {
				kind = client
				if token.literal {
					quoted = producerQuotedClients(file.name, token.value, token.line)
				}
			}
			if token.value == "load-card-corpus" && previous != "" {
				kind = "load-card-corpus"
			}
		}
		if kind != "" {
			sites = append(sites, producerUnresolvedSite(file.name, token.line, kind))
		}
		sites = append(sites, quoted...)
		previous = token.value
	}
	return sites
}

func producerUnresolvedSite(source string, line int, kind string) ProducerSite {
	return ProducerSite{Source: source, Line: line, Kind: kind, Unknown: []string{"SQL generation or execution input is unresolved"}}
}

func producerClient(text string) string {
	if fields := strings.Fields(text); len(fields) != 0 {
		switch client := path.Base(fields[0]); client {
		case "psql", "pg_dump", "pg_dumpall":
			return client
		}
	}
	return ""
}
