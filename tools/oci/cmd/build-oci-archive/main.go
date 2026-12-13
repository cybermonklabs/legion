// Command build-oci-archive is the program of an oci_archive action. It builds one image with
// docker buildx, from the real checkout, into an OCI image layout tar, and writes the archive's
// metadata beside it, once it has held the builder, the base and the result to what the action
// declares:
//
//   - identity.json (--identity) holds SOURCE_DATE_EPOCH, DISPATCH_BUILD and the builder's three
//     premeasured identities (LEGION_ID_DOCKER_SERVER, LEGION_ID_BUILDX, LEGION_ID_BUILDKIT), each
//     well formed, and tools/runtimeids (--runtimeids) must measure the builder to those same three
//     identities now;
//   - builder.json (--builder-config) names the builder, the docker client by its absolute path,
//     DOCKER_CONFIG and, where set, DOCKER_HOST; every program this one runs gets an environment
//     made of those alone, so the action needs neither HOME nor PATH nor any variable of its own;
//   - docker buildx inspect must report BuildKit v0.13.0 or later;
//   - with --base-archive, the base's metadata must name this build's SOURCE_DATE_EPOCH and
//     DISPATCH_BUILD and the SHA-256 of the base archive's bytes; the base is extracted into a fresh
//     OCI layout directory, every blob verified, and given to the build as the build context
//     --base-name, and the built image's layers must begin with the base's. This checks the layer
//     relationship, not the transport. The local OCI context and real CI build evidence establish
//     that the build uses the local base without registry resolution;
//   - the built archive must hold one image (internal/ocilayout).
//
// The metadata is JSON with its keys sorted: builder_image (the BuildKit image's digest reference,
// "" for the docker driver), buildkit_version, buildx_version, docker_server_version,
// SOURCE_DATE_EPOCH, DISPATCH_BUILD, inputs_sha256 (the SHA-256 of sorted "<name> <file-sha256>\n"
// lines for every --inputs entry), archive_sha256, manifest_digest and config_digest.
// It holds no time, host name or absolute path.
//
// --inputs is one JSON array of objects with string fields name and path. Each name is a unique,
// clean relative logical name without newline, tab or NUL. Each path names a readable regular file:
// source, generated, external or executable. Relative paths resolve from the program's initial
// working directory, not the checkout. Absolute paths are accepted. Only names and file hashes
// enter inputs_sha256, so relocating equal files does not change it. The array must not be empty.
//
// It writes --out and --metadata only once every check has passed, and leaves neither behind when
// one fails. Exit codes: 0 built, 1 a check or a command failed, 2 a usage error.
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
	"regexp"
	"strings"
	"syscall"
)

