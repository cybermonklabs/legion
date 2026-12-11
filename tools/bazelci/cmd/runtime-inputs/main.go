// Command runtime-inputs prints, as NAME=value lines for GITHUB_ENV or a shell's export, the
// identities of the inputs a CI job's results depend on outside the repository.
//
//	runtime-inputs runner
//	runtime-inputs services [--services-json JSON] [--images-json JSON] [--settings-json JSON]
//
// runner prints LEGION_RUNNER_TOOLS, the identity of this runner's tools, then the service
// identities of a job with no services. services prints LEGION_SERVICE_IMAGES and
// LEGION_SERVICE_SETTINGS: --services-json is the job's service containers by name (toJSON of the
// job's services), each read with docker inspect; --images-json and --settings-json are the
// inputs of services the job starts itself, by name. Empty JSON is {}.
//
// Exit codes: 0 done, 1 a failure, 2 a usage error. Only the identities go to standard output;
// a failure prints none of them.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
	"github.com/sjawhar/legion/tools/bazelci/runtimeinputs"
)

const usage = "usage: runtime-inputs {runner,services} [--services-json JSON] [--images-json JSON] [--settings-json JSON]"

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
	lines, err := identities(kinds[0], *servicesJSON, *imagesJSON, *settingsJSON)
	if err != nil {
		fmt.Fprintf(stderr, "runtime-inputs: %v\n", err)
		return 1
	}
	if _, err := io.WriteString(stdout, lines); err != nil {
		fmt.Fprintf(stderr, "runtime-inputs: %v\n", err)
		return 1
	}
	return 0
}

// identities returns the lines kind prints. runner reads no option.
func identities(kind, servicesJSON, imagesJSON, settingsJSON string) (string, error) {
	var lines string
	var services, extraImages, extraSettings map[string]any
	if kind == "runner" {
		host, err := runtimeinputs.CurrentHost()
		if err != nil {
			return "", err
		}
		value, err := runtimeinputs.Runner(host)
		if err != nil {
			return "", err
		}
		tools, err := inputidentity.Identity(value)
		if err != nil {
			return "", err
		}
		lines = "LEGION_RUNNER_TOOLS=" + tools + "\n"
	} else {
		var err error
		if services, err = runtimeinputs.ParseObject(servicesJSON); err != nil {
			return "", fmt.Errorf("--services-json: %w", err)
		}
		if extraImages, err = runtimeinputs.ParseObject(imagesJSON); err != nil {
			return "", fmt.Errorf("--images-json: %w", err)
		}
		if extraSettings, err = runtimeinputs.ParseObject(settingsJSON); err != nil {
			return "", fmt.Errorf("--settings-json: %w", err)
		}
	}
	images, settings, err := runtimeinputs.Services(services, runtimeinputs.DockerInspect, extraImages, extraSettings)
	if err != nil {
		return "", err
	}
	imagesID, err := inputidentity.Identity(images)
	if err != nil {
		return "", err
	}
	settingsID, err := inputidentity.Identity(settings)
	if err != nil {
		return "", err
	}
	return lines + "LEGION_SERVICE_IMAGES=" + imagesID + "\nLEGION_SERVICE_SETTINGS=" + settingsID + "\n", nil
}
