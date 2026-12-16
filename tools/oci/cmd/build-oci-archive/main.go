// Command build-oci-archive is the program of an oci_archive action (bazel/oci/defs.bzl). It builds
// one image with docker buildx into an OCI image layout tar, from inputs Bazel declares and nothing
// else, and writes the archive's metadata beside it.
//
// build --config <buildx.json> --out <archive> --metadata <file>
//
//	buildx.json is the action's one description of its build (config.go). The program unpacks the
//	context tar with the mode each header gives (unpack.go), holds the context, the Dockerfile and
//	the named contexts to the config (contexts.go), and builds on a builder it makes for this one
//	build from the pinned BuildKit image, with no network (builder.go): `docker buildx build
//	--network=none`. It writes --out and --metadata only once every check has passed, and leaves
//	neither behind when one fails. The whole run stops at the config's deadline_seconds.
//
// contexts --config <buildx.json> --execroot <dir> --unpack-to <dir>
//
//	The release path's half (.github/scripts/image-contexts.sh): it unpacks the context tar into
//	--unpack-to, holds the inputs to the config as build does, and prints what docker's
//	build-push-action takes: context=<the unpack directory>, file=<the Dockerfile's absolute path>
//	and one build-context=<name>=<value> line per named context, sorted. Each relative path of the
//	config resolves from --execroot.
//
// The metadata is JSON with its keys sorted: archive_sha256, buildkit_image, config_digest,
// manifest_digest and platform. It holds no time, host name, absolute path or host tool version.
//
// Exit codes: 0 done, 1 a check or a command failed, 2 a usage error.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
)

const usage = `usage: build-oci-archive build --config <buildx.json> --out <archive> --metadata <file>
       build-oci-archive contexts --config <buildx.json> --execroot <dir> --unpack-to <dir>`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintf(stderr, "build-oci-archive: no subcommand\n%s\n", usage)
		return 2
	}
	var run func() error
	switch args[0] {
	case "build":
		o, err := parseBuild(args[1:])
		if err != nil {
			return usageError(err, stdout, stderr)
		}
		run = func() error { return build(ctx, o, stderr) }
	case "contexts":
		o, err := parseContexts(args[1:])
		if err != nil {
			return usageError(err, stdout, stderr)
		}
		run = func() error { return printContexts(o, stdout) }
	case "-h", "-help", "--help":
		fmt.Fprintln(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "build-oci-archive: unknown subcommand %q\n%s\n", args[0], usage)
		return 2
	}
	if err := run(); err != nil {
		fmt.Fprintf(stderr, "build-oci-archive: %v\n", err)
		return 1
	}
	return 0
}

func usageError(err error, stdout, stderr io.Writer) int {
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "build-oci-archive: %v\n%s\n", err, usage)
	return 2
}

// buildOptions are build's flags. out and metadata are absolute.
type buildOptions struct {
	config, out, metadata string
}

// contextsOptions are contexts' flags, each absolute.
type contextsOptions struct {
	config, execroot, unpackTo string
}

// parseFlags reads args into the named flags, each required and not empty, and makes each absolute.
func parseFlags(name string, args []string, values map[string]*string) error {
	flags := flag.NewFlagSet("build-oci-archive "+name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	for flagName, value := range values {
		flags.StringVar(value, flagName, "", "")
	}
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	for flagName, value := range values {
		if *value == "" {
			return fmt.Errorf("--%s is missing or empty", flagName)
		}
		absolute, err := filepath.Abs(*value)
		if err != nil {
			return err
		}
		*value = absolute
	}
	return nil
}

func parseBuild(args []string) (buildOptions, error) {
	var o buildOptions
	if err := parseFlags("build", args, map[string]*string{"config": &o.config, "out": &o.out, "metadata": &o.metadata}); err != nil {
		return buildOptions{}, err
	}
	if o.out == o.metadata {
		return buildOptions{}, errors.New("--out and --metadata name the same file")
	}
	// buildx reads --output as comma-separated fields, which a quote can also hold, and the build
	// writes its archive into a directory beside --out.
	if strings.ContainsAny(filepath.Dir(o.out), `,"`) {
		return buildOptions{}, fmt.Errorf("--out %s lies in a directory whose path holds a ',' or a '\"', which buildx's --output reads as its own", o.out)
	}
	return o, nil
}

func parseContexts(args []string) (contextsOptions, error) {
	var o contextsOptions
	if err := parseFlags("contexts", args, map[string]*string{"config": &o.config, "execroot": &o.execroot, "unpack-to": &o.unpackTo}); err != nil {
		return contextsOptions{}, err
	}
	return o, nil
}

// printContexts is the contexts subcommand: unpack, check, and print the lines buildx takes.
func printContexts(o contextsOptions, stdout io.Writer) error {
	c, err := parseConfig(o.config)
	if err != nil {
		return err
	}
	if entries, err := os.ReadDir(o.unpackTo); err == nil && len(entries) > 0 {
		return fmt.Errorf("--unpack-to %s is not empty", o.unpackTo)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := unpackContext(resolve(o.execroot, c.ContextTar), o.unpackTo); err != nil {
		return err
	}
	dockerfile, buildContexts, err := resolveContexts(c, o.execroot, o.unpackTo)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "context=%s\nfile=%s\n", o.unpackTo, dockerfile)
	for _, value := range buildContexts {
		fmt.Fprintf(stdout, "build-context=%s\n", value)
	}
	return nil
}
