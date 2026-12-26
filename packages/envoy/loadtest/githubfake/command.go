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
commits answers from where the heads and those merges put them.

With -graphql-costs FILE, it reads a JSON array of GraphQL point costs once at start.
Each entry holds kind, query_sha256, optional variables, cost (a whole number of at least 1), and
source. The query_sha256 is the lowercase hex SHA-256 of the exact request query string.
The first entry in file order whose fingerprint and named JSON variable values match sets
rateLimit.cost and the GraphQL points charged. Unmatched queries still answer and charge 1 point,
and count as unpriced by fingerprint. REST charges stay one point, and requests stay request counts.
It refuses an unreadable or malformed file, invalid entries and exact duplicate entries.
The pricing table hash is SHA-256 of the supplied file bytes, including whitespace.
Without a file, the hash is empty. An explicit [] file has a hash but prices no query.
A path no route names, and a GraphQL query of a field or a fragment's type the fake does not hold,
is answered 501 and counted unhandled, so a call the fake misses shows as a count.

A POST of a history to %s has the fake answer each repository it names from that history
in place of the heads: its default branch, each commit's message, parents and date, each branch's
tip, each pull request and its commits, each commit's pull requests, and each comparison of two of
its commits or branches by their merge base, the commits each holds that the other does not and its
status, as GitHub answers them. A POST of a move to %s puts a branch of such a history at
one of its commits, merging a pull request where it names one, and a GET there lists every move the
fake took, the merges it was told of included. A POST of a rule to %s counts the requests
of one endpoint class to one repository whose path names the rule's names, and answers the first
Times of them its Status in place of the read. A GET of %s answers when every head's CI
was last made.

It counts every request by endpoint class and token class (%s, %s, %s, %s, %s), by the
dependency of a results answer it reads (%s), each armed rule's matches and refusals, each
installation's charged points by counter (core, graphql) and hour, and GraphQL pricing coverage
(graphql_pricing: table_sha256, priced by kind, unpriced by query SHA-256), and serves those counts
as JSON at %s, which loadgen run -github-fake reads at the window's start and end into
github-fake.json. It logs to standard error the address it listens on, its latency, each
installation and the heads it read, then one line for each request it has no route for, each
limit switch, each making of the heads' CI, each history, move and rule it takes. It counts
neither a GET of its counts, a POST of a merge, nor any request to its other paths above; any
other request under /_githubfake/ is a path no route names, answered 501 and counted unhandled.

cluster.sh up --github-fake sample|0 --github-fake-image <ref> runs it as the Deployment and Service
github-fake of the loadtest image, reading the copy's database, and results-load.sh runs it beside
its stack.`,
	CoreLimit, GraphQLLimit, LimitsPath, CIMadePath, MergesPath, HistoryPath, MovesPath, RulesPath, CIMadePath,
	TokenInstallation, TokenAppJWT, TokenUser, TokenUnknown, TokenNone, strings.Join(dependencies, ", "), CountsPath)

// Flags are github-fake's flags on a flag set (RegisterFlags), read once the set has parsed
// (Command).
type Flags struct {
	set                                          *flag.FlagSet
	listen, latency, repos, pgFile, graphQLCosts *string
}

// RegisterFlags defines github-fake's flags on fs: -listen, -latency sample|0, -repos, the copy's
// repositories as owner/name, comma separated, -pg-file, the file holding the copy's database, and
// -graphql-costs, the JSON file holding GraphQL point costs.
func RegisterFlags(fs *flag.FlagSet) *Flags {
	return &Flags{
		set:          fs,
		listen:       fs.String("listen", ":9022", "the address the fake listens on"),
		latency:      fs.String("latency", string(LatencySample), "sample: wait as long as the sample's read of each endpoint class took; 0: answer at once"),
		repos:        fs.String("repos", "", "the copy's repositories, owner/name, comma separated: one installation for each owner (required)"),
		pgFile:       fs.String("pg-file", "", "file holding the Postgres URL of the copy's dispatch database, whose open, closed and merged pull request heads the fake reads once at start: each open head is an open pull request the fake lists, each closed one is answered closed, and each merged head is one its search finds (none without it)"),
		graphQLCosts: fs.String("graphql-costs", "", "JSON file holding GraphQL point costs: array of {kind, query_sha256, variables?, cost, source}; first match in file order sets rateLimit.cost and GraphQL point charges, and unmatched queries charge 1 point and count unpriced by query SHA-256"),
	}
}

// Command is what `loadgen github-fake` was given: the address it listens on and the fake it
// serves.
type Command struct {
	Listen  string
	Options Options
}

// Command reads the parsed flags, the copy's heads from the database -pg-file names, and the
// GraphQL point cost table -graphql-costs names, and refuses an argument, a -latency other than
// sample or 0, a repository that is not owner/name, an empty -repos, a -pg-file it cannot read or
// whose database it cannot read heads from, and a -graphql-costs file it cannot read or parse or
// whose entries are invalid or exact duplicates.
func (f *Flags) Command(ctx context.Context) (Command, error) {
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
		raw, err := os.ReadFile(*f.graphQLCosts)
		if err != nil {
			return Command{}, fmt.Errorf("-graphql-costs: %w", err)
		}
		var costs []GraphQLCost
		decoder := json.NewDecoder(bytes.NewReader(raw))
		if err := decoder.Decode(&costs); err != nil {
			return Command{}, fmt.Errorf("-graphql-costs %s: %w", *f.graphQLCosts, err)
		}
		var trailing any
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			return Command{}, fmt.Errorf("-graphql-costs %s: trailing data after the JSON array", *f.graphQLCosts)
		}
		if costs == nil {
			return Command{}, fmt.Errorf("-graphql-costs %s: want a JSON array, not null", *f.graphQLCosts)
		}
		if _, _, err := prepareGraphQLCosts(costs); err != nil {
			return Command{}, fmt.Errorf("-graphql-costs %s: %w", *f.graphQLCosts, err)
		}
		sum := sha256.Sum256(raw)
		options.GraphQLCosts = costs
		options.graphQLTableSHA256 = hex.EncodeToString(sum[:])
	}
	return Command{Listen: *f.listen, Options: options}, nil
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
	_, _ = fmt.Fprintf(log, "githubfake: listening on %s, latency %s, installations %s, heads %d\n", listener.Addr(), command.Options.Latency, strings.Join(installations, " "), len(command.Options.Heads))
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
