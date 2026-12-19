// Package hooks is the processor's hook list: the file the deployment gives it at the path
// ENVOY_INTAKE_HOOK_LIST names (the key hooks.json of the ConfigMap envoy-intake-processor-hooks),
// with each GitHub hook that delivers to webhook intake, its kind, its owner, its webhook id, for
// the installation's one App its App id, installations and the Cipher profile entry that sweeps it
// (R12). It is a setting and not code because the hooks of private repositories are no text for
// this public repository, and because the App is the one the installation configures, whose name
// and id no code fixes; its tests use example hooks.
package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
)

// ListSetting is the processor's setting that names the hook list file.
const ListSetting = "ENVOY_INTAKE_HOOK_LIST"

// hookIDLimit bounds the hook id used in sweep leases and other store keys.
const hookIDLimit = 32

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

// Hook is one entry of the list.
type Hook struct {
	// Kind is the hook's kind.
	Kind Kind `json:"kind"`
	// Owner is the App's slug for an App's webhook, the owner/name of a repository for a
	// repository's hook and the organization's login for an organization's.
	Owner string `json:"owner"`
	// ID is GitHub's id of the hook, the webhook id, as X-GitHub-Hook-ID carries it: the key a
	// stored delivery's hook is looked up by (Lookup) and a sweep's lease is named by.
	// Parse refuses an empty id or one longer than 32 bytes.
	ID string `json:"id"`
	// AppID is an App's id, as X-GitHub-Hook-Installation-Target-ID carries it on a delivery of
	// the App's webhook; empty for a repository's or an organization's hook. It never takes ID's
	// place.
	AppID string `json:"app_id,omitempty"`
	// Profile is the Cipher profile entry whose grant sweeps the hook.
	Profile string `json:"profile"`
	// Installations is an App's installations, from each account's login, as GitHub spells it, to
	// its positive int64 installation id: the installation an installation token's call goes under.
	// The processor keeps its calls and backoff (the keys calls.<installation>.<loop> and
	// backoff.<installation> of envoy_intake_state), and gives read grants to the accounts whose
	// covered repositories it reads. Required and nonempty for an App's entry; empty for a
	// repository's or an organization's hook.
	Installations map[string]int64 `json:"installations,omitempty"`
}

// String names the entry in a refusal: its owner, its kind and its webhook id.
func (h Hook) String() string {
	return fmt.Sprintf("%q of kind %q, webhook id %q", h.Owner, h.Kind, h.ID)
}

// List is the hook list, in the file's order.
type List []Hook

// Lookup is the entry whose webhook id is id, as X-GitHub-Hook-ID carries it: the processor looks
// up a stored delivery's hook on the list with it (the count of deliveries from unlisted hooks,
// the admin port's /admin/hooks/<hook>/deliveries). An App id never matches, also where it equals
// another entry's webhook id.
func (l List) Lookup(id string) (Hook, bool) {
	for _, hook := range l {
		if hook.ID == id {
			return hook, true
		}
	}
	return Hook{}, false
}

// Parse reads a hook list file's bytes: one JSON object {"hooks": [<hook>, ...]}, each member under
// its name and no other, and nothing after it but white space. It refuses an entry of a kind Kinds
// does not name, an empty hook id or one over 32 bytes, an App's entry with no app_id, no profile
// or no installations, or an installation id that is not a positive int64, naming the entry.
func Parse(data []byte) (List, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file struct {
		Hooks []struct {
			Hook
			// Decode the map after the entry's identity, so type errors name the entry too.
			Installations json.RawMessage `json:"installations"`
		} `json:"hooks"`
	}
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("intake hooks: the hook list does not read as {\"hooks\": [{kind, owner, id, app_id, profile, installations}, ...]}: %w", err)
	}
	// The decoder stops at the end of the object, before the white space after it, so whatever
	// follows that white space is a second value, a stray bracket or a word alike, as the broker's
	// profiles file reads it (internal/cipher/policy/profilesfile.go).
	if rest := bytes.TrimLeft(data[decoder.InputOffset():], " \t\r\n"); len(rest) > 0 {
		return nil, fmt.Errorf("intake hooks: the hook list goes on after its one JSON object, at offset %d", len(data)-len(rest))
	}
	var list List
	if file.Hooks != nil {
		list = make(List, len(file.Hooks))
	}
	for i, entry := range file.Hooks {
		hook := entry.Hook
		switch {
		case !slices.Contains(Kinds(), hook.Kind):
			return nil, fmt.Errorf("intake hooks: entry %d of the hook list, %s, is of no kind a hook list names (%v)", i+1, hook, Kinds())
		case hook.ID == "":
			return nil, fmt.Errorf("intake hooks: entry %d of the hook list, %s, has no webhook id", i+1, hook)
		case len(hook.ID) > hookIDLimit:
			return nil, fmt.Errorf("intake hooks: entry %d of the hook list, %s, has a webhook id over %d bytes", i+1, hook, hookIDLimit)
		case hook.Kind == App && hook.AppID == "":
			return nil, fmt.Errorf("intake hooks: entry %d of the hook list, %s, is an App's with no app_id", i+1, hook)
		case hook.Kind == App && hook.Profile == "":
			return nil, fmt.Errorf("intake hooks: entry %d of the hook list, %s, is an App's with no profile", i+1, hook)
		}
		if len(entry.Installations) > 0 {
			if err := json.Unmarshal(entry.Installations, &hook.Installations); err != nil {
				return nil, fmt.Errorf("intake hooks: entry %d of the hook list, %s, has installations that are not a map of positive int64 ids: %w", i+1, hook, err)
			}
		}
		if hook.Kind == App && len(hook.Installations) == 0 {
			return nil, fmt.Errorf("intake hooks: entry %d of the hook list, %s, is an App's with no installations", i+1, hook)
		}
		for account, installation := range hook.Installations {
			if installation <= 0 {
				return nil, fmt.Errorf("intake hooks: entry %d of the hook list, %s, has a non-positive id in installations for account %q: %d", i+1, hook, account, installation)
			}
		}
		list[i] = hook
	}
	return list, nil
}

// Load reads the hook list file at path (Parse).
func Load(path string) (List, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("intake hooks: read the hook list: %w", err)
	}
	list, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%w (%s)", err, path)
	}
	return list, nil
}
