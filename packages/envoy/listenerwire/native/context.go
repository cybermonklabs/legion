package native

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"
)

// ContextAuthority is what a context id binds beside its session: the scope, read_only and
// projects of the token answer, the session's owner ("" where it has none) and its binding
// generation (0 where it has no binding). Only NewContextAuthority makes one. The zero value names
// no owner and no generation on purpose, so Check, and with it ContextID, ContextText and every
// encoder that takes an authority, refuses it. The TypeScript twin is EnvoyContextAuthority in
// packages/contracts (src/envoy-native-context.ts).
type ContextAuthority struct {
	scope             string
	readOnly          bool
	projects          []string
	owner             string
	bindingGeneration uint64
	made              bool
}

// NewContextAuthority is the authority of scope, readOnly, projects, owner and bindingGeneration,
// holding its own copy of projects. It checks no value: Check refuses an invalid one.
func NewContextAuthority(scope string, readOnly bool, projects []string, owner string, bindingGeneration uint64) ContextAuthority {
	return ContextAuthority{scope: scope, readOnly: readOnly, projects: slices.Clone(projects), owner: owner, bindingGeneration: bindingGeneration, made: true}
}

// Scope is the token answer's canonical scope.
func (a ContextAuthority) Scope() string { return a.scope }

// ReadOnly is the token answer's read_only.
func (a ContextAuthority) ReadOnly() bool { return a.readOnly }

// Projects is a copy of the token answer's projects.
func (a ContextAuthority) Projects() []string { return slices.Clone(a.projects) }

// Owner is the session's owner, "" where it has none.
func (a ContextAuthority) Owner() string { return a.owner }

// BindingGeneration is the session's binding generation, 0 where it has no binding.
func (a ContextAuthority) BindingGeneration() uint64 { return a.bindingGeneration }

// ValidContextOwner reports whether owner is a session's owner: 1 to ContextOwnerMaxBytes bytes of
// lowercase ASCII letters, digits and '-' (contextOwnerPattern). The TypeScript twin is
// isContextOwner.
func ValidContextOwner(owner string) bool {
	return contextOwnerPattern.MatchString(owner)
}

// ContextID is the id of a session's authorization context: lowercase hexadecimal SHA-256 of the
// UTF-8 JSON text of ["envoy-context-v1", sid, scope, read_only, projects, owner,
// binding_generation], with projects each once and in bytewise order. Every member but sid comes
// from the token answer. The text is what ECMAScript's JSON.stringify writes for that array, the
// rule of contextId in packages/contracts (src/envoy-native-context.ts): encoding/json writes other
// text, since it escapes <, >, & and U+2028 and U+2029, so the array is written here by hand
// (AppendJSONString). It refuses what ContextText refuses. fixtures/envoy-native/context.json
// holds both languages to the same ids.
func ContextID(sid string, a ContextAuthority) (string, error) {
	a.projects = slices.Compact(slices.Sorted(slices.Values(a.projects)))
	text, err := ContextText(sid, a)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:]), nil
}

// Check refuses an authority NewContextAuthority did not make, an owner that is neither "" nor
// ValidContextOwner's, and a binding generation past JSONSequenceMax, which TypeScript cannot hold
// exactly: every rule of an authority but its text's UTF-8, which ContextText checks with sid.
func (a ContextAuthority) Check() error {
	switch {
	case !a.made:
		return errors.New("native: a context authority that NewContextAuthority did not make names no owner and binding generation")
	case a.owner != "" && !ValidContextOwner(a.owner):
		return fmt.Errorf("native: a context names an owner that is not 1 to %d bytes of [a-z0-9-]: %q", ContextOwnerMaxBytes, a.owner)
	case a.bindingGeneration > JSONSequenceMax:
		return fmt.Errorf("native: a context names binding generation %d, past %d", a.bindingGeneration, uint64(JSONSequenceMax))
	}
	return nil
}

// ContextText is the text ContextID hashes, with projects in the order given, which a context's
// authority parts hold. It refuses what Check refuses, and text that is not UTF-8.
func ContextText(sid string, a ContextAuthority) ([]byte, error) {
	if err := a.Check(); err != nil {
		return nil, err
	}
	for _, texts := range [2][]string{{sid, a.scope}, a.projects} {
		for _, text := range texts {
			if !utf8.ValidString(text) {
				return nil, fmt.Errorf("native: a context names text that is not UTF-8: %q", text)
			}
		}
	}
	text := []byte{'['}
	text = AppendJSONString(text, ContextDomain)
	text = append(text, ',')
	text = AppendJSONString(text, sid)
	text = append(text, ',')
	text = AppendJSONString(text, a.scope)
	text = append(text, ',')
	text = strconv.AppendBool(text, a.readOnly)
	text = append(text, ',', '[')
	for i, project := range a.projects {
		if i > 0 {
			text = append(text, ',')
		}
		text = AppendJSONString(text, project)
	}
	text = append(text, ']', ',')
	text = AppendJSONString(text, a.owner)
	text = append(text, ',')
	text = strconv.AppendUint(text, a.bindingGeneration, 10)
	return append(text, ']'), nil
}