const usage = `usage: build-oci-archive --checkout-marker <path> --dockerfile <path> --context <directory>
    --identity <identity.json> --runtimeids <program> --builder-config <builder.json> [--build-arg NAME=VALUE]...
    --inputs <file> --out <archive> --metadata <file>
    [--base-archive <archive> --base-metadata <file> --base-name <build context name>]
--dockerfile and --context are paths from the root of the checkout, which is the directory of the
file --checkout-marker links to.
--inputs is a nonempty JSON array: [{"name":"source/main.go","path":"packages/app/main.go"}].
Each name must be a unique, clean relative logical name without newline, tab or NUL.
Each path must name a readable regular source, generated, external or executable file.
Relative paths resolve from the initial working directory, not the checkout. Absolute paths are accepted.
inputs_sha256 hashes sorted "<name> <file-sha256>\n" lines, never the actual paths.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, err := parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "build-oci-archive: %v\n%s\n", err, usage)
		return 2
	}
	if err := build(ctx, o, stderr); err != nil {
		fmt.Fprintf(stderr, "build-oci-archive: %v\n", err)
		return 1
	}
	return 0
}

// options are the command line's values. Each path but dockerfile and context is absolute, from
// the directory the program started in, since the commands it runs start in the checkout.
type options struct {
	checkoutMarker, dockerfile, context string
	identity, runtimeids, builderConfig string
	buildArgs                           []string
	inputs, out, metadata               string
	baseArchive, baseMetadata, baseName string
}

// repeated is a flag that may be given more than once, each value kept in order.
type repeated []string

func (r *repeated) String() string { return strings.Join(*r, " ") }

func (r *repeated) Set(value string) error {
	*r = append(*r, value)
	return nil
}

var (
	buildArgName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	contextName  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
)

// parse reads the command line. Every error but flag.ErrHelp is a usage error.
func parse(args []string) (options, error) {
	var o options
	flags := flag.NewFlagSet("build-oci-archive", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.checkoutMarker, "checkout-marker", "", "")
	flags.StringVar(&o.dockerfile, "dockerfile", "", "")
	flags.StringVar(&o.context, "context", "", "")
	flags.StringVar(&o.identity, "identity", "", "")
	flags.StringVar(&o.runtimeids, "runtimeids", "", "")
	flags.StringVar(&o.builderConfig, "builder-config", "", "")
	flags.Var((*repeated)(&o.buildArgs), "build-arg", "")
	flags.StringVar(&o.inputs, "inputs", "", "")
	flags.StringVar(&o.out, "out", "", "")
	flags.StringVar(&o.metadata, "metadata", "", "")
	flags.StringVar(&o.baseArchive, "base-archive", "", "")
	flags.StringVar(&o.baseMetadata, "base-metadata", "", "")
	flags.StringVar(&o.baseName, "base-name", "", "")
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	for _, required := range []struct{ name, value string }{
		{"checkout-marker", o.checkoutMarker}, {"dockerfile", o.dockerfile}, {"context", o.context},
		{"identity", o.identity}, {"runtimeids", o.runtimeids}, {"builder-config", o.builderConfig},
		{"inputs", o.inputs}, {"out", o.out}, {"metadata", o.metadata},
	} {
		if required.value == "" {
			return options{}, fmt.Errorf("--%s is missing or empty", required.name)
		}
	}
	given := 0
	for _, value := range []string{o.baseArchive, o.baseMetadata, o.baseName} {
		if value != "" {
			given++
		}
	}
	if given != 0 && given != 3 {
		return options{}, errors.New("--base-archive, --base-metadata and --base-name are given all three or none, each not empty")
	}
	for _, local := range []struct{ name, value string }{{"dockerfile", o.dockerfile}, {"context", o.context}} {
		if !filepath.IsLocal(local.value) {
			return options{}, fmt.Errorf("--%s %s is no path inside the checkout", local.name, local.value)
		}
	}
	if given == 3 && !contextName.MatchString(o.baseName) {
		return options{}, fmt.Errorf("--base-name %q is no build context name (lower-case letters, digits, '.', '_' and '-')", o.baseName)
	}
	reserved := map[string]string{
		"SOURCE_DATE_EPOCH": "identity.json gives it",
		"DISPATCH_BUILD":    "identity.json gives it",
	}
	if given == 3 {
		reserved["BASE"] = "--base-name gives it"
	}
	seen := map[string]bool{}
	for _, arg := range o.buildArgs {
		name, _, ok := strings.Cut(arg, "=")
		if !ok || !buildArgName.MatchString(name) {
			return options{}, fmt.Errorf("--build-arg %q is no NAME=VALUE", arg)
		}
		if why, ok := reserved[name]; ok {
			return options{}, fmt.Errorf("--build-arg %s is not this command line's to give: %s", name, why)
		}
		if seen[name] {
			return options{}, fmt.Errorf("--build-arg %s is given twice", name)
		}
		seen[name] = true
	}
	for _, path := range []*string{&o.checkoutMarker, &o.identity, &o.runtimeids, &o.builderConfig, &o.inputs, &o.out, &o.metadata, &o.baseArchive, &o.baseMetadata} {
		if *path == "" {
			continue
		}
		absolute, err := filepath.Abs(*path)
		if err != nil {
			return options{}, err
		}
		*path = absolute
	}
	if o.out == o.metadata {
		return options{}, errors.New("--out and --metadata name the same file")
	}
	// buildx reads --output as comma-separated fields, which a quote can also hold.
	if strings.ContainsAny(filepath.Dir(o.out), `,"`) {
		return options{}, fmt.Errorf("--out %s lies in a directory whose path holds a ',' or a '\"', which buildx's --output reads as its own", o.out)
	}
	return o, nil
}
