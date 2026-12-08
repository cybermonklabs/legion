// Command browser-package-resolve records the browser Dockerfile's apt transaction inside its
// independent, digest-pinned Playwright base. Only CI runs resolve; the base subcommand is offline.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/tools/bazelci/pins"
)

const (
	browserDockerfile = ".github/docker/browser.Dockerfile"
	playwrightImage   = "ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f"
)

var directPackages = []string{
	"postgresql-18", "postgresql-client-18", "postgresql-18-pgvector", "python3", "python3-yaml",
	"util-linux", "jq", "fontconfig", "fonts-dejavu-core", "unzip", "build-essential", "gstreamer1.0-tools",
}

var (
	packageName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+$`)
	sha256Text  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type fileIdentity struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type keyInput struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	URLs    []string `json:"urls"`
	SHA256  string   `json:"sha256"`
	File    string   `json:"file"`
}

type inputs struct {
	Base              string         `json:"base"`
	Platform          string         `json:"platform"`
	Architecture      string         `json:"architecture"`
	Request           []string       `json:"request"`
	InstallRecommends bool           `json:"install_recommends"`
	Key               keyInput       `json:"key"`
	Sources           []fileIdentity `json:"sources"`
}

// readInputs refuses a changed request or base: this diagnostic must resolve the original
// transaction, not silently follow a later production cutover or its self-built image pin.
func readInputs(root string) (inputs, error) {
	in := inputs{Platform: "linux/amd64", Architecture: "amd64"}
	data, err := os.ReadFile(filepath.Join(root, browserDockerfile))
	if err != nil {
		return in, err
	}
	text := string(data)
	args := map[string]string{}
	for _, arg := range pins.DockerfileArgs(text) {
		args[arg.Name] = arg.Default
	}
	var request []string
	install := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "FROM ") {
			fields := strings.Fields(line)
			if len(fields) == 2 {
				in.Base = fields[1]
			}
		}
		if line == "apt-get install -y --no-install-recommends \\" {
			if install || len(request) != 0 {
				return in, fmt.Errorf("more than one apt install request")
			}
			install = true
			continue
		}
		if !install || strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		last := strings.HasSuffix(line, "; \\")
		line = strings.TrimSuffix(strings.TrimSuffix(line, " \\"), ";")
		line = strings.Trim(line, `"`)
		line = strings.ReplaceAll(line, "${PG_MAJOR}", args["PG_MAJOR"])
		if !packageName.MatchString(line) {
			return in, fmt.Errorf("unreadable direct package %q", line)
		}
		request = append(request, line)
		if last {
			install = false
		}
	}
	if in.Base != playwrightImage {
		return in, fmt.Errorf("base %q is not the independent pinned Playwright image %s", in.Base, playwrightImage)
	}
	if install || !slices.Equal(request, directPackages) {
		return in, fmt.Errorf("Dockerfile request is not the original twelve packages: %v", request)
	}
	in.Request = request
	data, err = os.ReadFile(filepath.Join(root, pins.CIToolsPath))
	if err != nil {
		return in, err
	}
	for _, row := range pins.ParseRows(string(data)) {
		if row.Name != "pgdg-key" {
			continue
		}
		if in.Key.Name != "" {
			return in, fmt.Errorf("duplicate pgdg-key row")
		}
		in.Key = keyInput{Name: row.Name, Version: row.Fields["version"], URLs: []string{row.Fields["url"]}, SHA256: row.Fields["digest"], File: "metadata/keys/pgdg.asc"}
	}
	if in.Key.Name == "" || !sha256Text.MatchString(in.Key.SHA256) || in.Key.SHA256 != args["PGDG_KEY_SHA256"] || in.Key.URLs[0] != "https://www.postgresql.org/media/keys/ACCC4CF8.asc" {
		return in, fmt.Errorf("pgdg-key row and Dockerfile must declare the same pinned PostgreSQL key")
	}
	for _, path := range []string{browserDockerfile, pins.CIToolsPath, ".github/ci-images.yaml"} {
		id, err := identify(root, path)
		if err != nil {
			return in, err
		}
		in.Sources = append(in.Sources, id)
	}
	return in, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "base" && args[0] != "resolve") {
		fmt.Fprintln(stderr, "usage: browser-package-resolve base|resolve -root <checkout> [-out <output> -base <pinned image> -revision <sha> -run-url <url>]")
		return 2
	}
	flags := flag.NewFlagSet("browser-package-resolve "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", ".", "checkout containing the original browser Dockerfile and CI pins")
	out := flags.String("out", "", "new output tree, with metadata separate from archives")
	base := flags.String("base", "", "the exact image Docker started")
	revision := flags.String("revision", "", "checkout commit SHA")
	runURL := flags.String("run-url", "", "CI run URL")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		return 2
	}
	in, err := readInputs(*root)
	if err == nil {
		if args[0] == "base" {
			fmt.Fprintln(stdout, in.Base)
			return 0
		}
		if *base != in.Base {
			err = fmt.Errorf("resolve -base %q does not match the independent pinned base %s", *base, in.Base)
		} else if *out == "" || *revision == "" || *runURL == "" {
			err = fmt.Errorf("resolve requires -out, -revision and -run-url")
		} else {
			err = resolve(ctx, *root, *out, *revision, *runURL, in, stdout)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "browser-package-resolve: %v\n", err)
		return 1
	}
	return 0
}
