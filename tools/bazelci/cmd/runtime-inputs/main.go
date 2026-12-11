// Command runtime-inputs prints, as NAME=value lines for GITHUB_ENV, GITHUB_OUTPUT or a shell's
// export, the inputs a CI job's results depend on outside the repository.
//
//	runtime-inputs runner
//	runtime-inputs services [--services-json JSON] [--images-json JSON] [--settings-json JSON]
//	runtime-inputs browser <lane>
//
// runner prints LEGION_RUNNER_TOOLS, the identity of this runner's tools, then the service
// identities of a job with no services. services prints LEGION_SERVICE_IMAGES and
// LEGION_SERVICE_SETTINGS: --services-json is the job's service containers by name (toJSON of the
// job's services), each read with docker inspect; --images-json and --settings-json are the
// inputs of services the job starts itself, by name. Empty JSON is {}.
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
// Exit codes: 0 done, 1 a failure, 2 a usage error. Only the lines go to standard output; a
// failure prints none of them.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
	"github.com/sjawhar/legion/tools/bazelci/runtimeinputs"
)

const usage = "usage: runtime-inputs {runner,services,browser <lane>} [--services-json JSON] [--images-json JSON] [--settings-json JSON]"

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
	if len(kinds) == 2 && kinds[0] == "browser" && slices.Contains(runtimeinputs.BrowserLanes[:], kinds[1]) {
		return printLines(stdout, stderr, func() (string, error) { return browser(kinds[1]) })
	}
	if len(kinds) != 1 || (kinds[0] != "runner" && kinds[0] != "services") {
		fmt.Fprintf(stderr, "runtime-inputs: want one kind, runner, services or browser <lane> (full, pull-request or references); got %q\n%s\n", kinds, usage)
		return 2
	}
	return printLines(stdout, stderr, func() (string, error) {
		return identities(kinds[0], *servicesJSON, *imagesJSON, *settingsJSON)
	})
}

// printLines prints the lines compute returns, and nothing when it fails.
func printLines(stdout, stderr io.Writer, compute func() (string, error)) int {
	lines, err := compute()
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
