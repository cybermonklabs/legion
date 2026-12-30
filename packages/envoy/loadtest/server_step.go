package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/gitfs"
)

// serverStepOpenStatus is loadgen server-step's exit status when it wrote every file and a decision
// is open. Any other status but 0 says that it wrote nothing.
const serverStepOpenStatus = 3

const (
	serverStepLoadtestDir   = "packages/envoy/loadtest"
	serverStepMigrationsDir = "packages/envoy/internal/dispatch/store/migrations"
)

// serverCatalog is the schema that a server's own migrations made in an empty database, as
// testdata/fillcompat/generate.go reads it.
type serverCatalog struct {
	ServerCommit string `json:"server_commit"`
	Migrations   []struct {
		Version  int    `json:"version"`
		Name     string `json:"name"`
		Checksum string `json:"checksum"`
		Applied  string `json:"applied_checksum"`
	} `json:"migrations"`
	Tables map[string]struct {
		Parent string `json:"parent"`
	} `json:"tables"`
	Columns map[string]struct {
		Type      string `json:"type"`
		Generated string `json:"generated"`
		Default   string `json:"default"`
		Identity  string `json:"identity"`
	} `json:"columns"`
	Constraints map[string]struct {
		Definition string `json:"definition"`
	} `json:"constraints"`
	Triggers  map[string]serverTrigger `json:"triggers"`
	Functions map[string]struct {
		Definition string `json:"definition"`
	} `json:"functions"`
	Indexes map[string]serverIndex `json:"indexes"`
}

type serverTrigger struct {
	Definition string `json:"definition"`
	Function   string `json:"function"`
	Enabled    string `json:"enabled"`
}

type serverIndex struct {
	Table      string `json:"table"`
	Definition string `json:"definition"`
	Valid      bool   `json:"valid"`
}

func readServerCatalog(file, commit string) (serverCatalog, error) {
	var catalog serverCatalog
	raw, err := os.ReadFile(file)
	if err != nil {
		return catalog, err
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return catalog, fmt.Errorf("decode %s: %w", file, err)
	}
	if !strings.HasPrefix(catalog.ServerCommit, commit) || len(catalog.Tables) == 0 || len(catalog.Columns) == 0 || len(catalog.Migrations) == 0 {
		return catalog, fmt.Errorf("%s is incomplete or names another server than %s: server %s, %d tables, %d columns, %d migrations",
			file, commit, catalog.ServerCommit, len(catalog.Tables), len(catalog.Columns), len(catalog.Migrations))
	}
	return catalog, nil
}

var foreignKey = regexp.MustCompile(`^FOREIGN KEY \(([^)]+)\) REFERENCES ([^(]+)\(`)

func (c serverCatalog) numbersNoEvent() map[string]bool {
	columns := map[string]bool{}
	for key, column := range c.Columns {
		columns[key] = column.Identity != "" || strings.HasPrefix(column.Default, "nextval(") && !strings.HasPrefix(column.Default, "nextval('events_id_seq'")
	}
	for key, constraint := range c.Constraints {
		table, _, _ := strings.Cut(key, ".")
		if parts := foreignKey.FindStringSubmatch(constraint.Definition); parts != nil && parts[2] != "events" {
			for _, name := range strings.Split(parts[1], ", ") {
				columns[table+"."+name] = true
			}
		}
	}
	return columns
}

func (c serverCatalog) ruleFailures(newest bool) []string {
	noEvent := c.numbersNoEvent()
	columns := map[string][]schemaColumn{}
	for _, key := range slices.Sorted(maps.Keys(c.Columns)) {
		column := c.Columns[key]
		table, name, _ := strings.Cut(key, ".")
		udt, array := strings.CutSuffix(column.Type, "[]")
		udt, _, _ = strings.Cut(udt, "(")
		eventSized := udt == "bigint" && !noEvent[key]
		if array {
			udt = "_" + udt
		}
		columns[table] = append(columns[table], schemaColumn{Table: table, Name: name, DataType: column.Type, UDTName: udt, Generated: column.Generated != "", EventSized: eventSized})
	}
	parents := map[string]string{}
	for name, table := range c.Tables {
		parents[name] = table.Parent
	}
	return copyRuleInventoryFailures(slices.Sorted(maps.Keys(c.Tables)), columns, parents, newest)
}

