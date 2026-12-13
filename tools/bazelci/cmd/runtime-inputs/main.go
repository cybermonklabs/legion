// Command runtime-inputs prints computed runtime identities as NAME=value lines. It writes
// nothing to stdout until every requested input has been inspected and validated.
//
//	runtime-inputs runner [--require NAME ...]
//	runtime-inputs services [--services-json JSON] [--images-json JSON] [--settings-json JSON] [--docker-images-json JSON] [--bazelrc PATH]
//	runtime-inputs checkout [--root DIR] [--verify]
//	runtime-inputs browser --lane {full,pull-request,references}
//	runtime-inputs browser --profile PROFILE --dispatch-bin PATH --connections N --postgresql-settings-json JSON {--discover-runtime|--browser-path PATH --native-path PATH} [provider options]
//
// Exit codes: 0 done, 1 computation/refusal failure, 2 usage error. Checkout verification
// is silent on success; browser prints images/settings JSON for GITHUB_OUTPUT. Services with
// --bazelrc writes test:ci --test_env lines atomically to that absolute path instead of stdout.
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

const usage = "usage: runtime-inputs {runner,services,checkout,browser} [options]"

type options struct {
	kind                                     string
	services, images, settings, dockerImages string
	require                                  []string
	root                                     string
	verify                                   bool
	lane                                     string
	bazelrc                                  string
	browser                                  runtimeinputs.Browser
	postgresqlSettings                       string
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
	flags.StringVar(&opts.bazelrc, "bazelrc", "", "services only: write identities to this absolute path as test:ci --test_env lines instead of printing them")
	flags.StringVar(&opts.browser.Profile, "profile", "shard", "browser profile: shard, chromium-alone, chromium-bus, firefox-alone, webkit-alone, multiprocess, embedder or ask-card")
	flags.StringVar(&opts.browser.DispatchBin, "dispatch-bin", "", "selected prepared Dispatch executable")
	flags.StringVar(&opts.browser.IssuerBin, "issuer-bin", "", "multiprocess: selected prepared OIDC issuer executable")
	flags.StringVar(&opts.browser.NATSD, "natsd", "", "chromium-bus: selected Bazel-built natsd executable")
	flags.StringVar(&opts.browser.PostgreSQLBin, "postgresql-bin", "", "alone: unchanged browser image PostgreSQL 18 bin directory; shard default is /usr/lib/postgresql/18/bin")
	flags.StringVar(&opts.browser.PostgreSQLImage, "postgresql-image", "", "host profiles: preloaded digest-pinned native PostgreSQL image")
	flags.StringVar(&opts.browser.Connections, "connections", "", "native requested connections before PostgreSQL reserved slots; shard default is CONNECTIONS")
	flags.StringVar(&opts.browser.PreviousWebDist, "previous-web-dist", "", "multiprocess: actual previous build web directory, with sibling COMMIT")
	flags.StringVar(&opts.browser.RetentionWebDist, "retention-web-dist", "", "multiprocess: selected retention web directory with sibling COMMIT; empty means no retention build")
	flags.StringVar(&opts.postgresqlSettings, "postgresql-settings-json", "{}", "native phase objects with complete ordered server_settings and effective run settings; phases: default, or two-builds/multiprocess/oidc")
	flags.BoolVar(&opts.browser.DiscoverRuntime, "discover-runtime", false, "profiles only: resolve native project browser payloads and host inputs through the installed Playwright registry")
	flags.Func("browser-path", "selected browser payload file or dedicated directory (repeatable)", func(path string) error {
		opts.browser.BrowserPaths = append(opts.browser.BrowserPaths, path)
		return nil
	})
	flags.Func("native-path", "consumed native library, font, locale, PostgreSQL support or loader payload path (repeatable)", func(path string) error {
		opts.browser.NativePaths = append(opts.browser.NativePaths, path)
		return nil
	})
	flags.Func("require", "required runner input (repeatable); browser_runtime also declares the host screenshot browser, fonts, locale and timezone", func(name string) error {
		if !runtimeinputs.ValidRequirement(name) {
			return fmt.Errorf("unknown runner input: %s", name)
		}
		opts.require = append(opts.require, name)
		return nil
	})
	// The kind may appear before, between or after options.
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
	invalid, writeFile := false, false
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "require":
			invalid = invalid || opts.kind != "runner"
		case "root":
			invalid = invalid || opts.kind != "checkout" && opts.kind != "browser"
		case "verify":
			invalid = invalid || opts.kind != "checkout"
		case "lane", "profile", "dispatch-bin", "issuer-bin", "natsd", "postgresql-bin", "postgresql-image",
			"connections", "previous-web-dist", "retention-web-dist", "postgresql-settings-json", "browser-path", "native-path", "discover-runtime":
			invalid = invalid || opts.kind != "browser"
		case "services-json", "images-json", "settings-json", "docker-images-json":
			invalid = invalid || opts.kind != "runner" && opts.kind != "services"
		case "bazelrc":
			writeFile = true
			invalid = invalid || opts.kind != "services"
		}
	})
	if opts.kind == "browser" {
		switch opts.browser.Profile {
		case "shard":
			invalid = invalid || opts.lane == ""
			invalid = invalid || opts.browser.DiscoverRuntime
		case "chromium-alone", "chromium-bus", "firefox-alone", "webkit-alone", "multiprocess", "embedder", "ask-card":
		default:
			invalid = true
		}
		invalid = invalid || opts.lane != "" && opts.lane != "full" && opts.lane != "pull-request" && opts.lane != "references"
	}
	if invalid {
		fmt.Fprintln(stderr, "runtime-inputs: option does not apply to the selected kind\n"+usage)
		return 2
	}
	// Under bazel run the working directory is the program's runfiles, not the caller's.
	if writeFile && !filepath.IsAbs(opts.bazelrc) {
		fmt.Fprintf(stderr, "runtime-inputs: --bazelrc %q: want an absolute path\n%s\n", opts.bazelrc, usage)
		return 2
	}
	lines, err := identities(opts)
	if err != nil {
		fmt.Fprintf(stderr, "runtime-inputs: %v\n", err)
		return 1
	}
	if writeFile {
		err = writeBazelrc(opts.bazelrc, lines)
	} else {
		_, err = io.WriteString(stdout, lines)
	}
	if err != nil {
		fmt.Fprintf(stderr, "runtime-inputs: %v\n", err)
		return 1
	}
	return 0
}

