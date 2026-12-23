package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
)

//go:embed scan.ts
var scanJS string

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "uncomment:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("uncomment", flag.ContinueOnError)
	check := fs.Bool("check", false, "list files that would change without writing them")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: uncomment [-check] <file-or-directory> ... (paths from the checkout root)")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("name at least one file or directory")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if root := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); root != "" {
		cwd = root
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return err
	}
	defer root.Close()
	prefix, err := command(cwd, nil, "git", "rev-parse", "--show-prefix")
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(prefix)) != 0 {
		return errors.New("run from the checkout root")
	}
	paths, err := trackedPaths(cwd, fs.Args())
	if err != nil {
		return err
	}

	type change struct {
		data []byte
		mode os.FileMode
	}
	changes := make(map[string]change)
	input := struct {
		Scripts []string `json:"scripts"`
		Shell   []string `json:"shell"`
	}{[]string{}, []string{}}
	modes := make(map[string]os.FileMode)
	shell := make(map[string][]byte)
	var parseErrors []error
	for _, name := range paths {
		file := filepath.Join(cwd, name)
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		resolved, err := filepath.EvalSymlinks(file)
		if err != nil {
			return err
		}
		if resolved != file {
			return fmt.Errorf("tracked path is redirected through a symbolic link: %q", name)
		}
		if scriptPath(name) {
			input.Scripts = append(input.Scripts, name)
			modes[name] = info.Mode()
			continue
		}
		src, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		result, err := rewrite(name, src)
		if err != nil {
			if filepath.Ext(name) != ".go" && !starlarkPath(name) {
				if _, syntaxErr := command(cwd, src, "env", "-u", "BASH_ENV", "bash", "-n"); syntaxErr == nil {
					input.Shell = append(input.Shell, name)
					shell[name] = src
					modes[name] = info.Mode()
					continue
				}
			}
			parseErrors = append(parseErrors, fmt.Errorf("%s: %w", name, err))
			continue
		}
		if !bytes.Equal(src, result) {
			changes[name] = change{result, info.Mode()}
		}
	}
	if err := errors.Join(parseErrors...); err != nil {
		return err
	}
	if len(input.Scripts)+len(input.Shell) > 0 {
		args, err := json.Marshal(input)
		if err != nil {
			return err
		}
		out, err := command(cwd, args, "bun", "--eval", scanJS)
		if err != nil {
			return err
		}
		var result struct {
			Scripts map[string]string   `json:"scripts"`
			Shell   map[string][][2]int `json:"shell"`
		}
		if err := json.Unmarshal(out, &result); err != nil {
			return fmt.Errorf("read the Bun scanner result: %w", err)
		}
		for name := range result.Scripts {
			if _, ok := modes[name]; !ok {
				return fmt.Errorf("Bun scanner returned an unrequested path: %q", name)
			}
		}
		if *check {
			for name, content := range result.Scripts {
				changes[name] = change{[]byte(content), modes[name]}
			}
		} else if len(result.Scripts) > 0 {
			biome := filepath.Join(cwd, "node_modules", ".bin", "biome")
			workers := min(len(result.Scripts), 8, runtime.GOMAXPROCS(0))
			err := formatScripts(context.Background(), cwd, biome, result.Scripts, workers, func(name string, formatted []byte) {
				changes[name] = change{formatted, modes[name]}
			})
			if err != nil {
				return err
			}
		}
		for _, name := range input.Shell {
			src := shell[name]
			list, ok := result.Shell[name]
			if !ok {
				return fmt.Errorf("Bash grammar returned no result for %q", name)
			}
			spans := make([]span, 0, len(list))
			end := 0
			for _, pair := range list {
				if pair[0] < end || pair[1] <= pair[0] || pair[1] > len(src) || src[pair[0]] != '#' {
					return fmt.Errorf("Bash grammar returned an invalid comment range in %q", name)
				}
				spans = append(spans, span{pair[0], pair[1]})
				end = pair[1]
			}
			rewritten := stripShell(name, src, spans)
			if !bytes.Equal(src, rewritten) {
				if _, err := command(cwd, rewritten, "env", "-u", "BASH_ENV", "bash", "-n"); err != nil {
					return fmt.Errorf("%s after comment removal: %w", name, err)
				}
				changes[name] = change{rewritten, modes[name]}
			}
		}
	}
	for _, name := range paths {
		if edit, ok := changes[name]; ok {
			if !*check {
				if err := root.WriteFile(name, edit.data, edit.mode); err != nil {
					return err
				}
			}
			fmt.Fprintln(stdout, name)
		}
	}
	if *check && len(changes) != 0 {
		return fmt.Errorf("%d files contain removable comments", len(changes))
	}
	return nil
}

func trackedPaths(cwd string, scopes []string) ([]string, error) {
	list, err := command(cwd, nil, "git", append([]string{"--literal-pathspecs", "ls-files", "-z", "--deduplicate", "--"}, scopes...)...)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errors.New("no tracked files match the requested paths")
	}
	protected, err := protectedSources(cwd)
	if err != nil {
		return nil, err
	}
	attrs, err := command(cwd, list, "git", "check-attr", "-z", "--stdin", "quality-class")
	if err != nil {
		return nil, err
	}
	fields := bytes.Split(bytes.TrimSuffix(attrs, []byte{0}), []byte{0})
	if len(fields)%3 != 0 {
		return nil, errors.New("Git returned an incomplete quality-class record")
	}
	var paths []string
	for i := 0; i < len(fields); i += 3 {
		name, class := string(fields[i]), string(fields[i+2])
		switch class {
		case "generated", "vendored", "test-data", "history", "research":
			continue
		}
		if protected[name] || protectedPath(name) {
			continue
		}
		ext := filepath.Ext(name)
		if ext == ".go" || scriptPath(name) || starlarkPath(name) || ext == ".sh" || ext == ".bash" || (class == "shell" && ext == "") {
			paths = append(paths, name)
		}
	}
	return paths, nil
}

func scriptPath(path string) bool {
	switch filepath.Ext(path) {
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		return true
	default:
		return false
	}
}

func formatScripts(parent context.Context, cwd, biome string, sources map[string]string, workers int, save func(string, []byte)) error {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	slots := make(chan struct{}, workers)
	var group sync.WaitGroup
	var lock sync.Mutex
queue:
	for name, content := range sources {
		select {
		case <-ctx.Done():
			break queue
		case slots <- struct{}{}:
		}
		if ctx.Err() != nil {
			<-slots
			break
		}
		group.Go(func() {
			defer func() { <-slots }()
			cmd := exec.CommandContext(ctx, biome, "format", "--write", "--stdin-file-path", name)
			cmd.Env = append(os.Environ(), "RAYON_NUM_THREADS=1")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			cmd.Cancel = func() error {
				err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				if errors.Is(err, syscall.ESRCH) {
					return os.ErrProcessDone
				}
				return err
			}
			formatted, err := runCommand(cmd, cwd, []byte(content))
			if err != nil {
				cancel(fmt.Errorf("%s: format the result: %w", name, err))
				return
			}
			if len(formatted) == 0 && len(content) != 0 {
				cancel(fmt.Errorf("%s: Biome returned empty output", name))
				return
			}
			lock.Lock()
			defer lock.Unlock()
			save(name, formatted)
		})
	}
	group.Wait()
	return context.Cause(ctx)
}

func command(dir string, input []byte, name string, args ...string) ([]byte, error) {
	return runCommand(exec.Command(name, args...), dir, input)
}

func runCommand(cmd *exec.Cmd, dir string, input []byte) ([]byte, error) {
	cmd.Dir = dir
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", filepath.Base(cmd.Path), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
