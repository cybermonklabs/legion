package textcheck

import (
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	// localTransactionTimeout is a setting of transaction_timeout for the transaction alone: SET
	// LOCAL, whose value runs to the next ; or to the end of the literal, where a Go expression
	// joined to it gives the value, or set_config with is_local true. Its value is the first group
	// that took part in the match.
	localTransactionTimeout = regexp.MustCompile(`(?i)set\s+local\s+transaction_timeout\s*(?:=|\bto\b)\s*([^;]*)|set_config\(\s*'transaction_timeout'\s*,\s*([^,]*?)\s*,\s*true\s*\)`)
	// zeroTransactionTimeout is a value that turns the timer off: 0 in any unit, quoted or not.
	zeroTransactionTimeout = regexp.MustCompile(`(?i)^'?0+(?:\.0+)?\s*(?:us|ms|s|min|h|d)?'?$`)
)

// Every local transaction_timeout a non-test Go file of this module sets to anything but 0 is set
// to 0 immediately before, in the same SQL: PostgreSQL arms the timer at a transaction's begin
// from the session's default, which a role, a database or a connection's options can make
// positive, leaves that timer running when a positive value replaces the default, and arms one
// anew only from 0. A bound set without the 0 would end its transaction only at the session
// default's time. The check reads every string literal of the module's non-test Go files, not
// comments, and names each such setting not preceded, within its literal, by a setting to 0 with
// nothing but ; or , and spaces between them, or, at the start of its literal, not preceded by a
// literal that ends in one, the two joined by a , (elements of one list joined into one query) or
// a +.
//
// It does not see a setting whose 0 is joined to it another way, such as a format verb or a
// helper's result, or a session-level SET, which no transaction undoes.
func TestEveryLocalTransactionTimeoutIsSetToZeroFirst(t *testing.T) {
	t.Parallel()
	offences, err := localTransactionTimeoutsWithoutZero("../..")
	if err != nil {
		t.Fatal(err)
	}
	if len(offences) > 0 {
		t.Fatalf("%d local transaction_timeout settings are not set to 0 first:\n\t%s\n"+
			"set it to 0 immediately before its own value, in the same round trip",
			len(offences), strings.Join(offences, "\n\t"))
	}
}

// The check names each planted setting its row marks named, at the line it is on, and leaves the
// rest alone: a test file, a comment, a module below the root, and a session-level setting. A root
// that holds no go.mod, and one in which it reads no Go file, is an error.
func TestTheLocalTransactionTimeoutCheckSeesWhatItGuards(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	plant := func(path string, lines ...string) string {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(full)
	}
	rows := []struct {
		source string // one Go line, or more for a raw literal, whose last line holds the setting
		named  bool
	}{
		{"// set local transaction_timeout = 2500 in a comment is prose.", false},
		{"var zeroed = \"set local transaction_timeout = 0; set local transaction_timeout = '2500ms'\"", false},
		{"var alone = \"set local transaction_timeout = '2500ms'; set local lock_timeout = '1ms'\"", true},
		{"var upper = \"SET LOCAL TRANSACTION_TIMEOUT TO 2500\"", true},
		{"var apart = \"set local transaction_timeout = 0; set local lock_timeout = 1; set local transaction_timeout = 2500\"", true},
		{"var after = \"set local transaction_timeout = 2500; set local transaction_timeout = 0\"", true},
		{"var computed = \"set local transaction_timeout = \" + ms", true},
		{"var joinedComputed = \"set local transaction_timeout = 0; set local transaction_timeout = \" + ms", false},
		{"var concatenated = \"set local transaction_timeout = 0; \" + \"set local transaction_timeout = 2500\"", false},
		{"var listed = []string{\"begin\", \"set local transaction_timeout = 0\", \"set local transaction_timeout = \" + ms}", false},
		{"var spaced = []string{\"set local transaction_timeout = 0\", other, \"set local transaction_timeout = \" + ms}", true},
		{"var configured = \"select set_config('transaction_timeout', '0', true), set_config('transaction_timeout', $2, true)\"", false},
		{"var configuredAlone = \"select set_config('lock_timeout', '1ms', true), set_config('transaction_timeout', $2, true)\"", true},
		{"var session = \"select set_config('transaction_timeout', '0', false)\"", false},
		{"var lifted = \"set local transaction_timeout = 0\"", false},
		{"var raw = `select set_config('statement_timeout', $1, true),\n\tset_config('transaction_timeout', $2, true)`", true},
		{"var rawZeroed = `select set_config('transaction_timeout', '0', true),\n\tset_config('transaction_timeout', $2, true)`", false},
	}
	lines, line := []string{"package planted", ""}, 2
	var want []string
	planted := filepath.ToSlash(filepath.Join(root, "planted.go"))
	for _, row := range rows {
		lines = append(lines, row.source)
		line += 1 + strings.Count(row.source, "\n")
		if row.named {
			want = append(want, planted+":"+strconv.Itoa(line)+": "+localTransactionTimeoutOffence)
		}
	}
	plant("planted.go", lines...)
	plant("planted_test.go", "package planted", "", "var tested = \"set local transaction_timeout = 2500\"")
	plant("go.mod", "module planted")
	plant("nested/go.mod", "module nested")
	plant("nested/nested.go", "package nested", "", "var alone = \"set local transaction_timeout = 2500\"")

	got, err := localTransactionTimeoutsWithoutZero(root)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the check found\n\t%s\nwant\n\t%s", strings.Join(got, "\n\t"), strings.Join(want, "\n\t"))
	}

	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, "go.mod"), []byte("module empty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := localTransactionTimeoutsWithoutZero(empty); err == nil || !strings.Contains(err.Error(), "read no Go file under "+empty) {
		t.Errorf("a module root holding no Go file answered %v, want an error naming it", err)
	}
	inside := filepath.Join(root, "nested")
	if err := os.Remove(filepath.Join(inside, "go.mod")); err != nil {
		t.Fatal(err)
	}
	if _, err := localTransactionTimeoutsWithoutZero(inside); err == nil || !strings.Contains(err.Error(), "read no module at "+inside) {
		t.Errorf("a root that holds Go files and no go.mod answered %v, want an error naming it", err)
	}
}

