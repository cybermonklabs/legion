package natslayout_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
)

const (
	markerValue   = "envoymarker"
	otherValue    = "envoyother"
	seedAuthConf  = "authorization {\n  users: []\n  timeout: 2\n}\n"
	hubAuthConfIn = "auth.conf"
)

var (
	markerIncludes  = []string{"graph.conf", "f", "auth.conf", "other.conf"}
	markerVariables = []string{"X", "VAR", "REVIEW_PROBE_GRAPH", "{", "{X", "UNEXPECTED", "SERVER_NAME", "NATS_ROUTE_URLS", "NATS_ROUTE_PASSWORD"}
	coreGoldens     = []string{
		"authorization-callout-before-timeout.golden",
		"authorization-callout-private-before-timeout.golden",
		"authorization-callout-private.golden",
		"authorization-callout.golden",
		"authorization-containment.golden",
		"authorization-first-hold-private.golden",
		"authorization-first-hold.golden",
		"authorization-no-callout-before-timeout.golden",
	}
)

func hubShapedAllowance(authConf string) natslayout.ConfAllowance {
	return natslayout.ConfAllowance{
		Includes: map[string]string{hubAuthConfIn: authConf},
		Variables: map[string]natslayout.ConfVariable{
			"server_name":                    {Name: "SERVER_NAME", Value: `"validation-hub"`},
			"cluster.routes":                 {Name: "NATS_ROUTE_URLS", Value: `["nats://route:x@validation-hub:6222"]`},
			"cluster.authorization.password": {Name: "NATS_ROUTE_PASSWORD", Value: `"pw"`},
		},
	}
}

func readGolden(tb testing.TB, name string) string {
	tb.Helper()
	data, err := os.ReadFile(filepath.Join("..", "infra", "core", "testdata", name))
	require.NoError(tb, err)
	return string(data)
}

var prepareConfSeeds = []string{
	"ping_max: -1# x \"\ninclude graph.conf\n# \"",
	"ping_max: -1# x \"\naccounts: $REVIEW_PROBE_GRAPH\n# \"",
	"a: -1#",
	"a: 1#",
	"a: 1.5#",
	"a: true#",
	"a: -1//",
	"a: \"x\"#",
	"a: 'x'#",
	"a: 1.5# x \"\ninclude graph.conf\n# \"",
	"a: -1// x \"\ninclude graph.conf\n// \"",
	"a: \"x\"# x \"\ninclude graph.conf\n# \"",
	"a: 'x'# x \"\na: $X\n# \"",
	"a: (\ninclude f\n)\n",
	"a: (\nx\n)\n",
	"# x\rinclude f",
	"# x\r$VAR",
	"# x\ra: $VAR",
	"a: 1 # x\rinclude f\n",
	"# x\r\nport: 1\n",
	"# x\nport: 1\n",
	"include f",
	"Include f",
	"INCLUDE f",
	"include 'f'",
	"\"include\" f",
	"include: f",
	"INCLUDE: 1",
	"\"include\": \"f\"",
	"a { include f }",
	"a: include",
	"a: INCLUDE",
	"a: \"include f\"",
	"$X: 1",
	"${X}: 1",
	"a: $X",
	"a: ${X}",
	"a: ${}",
	"a: \"$X\"",
	"a: \"${X}\"",
	"\"$X\": 1",
	"server_name: $SERVER_NAME\ninclude auth.conf;\n",
	"SERVER_NAME: \"x\"\nserver_name: $SERVER_NAME\n",
	"cluster {routes: $NATS_ROUTE_URLS}\ninclude auth.conf;\n",
	"cluster {routes: $SERVER_NAME}\n",
	"{\n  include auth.conf;\n  \"cluster\": {\n    \"authorization\": {\n      \"password\": $NATS_ROUTE_PASSWORD,\n      \"user\": \"route\"\n    },\n    \"name\": \"envoy-nats\",\n    \"no_advertise\": true,\n    \"port\": 6222,\n    \"routes\": $NATS_ROUTE_URLS\n  },\n  \"http_port\": 8222,\n  \"jetstream\": {\n    \"max_file_store\": 9Gi,\n    \"max_memory_store\": 0,\n    \"store_dir\": \"/data\"\n  },\n  \"port\": 4222,\n  \"server_name\": $SERVER_NAME\n}\n",
	"accounts { A {}, B {} }",
	"a: [1]\n",
	"a: [\n  1\n]\n",
}

