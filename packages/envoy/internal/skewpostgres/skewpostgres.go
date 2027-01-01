// Package skewpostgres starts, verifies and removes the PostgreSQL container of the daemon and Dispatch
// skew proof with Testcontainers, and records what it checked in the arm's evidence directory.
// scripts/e2e/docs/skew-postgres.md describes its command line, its checks and its evidence.
package skewpostgres

import (
	"context"
	"fmt"
	"io"
	stdlog "log"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tclog "github.com/testcontainers/testcontainers-go/log"
)

const reaperOff = "TESTCONTAINERS_RYUK_DISABLED"

const usage = `usage:
  skew-postgres start --image <ref to run> --pin <digest ref> --name <name> --prefix <prefix> --env-file <absolute path>/postgres.env --evidence <dir> --private <dir> -- <postgres server arguments...>
  skew-postgres remove --name <name> --evidence <dir> --private <dir>`

var digestReference = regexp.MustCompile(`\A[^\s@]+@sha256:[0-9a-f]{64}\z`)

// Run runs the command line args, start or remove, on the Docker that DOCKER_HOST names, writes the
// start's answer to stdout and every message to stderr, and returns the exit status: 0 on success, 2
// for a refusal before it creates or removes a container, 1 for a failure after it may have. extra
// customizes the start's container request after the harness's own options, so a test can start the
// container with a wrong limit.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer, extra ...testcontainers.ContainerCustomizer) int {
	out := &messages{to: stderr}
	logger := stdlog.New(out, "skew-postgres: testcontainers: ", 0)
	tclog.SetDefault(logger)
	return run(ctx, args, stdout, out, world{
		getenv:   os.Getenv,
		docker:   &realDocker{extra: extra, logger: logger},
		database: pgxDatabase{},
		limits:   defaultLimits,
	})
}

type world struct {
	getenv   func(string) string
	docker   docker
	database database
	limits   limits
}

type limits struct {
	start, inspect, ready, attempt, pause, read, logs, removal time.Duration
	final, finalHard, address, peak, events, margin, least     time.Duration
}

var defaultLimits = limits{
	start:     120 * time.Second,
	inspect:   10 * time.Second,
	ready:     300 * time.Second,
	attempt:   5 * time.Second,
	pause:     time.Second,
	read:      5 * time.Second,
	logs:      10 * time.Second,
	removal:   60 * time.Second,
	final:     4500 * time.Millisecond,
	finalHard: 5 * time.Second,
	address:   1500 * time.Millisecond,
	peak:      1500 * time.Millisecond,
	events:    time.Second,
	margin:    200 * time.Millisecond,
	least:     100 * time.Millisecond,
}

type startOptions struct {
	image, pin, name, prefix, envFile, evidence, private string
	server                                               []string
}

type removeOptions struct {
	name, evidence, private string
}

func run(ctx context.Context, args []string, stdout io.Writer, out *messages, w world) int {
	if len(args) == 0 {
		out.say("name a command, start or remove\n%s", usage)
		return 2
	}
	switch args[0] {
	case "start":
		o, err := parseStart(args[1:])
		if err != "" {
			out.say("start: %s\n%s", err, usage)
			return 2
		}
		return w.start(ctx, o, stdout, out)
	case "remove":
		o, err := parseRemove(args[1:])
		if err != "" {
			out.say("remove: %s\n%s", err, usage)
			return 2
		}
		return w.remove(ctx, o, out)
	}
	out.say("the command is start or remove\n%s", usage)
	return 2
}

func parseStart(args []string) (startOptions, string) {
	dash := slices.Index(args, "--")
	if dash < 0 {
		return startOptions{}, "give the server's arguments after --"
	}
	given, err := parseFlags(args[:dash], "image", "pin", "name", "prefix", "env-file", "evidence", "private")
	if err != "" {
		return startOptions{}, err
	}
	o := startOptions{
		image: given["image"], pin: given["pin"], name: given["name"], prefix: given["prefix"],
		envFile: given["env-file"], evidence: given["evidence"], private: given["private"],
		server: args[dash+1:],
	}
	if len(o.server) == 0 {
		return startOptions{}, "give the server's arguments after --"
	}
	if !digestReference.MatchString(o.pin) {
		return startOptions{}, "--pin is no digest reference <repository>@sha256:<64 hexadecimal digits>"
	}
	return o, ""
}

func parseRemove(args []string) (removeOptions, string) {
	given, err := parseFlags(args, "name", "evidence", "private")
	if err != "" {
		return removeOptions{}, err
	}
	return removeOptions{name: given["name"], evidence: given["evidence"], private: given["private"]}, ""
}

func parseFlags(args []string, names ...string) (map[string]string, string) {
	given := map[string]string{}
	for i := 0; i < len(args); i++ {
		name, value, inline := strings.Cut(strings.TrimPrefix(args[i], "--"), "=")
		if !strings.HasPrefix(args[i], "--") || !slices.Contains(names, name) {
			return nil, fmt.Sprintf("argument %d is none of the flags --%s", i+1, strings.Join(names, ", --"))
		}
		if !inline {
			i++
			if i == len(args) {
				return nil, "--" + name + " takes a value"
			}
			value = args[i]
		}
		if _, seen := given[name]; seen {
			return nil, "--" + name + " is given twice"
		}
		given[name] = value
	}
	for _, name := range names {
		if given[name] == "" {
			return nil, "give --" + name
		}
	}
	return given, ""
}

type messages struct {
	mu     sync.Mutex
	to     io.Writer
	secret string
}

func (m *messages) say(format string, args ...any) {
	_, _ = m.Write([]byte("skew-postgres: " + fmt.Sprintf(format, args...) + "\n"))
}

func (m *messages) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	text := string(p)
	if m.secret != "" {
		text = strings.ReplaceAll(text, m.secret, "[redacted]")
	}
	if _, err := io.WriteString(m.to, text); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (m *messages) keep(secret string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.secret = secret
}

func (m *messages) password() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.secret
}
