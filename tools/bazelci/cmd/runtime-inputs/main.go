// Command runtime-inputs prints, as NAME=value lines for GITHUB_ENV, GITHUB_OUTPUT or a shell's
// export, the inputs a CI job's results depend on outside the repository.
//
//	runtime-inputs runner
//	runtime-inputs services [--services-json JSON] [--images-json JSON] [--settings-json JSON] [--bazelrc PATH]
//	runtime-inputs browser <lane>
//
// runner prints LEGION_RUNNER_TOOLS, the identity of this runner's tools, then the service
// identities of a job with no services. services prints LEGION_SERVICE_IMAGES and
// LEGION_SERVICE_SETTINGS: --services-json is the job's service containers by name (toJSON of the
// job's services), each read with docker inspect; --images-json and --settings-json are the
// inputs of services the job starts itself, by name. Empty JSON is {}. With --bazelrc, services
// prints nothing and writes the two identities to PATH, an absolute path, as the lines
// `test:ci --test_env=NAME=value` of a file that `bazel --bazelrc=PATH test --config=ci` reads.
//
// browser prints images= and settings=, the canonical JSON of the inputs of the service
// "dispatch-browser" that a Dispatch browser shard of <lane> (full, pull-request or references)
// starts itself, for services' --images-json and --settings-json
// (runtimeinputs.BrowserService). It runs from the checkout's root and reads the environment:
// CONNECTIONS, the connection limit of each stack's PostgreSQL; BROWSER_IMAGE and
// BROWSER_CONTAINER_OPTIONS, the shard job's container image and options; on the full lane
// DISPATCH_E2E_LEGACY_WEB_DIST, the historical dashboard's directory; and PATH, for the leg's
// tools. The PostgreSQL server is runtimeinputs.PostgreSQLServerBinaries.
//
// Exit codes: 0 done, 1 a failure, 2 a usage error. Only the lines go to standard output;
// a failure prints none of them and leaves the --bazelrc file as it was.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
	"github.com/sjawhar/legion/tools/bazelci/runtimeinputs"
)

const usage = "usage: runtime-inputs {runner,services,browser <lane>} [--services-json JSON] [--images-json JSON] [--settings-json JSON] [--bazelrc PATH]"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("runtime-inputs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		fmt.Fprintln(stderr, usage)
		flags.PrintDefaults()
	}
	servicesJSON := flags.String("services-json", "{}", "the job's service containers by name, as JSON")
	imagesJSON := flags.String("images-json", "{}", "the images of the services the job starts itself, by name, as JSON")
	settingsJSON := flags.String("settings-json", "{}", "the settings of the services the job starts itself, by name, as JSON")
	bazelrc := flags.String("bazelrc", "", "services only: write the identities to this absolute path as test:ci --test_env lines instead of printing them")
	// The kind may come before, between or after the options.
	var kinds []string
	for {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if flags.NArg() == 0 {
			break
		}
		kinds = append(kinds, flags.Arg(0))
		args = flags.Args()[1:]
	}
	writeFile := false
	flags.Visit(func(f *flag.Flag) { writeFile = writeFile || f.Name == "bazelrc" })
	if writeFile && (len(kinds) != 1 || kinds[0] != "services") {
		fmt.Fprintf(stderr, "runtime-inputs: --bazelrc writes the service identities, so it goes with services\n%s\n", usage)
		return 2
	}
	if len(kinds) == 2 && kinds[0] == "browser" && slices.Contains(runtimeinputs.BrowserLanes[:], kinds[1]) {
		return printLines(stdout, stderr, func() (string, error) { return browser(kinds[1]) })
	}
	if len(kinds) != 1 || (kinds[0] != "runner" && kinds[0] != "services") {
		fmt.Fprintf(stderr, "runtime-inputs: want one kind, runner, services or browser <lane> (full, pull-request or references); got %q\n%s\n", kinds, usage)
		return 2
	}
	// Under `bazel run` the working directory is the program's runfiles, not the caller's.
	if writeFile && !filepath.IsAbs(*bazelrc) {
		fmt.Fprintf(stderr, "runtime-inputs: --bazelrc %q: want an absolute path\n%s\n", *bazelrc, usage)
		return 2
	}
	assignments, err := identities(kinds[0], *servicesJSON, *imagesJSON, *settingsJSON)
	if err != nil {
		fmt.Fprintf(stderr, "runtime-inputs: %v\n", err)
		return 1
	}
	if writeFile {
		err = writeBazelrc(*bazelrc, assignments)
	} else {
		_, err = io.WriteString(stdout, strings.Join(assignments, "\n")+"\n")
	}
	if err != nil {
		fmt.Fprintf(stderr, "runtime-inputs: %v\n", err)
		return 1
	}
	return 0
}