// FuzzPrepareConfMatchesNATSServer holds PrepareConf to nats-server's own conf package: each text
// is parsed by conf.Parse and conf.ParseWithChecks from a directory whose include files and an
// environment whose variables hold a marker, and wherever nats-server's result holds a marker,
// PrepareConf must have refused the text. Wherever PrepareConf accepts, what it returns parses,
// from an empty directory with every variable holding another value, to the tree nats-server reads
// from the text with the allowance's include file and variables in place. Each text runs with no
// allowance, as the declared-graph digest calls it, and with an allowance of the closed-limit
// check's shape, whose included auth.conf is the second input. The markers reach the parser as
// nats-server v2.15.4 reads them (conf/parse.go): processItem opens an include relative to the
// parser's fp, the directory of no file and so the working directory, and lookupVariable reads a
// variable from the enclosing maps and then the process environment. A text the parser fails on
// for a missing file or variable counts as one it tried to read.
func FuzzPrepareConfMatchesNATSServer(f *testing.F) {
	for _, seed := range prepareConfSeeds {
		f.Add(seed, seedAuthConf)
	}
	for _, name := range coreGoldens {
		f.Add(readGolden(f, name), seedAuthConf)
	}
	marked := f.TempDir()
	for _, name := range markerIncludes {
		require.NoError(f, os.WriteFile(filepath.Join(marked, name), []byte(markerValue+"file: "+markerValue+"file\n"), 0o600))
	}
	allowed := f.TempDir()
	for _, name := range markerIncludes {
		if name != hubAuthConfIn {
			require.NoError(f, os.WriteFile(filepath.Join(allowed, name), []byte(markerValue+"file: "+markerValue+"file\n"), 0o600))
		}
	}
	empty := f.TempDir()
	f.Fuzz(func(t *testing.T, text, authConf string) {
		checkAgainstNATSServer(t, text, "", natslayout.ConfAllowance{}, marked, empty)
		require.NoError(t, os.WriteFile(filepath.Join(allowed, hubAuthConfIn), []byte(authConf), 0o600))
		checkAgainstNATSServer(t, text, authConf, hubShapedAllowance(authConf), allowed, empty)
	})
}

type parsed struct {
	tree  any
	err   error
	panic any
}

func parseFrom(t *testing.T, dir string, env map[string]string, parse func(string) (map[string]any, error), text string) (result parsed) {
	t.Helper()
	t.Chdir(dir)
	for name, value := range env {
		t.Setenv(name, value)
	}
	defer func() {
		if r := recover(); r != nil {
			result = parsed{panic: r}
		}
	}()
	tree, err := parse(text)
	if err != nil {
		return parsed{err: err}
	}
	return parsed{tree: plainTree(tree)}
}

func plainTree(value any) any {
	if token, ok := value.(interface{ Value() any }); ok {
		value = token.Value()
	}
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = plainTree(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = plainTree(item)
		}
		return out
	}
	return value
}

func holdsMarker(value any) bool {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			if strings.Contains(key, markerValue) || holdsMarker(item) {
				return true
			}
		}
	case []any:
		for _, item := range v {
			if holdsMarker(item) {
				return true
			}
		}
	case string:
		return strings.Contains(v, markerValue)
	}
	return false
}

func resolutionFailure(err error, allow natslayout.ConfAllowance) bool {
	message := err.Error()
	if strings.Contains(message, "variable reference") {
		return true
	}
	for name := range allow.Includes {
		if strings.Contains(message, fmt.Sprintf("include file '%s'", name)) {
			return false
		}
	}
	return strings.Contains(message, "include file")
}

