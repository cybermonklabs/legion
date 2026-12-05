package main

import (
	"fmt"
	"go/version"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	pgquery "github.com/wasilibs/go-pgquery"
)

const contractFloor = "30.11.0"

var contractTag = regexp.MustCompile(`^legion-envoy-v((?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*))$`)

func migrationsAddedTo(base, head []pgmigrate.Migration) []pgmigrate.Migration {
	versions := make(map[int]bool, len(base))
	for _, migration := range base {
		versions[migration.Version] = true
	}
	var added []pgmigrate.Migration
	for _, migration := range head {
		if !versions[migration.Version] {
			added = append(added, migration)
		}
	}
	return added
}

type addedMigrations struct {
	paths, tags, admitted []string
	refusals              []error
}

// pullRequest is what every added migration of a pull request is judged against alike: the base's
// and the head's records and owner files, the tables that each owned function writes, and the public
// function overloads that the pull request's added migrations define (addDefinedFunctions).
type pullRequest struct {
	base, head *tables.Set
	functions  map[string][]string
	defined    map[string]map[string]bool
}

func checkAddedMigrations(dir string, baseHistory, headHistory, migrations []pgmigrate.Migration, base, head *tables.Set, admitted map[string]bool) addedMigrations {
	var result addedMigrations
	readHistory := sync.OnceValues(func() (objectHistories, error) {
		return readObjectHistories(baseHistory, headHistory, migrations)
	})
	// Each added file is judged alone on a copy of the shipped migrations' histories: nothing that one
	// added file does reaches the judgment of another. Every file reads alike one fact of the pull
	// request: the public function overloads that its added files, admitted ones too, define.
	pull := pullRequest{base: base, head: head, functions: head.FunctionWrites(), defined: make(map[string]map[string]bool)}
	parsed := make([]*pg.ParseResult, len(migrations))
	for i, migration := range migrations {
		// A file that does not parse is refused below, or fails where it runs if it is admitted.
		if tree, err := pgquery.Parse(migration.SQL); err == nil {
			parsed[i] = tree
			addDefinedFunctions(pull.defined, tree, migration.SQL)
		}
	}
	for i, migration := range migrations {
		file := path.Join(dir, migration.Name)
		var tags []string
		var err error
		if admitted[file] {
			tags, err = readContracts(migration.SQL)
		} else {
			var objects objectHistories
			if objects, err = readHistory(); err == nil {
				tags, err = checkAddedMigration(migration, parsed[i], pull, objects.clone())
			}
		}
		if err != nil {
			result.refusals = append(result.refusals, fmt.Errorf("%s: %w", file, err))
			continue
		}
		if admitted[file] {
			result.admitted = append(result.admitted, file)
		} else {
			result.paths = append(result.paths, file)
		}
		result.tags = append(result.tags, tags...)
	}
	slices.Sort(result.tags)
	result.tags = slices.Compact(result.tags)
	return result
}

func (a addedMigrations) report(out io.Writer, pr uint) {
	for _, file := range a.admitted {
		fmt.Fprintf(out, "edited-migrations: PR #%d admits %s without an owner line or Squawk\n", pr, file)
	}
	for _, err := range a.refusals {
		fmt.Fprintf(out, "edited-migrations: %v\n", err)
	}
}

func (a addedMigrations) write(addedFile string, printTags bool, stdout io.Writer) error {
	if addedFile != "" {
		var text string
		if len(a.paths) > 0 {
			text = strings.Join(a.paths, "\n") + "\n"
		}
		if err := os.WriteFile(addedFile, []byte(text), 0o644); err != nil {
			return fmt.Errorf("write added migration paths: %w", err)
		}
	}
	if printTags {
		for _, tag := range a.tags {
			if _, err := fmt.Fprintln(stdout, tag); err != nil {
				return fmt.Errorf("write contract tags: %w", err)
			}
		}
	}
	return nil
}