type serverSide struct {
	serverCatalog
	fixture    string
	migrations []pgmigrate.Migration
	sql        []string
}

func readServerSide(root, fixtures, commit string) (*serverSide, error) {
	side := &serverSide{fixture: filepath.Join(fixtures, commit[:7])}
	var err error
	if side.serverCatalog, err = readServerCatalog(filepath.Join(side.fixture, "catalog.json"), commit); err != nil {
		return nil, err
	}
	if len(side.Indexes) == 0 {
		return nil, fmt.Errorf("the catalog of %s holds no index", commit)
	}
	files, err := gitfs.Read(root, commit, serverStepMigrationsDir)
	if err != nil {
		return nil, err
	}
	if side.migrations, err = pgmigrate.LoadBuilt(files, serverStepMigrationsDir); err != nil {
		return nil, fmt.Errorf("read the migrations of %s: %w", commit, err)
	}
	for _, migration := range side.migrations {
		side.sql = append(side.sql, pgmigrate.WithoutComments(migration.SQL))
	}
	return side, nil
}

const serverStepNoText = "no migration's text names it"

// broughtBy names the last migration whose text matches one of patterns. A baseline repeats the
// migrations it covers, so it brings nothing.
func (s *serverSide) broughtBy(patterns ...string) string {
	form := regexp.MustCompile(`(?is)` + strings.Join(patterns, "|"))
	for i := len(s.migrations) - 1; i >= 0; i-- {
		if s.migrations[i].Baseline == nil && form.MatchString(s.sql[i]) {
			return s.migrations[i].Name
		}
	}
	return serverStepNoText
}

func sqlName(names ...string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = regexp.QuoteMeta(name)
	}
	return `(?:"?public"?\s*\.\s*)?"?(?:` + strings.Join(quoted, "|") + `)\b"?`
}

func (s *serverSide) tableBroughtBy(table string) string {
	return s.broughtBy(`\bcreate\s+(?:unlogged\s+)?table\s+(?:if\s+not\s+exists\s+)?`+sqlName(table), `\brename\s+to\s+`+sqlName(table))
}

func (s *serverSide) columnBroughtBy(table, column string) string {
	alter := `\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?` + sqlName(table) + `[^;]*?`
	return s.broughtBy(alter+`\badd\s+(?:column\s+)?(?:if\s+not\s+exists\s+)?`+sqlName(column),
		alter+`\brename\s+(?:column\s+)?\S+\s+to\s+`+sqlName(column),
		`\bcreate\s+(?:unlogged\s+)?table\s+(?:if\s+not\s+exists\s+)?`+sqlName(table)+`[^;]*?[(,]\s*`+sqlName(column))
}

func (s *serverSide) triggerBroughtBy(table, trigger string) string {
	return s.broughtBy(`\bcreate\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+` + sqlName(trigger) + `[^;]*?\bon\s+` + sqlName(table, s.root(table)))
}

func (s *serverSide) indexBroughtBy(name string) string {
	file := s.broughtBy(`\bcreate\s+(?:unique\s+)?index\s+(?:concurrently\s+)?(?:if\s+not\s+exists\s+)?`+sqlName(name),
		`\bconstraint\s+`+sqlName(name), `\brename\s+to\s+`+sqlName(name))
	if file != serverStepNoText {
		return file
	}
	return s.tableBroughtBy(s.Indexes[name].Table) + " (the file that brought its table)"
}

func (s *serverSide) root(table string) string {
	if parent := s.Tables[table].Parent; parent != "" {
		return s.root(parent)
	}
	return table
}

func (s *serverSide) functionText(signature string) string {
	text := pgmigrate.WithoutComments(s.Functions[signature].Definition)
	return strings.Join(strings.Fields(text), " ") + "\x00" + strings.Join(serverFunctionLiterals.FindAllString(text, -1), "\x00")
}

var serverFunctionLiterals = regexp.MustCompile(`(?s)'(?:''|\\.|[^'\\])*'|"(?:[^"]|"")*"`)