func checkAgainstNATSServer(t *testing.T, text, authConf string, allow natslayout.ConfAllowance, dir, empty string) {
	t.Helper()
	inputEnv, outputEnv := map[string]string{}, map[string]string{}
	for _, name := range markerVariables {
		inputEnv[name], outputEnv[name] = markerValue+"env", otherValue+"env"
	}
	for _, bound := range allow.Variables {
		inputEnv[bound.Name], outputEnv[bound.Name] = bound.Value, `"`+otherValue+`"`
	}
	which := "with no allowance"
	if allow.Includes != nil {
		which = fmt.Sprintf("with the closed-limit check's allowance and auth.conf %q", authConf)
	}
	prepared, refusal := natslayout.PrepareConf([]byte(text), allow)
	if refusal != nil {
		var named *natslayout.ConfRefusal
		if !errors.As(refusal, &named) || named.Construct == "" || named.Line < 1 {
			t.Fatalf("PrepareConf(%q) %s refused with %v, which names no construct and line", text, which, refusal)
		}
	}
	for _, parser := range []struct {
		name  string
		parse func(string) (map[string]any, error)
	}{{"conf.Parse", conf.Parse}, {"conf.ParseWithChecks", conf.ParseWithChecks}} {
		in := parseFrom(t, dir, inputEnv, parser.parse, text)
		if refusal != nil {
			continue
		}
		if holdsMarker(in.tree) {
			t.Fatalf("PrepareConf(%q) %s accepted a text from which nats-server's %s read a file or a variable: %v", text, which, parser.name, in.tree)
		}
		if in.err != nil && resolutionFailure(in.err, allow) {
			t.Fatalf("PrepareConf(%q) %s accepted a text for which nats-server's %s looked up a file or a variable: %v", text, which, parser.name, in.err)
		}
		out := parseFrom(t, empty, outputEnv, parser.parse, string(prepared))
		if out.panic != nil {
			t.Fatalf("PrepareConf(%q) %s returned %q, on which nats-server's %s panics: %v", text, which, prepared, parser.name, out.panic)
		}
		if (in.err == nil && in.panic == nil) != (out.err == nil) {
			t.Fatalf("PrepareConf(%q) %s returned %q: nats-server's %s reads the text with error %v (panic %v) and what PrepareConf returned with error %v", text, which, prepared, parser.name, in.err, in.panic, out.err)
		}
		if out.err == nil && !reflect.DeepEqual(in.tree, out.tree) {
			t.Fatalf("PrepareConf(%q) %s returned %q: nats-server's %s reads the text as %v and what PrepareConf returned as %v", text, which, prepared, parser.name, in.tree, out.tree)
		}
	}
}

func requireRefusal(t *testing.T, err error, line int, construct string) {
	t.Helper()
	var refusal *natslayout.ConfRefusal
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, construct, refusal.Construct)
	require.Equal(t, line, refusal.Line)
}