// writeBazelrc writes each NAME=value assignment as test:ci --test_env=NAME=value. A plain
// test line would lose to .bazelrc's forwarding when --config=ci expands on the command line.
// A target whose env_inherit names NAME still takes the client's value over this file's.
// A file beside path is renamed over it only after a complete successful write.
func writeBazelrc(path, assignments string) error {
	var text strings.Builder
	for assignment := range strings.SplitSeq(strings.TrimSuffix(assignments, "\n"), "\n") {
		text.WriteString("test:ci --test_env=")
		text.WriteString(assignment)
		text.WriteByte('\n')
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
		prepared := opts.browser
		prepared.Root, prepared.Lane = opts.root, opts.lane
		if prepared.Profile == "" || prepared.Profile == "shard" {
			prepared.LegacyWebDist = os.Getenv("DISPATCH_E2E_LEGACY_WEB_DIST")
			if prepared.PostgreSQLBin == "" {
				prepared.PostgreSQLBin = "/usr/lib/postgresql/18/bin"
			}
			if prepared.Connections == "" {
				prepared.Connections = os.Getenv("CONNECTIONS")
			}
		} else {
			prepared.PostgreSQLSettings, err = runtimeinputs.ParseObject(opts.postgresqlSettings)
			if err != nil {
				return "", errors.New("--postgresql-settings-json: invalid JSON object")
			}
		}
		images, settings, err := runtimeinputs.BrowserInputs(host, prepared)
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
		host.Required = opts.require
		value, err := runtimeinputs.Runner(host)
		if err != nil {
			return "", err
		}
		if err := runtimeinputs.Require(value, opts.require); err != nil {
			return "", err
		}
		encodingDone := runtimeinputs.DiagnosticTiming("runner_canonical_encoding")
		id, err := inputidentity.Identity(value)
		encodingDone()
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
	imagesEncodingDone := runtimeinputs.DiagnosticTiming("service_images_canonical_encoding")
	imageID, err := inputidentity.Identity(images)
	imagesEncodingDone()
	if err != nil {
		return "", err
	}
	settingsEncodingDone := runtimeinputs.DiagnosticTiming("service_settings_canonical_encoding")
	settingsID, err := inputidentity.Identity(settings)
	settingsEncodingDone()
	if err != nil {
		return "", err
	}
	return lines + "LEGION_SERVICE_IMAGES=" + imageID + "\nLEGION_SERVICE_SETTINGS=" + settingsID + "\n", nil
}
