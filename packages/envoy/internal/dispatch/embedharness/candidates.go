package embedharness

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// Client is what the harness asks of a candidate's client: one vector a text, embedded as a
// passage or as a query in the model's documented form for each, the identity of the model and
// its place, and the batch limits and token budget the harness paces its calls by. It is the
// methods of embed.Embedder, so a client of internal/dispatch/embed is one as it stands, and a
// measurement client of this package, written for a candidate no setting of Dispatch names, is
// one by declaring those three methods.
type Client interface {
	Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error)
	Identity() string
	Limits() embed.Limits
}

var _ Client = embed.Embedder(nil)

// Steps is which text steps of the change a candidate is measured at.
type Steps string

const (
	// StepsAll measures a candidate at every step: main's text (version 1), the passages' new
	// context with main's issue text, and the new context with the issue's new text at each
	// candidate length.
	StepsAll Steps = "all"
	// StepsNew measures a candidate at the new text alone, at each candidate length: the setups
	// the model and the length are chosen among.
	StepsNew Steps = "new"
	// StepsNone measures a candidate at no step: the candidate marked current in a run that
	// measures another one alone, where its client only embeds queries for the copy's current
	// vectors.
	StepsNone Steps = "none"
)

// Candidate is one candidate of the comparison, as a --candidate of embed-harness.sh describes it.
type Candidate struct {
	// Name names the candidate in each of its saved runs' labels.
	Name string
	// Kind is the kind of client that embeds for it (ClientKinds).
	Kind string
	// Endpoint, Deployment and QueryDeployment are an azure candidate's: the endpoint's URL, the
	// deployment its passages are embedded through, and the deployment its queries are, "" for
	// the same one.
	Endpoint        string
	Deployment      string
	QueryDeployment string
	// Size is the size its vectors are asked at: 1,536 where the model offers it, else the
	// model's default (RC3).
	Size int
	// TokensPerMinute is the quota of the deployment or endpoint it embeds through. The harness
	// spends the background share of it, as a build's embedding queue does.
	TokensPerMinute int
	// Current marks the one candidate whose client embeds a query for the copy's current vectors:
	// production's model, on its evaluation deployment. The sample's nearest items and both
	// controls read those vectors.
	Current bool
	// Steps is the text steps it is measured at.
	Steps Steps
}

// candidateName is a name a saved run's label can hold: score_set.py takes a label of letters,
// digits, dots, underscores and hyphens, and the harness joins a candidate's name and its step
// with a dot.
var candidateName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// ParseCandidates reads the candidates of a run: one a line, each a candidate as ParseCandidate
// reads one. It refuses a candidate ParseCandidate refuses, a name that repeats, and a list where
// the candidates marked current are not exactly one.
func ParseCandidates(lines string) ([]Candidate, error) {
	var candidates []Candidate
	names := map[string]bool{}
	current := 0
	for _, line := range strings.Split(lines, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		candidate, err := ParseCandidate(line)
		if err != nil {
			return nil, err
		}
		if names[candidate.Name] {
			return nil, fmt.Errorf("candidate %q: expected a name of letters, digits, underscores and hyphens that no other candidate has", line)
		}
		names[candidate.Name] = true
		if candidate.Current {
			current++
		}
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		return nil, errors.New("no candidate is named")
	}
	if current != 1 {
		return nil, fmt.Errorf("%d candidates are marked current=true, and exactly one embeds queries for the copy's current vectors", current)
	}
	return candidates, nil
}

// ParseCandidate reads one candidate: a comma-separated list of key=value pairs, the keys name,
// kind, endpoint, deployment, query_deployment, size, tokens_per_minute, current and steps. It
// refuses a key it does not know or that repeats, a name that is missing or cannot stand in a
// label, a kind ClientKinds does not hold, and a size or a quota that is no positive number.
func ParseCandidate(line string) (Candidate, error) {
	candidate := Candidate{Size: embed.DefaultDimension, Steps: StepsAll}
	seen := map[string]bool{}
	for _, pair := range strings.Split(line, ",") {
		key, value, found := strings.Cut(strings.TrimSpace(pair), "=")
		if !found || seen[key] {
			return Candidate{}, fmt.Errorf("candidate %q: expected key=value pairs, each key once", line)
		}
		seen[key] = true
		var err error
		switch key {
		case "name":
			candidate.Name = value
		case "kind":
			candidate.Kind = value
		case "endpoint":
			candidate.Endpoint = value
		case "deployment":
			candidate.Deployment = value
		case "query_deployment":
			candidate.QueryDeployment = value
		case "size":
			candidate.Size, err = positive(value)
		case "tokens_per_minute":
			candidate.TokensPerMinute, err = positive(value)
		case "current":
			candidate.Current, err = strconv.ParseBool(value)
		case "steps":
			candidate.Steps = Steps(value)
			if candidate.Steps != StepsAll && candidate.Steps != StepsNew && candidate.Steps != StepsNone {
				err = fmt.Errorf("expected %s, %s or %s", StepsAll, StepsNew, StepsNone)
			}
		default:
			return Candidate{}, fmt.Errorf("candidate %q: unknown key %s", line, key)
		}
		if err != nil {
			return Candidate{}, fmt.Errorf("candidate %q: %s: %w", line, key, err)
		}
	}
	if !candidateName.MatchString(candidate.Name) {
		return Candidate{}, fmt.Errorf("candidate %q: expected a name of letters, digits, underscores and hyphens", line)
	}
	if _, known := ClientKinds[candidate.Kind]; !known {
		return Candidate{}, fmt.Errorf("candidate %s: kind %q (expected one of %s)", candidate.Name, candidate.Kind, strings.Join(slices.Sorted(maps.Keys(ClientKinds)), ", "))
	}
	return candidate, nil
}

