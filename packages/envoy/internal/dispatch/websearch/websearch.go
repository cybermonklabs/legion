// Package websearch searches the web for the command bar, through the search provider the
// operator configured. A provider is one file holding its own request and answer and one
// Register call; nothing outside that file names it.
package websearch

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

// Result is one page a search found: its title, its address and the text the provider gives for
// it, the excerpts or cited text it carries rather than the page itself.
type Result struct {
	Title string `json:"title"`
	URL   string `json:"url"`
	Text  string `json:"text"`
}

// Provider searches the web for a query and answers the pages it found, most relevant first.
type Provider interface {
	Search(ctx context.Context, query string) ([]Result, error)
}

// Config is what a provider is built from: the settings the operator set for it, and the command
// bar's own model group, which the kind that searches through the model needs.
type Config struct {
	// Kind names the provider; Kinds lists the kinds a build holds.
	Kind string
	// Endpoint is the service's base URL; a provider with a default of its own takes that where
	// the operator set none.
	Endpoint string
	// Key reads the provider's credential on each call, so a rotation needs no restart; nil where
	// the operator named no key file. New wraps it: a key that is blank or cannot be read sends no
	// search and answers ErrUnavailable.
	Key func(context.Context) (string, error)
	// Model is the command bar's model group, for a provider that searches through the model
	// itself; its ID is empty where the server has no model. New wraps its token as it wraps Key.
	Model agentloop.Model
	// HTTP is the client every call of the provider makes; nil takes one with SearchTime. New
	// gives each provider a copy that follows no redirect, so a redirect answers as a failed
	// search and neither the key nor the query reaches the host it names.
	HTTP *http.Client
}

// SearchTime bounds one search, its connection and its answer together.
const SearchTime = 20 * time.Second

// ErrUnavailable is a search the server cannot make: a key that is blank or cannot be read, or a
// service that answers that it serves no search, such as a model endpoint that refuses the search
// tool. A server whose provider answers it says it has no web search and keeps working.
var ErrUnavailable = errors.New("websearch: this server has no web search")

// ErrNoKind is a configuration that names a kind no build holds.
var ErrNoKind = errors.New("websearch: no provider of this kind")

var builders = map[string]func(Config) (Provider, error){}

// Register binds a kind to the function that builds it. A provider file holds one call of it, as
// a package-level var, and nothing else registers that kind. Registering a kind twice panics,
// since a build cannot hold two providers of one name.
func Register(kind string, build func(Config) (Provider, error)) struct{} {
	if _, taken := builders[kind]; taken {
		panic("websearch: the kind " + kind + " is registered twice")
	}
	builders[kind] = build
	return struct{}{}
}

// Kinds names every registered kind, in order.
func Kinds() []string {
	return slices.Sorted(maps.Keys(builders))
}

// New builds the provider the configuration names. A kind no build holds answers ErrNoKind and
// names the kinds it holds.
func New(cfg Config) (Provider, error) {
	kind := strings.TrimSpace(cfg.Kind)
	build, known := builders[kind]
	if !known {
		return nil, fmt.Errorf("%w: %q is no search provider, which are %s", ErrNoKind, kind, strings.Join(Kinds(), ", "))
	}
	cfg.Kind = kind
	client := http.Client{Timeout: SearchTime}
	if cfg.HTTP != nil {
		client = *cfg.HTTP
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.HTTP = &client
	cfg.Key = keyed(cfg.Key)
	cfg.Model.Endpoint.Token = keyed(cfg.Model.Endpoint.Token)
	return build(cfg)
}

func keyed(read func(context.Context) (string, error)) func(context.Context) (string, error) {
	if read == nil {
		return nil
	}
	return func(ctx context.Context) (string, error) {
		key, err := read(ctx)
		switch key = strings.TrimSpace(key); {
		case err != nil:
			return "", fmt.Errorf("%w: the key cannot be read: %w", ErrUnavailable, err)
		case key == "":
			return "", fmt.Errorf("%w: the key is empty", ErrUnavailable)
		}
		return key, nil
	}
}