type serverStep struct {
	server, previous *serverSide
	open, settled    []string
}

func (s *serverStep) leaveOpen(fields ...string) {
	s.open = append(s.open, strings.Join(fields, "\t"))
}

func (s *serverStep) settle(fields ...string) {
	s.settled = append(s.settled, strings.Join(fields, "\t"))
}

func newServerStep(server, previous *serverSide) *serverStep {
	s := &serverStep{server: server, previous: previous}
	s.beforeInsertTriggers()
	s.unruled()
	s.otherTriggers()
	s.indexes()
	s.goneRules()
	s.goneBehavior()
	s.migrationTexts()
	return s
}

// triggerHead reads the timing and the events of pg_get_triggerdef's text, which names INSERT before
// every other event.
var triggerHead = regexp.MustCompile(`^CREATE (?:CONSTRAINT )?TRIGGER (?:"(?:[^"]|"")+"|\S+) (BEFORE|AFTER|INSTEAD OF) (.+?) ON `)

func (t serverTrigger) before() bool {
	head := triggerHead.FindStringSubmatch(t.Definition)
	return head != nil && head[1] == "BEFORE"
}

func (t serverTrigger) beforeInsert() bool {
	head := triggerHead.FindStringSubmatch(t.Definition)
	return head != nil && head[1] == "BEFORE" && strings.HasPrefix(head[2], "INSERT")
}

func (s *serverStep) triggerChange(key string) (change, file string) {
	table, name, _ := strings.Cut(key, ".")
	now := s.server.Triggers[key]
	was, existed := s.previous.Triggers[key]
	switch {
	case !existed:
		return "new", s.server.triggerBroughtBy(table, name)
	case now != was:
		return "changed", s.server.triggerBroughtBy(table, name)
	case s.server.functionText(now.Function) != s.previous.functionText(was.Function):
		function, _, _ := strings.Cut(now.Function, "(")
		return "its function changed", s.server.broughtBy(`\bcreate\s+(?:or\s+replace\s+)?function\s+` + sqlName(function))
	}
	return "", s.server.triggerBroughtBy(table, name)
}

func copyNamesTrigger(table, name string) bool {
	return slices.Contains(copyRequiredTriggers, table+"."+name) || slices.Contains(copyPausedTriggers[table], name) || slices.Contains(copyVectorTriggers(), name)
}

// beforeInsertTriggers lists each trigger that can overwrite what the copy inserts: the multiply
// pauses the triggers of its quiet tables that fire after a write, never these.
func (s *serverStep) beforeInsertTriggers() {
	var unchanged [][]string
	for _, key := range slices.Sorted(maps.Keys(s.server.Triggers)) {
		trigger := s.server.Triggers[key]
		table, name, _ := strings.Cut(key, ".")
		rule, ruled := copyRules[s.server.root(table)]
		if !trigger.beforeInsert() || rule.Table == copyRuleCache || rule.Table == copyRuleOmit {
			continue
		}
		kind := "table has no copy rule"
		if ruled {
			kind = "table rule " + string(rule.Table)
		}
		change, file := s.triggerChange(key)
		line := []string{"before-insert-trigger", key, file, kind, trigger.Definition}
		switch {
		case change != "":
			s.leaveOpen(append(line, change)...)
		case copyNamesTrigger(table, name):
			s.settle(append(line, "a trigger list of the copy names it")...)
		default:
			unchanged = append(unchanged, append(line, "unchanged, and no trigger list of the copy names it"))
		}
	}
	for _, line := range unchanged {
		s.leaveOpen(line...)
	}
}

var ruleFailureObject = regexp.MustCompile(`(?:table|copyRules names) "([^"]+)"(?:.* column "([^"]+)")?`)

func (s *serverStep) unruled() {
	for _, failure := range s.server.ruleFailures(false) {
		object := ruleFailureObject.FindStringSubmatch(failure)
		switch {
		case object == nil:
			s.leaveOpen("rule", "-", "-", failure)
		case object[2] == "":
			s.leaveOpen("table", object[1], s.server.tableBroughtBy(object[1]), failure)
		default:
			s.leaveOpen("column", object[1]+"."+object[2], s.server.columnBroughtBy(object[1], object[2]), failure)
		}
	}
}

