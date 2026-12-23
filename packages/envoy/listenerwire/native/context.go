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

// The zero value names no owner and no generation on purpose, so Check refuses it: only
// NewContextAuthority makes an authority.
type ContextAuthority struct {
	scope             string
	readOnly          bool
	projects          []string
	owner             string
	bindingGeneration uint64
	made              bool
}

func NewContextAuthority(scope string, readOnly bool, projects []string, owner string, bindingGeneration uint64) ContextAuthority {
	return ContextAuthority{scope: scope, readOnly: readOnly, projects: slices.Clone(projects), owner: owner, bindingGeneration: bindingGeneration, made: true}
}

func (a ContextAuthority) Scope() string { return a.scope }

func (a ContextAuthority) ReadOnly() bool { return a.readOnly }

func (a ContextAuthority) Projects() []string { return slices.Clone(a.projects) }

func (a ContextAuthority) Owner() string { return a.owner }

func (a ContextAuthority) BindingGeneration() uint64 { return a.bindingGeneration }

func ValidContextOwner(owner string) bool {
	return contextOwnerPattern.MatchString(owner)
}

func ContextID(sid string, a ContextAuthority) (string, error) {
	a.projects = slices.Compact(slices.Sorted(slices.Values(a.projects)))
	text, err := ContextText(sid, a)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:]), nil
}

// Check refuses a binding generation past JSONSequenceMax because TypeScript cannot hold it
// exactly.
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
