package dispatchstack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The two proxies of packages/dispatch/e2e a stack runs, which stay TypeScript (their relay is
// e2e/http-relay.ts) and run under bun from packages/dispatch:
//
//   - the round-robin proxy (e2e/round-robin-proxy.ts), two-process mode's origin, in front of
//     Dispatch A on DISPATCH_E2E_PORT_A and B on DISPATCH_E2E_PORT_B, both held before it starts so
//     it can name them; it serves on DISPATCH_E2E_PORT, which every helper addresses;
//   - the plain-HTTP proxy (e2e/plain-http-proxy.ts), the chromium-plain-http project's origin,
//     forwarded to the server under test, after Dispatch, on PLAIN_HTTP_PORT.
//
// Each binds its own port, the one its variable names or, with it unset, one the kernel chooses,
// and prints it once it serves, which is its readiness: the line follows Bun.serve's bind.

// proxyBound is how long a proxy may take to print its listening line, from its start: bun starts
// in well under a second on a quiet machine, and the bound is a fake's.
const proxyBound = fakeBound

// The lines the proxies print once they serve, each with the port the proxy binds:
// `round-robin proxy on http://127.0.0.1:<port> for Dispatch A at … and Dispatch B at …` and
// `plain-HTTP proxy on http://dispatch-e2e.test:<port> for <target>`.
var (
	roundRobinListening = regexp.MustCompile(`^round-robin proxy on http://127\.0\.0\.1:(\d+) for `)
	plainHTTPListening  = regexp.MustCompile(`^plain-HTTP proxy on http://dispatch-e2e\.test:(\d+) for `)
)

// parseRoundRobinListening is the port line reports the round-robin proxy serving on, and whether
// it is the proxy's listening line at all.
func parseRoundRobinListening(line string) (int, bool) {
	return portOf(roundRobinListening.FindStringSubmatch(line))
}

// parsePlainHTTPListening is the port line reports the plain-HTTP proxy serving on, and whether it
// is the proxy's listening line at all.
func parsePlainHTTPListening(line string) (int, bool) {
	return portOf(plainHTTPListening.FindStringSubmatch(line))
}

// The proxies' scripts, from packages/dispatch.
const (
	roundRobinScript = "e2e/round-robin-proxy.ts"
	plainHTTPScript  = "e2e/plain-http-proxy.ts"
)

// startRoundRobinProxy starts st's round-robin proxy in front of the ports its variables name
// already (DISPATCH_E2E_PORT_A and _B) and returns the port it serves on.
func (l *launcher) startRoundRobinProxy(ctx context.Context, st *stack) (int, error) {
	return l.startProxy(ctx, st, serviceRoundRobinProxy, roundRobinScript, dispatchPortVariable, parseRoundRobinListening)
}

// startPlainHTTPProxy starts st's plain-HTTP proxy in front of the server its DISPATCH_E2E_PORT
// names, or the deployed server PLAYWRIGHT_BASE_URL names, and puts its port in the stack's
// variables.
func (l *launcher) startPlainHTTPProxy(ctx context.Context, st *stack) error {
	port, err := l.startProxy(ctx, st, servicePlainHTTPProxy, plainHTTPScript, plainHTTPPortVariable, parsePlainHTTPListening)
	if err != nil {
		return err
	}
	st.env[plainHTTPPortVariable] = strconv.Itoa(port)
	return nil
}

// startProxy starts the proxy service, `bun script` in packages/dispatch, and returns the port it
// reports once it has. Its environment is the launcher's with the stack's variables over it, as
// every row of the TypeScript harness ran in the variables the rows before it reported, and with
// no port variable but the stack's own and the proxy's own port variable, ownPort, as the run gave
// it: unset, the proxy binds a port the kernel chooses (e2e/harness-ports.ts's harnessPort).
func (l *launcher) startProxy(ctx context.Context, st *stack, service, script, ownPort string, parse func(string) (int, bool)) (int, error) {
	bun, err := l.program("bun")
	if err != nil {
		return 0, fmt.Errorf("%s: %w", st.what(service), err)
	}
	env := make([]string, 0, len(l.host.environ)+len(st.env)+1)
	for _, entry := range l.host.environ {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.Contains(portVariables, name) && st.env[name] == "" {
			env = append(env, entry)
		}
	}
	for name, value := range st.env {
		env = append(env, name+"="+value)
	}
	if port, given := l.plan.settings.Ports[ownPort]; given {
		env = append(env, ownPort+"="+strconv.Itoa(port))
	}
	proxy, err := l.startChild(st, childSpec{
		service:   service,
		path:      bun,
		args:      []string{script},
		env:       env,
		dir:       l.dispatchDir,
		listening: parse,
	})
	if err != nil {
		return 0, err
	}
	if err := awaitReady(ctx, proxy.readiness("", proxyBound)); err != nil {
		return 0, err
	}
	return proxy.port(), nil
}

// program is the executable file name names on the launcher's PATH, as an absolute path, so a
// process it starts in another directory runs that one.
func (l *launcher) program(name string) (string, error) {
	path := ""
	for _, entry := range l.host.environ {
		if value, found := strings.CutPrefix(entry, "PATH="); found {
			path = value
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			dir = "."
		}
		candidate := filepath.Join(dir, name)
		if !filepath.IsAbs(candidate) {
			candidate = filepath.Join(l.host.workDir, candidate)
		}
		if executableFile(candidate) == nil {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no %s on the launcher's PATH (%s): the proxies of packages/dispatch/e2e run under bun", name, path)
}

// executableFile refuses path unless it names a regular file someone may execute.
func executableFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not an executable file", path)
	}
	return nil
}
