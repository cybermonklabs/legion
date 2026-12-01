package prepush

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itchyny/gojq"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// GHEnv names the socket a run's `gh` shim forwards each call to: the run reads GitHub for its
// steps through the caller's own gh, which a step's filtered environment cannot reach, making
// only the reads the repository's CI scripts make (parseGHCall). It guards against an ordinary
// script's mistake, not a hostile step, which can read its parent's environment itself.
const GHEnv = "QUALITY_PREPUSH_GH"

// ghCall is one `gh` call a step made, as the shim forwards it; ghAnswer what it did.
type ghCall struct {
	Args  []string
	Dir   string
	Stdin []byte
}

type ghAnswer struct {
	Stdout, Stderr []byte
	Exit           int
}

// ghRequest is a step's gh call as the run makes it: argv built again from the parts parseGHCall
// checked, the request a GraphQL call sends on gh's stdin, and the jq expression the run applies
// to gh's answer itself.
type ghRequest struct {
	argv  []string
	stdin []byte
	jq    string
}

// The REST reads the repository's CI scripts make, each of the run's own repository (the
// placeholder REPO), and whether it takes --paginate or a raw Accept header.
var restShapes = []struct {
	path      *regexp.Regexp
	paginate  bool
	rawAccept bool
}{
	{regexp.MustCompile(`^REPO/releases/tags/[^/?]+$`), false, false},
	{regexp.MustCompile(`^REPO/compare/[^/?.]+\.\.\.[^/?.]+\?per_page=100$`), true, false},
	{regexp.MustCompile(`^REPO/commits/[0-9a-f]{7,40}\?per_page=100$`), true, false},
	{regexp.MustCompile(`^REPO/pulls/[0-9]+/files\?per_page=100$`), true, false},
	{regexp.MustCompile(`^REPO/contents/[^?]+(\?ref=[^&]+)?$`), false, true},
}

// rawAccept are the Accept headers a contents read may name.
var rawAccept = []string{"Accept: application/vnd.github.raw", "Accept: application/vnd.github.raw+json"}

