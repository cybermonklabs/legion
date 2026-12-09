// Command ci-composite runs one local composite action for the live tool fallback
// proofs. It executes the action's real Bash bodies, propagates the runner files,
// and refuses expressions, shells and uses steps outside its supported subset.
// Exit 0 means success, 1 means failure, and 2 means unsupported input.
//
// github.token is the content of the file CI_COMPOSITE_GITHUB_TOKEN_FILE names,
// read when an expression reads it: the Bazel test that runs this command holds
// the path in its key and the token in no argument, environment value or input.
// Off CI no file is the empty token. Under GITHUB_ACTIONS a missing or empty
// token fails, and an unreadable file fails everywhere.
//
// Usage: ci-composite <action directory> [<input>=<value>...]
package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"
)

type refusal struct{ message string }

func (e *refusal) Error() string              { return e.message }
func refuse(format string, args ...any) error { return &refusal{fmt.Sprintf(format, args...)} }

// Keep mapping order for defaults, environment expansion and the caller's output
// files, just as action.yml declares them.
type namedValue struct {
	name  string
	value any
}
type values []namedValue

func (v *values) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: expected a mapping", node.Line)
	}
	for i := 0; i < len(node.Content); i += 2 {
		var value any
		if err := node.Content[i+1].Decode(&value); err != nil {
			return err
		}
		*v = append(*v, namedValue{node.Content[i].Value, value})
	}
	return nil
}

func specValue(value any, key string) any {
	if object, ok := value.(map[string]any); ok {
		if held, exists := object[key]; exists {
			return held
		}
	}
	return ""
}

// PyYAML read these unquoted YAML 1.1 booleans in the source runner.
// yaml.v3 otherwise keeps them as strings when decoding an interface value.
func legacyBooleans(node *yaml.Node) {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" && node.Style == 0 {
		switch node.Value {
		case "yes", "Yes", "YES", "on", "On", "ON":
			node.Tag, node.Value = "!!bool", "true"
		case "no", "No", "NO", "off", "Off", "OFF":
			node.Tag, node.Value = "!!bool", "false"
		}
	}
	for _, child := range node.Content {
		legacyBooleans(child)
	}
}

type action struct {
	Inputs  values `yaml:"inputs"`
	Outputs values `yaml:"outputs"`
	Runs    struct {
		Using string       `yaml:"using"`
		Steps []actionStep `yaml:"steps"`
	} `yaml:"runs"`
}

type actionStep struct {
	ID              string  `yaml:"id"`
	Name            string  `yaml:"name"`
	If              any     `yaml:"if"`
	Shell           string  `yaml:"shell"`
	Run             *string `yaml:"run"`
	Uses            *string `yaml:"uses"`
	Env             values  `yaml:"env"`
	With            values  `yaml:"with"`
	ContinueOnError any     `yaml:"continue-on-error"`
}

func main() { os.Exit(run(os.Args[1:], os.Environ(), os.Stdout, os.Stderr)) }

func run(args, environ []string, stdout, stderr io.Writer) int {
	status, err := runAction(args, environ, stdout, stderr)
	if err == nil {
		return status
	}
	fmt.Fprintf(stderr, "::error::composite-action: %s\n", err)
	var unsupported *refusal
	if errors.As(err, &unsupported) {
		return 2
	}
	return 1
}

