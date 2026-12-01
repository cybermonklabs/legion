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
// placeholder REPO), and whether it takes --paginate.
var restShapes = []struct {
	path     *regexp.Regexp
	paginate bool
}{
	{regexp.MustCompile(`^REPO/releases/tags/[^/?]+$`), false},
	{regexp.MustCompile(`^REPO/compare/[^/?.]+\.\.\.[^/?.]+\?per_page=100$`), true},
	{regexp.MustCompile(`^REPO/commits/[0-9a-f]{7,40}\?per_page=100$`), true},
	{regexp.MustCompile(`^REPO/pulls/[0-9]+/files\?per_page=100$`), true},
}

// maxGHInput is the most bytes a step's gh reads as its GraphQL request.
const maxGHInput = 1 << 20

// maxJQOutput is the most bytes a jq expression writes for a step's gh.
var maxJQOutput = 64 << 20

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
	var endpoint, jq, input string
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
	case dotSegment(endpoint):
		return ghRequest{}, fmt.Errorf("the endpoint %s holds a dot segment", endpoint)
	case endpoint == "rate_limit":
		if paginate || hasInput || !hasJQ {
			return ghRequest{}, errors.New("rate_limit is read with --jq alone")
		}
		return ghRequest{argv: []string{"api", "rate_limit"}, jq: jq}, nil
	case endpoint == "graphql":
		if paginate || hasJQ || !hasInput {
			return ghRequest{}, errors.New("graphql is read with --input alone")
		}
		body := stdin
		if input != "-" {
			var err error
			if body, err = readInput(dir, input); err != nil {
				return ghRequest{}, err
			}
		}
		if len(body) > maxGHInput {
			return ghRequest{}, fmt.Errorf("the GraphQL input holds more than %d bytes", maxGHInput)
		}
		sent, err := allowedRequest(body, repo)
		if err != nil {
			return ghRequest{}, err
		}
		return ghRequest{argv: []string{"api", "graphql", "--input", "-"}, stdin: sent}, nil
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
		argv := []string{"api", endpoint}
		if paginate {
			argv = append(argv, "--paginate")
		}
		return ghRequest{argv: argv}, nil
	}
	return ghRequest{}, fmt.Errorf("the endpoint %s is none of the repository's CI scripts' reads", endpoint)
}

// dotSegment reports whether the path of an endpoint holds a "." or ".." segment, plain or
// percent-encoded.
func dotSegment(endpoint string) bool {
	path, _, _ := strings.Cut(endpoint, "?")
	for _, seg := range strings.Split(strings.ReplaceAll(strings.ToLower(path), "%2e", "."), "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// readInput reads a GraphQL --input file of dir: a regular file, at most maxGHInput bytes.
func readInput(dir, input string) ([]byte, error) {
	path := input
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("the GraphQL input %s cannot be read: %w", input, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("the GraphQL input %s is no regular file", input)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("the GraphQL input %s cannot be read: %w", input, err)
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxGHInput+1))
	if err != nil {
		return nil, fmt.Errorf("the GraphQL input %s cannot be read: %w", input, err)
	}
	if len(body) > maxGHInput {
		return nil, fmt.Errorf("the GraphQL input %s holds more than %d bytes", input, maxGHInput)
	}
	return body, nil
}

// allowedRequest checks a GraphQL request body, a JSON object of query, operationName and
// variables alone, and returns the body to send, rebuilt from what it checked: the shipped query
// file's own text (allowedDocument), the operationName when given (that document's operation),
// and the variables, whose owner and repo are the run's repository wherever the document declares
// them. A key given twice, which JSON decoding reads as its last value, is never sent.
func allowedRequest(body []byte, repo string) ([]byte, error) {
	var req map[string]json.RawMessage
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, fmt.Errorf("the GraphQL request is no JSON object: %w", err)
	}
	for k := range req {
		if k != "query" && k != "operationName" && k != "variables" {
			return nil, fmt.Errorf("the GraphQL request holds %q", k)
		}
	}
	var query, operation string
	if err := json.Unmarshal(req["query"], &query); err != nil {
		return nil, errors.New("the GraphQL request holds no query string")
	}
	if raw, ok := req["operationName"]; ok {
		if err := json.Unmarshal(raw, &operation); err != nil {
			return nil, errors.New("the GraphQL request's operationName is no string")
		}
	}
	vars := map[string]any{}
	if raw, ok := req["variables"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &vars); err != nil {
			return nil, errors.New("the GraphQL request's variables are no object")
		}
	}
	name, text, err := allowedDocument(query, operation)
	if err != nil {
		return nil, err
	}
	owner, repoName, _ := strings.Cut(repo, "/")
	for key, want := range map[string]string{"owner": owner, "repo": repoName} {
		declared := regexp.MustCompile(`\$` + key + `\s*:`).MatchString(text)
		got, given := vars[key]
		switch {
		case declared && got != want:
			return nil, fmt.Errorf("the GraphQL request's %s is %v, not the run's repository's %s", key, got, want)
		case !declared && given:
			return nil, fmt.Errorf("the GraphQL request gives %s, which %s does not declare", key, name)
		}
	}
	sent := map[string]any{"query": text, "variables": vars}
	if operation != "" {
		sent["operationName"] = operation
	}
	return json.Marshal(sent)
}

//go:embed graphql/*.graphql
var queryFiles embed.FS

// allowedDocument is the name and text of the shipped query file whose document is query, token by
// token (graphqlTokens), or an error; operation, when not empty, must be that document's operation.
func allowedDocument(query, operation string) (name, text string, err error) {
	got, err := graphqlTokens(query)
	if err != nil {
		return "", "", err
	}
	files, err := queryFiles.ReadDir("graphql")
	if err != nil {
		return "", "", err
	}
	for _, f := range files {
		raw, err := queryFiles.ReadFile("graphql/" + f.Name())
		if err != nil {
			return "", "", err
		}
		want, err := graphqlTokens(string(raw))
		if err != nil {
			return "", "", fmt.Errorf("the shipped query %s: %w", f.Name(), err)
		}
		if !slices.Equal(got, want) {
			continue
		}
		name := strings.TrimSuffix(f.Name(), ".graphql")
		if operation != "" && operation != name {
			return "", "", fmt.Errorf("the GraphQL request names the operation %q, and its document is %s", operation, name)
		}
		return name, string(raw), nil
	}
	return "", "", errors.New("the GraphQL document is none of the query files the tool ships")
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
// raw, any other value as compact JSON), but with no environment, so `env` and `$ENV` are empty,
// ending with ctx, and writing at most maxJQOutput bytes.
func evaluateJQ(ctx context.Context, answer []byte, w io.Writer, expr string) error {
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
	iter := code.RunWithContext(ctx, data)
	written := 0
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
		if written += len(line) + 1; written > maxJQOutput {
			return fmt.Errorf("the jq expression wrote more than %d bytes", maxJQOutput)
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
				dec := json.NewDecoder(io.LimitReader(conn, 2*maxGHInput))
				if err := dec.Decode(&call); err != nil {
					return
				}
				// The call ends when the step's gh does: the client writes nothing more, so a read
				// that returns means it closed.
				callCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				go func() {
					_, _ = io.Copy(io.Discard, conn)
					cancel()
				}()
				_ = json.NewEncoder(conn).Encode(answerGH(callCtx, gh, env, repo, call))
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
	if err := evaluateJQ(ctx, []byte(r.Stdout), &out, req.jq); err != nil {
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
		in, _ = io.ReadAll(io.LimitReader(stdin, maxGHInput+1))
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