func (s *serverStep) otherTriggers() {
	for _, key := range slices.Sorted(maps.Keys(s.server.Triggers)) {
		trigger := s.server.Triggers[key]
		table, name, _ := strings.Cut(key, ".")
		change, file := s.triggerChange(key)
		rule := copyRules[s.server.root(table)]
		listedBefore := trigger.beforeInsert() && rule.Table != copyRuleCache && rule.Table != copyRuleOmit
		if change == "" || listedBefore {
			continue
		}
		timing := "fires while the multiply writes"
		if slices.Contains(copyVectorTriggers(), name) || slices.Contains(copyQuietTables, table) && !trigger.before() &&
			!strings.Contains(s.server.Functions[trigger.Function].Definition, "search_coverage_deltas") {
			timing = "paused while the multiply writes"
		}
		s.leaveOpen("trigger", key, file, change, timing, trigger.Definition)
	}
}

func (s *serverStep) indexes() {
	for _, name := range slices.Sorted(maps.Keys(s.server.Indexes)) {
		was, existed := s.previous.Indexes[name]
		change := "changed"
		if !existed {
			change = "new"
		} else if was == s.server.Indexes[name] {
			continue
		}
		s.leaveOpen("index", s.server.Indexes[name].Table+"."+name, s.server.indexBroughtBy(name), change, s.server.Indexes[name].Definition)
	}
}

func (s *serverStep) goneRules() {
	ordinary := s.server.ruleFailures(false)
	before := s.previous.ruleFailures(true)
	for _, failure := range s.server.ruleFailures(true) {
		if slices.Contains(ordinary, failure) {
			continue
		}
		if slices.Contains(before, failure) {
			s.settle("gone-rule", "-", "-", failure, "the previous server does not have it either")
			continue
		}
		object := ruleFailureObject.FindStringSubmatch(failure)
		if object == nil {
			s.leaveOpen("gone-rule", "-", "-", failure)
			continue
		}
		drop := `\bdrop\s+table\s+(?:if\s+exists\s+)?[^;]*?` + sqlName(object[1])
		key := object[1]
		if object[2] != "" {
			key += "." + object[2]
			drop = `\balter\s+table\s+(?:if\s+exists\s+)?(?:only\s+)?` + sqlName(object[1]) + `[^;]*?\bdrop\s+(?:column\s+)?(?:if\s+exists\s+)?` + sqlName(object[2])
		}
		s.leaveOpen("gone-rule", key, s.server.broughtBy(drop), failure)
	}
}

func (s *serverStep) goneBehavior() {
	named := slices.Clone(copyRequiredTriggers)
	for table, names := range copyPausedTriggers {
		for _, name := range names {
			named = append(named, table+"."+name)
		}
	}
	for table, vector := range copyTextVectors {
		named = append(named, table+"."+vector.trigger)
	}
	slices.Sort(named)
	for _, key := range slices.Compact(named) {
		if _, had := s.previous.Triggers[key]; !had {
			continue
		}
		if _, has := s.server.Triggers[key]; !has {
			table, name, _ := strings.Cut(key, ".")
			s.leaveOpen("gone-trigger", key, s.server.broughtBy(`\bdrop\s+trigger\s+(?:if\s+exists\s+)?`+sqlName(name)+`\s*on\s+`+sqlName(table)), "a trigger list of the copy names it")
		}
	}
	for _, signature := range copyRequiredFunctions {
		if _, has := s.server.Functions[serverFunctionKey(s.server, signature)]; !has {
			function, _, _ := strings.Cut(signature, "(")
			s.leaveOpen("gone-function", signature, s.server.broughtBy(`\bdrop\s+function\s+(?:if\s+exists\s+)?`+sqlName(function)), "the copy requires it")
		}
	}
}

