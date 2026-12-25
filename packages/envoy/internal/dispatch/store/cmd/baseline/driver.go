package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/pgdsn"
)

const migrationsPath = "packages/envoy/internal/dispatch/store/migrations"

const mainRef = "refs/remotes/origin/main"

const driverPath = "packages/envoy/internal/dispatch/store/cmd/baselinedriver"

const driverMain = `// Command baselinedriver migrates, with this commit's runner, the database whose URL is the first
// line of its standard input.
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		fmt.Fprintln(os.Stderr, "baselinedriver: read the database's URL from standard input:", err)
		os.Exit(2)
	}
	ctx := context.Background()
	database, err := store.Open(ctx, strings.TrimSuffix(line, "\n"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "baselinedriver:", err)
		os.Exit(1)
	}
	if err := database.Migrate(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "baselinedriver:", err)
		os.Exit(1)
	}
}
`

const sourceDriverMain = `package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--applied-texts" {
		set, err := store.EmbeddedMigrations()
		if err != nil {
			fmt.Fprintln(os.Stderr, "baselinedriver:", err)
			os.Exit(1)
		}
		applied := make(map[int]string, len(set))
		for _, m := range set {
			applied[m.Version] = m.AppliedChecksum()
		}
		if err := json.NewEncoder(os.Stdout).Encode(applied); err != nil {
			fmt.Fprintln(os.Stderr, "baselinedriver:", err)
			os.Exit(1)
		}
		return
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		fmt.Fprintln(os.Stderr, "baselinedriver: read the database's URL from standard input:", err)
		os.Exit(2)
	}
	ctx := context.Background()
	database, err := store.Open(ctx, strings.TrimSuffix(line, "\n"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "baselinedriver:", err)
		os.Exit(1)
	}
	if err := database.Migrate(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "baselinedriver:", err)
		os.Exit(1)
	}
}
`

var driverBuildMu sync.Mutex

func buildDriverMain(ctx context.Context, repo, commit, dir, main, toolchain string) (string, error) {
	driverBuildMu.Lock()
	defer driverBuildMu.Unlock()
	src := filepath.Join(dir, "src")
	if err := extractArchive(ctx, repo, commit, []string{"packages/envoy"}, src); err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(src) }()
	driverDir := filepath.Join(src, filepath.FromSlash(driverPath))
	if err := os.MkdirAll(driverDir, 0o755); err != nil {
		return "", fmt.Errorf("make the driver's directory in the archive of %s: %w", commit, err)
	}
	if err := os.WriteFile(filepath.Join(driverDir, "main.go"), []byte(main), 0o644); err != nil {
		return "", fmt.Errorf("write the driver into the archive of %s: %w", commit, err)
	}
	binary := filepath.Join(dir, "baselinedriver")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./"+strings.TrimPrefix(driverPath, "packages/envoy/"))
	build.Dir = filepath.Join(src, "packages", "envoy")
	if toolchain == "" {
		toolchain = "auto"
	}
	build.Env = append(build.Environ(), "GOTOOLCHAIN="+toolchain, "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build of the driver of %s: %w\n%s", commit, err, out)
	}
	return binary, nil
}

func runDriver(ctx context.Context, driver, databaseURL string) error {
	bare, password, given, err := pgdsn.WithoutPassword(databaseURL)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, driver)
	if given {
		env := cmd.Environ()
		for _, entry := range env {
			if service, ok := strings.CutPrefix(entry, "PGSERVICE="); ok && service != "" {
				return errors.New("the driver refused a URL password with PGSERVICE set (the URL is not printed)")
			}
		}
		cmd.Env = append(env, "PGPASSWORD="+password)
	}
	cmd.Stdin = strings.NewReader(bare + "\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("the driver did not migrate the database: %w\n%s", err, out)
	}
	return nil
}

func driverAppliedTexts(ctx context.Context, driver string) (map[int]string, error) {
	command := exec.CommandContext(ctx, driver, "--applied-texts")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("read the source runner's applied texts: %w\n%s", err, stderr.String())
	}
	var applied map[int]string
	if err := json.Unmarshal(output, &applied); err != nil {
		return nil, fmt.Errorf("read the source runner's applied-text JSON: %w", err)
	}
	return applied, nil
}

func archivedSet(ctx context.Context, repo, commit, dir string) (fs.FS, error) {
	if err := extractArchive(ctx, repo, commit+":"+path.Dir(migrationsPath), []string{path.Base(migrationsPath)}, dir); err != nil {
		return nil, err
	}
	return os.DirFS(dir), nil
}

func extractArchive(ctx context.Context, repo, treeish string, paths []string, dir string) error {
	var stderr bytes.Buffer
	archive := exec.CommandContext(ctx, "git", append([]string{"-C", repo, "archive", "--format=tar", treeish, "--"}, paths...)...)
	archive.Stderr = &stderr
	out, err := archive.StdoutPipe()
	if err != nil {
		return err
	}
	if err := archive.Start(); err != nil {
		return fmt.Errorf("git archive of %s: %w", treeish, err)
	}
	extracted := extractTar(out, dir)
	_, _ = io.Copy(io.Discard, out)
	if err := archive.Wait(); err != nil {
		return fmt.Errorf("git archive of %s in %s: %w\n%s", treeish, repo, err, stderr.String())
	}
	if extracted != nil {
		return fmt.Errorf("extract git archive of %s: %w", treeish, extracted)
	}
	return nil
}

func extractTar(r io.Reader, dir string) error {
	entries := tar.NewReader(r)
	for {
		header, err := entries.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(header.Name)
		if !fs.ValidPath(name) {
			return fmt.Errorf("the archive holds %q, a path outside its root", header.Name)
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := writeEntry(target, entries); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(header.Linkname, target); err != nil {
				return err
			}
		case tar.TypeXGlobalHeader:
		default:
			return fmt.Errorf("the archive holds %s, which is no file, directory or link", header.Name)
		}
	}
}

func writeEntry(target string, r io.Reader) error {
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(file, r); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func resolveCommit(ctx context.Context, repo, flag, commit string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "--quiet", commit+"^{commit}").Output()
	if err != nil {
		return "", fmt.Errorf("%s %s is no commit of the checkout %s; fetch main (git fetch origin main) and run again", flag, commit, repo)
	}
	return strings.TrimSpace(string(out)), nil
}

func onMain(ctx context.Context, repo, commit string) error {
	ancestor, err := isAncestor(ctx, repo, commit, mainRef)
	if err != nil {
		return fmt.Errorf("read whether main holds %s: %w; fetch main (git fetch origin main) and run again", commit, err)
	}
	if !ancestor {
		return fmt.Errorf("%s is not a commit of main: %s does not hold it; fetch main (git fetch origin main) and run again, or name a commit of main", commit, mainRef)
	}
	return nil
}

func isAncestor(ctx context.Context, repo, commit, descendant string) (bool, error) {
	var stderr bytes.Buffer
	check := exec.CommandContext(ctx, "git", "-C", repo, "merge-base", "--is-ancestor", commit, descendant)
	check.Stderr = &stderr
	err := check.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1:
		return false, nil
	default:
		return false, fmt.Errorf("git merge-base --is-ancestor %s %s: %w: %s", commit, descendant, err, strings.TrimSpace(stderr.String()))
	}
}