// parseGHCall checks a step's gh call against the calls the repository's CI scripts make, and
// builds the call the run makes: gh api with, as its endpoint, rate_limit (with a jq expression,
// as gh-read.sh reads it), a REST read of repo (restShapes), or graphql with --input (a file of
// dir, or - for stdin) whose query is one of the query files the tool ships (allowedDocument). Any
// other command, flag, endpoint or host is refused: -f/-F fields, -X, --hostname, -t, an
// absolute URL, another repository. A jq expression is not handed to gh, which would evaluate it
// with the caller's environment; the run evaluates it with none (evaluateJQ).
func parseGHCall(args []string, dir string, stdin []byte, repo string) (ghRequest, error) {
	if len(args) == 0 || args[0] != "api" {
		return ghRequest{}, errors.New("only `gh api` reads run here")
	}
	var endpoint, header, jq, input string
	paginate, hasJQ, hasInput := false, false, false
	for i := 1; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			if endpoint != "" {
				return ghRequest{}, fmt.Errorf("a second endpoint %q", a)
			}
			endpoint = a
			continue
		}
		name, value, inline := strings.Cut(a, "=")
		take := func() (string, error) {
			if inline {
				return value, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s takes a value", name)
			}
			i++
			return args[i], nil
		}
		var err error
		switch name {
		case "--paginate":
			paginate = true
		case "-H", "--header":
			header, err = take()
		case "-q", "--jq":
			jq, err = take()
			hasJQ = true
		case "--input":
			input, err = take()
			hasInput = true
		default:
			return ghRequest{}, fmt.Errorf("the flag %s is none of the repository's CI scripts' reads", name)
		}
		if err != nil {
			return ghRequest{}, err
		}
	}
	switch {
	case endpoint == "":
		return ghRequest{}, errors.New("gh api names no endpoint")
	case strings.Contains(endpoint, "://") || strings.HasPrefix(endpoint, "/"):
		return ghRequest{}, fmt.Errorf("the endpoint %s is not a path of GitHub's API", endpoint)
	case endpoint == "rate_limit":
		if paginate || header != "" || hasInput || !hasJQ {
			return ghRequest{}, errors.New("rate_limit is read with --jq alone")
		}
		return ghRequest{argv: []string{"api", "rate_limit"}, jq: jq}, nil
	case endpoint == "graphql":
		if paginate || header != "" || hasJQ || !hasInput {
			return ghRequest{}, errors.New("graphql is read with --input alone")
		}
		body := stdin
		if input != "-" {
			path := input
			if !filepath.IsAbs(path) {
				path = filepath.Join(dir, path)
			}
			var err error
			if body, err = os.ReadFile(path); err != nil {
				return ghRequest{}, fmt.Errorf("the GraphQL input %s cannot be read: %w", input, err)
			}
		}
		if err := allowedRequest(body); err != nil {
			return ghRequest{}, err
		}
		return ghRequest{argv: []string{"api", "graphql", "--input", "-"}, stdin: body}, nil
	}
	if hasJQ || hasInput {
		return ghRequest{}, fmt.Errorf("%s is read with no --jq and no --input", endpoint)
	}
	rest, ok := strings.CutPrefix(endpoint, "repos/"+repo+"/")
	if !ok {
		return ghRequest{}, fmt.Errorf("the endpoint %s is no read of %s", endpoint, repo)
	}
	for _, shape := range restShapes {
		if !shape.path.MatchString("REPO/" + rest) {
			continue
		}
		if paginate && !shape.paginate {
			return ghRequest{}, fmt.Errorf("%s is read with no --paginate", endpoint)
		}
		if header != "" && (!shape.rawAccept || !slices.Contains(rawAccept, header)) {
			return ghRequest{}, fmt.Errorf("the header %q is none of the scripts' reads of %s", header, endpoint)
		}
		argv := []string{"api", endpoint}
		if paginate {
			argv = append(argv, "--paginate")
		}
		if header != "" {
			argv = append(argv, "-H", header)
		}
		return ghRequest{argv: argv}, nil
	}
	return ghRequest{}, fmt.Errorf("the endpoint %s is none of the repository's CI scripts' reads", endpoint)
}

// allowedRequest checks a GraphQL request body: a JSON object of query, operationName and
// variables alone, whose query is one of the shipped query files and whose operationName, when
// given, is that document's operation.
func allowedRequest(body []byte) error {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return fmt.Errorf("the GraphQL request is no JSON object: %w", err)
	}
	for k := range req {
		if k != "query" && k != "operationName" && k != "variables" {
			return fmt.Errorf("the GraphQL request holds %q", k)
		}
	}
	var query, operation string
	if err := json.Unmarshal(req["query"], &query); err != nil {
		return errors.New("the GraphQL request holds no query string")
	}
	if raw, ok := req["operationName"]; ok {
		if err := json.Unmarshal(raw, &operation); err != nil {
			return errors.New("the GraphQL request's operationName is no string")
		}
	}
	if raw, ok := req["variables"]; ok && string(raw) != "null" {
		var vars map[string]any
		if err := json.Unmarshal(raw, &vars); err != nil {
			return errors.New("the GraphQL request's variables are no object")
		}
	}
	_, err := allowedDocument(query, operation)
	return err
}

//go:embed graphql/*.graphql
var queryFiles embed.FS

// allowedDocument is the name of the shipped query file whose document is query, token by token
// (graphqlTokens), or an error; operation, when not empty, must be that document's operation.
func allowedDocument(query, operation string) (string, error) {
	got, err := graphqlTokens(query)
	if err != nil {
		return "", err
	}
	files, err := queryFiles.ReadDir("graphql")
	if err != nil {
		return "", err
	}
	for _, f := range files {
		raw, err := queryFiles.ReadFile("graphql/" + f.Name())
		if err != nil {
			return "", err
		}
		want, err := graphqlTokens(string(raw))
		if err != nil {
			return "", fmt.Errorf("the shipped query %s: %w", f.Name(), err)
		}
		if !slices.Equal(got, want) {
			continue
		}
		name := strings.TrimSuffix(f.Name(), ".graphql")
		if operation != "" && operation != name {
			return "", fmt.Errorf("the GraphQL request names the operation %q, and its document is %s", operation, name)
		}
		return name, nil
	}
	return "", errors.New("the GraphQL document is none of the query files the tool ships")
}

