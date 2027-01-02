// Package testdispatchstep runs the migrate step of an envoy-dispatch before a test or a harness
// starts it, as a deployment does.
package testdispatchstep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
)

const migrateStepSetting = "DISPATCH_MIGRATE_STEP"

// Run runs `binary migrate` before server, the command that is to start binary, an
// envoy-dispatch. The step gets server's directory and its environment without DISPATCH_LISTEN_FD,
// whose socket it is not handed, and without GOGC and GODEBUG, with which a test measures the
// server's heap and which can double the step's time. A build that migrates at its own start needs
// no step and gets none: its `settings` lists no DISPATCH_MIGRATE_STEP, or lists it with the
// default `off`, and server's environment does not set it to `on`.
func Run(ctx context.Context, binary string, server *exec.Cmd) error {
	env := server.Env
	if env == nil {
		env = os.Environ()
	}
	settings, err := Settings(ctx, binary, env)
	if err != nil {
		return err
	}
	value, listed := settings[migrateStepSetting]
	if !listed || value == "`off`" && !slices.Contains(env, migrateStepSetting+"=on") {
		return nil
	}
	step := exec.CommandContext(ctx, binary, "migrate")
	step.Dir = server.Dir
	step.Env = without(env, "DISPATCH_LISTEN_FD", "GOGC", "GODEBUG")
	if output, err := step.CombinedOutput(); err != nil {
		return fmt.Errorf("%s migrate: %w\n%s", binary, err, output)
	}
	return nil
}

func without(env []string, names ...string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(names, name)
	})
}

var listings sync.Map

// Settings answers the default of each setting that the `settings` command of binary, an
// envoy-dispatch, lists, by the setting's name, and nil for a build that has no such command. The
// command gets env, this process's environment where env is nil, since a test binary serves as an
// envoy-dispatch only under a variable of its own, but not its DATABASE_URL, without which a build
// that reads no arguments ends instead of serving. Settings reads each binary once. A binary that
// does not start, that a signal or ctx ends, or whose output is no listing, is an error and is read
// again at the next call, since none of them says which settings the build has.
func Settings(ctx context.Context, binary string, env []string) (map[string]string, error) {
	if read, ok := listings.Load(binary); ok {
		return read.(map[string]string), nil
	}
	if env == nil {
		env = os.Environ()
	}
	command := exec.CommandContext(ctx, binary, "settings")
	command.Env = without(env, "DATABASE_URL")
	output, err := command.Output()
	var exited *exec.ExitError
	if cut := ctx.Err(); cut != nil {
		return nil, fmt.Errorf("%s settings: %w", binary, cut)
	} else if err != nil && (!errors.As(err, &exited) || !exited.Exited()) {
		return nil, fmt.Errorf("%s settings: %w", binary, err)
	}
	var defaults map[string]string
	if err == nil {
		if defaults, err = listedDefaults(output); err != nil {
			return nil, fmt.Errorf("%s settings: read the listing: %w", binary, err)
		}
	}
	read, _ := listings.LoadOrStore(binary, defaults)
	return read.(map[string]string), nil
}

func listedDefaults(output []byte) (map[string]string, error) {
	var listing struct {
		Settings []struct{ Name, Default string }
	}
	if err := json.Unmarshal(output, &listing); err != nil {
		return nil, err
	}
	defaults := make(map[string]string, len(listing.Settings))
	for _, setting := range listing.Settings {
		defaults[setting.Name] = setting.Default
	}
	return defaults, nil
}