// serverFunctionKey finds a function that the copy names by its argument types alone, where the
// catalog's key also holds the arguments' names.
func serverFunctionKey(server *serverSide, signature string) string {
	name, types, _ := strings.Cut(strings.TrimSuffix(signature, ")"), "(")
	for key := range server.Functions {
		function, arguments, _ := strings.Cut(strings.TrimSuffix(key, ")"), "(")
		if function != name {
			continue
		}
		var got []string
		for argument := range strings.SplitSeq(arguments, ", ") {
			words := strings.Fields(argument)
			if len(words) > 0 {
				got = append(got, words[len(words)-1])
			}
		}
		if strings.Join(got, ",") == types {
			return key
		}
	}
	return ""
}

// migrationTexts says how the server takes a database that the previous server migrated: each text
// that differs between the two servers is accepted by its own replaces lines or refused at the boot.
func (s *serverStep) migrationTexts() {
	recorded := make([]pgmigrate.Recorded, len(s.previous.Migrations))
	names := map[int]string{}
	for i, row := range s.previous.Migrations {
		recorded[i] = pgmigrate.Recorded{Version: row.Version, Identity: pgmigrate.Identity{Name: row.Name, Checksum: row.Checksum}, Applied: row.Applied}
		names[row.Version] = row.Name
	}
	refused := map[int]bool{}
	check := pgmigrate.CheckRecorded(s.server.migrations, recorded)
	for _, version := range check.NoFile {
		refused[version] = true
		s.leaveOpen("refused-migration", names[version], "-", "the previous server applied it and this server holds no file of its version")
	}
	for _, failure := range check.Refusals {
		var refusal *pgmigrate.Refusal
		if !errors.As(failure, &refusal) {
			s.leaveOpen("refused-migration", "-", "-", failure.Error())
			continue
		}
		refused[refusal.Recorded.Version] = true
		s.leaveOpen("refused-migration", refusal.File.Name, refusal.File.Name, failure.Error())
	}
	texts := map[int]string{}
	for _, migration := range s.previous.migrations {
		texts[migration.Version] = migration.Checksum
	}
	for _, migration := range s.server.migrations {
		if was, had := texts[migration.Version]; had && was != migration.Checksum && !refused[migration.Version] {
			s.settle("changed-migration", migration.Name, migration.Name, "text changed from sha256:"+was+" to sha256:"+migration.Checksum+"; the server accepts the previous catalog's recorded identity and applied_checksum")
		}
	}
}

func (s *serverStep) report() string {
	var out strings.Builder
	fmt.Fprintf(&out, "server %s against %s: %d open decisions\n", s.server.ServerCommit, s.previous.ServerCommit, len(s.open))
	for _, part := range []struct {
		title string
		lines []string
	}{{"open: class, object, migration, detail", s.open}, {"settled: class, object, migration, detail", s.settled}} {
		fmt.Fprintf(&out, "\n# %s\n", part.title)
		for _, line := range part.lines {
			fmt.Fprintln(&out, line)
		}
	}
	return out.String()
}

func (s *serverStep) ledger() []byte {
	var out strings.Builder
	fmt.Fprintf(&out, "{\n  \"server_commit\": %q,\n  \"migrations\": [\n", s.server.ServerCommit)
	for i, row := range s.server.Migrations {
		end := ","
		if i == len(s.server.Migrations)-1 {
			end = ""
		}
		fmt.Fprintf(&out, "    {\"version\": %d, \"name\": %q, \"checksum\": %q}%s\n", row.Version, row.Name, row.Checksum, end)
	}
	out.WriteString("  ]\n}\n")
	return []byte(out.String())
}

// withLedgerSource adds the ledger to the embedded files of the BUILD file, at its place among the
// other servers' ledgers.
func withLedgerSource(build []byte, ledger string) ([]byte, error) {
	const first = `        "copy-ledger-`
	entry := fmt.Sprintf("        %q,", ledger)
	lines := strings.Split(string(build), "\n")
	at := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, first) })
	if at < 0 {
		return nil, errors.New("BUILD.bazel embeds no copy ledger")
	}
	for at < len(lines) && strings.HasPrefix(lines[at], first) && lines[at] < entry {
		at++
	}
	if lines[at] == entry {
		return build, nil
	}
	return []byte(strings.Join(slices.Insert(lines, at, entry), "\n")), nil
}

