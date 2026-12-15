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

// Command is what `loadgen github-fake` was given: the address it listens on and the fake it
// serves.
type Command struct {
	Listen  string
	Options Options
}

// ParseCommand reads the command line of `loadgen github-fake`: -listen, -latency sample|0 and
// -repos, the copy's repositories as owner/name, comma separated.
func ParseCommand(args []string) (Command, error) {
	flags := flag.NewFlagSet("github-fake", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	listen := flags.String("listen", ":9022", "the address the fake listens on")
	latency := flags.String("latency", string(LatencySample), "sample: wait as long as the sample's read of each endpoint class took; 0: answer at once")
	repos := flags.String("repos", "", "the copy's repositories, owner/name, comma separated: one installation for each owner")
	if err := flags.Parse(args); err != nil {
		return Command{}, err
	}
	if flags.NArg() > 0 {
		return Command{}, fmt.Errorf("github-fake takes no arguments, and was given %q", flags.Args())
	}
	if Latency(*latency) != LatencySample && Latency(*latency) != LatencyNone {
		return Command{}, fmt.Errorf("-latency %q: want %s or %s", *latency, LatencySample, LatencyNone)
	}
	var repositories []string
	for _, repository := range strings.Split(*repos, ",") {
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
	return Command{Listen: *listen, Options: Options{Repositories: repositories, Latency: Latency(*latency)}}, nil
}

// Run is `loadgen github-fake`: it serves the fake on -listen until ctx ends, and writes to log
// the address it listens on, then a line for each request it has no route for.
func Run(ctx context.Context, args []string, log io.Writer) error {
	command, err := ParseCommand(args)
	if err != nil {
		return err
	}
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
	fmt.Fprintf(log, "githubfake: listening on %s, latency %s, installations %s\n", listener.Addr(), command.Options.Latency, strings.Join(installations, " "))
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
