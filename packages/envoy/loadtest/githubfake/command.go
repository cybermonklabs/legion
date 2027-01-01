package githubfake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// Synopsis is the usage line of `loadgen github-fake`.
const Synopsis = "-repos <owner/name>[,<owner/name>...] [-pg-file <path>] [-graphql-costs <path>] [-listen :9022] [-latency sample|0]"

// Description is the help of `loadgen github-fake`.
var Description = fmt.Sprintf(`Serves the load stack's GitHub until SIGINT or SIGTERM: the API a Dispatch server reaches when its
DISPATCH_GITHUB_API_BASE names the fake. It answers each REST path and each GraphQL query the server
sends, in the shape the server decodes, built from the request alone, after the time a real read of
the same endpoint class took in the latency sample (-latency sample, github-latency.json) or
at once (-latency 0). It serves one installation for each owner of -repos, mints installation tokens
for it, and answers the X-RateLimit-* headers with production's installation's limits (core %d,
graphql %d an hour) to each installation token it minted and each user access token, on that
installation's or that user's counters, so the server's own GitHub counter and the fake's counts
agree. A PUT of {"core": N} (or "graphql", or both) to %s has it answer each installation token
the limit N in their place, its remaining count N less the hour's points, until a DELETE there, as
cluster.sh's CI-lane step does around its backfill; its counts keep production's limits. A pull
request's head is the head commit the copy's heads list for it, or HeadSHA of its repository and
number for one they do not list, and its check runs are drawn from the sample's check-run counts
with the sha as the seed, as loadgen pr-heads seeds them: the runs of one completed GitHub Actions
check suite and of its workflow run's one attempt, which the head's check-suites and workflow-runs
lists answer, all made at 2026-12-01 until a POST to %s makes every head's CI a minute
before the fake's clock and completes it at that clock, the same on each read from then on, so
Dispatch's CI backfill after the CI lane's activation reads them as made after it. Its reviews are
drawn from its sha too (ReviewCount).
With -pg-file, it reads the copy's open, closed and merged heads from the copy's database once at
start (pull_request_heads, as loadgen pr-heads leaves it): a repository's
open pull requests are its open heads, a closed head is answered closed, and a search of its merged
pull requests finds its merged heads; without it every pull request is open and none merged. A
POST of a merge to %s (the merges driver of loadgen run sends one before it
publishes the merge) closes that pull request as merged by its author, with its labels, moves the
default branch to the merge's commit (MergeCommitSHA) and is found by that search; a comparison of two
commits answers from where the heads and those merges put them. A path no route names, and a
GraphQL query of a field or a fragment's type the fake does not hold, is answered 501 and counted
unhandled, so a call the fake misses shows as a count.

It logs one line for each request it counts: the time, the caller's address, the method, the route's
pattern, the answer's status, the kind of token, a number for the repository, whether -repos lists
that repository, and a number for the commit. The numbers follow the order in which each first came,
and 0 is none. The line holds no name, no commit, no query and no token. A comparison's pattern says
what each side is: {default_branch}, {branch} or {sha}, and its commit is the second side.

With -graphql-costs FILE, it reads a JSON array of GraphQL point costs once at start.
Each entry holds kind, query_sha256, optional variables, cost (a whole number of at least 1), and
source. The query_sha256 is the lowercase hex SHA-256 of the exact request query string.
The first entry in file order whose fingerprint and named JSON variable values match sets
rateLimit.cost and the GraphQL points charged. Explicit null matches null, not an absent variable.
Unmatched queries still answer, count as unpriced by fingerprint, and charge what GitHub's published
formula gives their text (%s).
REST charges stay one point, and requests stay request counts.
It refuses an unreadable or malformed file, invalid entries and exact duplicate entries.
The pricing table hash is SHA-256 of the supplied file bytes, including whitespace.
Without a file, the hash is empty. An explicit [] file has a hash but prices no query.

It counts every request by endpoint class and token class (%s, %s, %s, %s, %s), each
installation's charged points by counter (core, graphql) and hour, and GraphQL pricing coverage
(graphql_pricing: table_sha256, priced by kind, unpriced by query SHA-256), and serves them as JSON at
%s, which loadgen run -github-fake reads at the window's start and end into
github-fake.json. It logs to standard error the address it listens on, its latency and how many
installations, repositories and heads it holds, then one line for each request it cannot answer,
each limit switch and each making of the heads' CI. The line for a request it cannot answer holds
the method, the path's shape and the status: the shape keeps the fixed words of GitHub's API and has
a placeholder for each other part. For a GraphQL query it adds what the fake cannot read or answer,
at which byte, and the query's SHA-256. It counts no request to %s or %s.

cluster.sh up --github-fake sample|0 --github-fake-image <ref> runs it as the Deployment and Service
github-fake of the loadtest image, reading the copy's database, and results-load.sh runs it beside
its stack.`,
	CoreLimit, GraphQLLimit, LimitsPath, CIMadePath, MergesPath, GraphQLFormula, TokenInstallation, TokenAppJWT, TokenUser, TokenUnknown, TokenNone, CountsPath,
	LimitsPath, CIMadePath)