// files makes every file of the step by its path in the output directory. Those of the harness's
// tree stand under tree/, at their paths in the repository.
func (s *serverStep) files(build []byte) (map[string][]byte, error) {
	base := path.Join("tree", serverStepLoadtestDir)
	fixture := path.Join(base, "testdata", "fillcompat", s.server.ServerCommit[:7])
	files := map[string][]byte{}
	entries, err := os.ReadDir(s.server.fixture)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(s.server.fixture, entry.Name()))
		if err != nil {
			return nil, err
		}
		files[path.Join(fixture, entry.Name())] = raw
	}
	before, err := os.ReadDir(s.previous.fixture)
	if err != nil {
		return nil, err
	}
	for _, entry := range before {
		if _, wrote := files[path.Join(fixture, entry.Name())]; !wrote {
			s.leaveOpen("fixture", entry.Name(), "-", "the generator wrote it for the previous server and not for this one, which lacks its table or worker")
		}
	}
	var refusals strings.Builder
	for _, failure := range s.server.ruleFailures(false) {
		fmt.Fprintln(&refusals, failure)
	}
	files[path.Join(fixture, "refusals.txt")] = []byte(refusals.String())
	ledger := "copy-ledger-" + s.server.ServerCommit[:9] + ".json"
	files[path.Join(base, ledger)] = s.ledger()
	if files[path.Join(base, "BUILD.bazel")], err = withLedgerSource(build, ledger); err != nil {
		return nil, err
	}
	files["report.txt"] = []byte(s.report())
	var sums strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(files[name]), name)
	}
	files["SHA256SUMS"] = []byte(sums.String())
	return files, nil
}

// publishDirectory writes files beside out and then gives the directory its name, so out is whole or
// absent.
func publishDirectory(out string, files map[string][]byte) error {
	if _, err := os.Lstat(out); err == nil {
		return fmt.Errorf("%s exists; name a new directory", out)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(out), ".server-step-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if err := os.Chmod(stage, 0o755); err != nil {
		return err
	}
	for name, content := range files {
		file := filepath.Join(stage, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, content, 0o644); err != nil {
			return err
		}
	}
	return os.Rename(stage, out)
}

func runServerStep(args []string) error {
	fs := newCommandFlagSet("server-step", "-root DIR -fixtures DIR -server COMMIT -previous COMMIT -out DIR",
		"Writes what the harness holds for one Dispatch server from the fixtures that testdata/fillcompat/regenerate.sh made of it and of an earlier server: its copy ledger, its fixtures, its copy rule refusals and the report of the decisions it leaves open.\n"+
			"It adds no copy rule. Exit 0: written, nothing open. Exit 3: written, and report.txt names what is open. Any other exit: nothing is written.")
	root := fs.String("root", "", "the harness's repository, which holds both commits")
	fixtures := fs.String("fixtures", "", "the directory of regenerate.sh's fixtures of both servers")
	server := fs.String("server", "", "the server's full commit")
	previous := fs.String("previous", "", "the full commit of the earlier server")
	out := fs.String("out", "", "the directory to make")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	commit := regexp.MustCompile(`^[0-9a-f]{40}$`)
	switch {
	case fs.NArg() != 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *root == "" || *fixtures == "" || *out == "":
		return errors.New("name -root, -fixtures and -out")
	case !commit.MatchString(*server) || !commit.MatchString(*previous) || *server == *previous:
		return errors.New("-server and -previous take two different full commits")
	}
	now, err := readServerSide(*root, *fixtures, *server)
	if err != nil {
		return err
	}
	before, err := readServerSide(*root, *fixtures, *previous)
	if err != nil {
		return err
	}
	build, err := os.ReadFile(filepath.Join(*root, filepath.FromSlash(serverStepLoadtestDir), "BUILD.bazel"))
	if err != nil {
		return err
	}
	step := newServerStep(now, before)
	files, err := step.files(build)
	if err != nil {
		return err
	}
	if err := publishDirectory(*out, files); err != nil {
		return err
	}
	if len(step.open) > 0 {
		return exitStatusError{status: serverStepOpenStatus, err: fmt.Errorf("%d open decisions, named in %s", len(step.open), filepath.Join(*out, "report.txt"))}
	}
	return nil
}
