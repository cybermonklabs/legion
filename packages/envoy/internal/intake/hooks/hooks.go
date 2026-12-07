// Package hooks is the processor's hook list: the file the deployment gives it at the path
// ENVOY_INTAKE_HOOK_LIST names (the key hooks.json of the ConfigMap envoy-intake-processor-hooks),
// with each GitHub hook that delivers to webhook intake, its kind, its owner, its id and the Cipher
// profile entry that sweeps it (R12 of dispatch://INFRA-8421). It is a setting and not code because
// the hooks of private repositories are no text for this public repository; its tests use example
// hooks.
package hooks

import "errors"

// errNotBuilt is what each reader of the list answers until the list is read.
var errNotBuilt = errors.New("intake hooks: the hook list is not read yet")

// ListSetting is the processor's setting that names the hook list file.
const ListSetting = "ENVOY_INTAKE_HOOK_LIST"

// Kind is the kind of a GitHub hook: an App's webhook, a repository's hook or an organization's.
type Kind string

// The kinds a hook list can name. Only the App's has a sweep at this head.
const (
	App          Kind = "app"
	Repository   Kind = "repository"
	Organization Kind = "organization"
)

// Kinds is every kind a hook list can name, so a test that walks them covers a kind added later.
func Kinds() []Kind { return []Kind{App, Repository, Organization} }

// LegionEnvoy is the one App whose webhook this build sweeps: every delivery the listener logged
// in the sample of 2026-12-07 came from it.
const LegionEnvoy = "legion-envoy"

// Hook is one entry of the list.
type Hook struct {
	// Kind is the hook's kind.
	Kind Kind `json:"kind"`
	// Owner is the App's slug for an App's webhook, the owner/name of a repository for a
	// repository's hook and the organization's login for an organization's.
	Owner string `json:"owner"`
	// ID is GitHub's id of the hook, as X-GitHub-Hook-ID carries it.
	ID string `json:"id"`
	// Profile is the Cipher profile entry whose grant sweeps the hook.
	Profile string `json:"profile"`
}

// List is the hook list, in the file's order.
type List []Hook

// Parse reads a hook list file's bytes: {"hooks": [<hook>, ...]}. It refuses an entry of a kind
// Kinds does not name, naming the entry.
func Parse(data []byte) (List, error) { return nil, errNotBuilt }

// Load reads the hook list file at path (Parse).
func Load(path string) (List, error) { return nil, errNotBuilt }