// Flags are github-fake's flags on a flag set (RegisterFlags), read once the set has parsed
// (Command).
type Flags struct {
	set                                          *flag.FlagSet
	listen, latency, repos, pgFile, graphQLCosts *string
}

// RegisterFlags defines github-fake's flags on fs: -listen, -latency sample|0, -repos, the copy's
// repositories as owner/name, comma separated, -pg-file for the copy's database, and -graphql-costs.
func RegisterFlags(fs *flag.FlagSet) *Flags {
	return &Flags{
		set:          fs,
		listen:       fs.String("listen", ":9022", "the address the fake listens on"),
		latency:      fs.String("latency", string(LatencySample), "sample: wait as long as the sample's read of each endpoint class took; 0: answer at once"),
		repos:        fs.String("repos", "", "the copy's repositories, owner/name, comma separated: one installation for each owner (required)"),
		pgFile:       fs.String("pg-file", "", "file holding the Postgres URL of the copy's dispatch database, whose open, closed and merged pull request heads the fake reads once at start: each open head is an open pull request the fake lists, each closed one is answered closed, and each merged head is one its search finds (none without it)"),
		graphQLCosts: fs.String("graphql-costs", "", "JSON file holding GraphQL point costs: array of {kind, query_sha256, variables?, cost, source}; first match in file order sets rateLimit.cost and GraphQL point charges, and unmatched queries charge what GitHub's published formula gives their text and count unpriced by query SHA-256"),
	}
}

// Command is what `loadgen github-fake` was given: the address it listens on and the fake it
// serves.
type Command struct {
	Listen  string
	Options Options
}

// Command reads the parsed flags, the copy's heads from -pg-file and the costs from -graphql-costs.
// It refuses invalid arguments, unreadable inputs and invalid or duplicate cost entries.
func (f *Flags) Command(ctx context.Context) (Command, error) {
	if f.set.NArg() > 0 {
		return Command{}, fmt.Errorf("github-fake takes no arguments, and was given %d", f.set.NArg())
	}
	latency := Latency(*f.latency)
	if latency != LatencySample && latency != LatencyNone {
		return Command{}, fmt.Errorf("-latency %q: want %s or %s", *f.latency, LatencySample, LatencyNone)
	}
	var repositories []string
	for i, repository := range strings.Split(*f.repos, ",") {
		repository = strings.TrimSpace(repository)
		if repository == "" {
			continue
		}
		if _, ok := ownerOf(repository); !ok {
			return Command{}, fmt.Errorf("-repos: entry %d is not owner/name", i+1)
		}
		repositories = append(repositories, repository)
	}
	if len(repositories) == 0 {
		return Command{}, errors.New("-repos names no repository: the fake serves an installation for each owner they name")
	}
	options := Options{Repositories: repositories, Latency: latency}
	if *f.pgFile != "" {
		raw, err := os.ReadFile(*f.pgFile)
		if err != nil {
			return Command{}, fmt.Errorf("-pg-file: %w", err)
		}
		pg := strings.TrimSpace(string(raw))
		if pg == "" {
			return Command{}, fmt.Errorf("-pg-file %s holds no Postgres URL", *f.pgFile)
		}
		if options.Heads, err = ReadHeads(ctx, pg); err != nil {
			return Command{}, fmt.Errorf("-pg-file %s: %w", *f.pgFile, err)
		}
	}
	if *f.graphQLCosts != "" {
		costs, sum, err := ReadGraphQLCosts(*f.graphQLCosts)
		if err != nil {
			return Command{}, fmt.Errorf("-graphql-costs %w", err)
		}
		options.GraphQLCosts, options.graphQLTableSHA256 = costs, sum
	}
	return Command{Listen: *f.listen, Options: options}, nil
}

// ReadGraphQLCosts reads the cost table at path, a JSON array of GraphQLCost entries, and its bytes'
// SHA-256. It refuses an unreadable or malformed file and invalid or duplicate entries, naming path.
func ReadGraphQLCosts(path string) (costs []GraphQLCost, sha string, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&costs); err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, "", fmt.Errorf("%s: trailing data after the JSON array", path)
	}
	if costs == nil {
		return nil, "", fmt.Errorf("%s: want a JSON array, not null", path)
	}
	if _, _, err := prepareGraphQLCosts(costs); err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	sum := sha256.Sum256(raw)
	return costs, hex.EncodeToString(sum[:]), nil
}

// ParseCommand reads the command line of `loadgen github-fake` on a flag set of its own.
func ParseCommand(ctx context.Context, args []string) (Command, error) {
	fs := flag.NewFlagSet("github-fake", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	flags := RegisterFlags(fs)
	if err := fs.Parse(args); err != nil {
		return Command{}, err
	}
	return flags.Command(ctx)
}

// Serve is `loadgen github-fake`: it serves the fake on command.Listen until ctx ends, and writes
// to log the address it listens on, then a line for each request it counts and one for each request
// it has no route for.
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
	repositories := 0
	for _, held := range fake.installations {
		repositories += len(held.repositories)
	}
	_, _ = fmt.Fprintf(log, "githubfake: listening on %s, latency %s, installations %d, repositories %d, heads %d\n",
		listener.Addr(), command.Options.Latency, len(fake.installations), repositories, len(command.Options.Heads))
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
