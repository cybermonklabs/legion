// Command runtime-inputs prints, as NAME=value lines for GITHUB_ENV or a shell's export, the
// identities of the inputs a CI job's results depend on outside the repository.
//
//	runtime-inputs runner
//	runtime-inputs services [--services-json JSON] [--images-json JSON] [--settings-json JSON] [--bazelrc PATH]
//
// runner prints LEGION_RUNNER_TOOLS, the identity of this runner's tools, then the service
// identities of a job with no services. services prints LEGION_SERVICE_IMAGES and
// LEGION_SERVICE_SETTINGS: --services-json is the job's service containers by name (toJSON of the
// job's services), each read with docker inspect; --images-json and --settings-json are the
// inputs of services the job starts itself, by name. Empty JSON is {}. With --bazelrc, services
// prints nothing and writes the two identities to PATH, an absolute path, as the lines
// `test:ci --test_env=NAME=value` of a file that `bazel --bazelrc=PATH test --config=ci` reads.
//
// Exit codes: 0 done, 1 a failure, 2 a usage error. Only the identities go to standard output;
// a failure prints none of them and leaves the --bazelrc file as it was.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
	"github.com/sjawhar/legion/tools/bazelci/runtimeinputs"
)

const usage = "usage: runtime-inputs {runner,services} [--services-json JSON] [--images-json JSON] [--settings-json JSON] [--bazelrc PATH]"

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
	if len(kinds) != 1 || (kinds[0] != "runner" && kinds[0] != "services") {
		fmt.Fprintf(stderr, "runtime-inputs: want one kind, runner or services; got %q\n%s\n", kinds, usage)
		return 2
	}
	writeFile := false
	flags.Visit(func(f *flag.Flag) { writeFile = writeFile || f.Name == "bazelrc" })
	if writeFile && kinds[0] != "services" {
		fmt.Fprintf(stderr, "runtime-inputs: --bazelrc writes the service identities, so it goes with services, not %s\n%s\n", kinds[0], usage)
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
		encodingDone := runtimeinputs.DiagnosticTiming("runner_canonical_encoding")
		tools, err := inputidentity.Identity(value)
		encodingDone()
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
	imagesEncodingDone := runtimeinputs.DiagnosticTiming("service_images_canonical_encoding")
	imagesID, err := inputidentity.Identity(images)
	imagesEncodingDone()
	if err != nil {
		return nil, err
	}
	settingsEncodingDone := runtimeinputs.DiagnosticTiming("service_settings_canonical_encoding")
	settingsID, err := inputidentity.Identity(settings)
	settingsEncodingDone()
	if err != nil {
		return nil, err
	}
	return append(assignments, "LEGION_SERVICE_IMAGES="+imagesID, "LEGION_SERVICE_SETTINGS="+settingsID), nil
}
