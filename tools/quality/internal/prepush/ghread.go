package prepush

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// GHEnv names the socket a run's `gh` shim forwards each call to: the run reads GitHub for its
// steps through the caller's own gh, which a step's filtered environment cannot reach, and only
// to read (readOnlyGH).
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

// readOnlyGH refuses a gh call that could change anything on GitHub: only `gh api` runs, a REST
// call by GET alone (gh sends POST once a field or an input is given, unless the method says
// GET), and a GraphQL call only with a query, never a mutation or a subscription. stdin is the
// call's standard input, which `--input -` reads.
func readOnlyGH(args []string, dir string, stdin ...[]byte) error {
	if len(args) == 0 || args[0] != "api" {
		return errors.New("only `gh api` reads run here")
	}
	var endpoint, method, input, query string
	fields := false
	valued := map[string]bool{"-H": true, "--header": true, "-q": true, "--jq": true, "-t": true, "--template": true, "--hostname": true, "--cache": true, "-p": true, "--preview": true}
	for i := 1; i < len(args); i++ {
		a := args[i]
		name, value, inline := strings.Cut(a, "=")
		if !strings.HasPrefix(a, "-") {
			if endpoint == "" {
				endpoint = a
				continue
			}
			return fmt.Errorf("the argument %q is none gh api takes", a)
		}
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
		switch name {
		case "-X", "--method":
			v, err := take()
			if err != nil {
				return err
			}
			method = strings.ToUpper(v)
		case "-f", "--raw-field", "-F", "--field":
			v, err := take()
			if err != nil {
				return err
			}
			fields = true
			if k, q, ok := strings.Cut(v, "="); ok && k == "query" {
				query = q
			}
		case "--input":
			v, err := take()
			if err != nil {
				return err
			}
			input = v
		case "--paginate", "--slurp", "-i", "--include", "--silent", "--verbose":
		default:
			if !valued[name] {
				return fmt.Errorf("the flag %s is none this run lets a step's gh api take", name)
			}
			if _, err := take(); err != nil {
				return err
			}
		}
	}
	if endpoint == "" {
		return errors.New("gh api names no endpoint")
	}
	if endpoint != "graphql" {
		if method == "GET" || (method == "" && !fields && input == "") {
			return nil
		}
		return fmt.Errorf("a REST call to %s by %s, which could change GitHub", endpoint, firstNonEmpty(method, "POST"))
	}
	if method != "" && method != "POST" {
		return fmt.Errorf("a GraphQL call by %s", method)
	}
	if input != "" {
		var raw []byte
		var err error
		if input == "-" {
			if len(stdin) > 0 {
				raw = stdin[0]
			}
		} else {
			path := input
			if !filepath.IsAbs(path) {
				path = filepath.Join(dir, path)
			}
			if raw, err = os.ReadFile(path); err != nil {
				return fmt.Errorf("the GraphQL input %s cannot be read: %w", input, err)
			}
		}
		var body struct {
			Query string `json:"query"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return fmt.Errorf("the GraphQL input %s is no JSON request: %w", input, err)
		}
		query = body.Query
	}
	operation := query
	for {
		operation = strings.TrimLeft(operation, " \t\r\n,")
		if !strings.HasPrefix(operation, "#") {
			break
		}
		_, operation, _ = strings.Cut(operation, "\n")
	}
	switch {
	case operation == "":
		return errors.New("a GraphQL call with no query")
	case strings.HasPrefix(operation, "mutation"), strings.HasPrefix(operation, "subscription"):
		return errors.New("a GraphQL mutation or subscription, which could change GitHub")
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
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
func serveGH(ctx context.Context, path, gh string, env []string) (func(), error) {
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
				_ = json.NewEncoder(conn).Encode(answerGH(ctx, gh, env, call))
			}()
		}
	}()
	return func() { listener.Close() }, nil
}

func answerGH(ctx context.Context, gh string, env []string, call ghCall) ghAnswer {
	if err := readOnlyGH(call.Args, call.Dir, call.Stdin); err != nil {
		return ghAnswer{Stderr: []byte(fmt.Sprintf("quality prepush: gh %s is refused: %v\n", strings.Join(call.Args, " "), err)), Exit: 1}
	}
	r, err := proc.RunCommand(ctx, proc.Command{ID: "gh " + strings.Join(call.Args, " "), Args: append([]string{gh}, call.Args...), Dir: call.Dir, Env: env, Stdin: bytes.NewReader(call.Stdin), Timeout: 10 * time.Minute})
	switch {
	case err != nil:
		return ghAnswer{Stderr: []byte("quality prepush: gh: " + err.Error() + "\n"), Exit: 1}
	case r.Incomplete != "":
		return ghAnswer{Stdout: []byte(r.Stdout), Stderr: []byte(r.Stderr + "quality prepush: gh: " + r.Incomplete + "\n"), Exit: 1}
	}
	return ghAnswer{Stdout: []byte(r.Stdout), Stderr: []byte(r.Stderr), Exit: r.ExitCode}
}

// GHMain is the `gh` shim a run puts on its steps' PATH: it forwards the call, its directory and
// its standard input to the socket GHEnv names, and answers with what the run's gh did.
func GHMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	conn, err := net.Dial("unix", os.Getenv(GHEnv))
	if err != nil {
		fmt.Fprintf(stderr, "quality prepush: the run's gh cannot be reached: %v\n", err)
		return 1
	}
	defer conn.Close()
	dir, _ := os.Getwd()
	var in []byte
	if f, ok := stdin.(*os.File); !ok || !isTerminalOrNull(f) {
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

// isTerminalOrNull reports whether f is a character device (a terminal or /dev/null), which a
// shim does not read to its end.
func isTerminalOrNull(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
