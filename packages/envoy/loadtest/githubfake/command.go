package githubfake

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Synopsis is the usage line of `loadgen github-fake`.
const Synopsis = "-repos <owner/name>[,<owner/name>...] [-listen :9022] [-latency sample|0]"

// Description is the help of `loadgen github-fake`.
var Description = fmt.Sprintf(`Serves the load stack's GitHub until SIGINT or SIGTERM: the API a Dispatch server reaches when its
DISPATCH_GITHUB_API_BASE names the fake. It answers each REST path and the GraphQL query the server
calls, in the shape the server decodes, built from the request alone, after the time a real read of
the same endpoint class took in the latency sample (-latency sample, testdata/github-latency.json) or
at once (-latency 0). It serves one installation for each owner of -repos, mints installation tokens
for it, and answers the X-RateLimit-* headers with production's installation's limits (core %d,
graphql %d an hour), so the server's own GitHub counter and the fake's counts agree. A head's
sha is HeadSHA of its repository and number, and its check runs are drawn from the sample's
check-run counts with the sha as the seed, as loadgen pr-heads seeds them. A path no route names is
answered 501 and counted unhandled, so a path the routes miss shows as a count.

It counts every request by endpoint class and token class (%s, %s, %s) and each
installation's charged calls by counter (core, graphql) and hour, and serves those counts as JSON at
%s, which loadgen run -github-fake reads at the window's start and end into
github-fake.json. It logs to standard error the address it listens on, its latency and each
installation, then one line for each request it has no route for.

cluster.sh up --github-fake sample|0 --github-fake-image <ref> runs it as the Deployment and Service
github-fake of the loadtest image, and results-load.sh runs it beside its stack.`,
	CoreLimit, GraphQLLimit, TokenInstallation, TokenAppJWT, TokenNone, CountsPath)

// Flags are github-fake's flags on a flag set (RegisterFlags), read once the set has parsed
// (Command).
type Flags struct {
	set                    *flag.FlagSet
	listen, latency, repos *string
}

// RegisterFlags defines github-fake's flags on fs: -listen, -latency sample|0 and -repos, the copy's
// repositories as owner/name, comma separated.
func RegisterFlags(fs *flag.FlagSet) *Flags {
	return &Flags{
		set:     fs,
		listen:  fs.String("listen", ":9022", "the address the fake listens on"),
		latency: fs.String("latency", string(LatencySample), "sample: wait as long as the sample's read of each endpoint class took; 0: answer at once"),
		repos:   fs.String("repos", "", "the copy's repositories, owner/name, comma separated: one installation for each owner (required)"),
	}
}

// Command is what `loadgen github-fake` was given: the address it listens on and the fake it
// serves.
type Command struct {
	Listen  string
	Options Options
}

// Command reads the parsed flags, and refuses an argument, a -latency other than sample or 0, a
// repository that is not owner/name, and an empty -repos.
func (f *Flags) Command() (Command, error) {
	if f.set.NArg() > 0 {
		return Command{}, fmt.Errorf("github-fake takes no arguments, and was given %q", f.set.Args())
	}
	latency := Latency(*f.latency)
	if latency != LatencySample && latency != LatencyNone {
		return Command{}, fmt.Errorf("-latency %q: want %s or %s", *f.latency, LatencySample, LatencyNone)
	}
	var repositories []string
	for _, repository := range strings.Split(*f.repos, ",") {
		repository = strings.TrimSpace(repository)
		if repository == "" {
			continue
		}
		if _, err := ownerOf(repository); err != nil {
			return Command{}, fmt.Errorf("-repos: %w", err)
		}
		repositories = append(repositories, repository)
	}
	if len(repositories) == 0 {
		return Command{}, errors.New("-repos names no repository: the fake serves an installation for each owner they name")
	}
	return Command{Listen: *f.listen, Options: Options{Repositories: repositories, Latency: latency}}, nil
}

// ParseCommand reads the command line of `loadgen github-fake` on a flag set of its own.
func ParseCommand(args []string) (Command, error) {
	fs := flag.NewFlagSet("github-fake", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	flags := RegisterFlags(fs)
	if err := fs.Parse(args); err != nil {
		return Command{}, err
	}
	return flags.Command()
}

// Serve is `loadgen github-fake`: it serves the fake on command.Listen until ctx ends, and writes
// to log the address it listens on, then a line for each request it has no route for.
func Serve(ctx context.Context, command Command, log io.Writer) error {
	command.Options.Log = log
	fake, err := New(command.Options)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", command.Listen)
	if err != nil {
		return err
	}
	var installations []string
	for _, held := range fake.installations {
		installations = append(installations, held.label+"="+held.owner)
	}
	_, _ = fmt.Fprintf(log, "githubfake: listening on %s, latency %s, installations %s\n", listener.Addr(), command.Options.Latency, strings.Join(installations, " "))
	server := &http.Server{Handler: fake, ReadHeaderTimeout: 10 * time.Second}
	stopped := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stopped <- server.Shutdown(shutdown)
	}()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return <-stopped
}