// PrepareConf refuses each construct outside the forms the renders and the bundled chart write,
// naming the construct and its line, and accepts each row's twin, which differs from it only in
// that construct, unchanged.
func TestPrepareConfRefusesEachConstructOutsideTheRenderedForms(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
		line       int
		construct  string
		twin       string
	}{
		{"a comment after a negative number", "ping_max: -1# x \"\ninclude graph.conf\n# \"", 1, "a # or // after other text on its line", "ping_max: -1\n# x \"\n# include graph.conf\n# \""},
		{"a slash comment after a number", "ping_max: 2// x", 1, "a # or // after other text on its line", "ping_max: 2\n// x"},
		{"a comment after a quoted string", "a: \"x\"# x", 1, "a # or // after other text on its line", "a: \"x\"\n# x"},
		{"a comment after an opening brace", "a { # x\n}", 1, "a # or // after other text on its line", "a {\n# x\n}"},
		{"a carriage return ending a comment", "# x\rinclude f", 1, "a carriage return", "# x\ninclude_f: 1"},
		{"a carriage return line end", "a: 1\r\nb: 2\n", 1, "a carriage return", "a: 1\nb: 2\n"},
		{"a single-quoted value", "a: 'x'", 1, "a single quote", "a: \"x\""},
		{"a single-quoted key", "'a': 1", 1, "a single quote", "\"a\": 1"},
		{"a block string", "a: (\nx\n)\n", 1, "a block string", "a: \"x\"\n"},
		{"a variable", "a: $X", 1, "a variable reference", "a: \"$X\""},
		{"a variable in braces", "a: ${X}", 1, "a variable reference", "a: \"${X}\""},
		{"an include", "include graph.conf", 1, "an include of a file the allowance does not name", "includes: \"graph.conf\""},
		{"an include in another case", "InClUdE graph.conf", 1, "a key spelled include", "InClUdEs: \"graph.conf\""},
		{"a quoted include key", "\"include\": \"graph.conf\"", 1, "a key spelled include", "\"includes\": \"graph.conf\""},
		{"an include in a map", "a {\n  include graph.conf\n}", 2, "an include below the top level", "a {\n  includes: \"graph.conf\"\n}"},
		{"a raw string", "a: x", 1, "a raw value other than an integer, a size, true, false or enabled", "a: \"x\""},
		{"a float", "a: 1.5", 1, "text after a value on its line", "a: 15"},
		{"a negative size", "a: -1k", 1, "text after a value on its line", "a: 1k"},
		{"a number before a closing bracket", "a: [1]", 1, "a number directly before ]", "a: [1\n]"},
		{"a key with a hyphen", "a-b: 1", 1, "a key that is not a bare name or a double-quoted string", "a_b: 1"},
		{"a key with an equals sign", "a=1", 1, "a key that is not a bare name or a double-quoted string", "a: 1"},
		{"a key with only a space before its value", "a 1", 1, "a key with no ': ' or ' {' after it", "a: 1"},
		{"a key with its value on the next line", "a:\n1", 1, "a key with no value on its line", "a: 1"},
		{"an escape nats-server reads as a byte", "a: \"\\x41\"", 1, "an escape other than \\\", \\\\, \\n, \\r or \\t", "a: \"\\t\""},
		{"a line break in a string", "a: \"x\ny\"", 1, "a control character in a string", "a: \"x\\ny\""},
		{"an unclosed string", "a: \"x", 1, "an unclosed string", "a: \"x\""},
		{"an unclosed map", "a {\n  b: 1\n", 1, "an unclosed map", "a {\n  b: 1\n}\n"},
		{"an unclosed array", "a: [\n  1\n", 1, "an unclosed array", "a: [\n  1\n]\n"},
		{"a separator before an array's first value", "a: [, 1\n]", 1, "a separator with no value before it", "a: [1\n]"},
		{"a semicolon after a value", "a: 1;\n", 1, "text after a value on its line", "a: 1\n"},
		{"two values on one line", "a: 1 b: 2", 1, "text after a value on its line", "a: 1\nb: 2"},
		{"text after the wrapping brace", "{\n  a: 1\n}\nb: 2\n", 4, "text after the closing brace", "{\n  a: 1\n  b: 2\n}\n"},
		{"a closing brace with no opening brace", "a: 1\n}\n", 2, "a closing brace with no opening brace", "a: 1\n"},
		{"a character outside ASCII in a key", "café: 1", 1, "a key that is not a bare name or a double-quoted string", "\"café\": 1"},
		{"a vertical tab", "a: 1\v\n", 1, "text after a value on its line", "a: 1 \n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			twin, err := natslayout.PrepareConf([]byte(row.twin), natslayout.ConfAllowance{})
			require.NoError(t, err, "twin %q", row.twin)
			require.Equal(t, row.twin, string(twin))
			prepared, err := natslayout.PrepareConf([]byte(row.text), natslayout.ConfAllowance{})
			requireRefusal(t, err, row.line, row.construct)
			require.Nil(t, prepared)
			require.NotContains(t, err.Error(), "graph.conf", "a refusal names the construct, never the text")
		})
	}
}