// positive is value as a whole number above zero.
func positive(value string) (int, error) {
	number, err := strconv.Atoi(value)
	if err != nil || number < 1 {
		return 0, fmt.Errorf("%q is no whole number above zero", value)
	}
	return number, nil
}

// SignIn is what a client signs in to its model service with, which the run supplies: the keyless
// Azure sign-in of an azure candidate. A candidate of another kind reads what its kind needs.
type SignIn struct {
	// AzureTokens hands an azure candidate's client its bearer tokens.
	AzureTokens embed.TokenSource
}

// SignInFromEnvironment is the keyless Azure sign-in the server's own three settings name
// (DISPATCH_AZURE_TENANT_ID, DISPATCH_AZURE_CLIENT_ID and DISPATCH_AZURE_FEDERATED_TOKEN_FILE),
// read through getenv: all three, or none, where no azure candidate can be built. The scripts that
// run a measurement set them from their --azure arguments.
func SignInFromEnvironment(getenv func(string) string) (SignIn, error) {
	tenant, client, tokenFile := getenv("DISPATCH_AZURE_TENANT_ID"), getenv("DISPATCH_AZURE_CLIENT_ID"), getenv("DISPATCH_AZURE_FEDERATED_TOKEN_FILE")
	if tenant == "" && client == "" && tokenFile == "" {
		return SignIn{}, nil
	}
	tokens, err := embed.NewEntraTokenSource(embed.EntraConfig{TenantID: tenant, ClientID: client, TokenFile: tokenFile, Scope: embed.DefaultEntraScope})
	if err != nil {
		return SignIn{}, fmt.Errorf("the keyless Azure sign-in: %w", err)
	}
	return SignIn{AzureTokens: tokens}, nil
}

// ClientKinds is how a candidate's client is built, by the candidate's kind. This is the one place
// the harness reads a candidate's client from: a measurement client of this package is a row
// here, and TestEmbeddingHarness embeds through whatever the row of a candidate's kind builds.
//
// azure is internal/dispatch/embed's own client for a deployment on Azure AI Foundry
// (embed.AzureClient), which sends Cohere's input types for a passage and a query: the client of
// Cohere Embed v4 and, until its measurement client is written against the service's captured
// answers, of Cohere Embed v5.
//
// dev is embed.DevClient, the embedder of a local harness, which hashes words and calls nothing:
// the candidate of a seeded copy run, whose builds embed with it, and of this package's own tests.
var ClientKinds = map[string]func(Candidate, SignIn) (Client, error){
	"azure": func(candidate Candidate, signIn SignIn) (Client, error) {
		if signIn.AzureTokens == nil {
			return nil, errors.New("an azure candidate needs the keyless Azure sign-in (embed-harness.sh's three --azure options)")
		}
		client, err := embed.NewAzure(embed.AzureConfig{
			Endpoint:        candidate.Endpoint,
			Deployment:      candidate.Deployment,
			QueryDeployment: candidate.QueryDeployment,
			Dimensions:      candidate.Size,
			TokensPerMinute: candidate.TokensPerMinute,
			Tokens:          signIn.AzureTokens,
		})
		if err != nil {
			return nil, err
		}
		return client, nil
	},
	"dev": func(candidate Candidate, _ SignIn) (Client, error) {
		return embed.NewDev(candidate.Size), nil
	},
}

// NewClient builds candidate's client (ClientKinds).
func NewClient(candidate Candidate, signIn SignIn) (Client, error) {
	build, known := ClientKinds[candidate.Kind]
	if !known {
		return nil, fmt.Errorf("candidate %s: kind %q", candidate.Name, candidate.Kind)
	}
	client, err := build(candidate, signIn)
	if err != nil {
		return nil, fmt.Errorf("candidate %s: %w", candidate.Name, err)
	}
	return client, nil
}
