// Command runtime-inputs prints computed runtime identities as NAME=value lines. It writes
// nothing to stdout until every requested input has been inspected and validated.
//
//	runtime-inputs runner [--require NAME ...]
//	runtime-inputs services [--services-json JSON] [--images-json JSON] [--settings-json JSON] [--docker-images-json JSON]
//	runtime-inputs checkout [--root DIR] [--verify]
//	runtime-inputs browser --lane {full,pull-request,references}
//
// Exit codes: 0 done, 1 computation/refusal failure, 2 usage error. Checkout verification
// is silent on success; browser prints images/settings JSON for GITHUB_OUTPUT.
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

const usage = "usage: runtime-inputs {runner,services,checkout,browser} [options]"

type options struct {
	kind                                     string
	services, images, settings, dockerImages string
	require                                  []string
	root                                     string
	verify                                   bool
	lane                                     string
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("runtime-inputs", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, usage); flags.PrintDefaults() }
	var opts options
	flags.StringVar(&opts.services, "services-json", "{}", "the job's service containers by name, as JSON")
	flags.StringVar(&opts.images, "images-json", "{}", "additional service images by name, as JSON")
	flags.StringVar(&opts.settings, "settings-json", "{}", "additional service settings by name, as JSON")
	flags.StringVar(&opts.dockerImages, "docker-images-json", "{}", "preloaded digest-pinned Docker images by name, as JSON")
	flags.StringVar(&opts.root, "root", ".", "checkout root")
	flags.BoolVar(&opts.verify, "verify", false, "refuse missing, invalid or stale LEGION_CHECKOUT_STATE")
	flags.StringVar(&opts.lane, "lane", "", "prepared browser lane: full, pull-request or references")
	flags.Func("require", "required runner input (repeatable)", func(name string) error {
		if !runtimeinputs.ValidRequirement(name) {
			return fmt.Errorf("unknown runner input: %s", name)
		}
		opts.require = append(opts.require, name)
		return nil
	})
	// Retain upstream kind placement: before, between or after options.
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
	if len(kinds) != 1 || (kinds[0] != "runner" && kinds[0] != "services" && kinds[0] != "checkout" && kinds[0] != "browser") {
		fmt.Fprintln(stderr, "runtime-inputs: want one kind, runner, services, checkout or browser\n"+usage)
		return 2
	}
	opts.kind = kinds[0]
	invalid := false
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "require":
			invalid = invalid || opts.kind != "runner"
		case "root", "verify":
			invalid = invalid || opts.kind != "checkout"
		case "lane":
			invalid = invalid || opts.kind != "browser"
		case "services-json", "images-json", "settings-json", "docker-images-json":
			invalid = invalid || opts.kind != "runner" && opts.kind != "services"
		}
	})
	if invalid || opts.kind == "browser" && opts.lane != "full" && opts.lane != "pull-request" && opts.lane != "references" {
		fmt.Fprintln(stderr, "runtime-inputs: option does not apply to the selected kind\n"+usage)
		return 2
	}
	lines, err := identities(opts)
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

func identities(opts options) (string, error) {
	if opts.kind == "checkout" {
		if opts.verify {
			return "", runtimeinputs.VerifyCheckout(opts.root, os.Getenv("LEGION_CHECKOUT_STATE"))
		}
		value, err := runtimeinputs.Checkout(opts.root)
		if err != nil {
			return "", err
		}
		id, err := inputidentity.Identity(value)
		if err != nil {
			return "", err
		}
		return "LEGION_CHECKOUT_STATE=" + id + "\n", nil
	}
	if opts.kind == "browser" {
		host, err := runtimeinputs.CurrentHost()
		if err != nil {
			return "", err
		}
		images, settings, err := runtimeinputs.BrowserInputs(host, runtimeinputs.Browser{
			Root: ".", Lane: opts.lane, LegacyWebDist: os.Getenv("DISPATCH_E2E_LEGACY_WEB_DIST"),
			PostgreSQLBin: "/usr/lib/postgresql/18/bin", Connections: os.Getenv("CONNECTIONS"),
		})
		if err != nil {
			return "", err
		}
		imageJSON, err := inputidentity.Canonical(images)
		if err != nil {
			return "", err
		}
		settingsJSON, err := inputidentity.Canonical(settings)
		if err != nil {
			return "", err
		}
		return "images=" + string(imageJSON) + "\nsettings=" + string(settingsJSON) + "\n", nil
	}
	var lines string
	var services, extraImages, extraSettings, named map[string]any
	if opts.kind == "runner" {
		host, err := runtimeinputs.CurrentHost()
		if err != nil {
			return "", err
		}
		value, err := runtimeinputs.Runner(host)
		if err != nil {
			return "", err
		}
		if err := runtimeinputs.Require(value, opts.require); err != nil {
			return "", err
		}
		id, err := inputidentity.Identity(value)
		if err != nil {
			return "", err
		}
		lines = "LEGION_RUNNER_TOOLS=" + id + "\n"
	} else {
		var err error
		if services, err = runtimeinputs.ParseObject(opts.services); err != nil {
			return "", errors.New("--services-json: invalid JSON object")
		}
		if extraImages, err = runtimeinputs.ParseObject(opts.images); err != nil {
			return "", errors.New("--images-json: invalid JSON object")
		}
		if extraSettings, err = runtimeinputs.ParseObject(opts.settings); err != nil {
			return "", errors.New("--settings-json: invalid JSON object")
		}
		named, err = runtimeinputs.ParseObject(opts.dockerImages)
		if err != nil {
			return "", errors.New("--docker-images-json: invalid JSON object")
		}
	}
	images, settings, err := runtimeinputs.Services(services, runtimeinputs.DockerInspect, extraImages, extraSettings, named, runtimeinputs.DockerImageInspect)
	if err != nil {
		return "", err
	}
	imageID, err := inputidentity.Identity(images)
	if err != nil {
		return "", err
	}
	settingsID, err := inputidentity.Identity(settings)
	if err != nil {
		return "", err
	}
	return lines + "LEGION_SERVICE_IMAGES=" + imageID + "\nLEGION_SERVICE_SETTINGS=" + settingsID + "\n", nil
}
