// Package sqllint holds Dispatch's SQL to the store packages of its owners: the lists of today's
// sites (internal/dispatch/tables/baseline) equal the tree, and only get shorter.
package sqllint

import (
	"bytes"
	"fmt"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

const migrationsDir = "packages/envoy/internal/dispatch/store/migrations"

// Entry names one line of the lists: the list's file and the line's rule and function.
type Entry struct {
	File string
	Key  tables.BaselineKey
}

// Census holds the sites of a tree that break a rule, and the lines that would admit exactly them.
type Census struct {
	Repo        fs.FS
	Set         *tables.Set
	Lists       map[string]tables.Baseline
	Sites       map[Entry][]sqlsites.Site
	Packages    int
	Files       []string
	OtherBuilds int // The files that no Linux build reads.
	SQLSites    int
}

func newCensus(repo fs.FS, set *tables.Set) *Census {
	return &Census{Repo: repo, Set: set, Lists: map[string]tables.Baseline{}, Sites: map[Entry][]sqlsites.Site{}}
}

func (c *Census) add(result sqlsites.ScanResult) {
	if result.Dir == "" {
		return
	}
	c.Packages++
	c.Files = append(c.Files, result.Files...)
	c.SQLSites += result.SQLSites
	file := tables.BaselineFile(result.Dir)
	c.Lists[file] = result.Baseline()
	for _, site := range result.Sites {
		entry := Entry{file, site.Key}
		c.Sites[entry] = append(c.Sites[entry], site)
	}
}

func (c *Census) addFunctions(functions tables.Baseline) error {
	c.Lists[tables.FunctionBaselineFile] = functions
	for key, line := range functions {
		position, err := c.definition(key.Name)
		if err != nil {
			return err
		}
		owner := c.Set.FunctionOwners[key.Name]
		foreign := make([]string, len(line.Writes))
		for i, table := range line.Writes {
			foreign[i] = fmt.Sprintf("table %q (owner %q)", table, c.Set.Records[table].Owner)
		}
		c.Sites[Entry{tables.FunctionBaselineFile, key}] = []sqlsites.Site{{
			Position: position, Key: key, Writes: line.Writes,
			Detail: fmt.Sprintf("SQL function %q (owner %q) writes %s; let a function of the table's owner write it", key.Name, owner, strings.Join(foreign, ", ")),
		}}
	}
	return nil
}

// definition finds the migration that last made the SQL function name.
func (c *Census) definition(name string) (token.Position, error) {
	files, err := fs.Glob(c.Repo, migrationsDir+"/*.up.sql")
	if err != nil {
		return token.Position{}, err
	}
	made := regexp.MustCompile(`(?i)\bcreate\s+(or\s+replace\s+)?function\s+(public\.)?"?` + regexp.QuoteMeta(name) + `"?\s*\(`)
	for _, file := range slices.Backward(files) {
		data, err := fs.ReadFile(c.Repo, file)
		if err != nil {
			return token.Position{}, err
		}
		if at := made.FindIndex(data); at != nil {
			return token.Position{Filename: file, Line: 1 + bytes.Count(data[:at[0]], []byte("\n"))}, nil
		}
	}
	return token.Position{}, fmt.Errorf("no migration below %s makes the SQL function %s", migrationsDir, name)
}

// lists is a baseline directory: its lines, the rules it knows and its cutoff.
type lists struct {
	files  map[string]tables.Baseline
	rules  map[string]bool
	cutoff tables.Cutoff
}

func readLists(repo fs.FS) (lists, error) {
	var read lists
	dir, err := fs.Sub(repo, tables.BaselineDir)
	if err != nil {
		return read, err
	}
	if read.rules, err = tables.ReadRules(dir); err != nil {
		return read, err
	}
	if read.cutoff, err = tables.ReadCutoff(dir); err != nil {
		return read, err
	}
	read.files, err = tables.ReadBaselines(dir)
	return read, err
}

func formatLine(key tables.BaselineKey, line tables.Allowance) string {
	return strings.TrimSuffix(tables.FormatBaseline(tables.Baseline{key: line}), "\n")
}

func listPath(file string) string { return path.Join(tables.BaselineDir, file) }

// covers says whether the line admits the sites and the tables of need.
func covers(line, need tables.Allowance) bool {
	return line.Sites >= need.Sites && !slices.ContainsFunc(need.Writes, func(table string) bool {
		return !slices.Contains(line.Writes, table)
	})
}