// printLines prints the lines compute returns, and nothing when it fails.
func printLines(stdout, stderr io.Writer, compute func() (string, error)) int {
	lines, err := compute()
	if err == nil {
		_, err = io.WriteString(stdout, lines)
	}
	if err != nil {
		fmt.Fprintf(stderr, "runtime-inputs: %v\n", err)
		return 1
	}
	return 0
}

// browser returns the images= and settings= lines of a browser shard of lane.
func browser(lane string) (string, error) {
	required := func(name string) (string, error) {
		value, ok := os.LookupEnv(name)
		if !ok {
			return "", fmt.Errorf("browser: %s is not set", name)
		}
		return value, nil
	}
	text, err := required("CONNECTIONS")
	if err != nil {
		return "", err
	}
	connections, err := strconv.Atoi(text)
	if err != nil {
		return "", fmt.Errorf("browser: CONNECTIONS is %q, not a whole number", text)
	}
	image, err := required("BROWSER_IMAGE")
	if err != nil {
		return "", err
	}
	options, err := required("BROWSER_CONTAINER_OPTIONS")
	if err != nil {
		return "", err
	}
	var legacy string
	if lane == "full" {
		if legacy, err = required("DISPATCH_E2E_LEGACY_WEB_DIST"); err != nil {
			return "", err
		}
	}
	images, settings, err := runtimeinputs.BrowserService(runtimeinputs.Browser{
		Lane:             lane,
		Root:             ".",
		Path:             os.Getenv("PATH"),
		Image:            image,
		ContainerOptions: options,
		Connections:      connections,
		LegacyDashboard:  legacy,
		PostgreSQLBin:    runtimeinputs.PostgreSQLServerBinaries,
	})
	if err != nil {
		return "", err
	}
	imagesJSON, err := inputidentity.Canonical(images)
	if err != nil {
		return "", err
	}
	settingsJSON, err := inputidentity.Canonical(settings)
	if err != nil {
		return "", err
	}
	return "images=" + string(imagesJSON) + "\nsettings=" + string(settingsJSON) + "\n", nil
}

// writeBazelrc writes each NAME=value assignment to path as the line `test:ci --test_env=NAME=value`.
//
// The lines are test:ci, not test: a CI step passes --config=ci on its command line, and Bazel
// expands that config after every rc file's plain test lines, so .bazelrc's
// `test:ci --test_env=NAME`, which takes the client's value, would come later than a plain test
// line and win. Within the expansion of --config=ci, Bazel reads .bazelrc's test:ci lines before
// those of a --bazelrc file, so this file's value is the one a test sees; and so the file applies
// only to a command that passes --config=ci. A target whose env_inherit names NAME still takes the
// client's value over the file's, so no target that reads these keys inherits them.
//
// It writes a file beside path and renames it over path, so a failure leaves path as it was.
func writeBazelrc(path string, assignments []string) error {
	var text strings.Builder
	for _, assignment := range assignments {
		text.WriteString("test:ci --test_env=" + assignment + "\n")
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("--bazelrc: %w", err)
	}
	_, err = file.WriteString(text.String())
	if err == nil {
		err = file.Chmod(0o644)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), path)
	}
	if err != nil {
		os.Remove(file.Name())
		return fmt.Errorf("--bazelrc: %w", err)
	}
	return nil
}

// identities returns the NAME=value assignments kind prints. runner reads no option.
func identities(kind, servicesJSON, imagesJSON, settingsJSON string) ([]string, error) {
	var assignments []string
	var services, extraImages, extraSettings map[string]any
	if kind == "runner" {
		host, err := runtimeinputs.CurrentHost()
		if err != nil {
			return nil, err
		}
		value, err := runtimeinputs.Runner(host)
		if err != nil {
			return nil, err
		}
		tools, err := inputidentity.Identity(value)
		if err != nil {
			return nil, err
		}
		assignments = append(assignments, "LEGION_RUNNER_TOOLS="+tools)
	} else {
		var err error
		if services, err = runtimeinputs.ParseObject(servicesJSON); err != nil {
			return nil, fmt.Errorf("--services-json: %w", err)
		}
		if extraImages, err = runtimeinputs.ParseObject(imagesJSON); err != nil {
			return nil, fmt.Errorf("--images-json: %w", err)
		}
		if extraSettings, err = runtimeinputs.ParseObject(settingsJSON); err != nil {
			return nil, fmt.Errorf("--settings-json: %w", err)
		}
	}
	images, settings, err := runtimeinputs.Services(services, runtimeinputs.DockerInspect, extraImages, extraSettings)
	if err != nil {
		return nil, err
	}
	imagesID, err := inputidentity.Identity(images)
	if err != nil {
		return nil, err
	}
	settingsID, err := inputidentity.Identity(settings)
	if err != nil {
		return nil, err
	}
	return append(assignments, "LEGION_SERVICE_IMAGES="+imagesID, "LEGION_SERVICE_SETTINGS="+settingsID), nil
}
