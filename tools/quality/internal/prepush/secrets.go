package prepush

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/proc"
)

// BrokerSecrets hands the named secrets to one step's command through the secrets broker's
// client at bin: `bin NAME... -- env -u <each broker variable> -- <command>`. The client reads
// brokerEnv, the variables it needs to reach the broker and name this session, puts each granted
// secret into the command's environment under its name, and execs it; env then removes those
// variables, so the command holds its own environment and the secrets alone. This process, the
// preparations and every other step never hold the value. The broker's agent tier grants it to
// any session the deployment enrolled, so this keeps the value out of what does not ask for it;
// it is no boundary against a process of the same identity that asks the broker itself.
//
// Each name is first asked for once with `bin NAME -- true`, which runs nothing that reads it: a
// name the broker refuses makes the step incomplete with the broker's own words, never a check
// whose exit is the client's.
func BrokerSecrets(bin string, brokerEnv []string) func(names []string) ([]string, []string, error) {
	var mu sync.Mutex
	probed := map[string]error{}
	probe := func(name string) error {
		mu.Lock()
		defer mu.Unlock()
		if err, ok := probed[name]; ok {
			return err
		}
		env := append([]string{"PATH=/usr/local/bin:/usr/bin:/bin"}, brokerEnv...)
		res, err := proc.RunCommand(context.Background(), proc.Command{ID: "agent-secrets " + name, Args: []string{bin, name, "--", "true"}, Env: env, Timeout: 2 * time.Minute})
		switch {
		case err != nil:
		case res.Incomplete != "":
			err = fmt.Errorf("the secrets broker did not answer for %s: %s", name, res.Incomplete)
		case res.ExitCode != 0:
			err = fmt.Errorf("the secrets broker did not hand %s: %s", name, proc.LastLines(res.Stderr, 3))
		}
		probed[name] = err
		return err
	}
	return func(names []string) ([]string, []string, error) {
		if bin == "" {
			return nil, nil, fmt.Errorf("no secrets broker client is on this machine, so %s cannot be handed to the step", strings.Join(names, ", "))
		}
		for _, name := range names {
			if err := probe(name); err != nil {
				return nil, nil, err
			}
		}
		wrap := append([]string{bin}, names...)
		wrap = append(wrap, "--", "env")
		for _, kv := range brokerEnv {
			k, _, _ := strings.Cut(kv, "=")
			wrap = append(wrap, "-u", k)
		}
		return append(wrap, "--"), brokerEnv, nil
	}
}

// brokerClient is the broker client a step runs: path, or, when path is a mise shim (a link to
// the mise program), the executable mise names for it.
func brokerClient(ctx context.Context, path string) (string, error) {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if filepath.Base(target) != "mise" || target == path {
		return path, nil
	}
	out, err := proc.Output(ctx, proc.Command{ID: "mise which " + filepath.Base(path), Args: []string{target, "which", filepath.Base(path)}, Timeout: time.Minute})
	if err != nil {
		return "", fmt.Errorf("%s is a mise shim, and mise names no executable for it: %w", path, err)
	}
	real := strings.TrimSpace(out)
	if !filepath.IsAbs(real) {
		return "", fmt.Errorf("%s is a mise shim, and mise names %q for it, no absolute path", path, real)
	}
	return real, nil
}