// graphqlTokens is a GraphQL document's tokens (GraphQL's lexical grammar: punctuators, names,
// numbers, strings and block strings), without what the grammar ignores (white space, line
// terminators, commas and comments), so two documents that differ only in those are equal.
func graphqlTokens(doc string) ([]string, error) {
	var out []string
	for i := 0; i < len(doc); {
		c := doc[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case strings.HasPrefix(doc[i:], "\ufeff"):
			i += len("\ufeff")
		case c == '#':
			for i < len(doc) && doc[i] != '\n' && doc[i] != '\r' {
				i++
			}
		case strings.HasPrefix(doc[i:], "..."):
			out = append(out, "...")
			i += 3
		case strings.ContainsRune("!$&()=:@[]{}|", rune(c)):
			out = append(out, string(c))
			i++
		case c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z':
			j := i + 1
			for j < len(doc) && (doc[j] == '_' || doc[j] >= 'A' && doc[j] <= 'Z' || doc[j] >= 'a' && doc[j] <= 'z' || doc[j] >= '0' && doc[j] <= '9') {
				j++
			}
			out = append(out, doc[i:j])
			i = j
		case c == '-' || c >= '0' && c <= '9':
			j := i + 1
			for j < len(doc) && strings.ContainsRune("0123456789.eE+-", rune(doc[j])) {
				j++
			}
			out = append(out, doc[i:j])
			i = j
		case strings.HasPrefix(doc[i:], `"""`):
			end := strings.Index(doc[i+3:], `"""`)
			if end < 0 {
				return nil, errors.New("an unterminated block string")
			}
			out = append(out, doc[i:i+3+end+3])
			i += 3 + end + 3
		case c == '"':
			j := i + 1
			for j < len(doc) && doc[j] != '"' {
				if doc[j] == '\\' {
					j++
				}
				if j < len(doc) && (doc[j] == '\n' || doc[j] == '\r') {
					return nil, errors.New("a line terminator in a string")
				}
				j++
			}
			if j >= len(doc) {
				return nil, errors.New("an unterminated string")
			}
			out = append(out, doc[i:j+1])
			i = j + 1
		default:
			return nil, fmt.Errorf("the character %q is no GraphQL token", c)
		}
	}
	return out, nil
}

// evaluateJQ applies expr to the JSON answer as gh's --jq does (go-gh's pkg/jq: a scalar result
// raw, any other value as compact JSON), but with no environment, so `env` and `$ENV` are empty.
func evaluateJQ(answer []byte, w io.Writer, expr string) error {
	query, err := gojq.Parse(expr)
	if err != nil {
		return err
	}
	code, err := gojq.Compile(query, gojq.WithEnvironLoader(func() []string { return nil }))
	if err != nil {
		return err
	}
	var data any
	if err := json.Unmarshal(answer, &data); err != nil {
		return err
	}
	iter := code.Run(data)
	for {
		v, ok := iter.Next()
		if !ok {
			return nil
		}
		if err, isErr := v.(error); isErr {
			var halt *gojq.HaltError
			if errors.As(err, &halt) && halt.Value() == nil {
				return nil
			}
			return err
		}
		var line string
		switch tt := v.(type) {
		case string:
			line = tt
		case float64:
			if math.Trunc(tt) == tt {
				line = strconv.FormatFloat(tt, 'f', 0, 64)
			} else {
				line = strconv.FormatFloat(tt, 'f', 2, 64)
			}
		case nil:
		case bool:
			line = strconv.FormatBool(tt)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			line = string(b)
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
}

// readsStdin reports whether a gh call reads its standard input: only gh api's --input -.
func readsStdin(args []string) bool {
	for i, a := range args {
		if a == "--input=-" || a == "--input" && i+1 < len(args) && args[i+1] == "-" {
			return true
		}
	}
	return false
}

// ghSocket is a new directory, which only this user can read, and the path of the socket in it
// that a run's gh shim reaches. It is under TMPDIR when that path is short enough for a socket's,
// else under /tmp.
func ghSocket() (dir, socket string, err error) {
	root := os.TempDir()
	if len(root) > 60 {
		root = "/tmp"
	}
	if dir, err = os.MkdirTemp(root, "qp-gh-"); err != nil {
		return "", "", err
	}
	return dir, filepath.Join(dir, "gh"), nil
}

// serveGH answers each call the run's gh shim forwards to the socket at path, while ctx lasts: a
// read-only call runs through gh, in the caller's environment env, in the step's directory;
// any other is refused with exit 1, naming why.
func serveGH(ctx context.Context, path, gh string, env []string, repo string) (func(), error) {
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen for the steps' gh calls at %s: %w", path, err)
	}
	go func() {
		<-ctx.Done()
		listener.Close()
	}()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var call ghCall
				if err := json.NewDecoder(conn).Decode(&call); err != nil {
					return
				}
				_ = json.NewEncoder(conn).Encode(answerGH(ctx, gh, env, repo, call))
			}()
		}
	}()
	return func() { listener.Close() }, nil
}