// With an allowance, PrepareConf puts the allowed file's text where the top-level include names it
// and the bound literal where a bound variable stands at its own key, so nats-server reads both
// with no file and no environment. Every other include and variable is refused, as are an include
// below the top level, a key spelled as a bound variable, which nats-server would read in its place,
// and an include or a variable in the included text.
func TestPrepareConfResolvesOnlyWhatTheAllowanceNames(t *testing.T) {
	t.Parallel()
	allow := hubShapedAllowance(seedAuthConf)
	for _, row := range []struct {
		name, text string
		want       map[string]any
	}{
		{"include and server name", "server_name: $SERVER_NAME\ninclude auth.conf;\n", map[string]any{
			"server_name":   "validation-hub",
			"authorization": map[string]any{"users": []any{}, "timeout": int64(2)},
		}},
		{"chart form", "{\n  include auth.conf;\n  \"cluster\": {\n    \"authorization\": {\n      \"password\": $NATS_ROUTE_PASSWORD,\n      \"user\": \"route\"\n    },\n    \"routes\": $NATS_ROUTE_URLS\n  },\n  \"server_name\": $SERVER_NAME\n}\n", map[string]any{
			"authorization": map[string]any{"users": []any{}, "timeout": int64(2)},
			"cluster": map[string]any{
				"authorization": map[string]any{"password": "pw", "user": "route"},
				"routes":        []any{"nats://route:x@validation-hub:6222"},
			},
			"server_name": "validation-hub",
		}},
		{"include without a semicolon", "include auth.conf\nport: 4222\n", map[string]any{
			"authorization": map[string]any{"users": []any{}, "timeout": int64(2)},
			"port":          int64(4222),
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prepared, err := natslayout.PrepareConf([]byte(row.text), allow)
			require.NoError(t, err)
			tree, err := conf.Parse(string(prepared))
			require.NoError(t, err)
			require.Equal(t, row.want, tree)
		})
	}
	for _, row := range []struct {
		name, text, authConf string
		file                 string
		line                 int
		construct            string
	}{
		{"another include", "include other.conf;\n", seedAuthConf, "", 1, "an include of a file the allowance does not name"},
		{"a quoted include", "include \"auth.conf\"\n", seedAuthConf, "", 1, "an include of a file the allowance does not name"},
		{"an include in another case", "Include auth.conf;\n", seedAuthConf, "", 1, "a key spelled include"},
		{"an include in a map", "cluster {\n  include auth.conf;\n}\n", seedAuthConf, "", 2, "an include below the top level"},
		{"text after the include", "include auth.conf; port: 1\n", seedAuthConf, "", 1, "text after an include on its line"},
		{"a bound variable at another key", "cluster {routes: $SERVER_NAME}\n", seedAuthConf, "", 1, "a variable reference"},
		{"another variable at a bound key", "server_name: $UNEXPECTED\n", seedAuthConf, "", 1, "a variable reference"},
		{"a longer name at a bound key", "server_name: $SERVER_NAMES\n", seedAuthConf, "", 1, "a variable reference"},
		{"a key spelled as a bound variable", "SERVER_NAME: \"x\"\nserver_name: $SERVER_NAME\n", seedAuthConf, "", 1, "a key spelled as a bound variable"},
		{"a key spelled as a bound variable in auth.conf", "include auth.conf;\nserver_name: $SERVER_NAME\n", "SERVER_NAME: \"x\"\n", "auth.conf", 1, "a key spelled as a bound variable"},
		{"an include in auth.conf", "include auth.conf;\n", "include auth.conf;\n", "auth.conf", 1, "an include of a file the allowance does not name"},
		{"a variable in auth.conf", "include auth.conf;\n", "server_name: $SERVER_NAME\n", "auth.conf", 1, "a variable reference"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prepared, err := natslayout.PrepareConf([]byte(row.text), hubShapedAllowance(row.authConf))
			requireRefusal(t, err, row.line, row.construct)
			var refusal *natslayout.ConfRefusal
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, row.file, refusal.File)
			require.Nil(t, prepared)
		})
	}
	t.Run("an include with no allowed text", func(t *testing.T) {
		t.Parallel()
		_, err := natslayout.PrepareConf([]byte("include auth.conf;\n"), natslayout.ConfAllowance{Variables: allow.Variables})
		requireRefusal(t, err, 1, "an include of a file the allowance does not name")
	})
	t.Run("a binding that is not one literal value", func(t *testing.T) {
		t.Parallel()
		_, err := natslayout.PrepareConf([]byte("server_name: $SERVER_NAME\n"), natslayout.ConfAllowance{Variables: map[string]natslayout.ConfVariable{
			"server_name": {Name: "SERVER_NAME", Value: "$HOME"},
		}})
		requireRefusal(t, err, 1, "a binding that is not one literal value")
	})
}

// Every core golden, the authorization renders the closed-limit check and the digest read, is in
// the rendered forms, so PrepareConf with no allowance returns it as it is.
func TestPrepareConfAcceptsEveryCoreGoldenUnchanged(t *testing.T) {
	t.Parallel()
	for _, name := range coreGoldens {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			text := readGolden(t, name)
			prepared, err := natslayout.PrepareConf([]byte(text), natslayout.ConfAllowance{})
			require.NoError(t, err)
			require.Equal(t, text, string(prepared))
		})
	}
}