// checkAddedMigration judges migration, whose parse tree is parsed, or nil for one that it parses
// itself, against what pull holds.
func checkAddedMigration(migration pgmigrate.Migration, parsed *pg.ParseResult, pull pullRequest, history objectHistories) ([]string, error) {
	header, line := migration.SQL, 1
	if migration.NonTransactional {
		_, header, _ = strings.Cut(header, "\n")
		line++
	}
	header, _, _ = strings.Cut(header, "\n")
	owner, ok := strings.CutPrefix(strings.TrimSuffix(header, "\r"), "-- owner: ")
	if !ok || owner == "" {
		return nil, fmt.Errorf("line %d must be -- owner: <owner ID>", line)
	}
	if _, known := pull.head.Owners[owner]; !known {
		return nil, fmt.Errorf("line %d names unknown owner %q", line, owner)
	}
	tags, err := readContracts(migration.SQL)
	if err != nil {
		return nil, err
	}
	if parsed == nil {
		if parsed, err = pgquery.Parse(migration.SQL); err != nil {
			return nil, fmt.Errorf("parse SQL: %w", err)
		}
	}
	state := &ownership{owner: owner, baseSet: pull.base, headSet: pull.head, defined: pull.defined, history: history}
	reader := writeReader{ownership: state, ownerJudge: migrationJudge{state}, functions: pull.functions, report: ruleError}
	if err := reader.readParsedSQL(migration.SQL, parsed, migrationFile); err != nil {
		return nil, err
	}
	return tags, nil
}

func readContracts(sql string) ([]string, error) {
	scan, err := pgquery.Scan(sql)
	if err != nil {
		return nil, fmt.Errorf("scan SQL comments: %w", err)
	}
	var tags []string
	var previousContractLine int
	line, lineStart, offset := 1, 0, 0
	for _, token := range scan.Tokens {
		lineComment := token.Token == pg.Token_SQL_COMMENT
		if !lineComment && token.Token != pg.Token_C_COMMENT {
			continue
		}
		comment := sql[token.Start+2 : token.End]
		if !lineComment {
			comment = strings.TrimSuffix(comment, "*/")
		}
		body := strings.TrimSpace(comment)
		preceding := sql[offset:token.Start]
		line += strings.Count(preceding, "\n")
		if newline := strings.LastIndexByte(preceding, '\n'); newline >= 0 {
			lineStart = offset + newline + 1
		}
		offset = int(token.Start)
		standalone := lineComment && strings.TrimSpace(sql[lineStart:offset]) == ""
		if tag, ok := strings.CutPrefix(body, "contract:"); ok && standalone {
			tag = strings.TrimSpace(tag)
			match := contractTag.FindStringSubmatch(tag)
			if match == nil {
				return nil, fmt.Errorf("line %d: contract must name a legion-envoy-v<major>.<minor>.<patch> release tag", line)
			}
			if version.Compare("go"+match[1], "go"+contractFloor) < 0 {
				return nil, fmt.Errorf("line %d: contract tag %s is below legion-envoy-v%s", line, tag, contractFloor)
			}
			tags = append(tags, tag)
			previousContractLine = line
			continue
		}
		// Squawk v2.74.0 trims a trailing comment and accepts both SQL comment forms.
		body, _, _ = strings.Cut(body, "--")
		switch {
		case strings.HasPrefix(body, "squawk-ignore-file"):
			return nil, fmt.Errorf("line %d: squawk-ignore-file is not allowed; ignore an individual rule at its statement", line)
		case strings.TrimSpace(body) == "squawk-disable-assume-in-transaction":
			return nil, fmt.Errorf("line %d: only the pgmigrate:non-transactional header can change the transaction mode", line)
		}
		if rules, ok := strings.CutPrefix(body, "squawk-ignore"); ok {
			for rule := range strings.SplitSeq(rules, ",") {
				switch rule = strings.TrimSpace(rule); rule {
				case "ban-drop-column", "ban-drop-table", "renaming-column", "renaming-table", "changing-column-type":
					if !standalone || previousContractLine == 0 || previousContractLine != line-1 {
						return nil, fmt.Errorf("line %d: put -- contract: legion-envoy-v<version> on the line immediately before the -- squawk-ignore for %s", line, rule)
					}
				}
			}
		}
	}
	return tags, nil
}