func answerGH(ctx context.Context, gh string, env []string, repo string, call ghCall) ghAnswer {
	req, err := parseGHCall(call.Args, call.Dir, call.Stdin, repo)
	if err != nil {
		return ghAnswer{Stderr: []byte(fmt.Sprintf("quality prepush: gh %s is refused: %v\n", strings.Join(call.Args, " "), err)), Exit: 1}
	}
	r, err := proc.RunCommand(ctx, proc.Command{ID: "gh " + strings.Join(req.argv, " "), Args: append([]string{gh}, req.argv...), Dir: call.Dir, Env: env, Stdin: bytes.NewReader(req.stdin), Timeout: 10 * time.Minute})
	switch {
	case err != nil:
		return ghAnswer{Stderr: []byte("quality prepush: gh: " + err.Error() + "\n"), Exit: 1}
	case r.Incomplete != "":
		return ghAnswer{Stdout: []byte(r.Stdout), Stderr: []byte(r.Stderr + "quality prepush: gh: " + r.Incomplete + "\n"), Exit: 1}
	case r.ExitCode != 0 || req.jq == "":
		return ghAnswer{Stdout: []byte(r.Stdout), Stderr: []byte(r.Stderr), Exit: r.ExitCode}
	}
	var out bytes.Buffer
	if err := evaluateJQ([]byte(r.Stdout), &out, req.jq); err != nil {
		return ghAnswer{Stdout: out.Bytes(), Stderr: []byte(r.Stderr + err.Error() + "\n"), Exit: 1}
	}
	return ghAnswer{Stdout: out.Bytes(), Stderr: []byte(r.Stderr)}
}

// GHMain is the `gh` shim a run puts on its steps' PATH: it forwards the call, its directory and,
// for --input -, its standard input to the socket GHEnv names, and answers with what the run did.
func GHMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	conn, err := net.Dial("unix", os.Getenv(GHEnv))
	if err != nil {
		fmt.Fprintf(stderr, "quality prepush: the run's gh cannot be reached: %v\n", err)
		return 1
	}
	defer conn.Close()
	dir, _ := os.Getwd()
	var in []byte
	if readsStdin(args) {
		in, _ = io.ReadAll(stdin)
	}
	if err := json.NewEncoder(conn).Encode(ghCall{Args: args, Dir: dir, Stdin: in}); err != nil {
		fmt.Fprintf(stderr, "quality prepush: forward the gh call: %v\n", err)
		return 1
	}
	var answer ghAnswer
	if err := json.NewDecoder(conn).Decode(&answer); err != nil {
		fmt.Fprintf(stderr, "quality prepush: read the gh answer: %v\n", err)
		return 1
	}
	stdout.Write(answer.Stdout)
	stderr.Write(answer.Stderr)
	return answer.Exit
}