// localTransactionTimeoutOffence is what the check says of each setting it names.
const localTransactionTimeoutOffence = "a local transaction_timeout set to a value other than 0 with no 0 set immediately before it"

// localTransactionTimeoutsWithoutZero names, as path:line: offence, sorted, each local
// transaction_timeout setting under root that TestEveryLocalTransactionTimeoutIsSetToZeroFirst
// names. Root must hold a go.mod and is walked alone: its test files, its node_modules, vendor,
// testdata and dot directories and each directory below it holding a go.mod are passed over, and a
// root that yields no Go file is an error.
func localTransactionTimeoutsWithoutZero(root string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return nil, fmt.Errorf("read no module at %s: it holds no go.mod, so it is not the root of a module whose Go files the check reads: %w", root, err)
	}
	var offences []string
	read := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == root {
				return nil
			}
			if name := entry.Name(); name == "node_modules" || name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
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
		read++
		offences = append(offences, localTransactionTimeoutsIn(path, source)...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the Go files under %s: %w", root, err)
	}
	if read == 0 {
		return nil, fmt.Errorf("read no Go file under %s: the check would pass having seen nothing of that module", root)
	}
	slices.Sort(offences)
	return offences, nil
}

// localTransactionTimeoutsIn is localTransactionTimeoutsWithoutZero for one file's source. A
// setting in a raw literal is named at its own line; one in an interpreted literal, which holds no
// line break, at the literal's.
func localTransactionTimeoutsIn(path string, source []byte) []string {
	files := token.NewFileSet()
	file := files.AddFile(path, files.Base(), len(source))
	var lex scanner.Scanner
	lex.Init(file, source, nil, 0)
	var offences []string
	previous, joined := "", false
	for {
		position, kind, literal := lex.Scan()
		if kind == token.EOF {
			return offences
		}
		if kind != token.STRING {
			joined = previous != "" && !joined && (kind == token.COMMA || kind == token.ADD)
			if !joined {
				previous = ""
			}
			continue
		}
		text, err := strconv.Unquote(literal)
		if err != nil {
			text = literal
		}
		line := files.Position(position).Line
		for _, match := range localTransactionTimeout.FindAllStringSubmatchIndex(text, -1) {
			if zeroTransactionTimeout.MatchString(settingValue(text, match)) {
				continue
			}
			before := strings.TrimRight(text[:match[0]], " \t\r\n;,")
			if before == "" && joined {
				before = previous
			}
			if endsInZeroSetting(before) {
				continue
			}
			at := line
			if strings.HasPrefix(literal, "`") {
				at += strings.Count(text[:match[0]], "\n")
			}
			offences = append(offences, filepath.ToSlash(path)+":"+strconv.Itoa(at)+": "+localTransactionTimeoutOffence)
		}
		previous, joined = strings.TrimRight(text, " \t\r\n;,"), false
	}
}

// settingValue is the value of the localTransactionTimeout match in text, trimmed.
func settingValue(text string, match []int) string {
	for group := 2; group+1 < len(match); group += 2 {
		if match[group] >= 0 {
			return strings.TrimSpace(text[match[group]:match[group+1]])
		}
	}
	return ""
}

// endsInZeroSetting is whether text ends with a local transaction_timeout set to 0.
func endsInZeroSetting(text string) bool {
	matches := localTransactionTimeout.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return false
	}
	last := matches[len(matches)-1]
	return last[1] == len(text) && zeroTransactionTimeout.MatchString(settingValue(text, last))
}
