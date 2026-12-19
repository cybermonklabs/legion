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
)

// migrationsPath is where a commit of this repository holds Dispatch's migrations.
const migrationsPath = "packages/envoy/internal/dispatch/store/migrations"

// mainRef is the ref a commit must be an ancestor of to be one of main: every CI leg fetches
// main's history into it (.github/scripts/fetch-main-history.sh), as a clone's fetch does.
const mainRef = "refs/remotes/origin/main"

// driverPath is where buildDriver adds the driver to a commit's archive: inside the module, so it
// may import the commit's internal packages.
const driverPath = "packages/envoy/internal/dispatch/store/cmd/baselinedriver"

// driverMain is the driver's one file: it migrates, with the runner of the commit it is built
// from, the database whose URL is the first line of its standard input, which keeps the URL out of
// the process's arguments. It calls only store.Open and Migrate, which every release has.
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

// A test can cut several sets at once, but its child Go builds share the pod's memory.
var driverBuildMu sync.Mutex

// buildDriver builds the driver of commit, a commit of the checkout repo, in dir, and answers the
// binary's path. It builds from git archive of the commit's packages/envoy, as
// packages/envoy/scripts/build-dispatch-build.sh builds an earlier commit, so it makes no worktree
// and changes no ref, with GOTOOLCHAIN=auto, so a commit that needs another Go toolchain gets it,
// and with no workspace, since the module needs nothing outside packages/envoy. The archive is
// removed once the binary is built.
func buildDriver(ctx context.Context, repo, commit, dir string) (string, error) {
	return buildDriverMain(ctx, repo, commit, dir, driverMain)
}

func buildSourceDriver(ctx context.Context, repo, commit, dir string) (string, error) {
	return buildDriverMain(ctx, repo, commit, dir, sourceDriverMain)
}

func buildDriverMain(ctx context.Context, repo, commit, dir, main string) (string, error) {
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
	build.Env = append(build.Environ(), "GOTOOLCHAIN=auto", "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build of the driver of %s: %w\n%s", commit, err, out)
	}
	return binary, nil
}

// runDriver migrates the database databaseURL names with the driver at driver, handing it the URL
// on its standard input. The driver's own output names no URL: store.Open names the server alone
// (pgdsn.ConnectError).
func runDriver(ctx context.Context, driver, databaseURL string) error {
	cmd := exec.CommandContext(ctx, driver)
	cmd.Stdin = strings.NewReader(databaseURL + "\n")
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

// archivedSet extracts the migrations of commit, a commit of the checkout repo, into dir and
// answers them as the store's embedded set lays its files out, under migrations/.
func archivedSet(ctx context.Context, repo, commit, dir string) (fs.FS, error) {
	if err := extractArchive(ctx, repo, commit+":"+path.Dir(migrationsPath), []string{path.Base(migrationsPath)}, dir); err != nil {
		return nil, err
	}
	return os.DirFS(dir), nil
}

// extractArchive extracts git archive of paths of treeish, from the checkout repo, into dir. No
// file it writes runs: the archive's modes are not kept. A link stays a link, and an entry that is
// no file, directory or link, or that names a path outside dir, is refused.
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
	// The rest of the stream is read so that git does not block on a full pipe after a refusal.
	_, _ = io.Copy(io.Discard, out)
	if err := archive.Wait(); err != nil {
		return fmt.Errorf("git archive of %s in %s: %w\n%s", treeish, repo, err, stderr.String())
	}
	if extracted != nil {
		return fmt.Errorf("extract git archive of %s: %w", treeish, extracted)
	}
	return nil
}

// extractTar writes each entry of the tar stream r under dir.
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

// writeEntry writes the rest of r to a new file at target.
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

// resolveCommit is the full hash of commit in the checkout repo; flag names the flag that gave it.
func resolveCommit(ctx context.Context, repo, flag, commit string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", "-C", repo, "rev-parse", "--verify", "--quiet", commit+"^{commit}").Output()
	if err != nil {
		return "", fmt.Errorf("%s %s is no commit of the checkout %s; fetch main (git fetch origin main) and run again", flag, commit, repo)
	}
	return strings.TrimSpace(string(out)), nil
}

// onMain refuses commit unless the checkout repo's main holds it (mainRef): each commit a
// baseline pins is one of main, so every later head's proof reads it.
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

// isAncestor says whether commit is an ancestor of descendant, or descendant itself, in the
// checkout repo.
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
