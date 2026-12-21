// Command runtime-inputs prints, as NAME=value lines for GITHUB_ENV, GITHUB_OUTPUT or a shell's
// export, the inputs a CI job's results depend on outside the repository.
//
//	runtime-inputs runner
//	runtime-inputs services [--services-json JSON] [--images-json JSON] [--settings-json JSON] [--bazelrc PATH]
//	runtime-inputs browser
//
// runner prints LEGION_RUNNER_TOOLS, the kernel, user and namespace identities for tests
// that inherit them, and the service identities of a job with no services. services prints
// LEGION_SERVICE_IMAGES and
// LEGION_SERVICE_SETTINGS: --services-json is the job's service containers by name (toJSON of the
// job's services), each read with docker inspect; --images-json and --settings-json are the
// inputs of services the job starts itself, by name. Empty JSON is {}. With --bazelrc, services
// prints nothing and writes the two identities to PATH, an absolute path, as the lines
// `test:ci --test_env=NAME=value` of a file that `bazel --bazelrc=PATH test --config=ci` reads.
//
// browser prints LEGION_SERVICE_IMAGES and LEGION_SERVICE_SETTINGS as services does, for the one
// service "dispatch-browser" that a Dispatch browser shard starts itself
// (runtimeinputs.BrowserService). It runs from the checkout's root and
// reads the environment: BROWSER_IMAGE and BROWSER_CONTAINER_OPTIONS, the shard job's container
// image and options, and PATH, for the leg's tools. The PostgreSQL server is
// runtimeinputs.PostgreSQLServerBinaries. It takes none of the JSON options, which name services.
//
// Exit codes: 0 done, 1 a failure, 2 a usage error. Only the lines go to standard output;
// a failure prints none of them and leaves the --bazelrc file as it was.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
	"github.com/sjawhar/legion/tools/bazelci/runtimeinputs"
)

const usage = "usage: runtime-inputs {runner,services,browser} [--services-json JSON] [--images-json JSON] [--settings-json JSON] [--bazelrc PATH]"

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
	if len(kinds) != 1 || (kinds[0] != "runner" && kinds[0] != "services" && kinds[0] != "browser") {
		fmt.Fprintf(stderr, "runtime-inputs: want one kind, runner, services or browser; got %q\n%s\n", kinds, usage)
		return 2
	}
	if kinds[0] == "browser" {
		jsonOption := ""
		flags.Visit(func(f *flag.Flag) {
			if strings.HasSuffix(f.Name, "-json") {
				jsonOption = f.Name
			}
		})
		if jsonOption != "" {
			fmt.Fprintf(stderr, "runtime-inputs: --%s names services for services; browser reads its one service's inputs itself\n%s\n", jsonOption, usage)
			return 2
		}
	}
	// Under `bazel run` the working directory is the program's runfiles, not the caller's.
	if writeFile && !filepath.IsAbs(*bazelrc) {
		fmt.Fprintf(stderr, "runtime-inputs: --bazelrc %q: want an absolute path\n%s\n", *bazelrc, usage)
		return 2
	}
	var assignments []string
	var err error
	if kinds[0] == "browser" {
		assignments, err = browser()
	} else {
		assignments, err = identities(kinds[0], *servicesJSON, *imagesJSON, *settingsJSON)
	}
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

// browserService reads the inputs of a browser shard's service; tests replace it.
var browserService = runtimeinputs.BrowserService

// browser returns the service identities of a browser shard.
func browser() ([]string, error) {
	required := func(name string) (string, error) {
		value, ok := os.LookupEnv(name)
		if !ok {
			return "", fmt.Errorf("browser: %s is not set", name)
		}
		return value, nil
	}
	image, err := required("BROWSER_IMAGE")
	if err != nil {
		return nil, err
	}
	options, err := required("BROWSER_CONTAINER_OPTIONS")
	if err != nil {
		return nil, err
	}
	images, settings, err := browserService(runtimeinputs.Browser{
		Root:             ".",
		Path:             os.Getenv("PATH"),
		Image:            image,
		ContainerOptions: options,
		PostgreSQLBin:    runtimeinputs.PostgreSQLServerBinaries,
	})
	if err != nil {
		return nil, err
	}
	return serviceIdentities(nil, images, settings)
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
		ids, err := hostTestIdentities(host.Machine, "/proc/sys")
		if err != nil {
			return nil, err
		}
		assignments = append(assignments, ids...)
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
	identities, err := serviceIdentities(services, extraImages, extraSettings)
	if err != nil {
		return nil, err
	}
	return append(assignments, identities...), nil
}

// hostTestIdentities records only the host properties used by opt-in tests.
func hostTestIdentities(machine, procSys string) ([]string, error) {
	readCommand := func(name string, args ...string) (string, error) {
		out, err := exec.Command(name, args...).Output()
		if err != nil {
			return "", fmt.Errorf("%s %v: %w", name, args, err)
		}
		return strings.TrimSpace(string(out)), nil
	}
	release, err := readCommand("uname", "-r")
	if err != nil {
		return nil, err
	}
	ticks, err := readCommand("getconf", "CLK_TCK")
	if err != nil {
		return nil, err
	}
	kernel := map[string]any{"release": release, "machine": machine, "CLK_TCK": ticks}
	namespaces := map[string]any{"sudo": nil}
	for _, setting := range []struct {
		path string
		dest map[string]any
	}{
		{"kernel/pid_max", kernel},
		{"kernel/yama/ptrace_scope", kernel},
		{"kernel/apparmor_restrict_unprivileged_userns", namespaces},
	} {
		data, err := os.ReadFile(filepath.Join(procSys, setting.path))
		if errors.Is(err, fs.ErrNotExist) {
			setting.dest[setting.path] = nil
		} else if err != nil {
			return nil, err
		} else {
			setting.dest[setting.path] = strings.TrimSpace(string(data))
		}
	}
	groups, err := os.Getgroups()
	if err != nil {
		return nil, err
	}
	slices.Sort(groups)
	values := make([]any, 0, len(groups))
	for _, id := range slices.Compact(groups) {
		values = append(values, id)
	}
	user := map[string]any{
		"uid": os.Getuid(), "euid": os.Geteuid(), "gid": os.Getgid(), "egid": os.Getegid(), "groups": values,
	}
	if sudo, err := exec.LookPath("sudo"); err == nil {
		status := 0
		if err := exec.Command(sudo, "-n", "true").Run(); err != nil {
			var failed *exec.ExitError
			if !errors.As(err, &failed) {
				return nil, err
			}
			status = failed.ExitCode()
		}
		namespaces["sudo"] = status
	} else if !errors.Is(err, exec.ErrNotFound) {
		return nil, err
	}
	assignments := make([]string, 0, 3)
	for _, entry := range []struct {
		name string
		data any
	}{
		{"LEGION_ID_KERNEL", kernel}, {"LEGION_ID_USER", user}, {"LEGION_ID_NAMESPACES", namespaces},
	} {
		digest, err := inputidentity.Identity(entry.data)
		if err != nil {
			return nil, err
		}
		assignments = append(assignments, entry.name+"="+digest)
	}
	return assignments, nil
}

// serviceIdentities returns the LEGION_SERVICE_IMAGES and LEGION_SERVICE_SETTINGS assignments of
// the job's service containers and the services it starts itself.
func serviceIdentities(services, extraImages, extraSettings map[string]any) ([]string, error) {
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
	return []string{"LEGION_SERVICE_IMAGES=" + imagesID, "LEGION_SERVICE_SETTINGS=" + settingsID}, nil
}