func runAction(args, environ []string, stdout, stderr io.Writer) (int, error) {
	if len(args) == 0 {
		return 0, refuse("usage: ci-composite <action directory> [<input>=<value>...]")
	}
	directory, err := filepath.Abs(args[0])
	if err != nil {
		return 0, err
	}
	directory, err = filepath.EvalSymlinks(directory)
	if err != nil {
		return 0, err
	}
	body, err := os.ReadFile(filepath.Join(directory, "action.yml"))
	if err != nil {
		return 0, err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(body, &document); err != nil {
		return 0, err
	}
	legacyBooleans(&document)
	var a action
	if err := document.Decode(&a); err != nil {
		return 0, err
	}
	if a.Runs.Using != "composite" {
		return 0, refuse("%s/action.yml is no composite action", directory)
	}
	inputs := make(map[string]string, len(a.Inputs))
	names := make([]string, 0, len(a.Inputs))
	for _, input := range a.Inputs {
		inputs[input.name] = textOf(specValue(input.value, "default"))
		names = append(names, input.name)
	}
	for _, given := range args[1:] {
		name, value, equals := strings.Cut(given, "=")
		if _, declared := inputs[name]; !equals || !declared {
			list := strings.Join(names, ", ")
			if list == "" {
				list = "none"
			}
			return 0, refuse("%q gives no input %s declares (%s)", given, filepath.Base(directory), list)
		}
		inputs[name] = value
	}
	env := make(map[string]string, len(environ))
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	caller := map[string]string{"GITHUB_ENV": env["GITHUB_ENV"], "GITHUB_PATH": env["GITHUB_PATH"], "GITHUB_OUTPUT": env["GITHUB_OUTPUT"]}
	context := &actionContext{inputs: inputs, steps: map[string]any{}, env: env}
	scratch, err := os.MkdirTemp(env["RUNNER_TEMP"], "composite-action.")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(scratch)
	return runSteps(directory, &a, context, caller, scratch, stdout, stderr)
}

func runSteps(directory string, a *action, context *actionContext, caller map[string]string, scratch string, stdout, stderr io.Writer) (int, error) {
	name := filepath.Base(directory)
	fmt.Fprintf(stdout, "composite-action: %s\n", name)
	for index, step := range a.Runs.Steps {
		number := index + 1
		label := step.Name
		if label == "" {
			label = step.ID
		}
		if label == "" && step.Uses != nil {
			label = *step.Uses
		}
		if label == "" {
			label = fmt.Sprintf("step %d", number)
		}
		record := map[string]any{"outputs": map[string]string{}, "outcome": "skipped", "conclusion": "skipped"}
		if step.ID != "" {
			context.steps[step.ID] = record
		}
		held, err := runs(step.If, context)
		if err != nil {
			return 0, err
		}
		if !held {
			fmt.Fprintf(stdout, "composite-action: %s: skipped: %s\n", name, label)
			continue
		}
		fmt.Fprintf(stdout, "composite-action: %s: %s\n", name, label)
		files := make(map[string]string, 3)
		for _, key := range runnerFiles {
			files[key] = filepath.Join(scratch, fmt.Sprintf("%s-%d", strings.ToLower(key), number))
			if err := os.WriteFile(files[key], nil, 0600); err != nil {
				return 0, err
			}
		}
		stepEnv := maps.Clone(context.env)
		for _, pair := range step.Env {
			value, err := expand(sourceText(pair.value), context)
			if err != nil {
				return 0, err
			}
			stepEnv[pair.name] = value
		}
		maps.Copy(stepEnv, files)
		stepEnv["GITHUB_ACTION_PATH"] = directory
		status := 0
		switch {
		case step.Uses != nil:
			if !strings.HasPrefix(*step.Uses, "oven-sh/setup-bun@") {
				return 0, refuse("%s uses %s, which this program does not run", name, *step.Uses)
			}
			arguments := make(map[string]string, len(step.With))
			for _, pair := range step.With {
				value, err := expand(sourceText(pair.value), context)
				if err != nil {
					return 0, err
				}
				arguments[pair.name] = value
			}
			status, err = setupBunRelease(arguments, stepEnv, files, stdout, stderr)
		case step.Run != nil:
			if step.Shell != "bash" {
				return 0, refuse("%s's step %q runs in %q, and this program runs bash alone", name, label, step.Shell)
			}
			var script string
			script, err = expand(*step.Run, context)
			if err != nil {
				return 0, err
			}
			path := filepath.Join(scratch, fmt.Sprintf("step-%d.sh", number))
			// This file is Bash input, not an executable: Bash opens it only
			// after WriteFile has closed it, and never execs the file itself.
			if err := os.WriteFile(path, []byte(script), 0600); err != nil {
				return 0, err
			}
			status, err = execute("bash", []string{"--noprofile", "--norc", "-eo", "pipefail", path}, stepEnv, stdout, stderr)
		default:
			return 0, refuse("%s's step %q has neither run nor uses", name, label)
		}
		if err != nil {
			return 0, err
		}
		setEnv, err := readPairs(files["GITHUB_ENV"])
		if err != nil {
			return 0, err
		}
		for _, pair := range setEnv {
			context.env[pair.name] = pair.value
		}
		if err := writePairs(caller["GITHUB_ENV"], setEnv); err != nil {
			return 0, err
		}
		pathBody, err := os.ReadFile(files["GITHUB_PATH"])
		if err != nil {
			return 0, err
		}
		var added strings.Builder
		for _, line := range strings.Split(normalizeNewlines(string(pathBody)), "\n") {
			if line != "" {
				context.env["PATH"] = line + ":" + context.env["PATH"]
				added.WriteString(line)
				added.WriteByte('\n')
			}
		}
		if err := appendFile(caller["GITHUB_PATH"], added.String()); err != nil {
			return 0, err
		}
		outputs, err := readPairs(files["GITHUB_OUTPUT"])
		if err != nil {
			return 0, err
		}
		outputMap := make(map[string]string, len(outputs))
		for _, pair := range outputs {
			outputMap[pair.name] = pair.value
		}
		record["outputs"] = outputMap
		record["outcome"], record["conclusion"] = "success", "success"
		if status != 0 {
			record["outcome"], record["conclusion"] = "failure", "failure"
			fmt.Fprintf(stdout, "composite-action: %s: %s exited %d\n", name, label, status)
			if step.ContinueOnError == true {
				record["conclusion"] = "success"
			} else {
				context.failed = true
			}
		}
	}
	outputs := make([]pair, 0, len(a.Outputs))
	for _, output := range a.Outputs {
		value, err := expand(sourceText(specValue(output.value, "value")), context)
		if err != nil {
			return 0, err
		}
		outputs = append(outputs, pair{output.name, value})
	}
	if err := writePairs(caller["GITHUB_OUTPUT"], outputs); err != nil {
		return 0, err
	}
	if context.failed {
		fmt.Fprintf(stdout, "composite-action: %s: failure\n", name)
		return 1, nil
	}
	fmt.Fprintf(stdout, "composite-action: %s: success\n", name)
	return 0, nil
}

// exec.Command resolves against this process's PATH, not Cmd.Env. The step may
// have changed PATH via GITHUB_ENV/PATH, so resolve against its own environment.
func command(name string, args []string, env map[string]string) *exec.Cmd {
	path, found := name, strings.ContainsRune(name, '/')
	if !found {
		search := env["PATH"]
		if _, set := env["PATH"]; !set {
			search = "/bin:/usr/bin"
		}
		for _, dir := range filepath.SplitList(search) {
			candidate := filepath.Join(dir, name)
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0111 != 0 {
				path, found = candidate, true
				break
			}
		}
	}
	// Set Path directly so os/exec does not search the parent's PATH again.
	cmd := &exec.Cmd{Path: path, Args: append([]string{name}, args...)}
	if !found {
		cmd.Err = fmt.Errorf("%s: %w", name, exec.ErrNotFound)
	}
	cmd.Env = make([]string, 0, len(env))
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	return cmd
}

func execute(name string, args []string, env map[string]string, stdout, stderr io.Writer) (int, error) {
	cmd := command(name, args, env)
	cmd.Stdout, cmd.Stderr, cmd.Stdin = stdout, stderr, os.Stdin
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exited *exec.ExitError
	if !errors.As(err, &exited) {
		return 0, err
	}
	if status, ok := exited.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return -int(status.Signal()), nil
	}
	return exited.ExitCode(), nil
}
