// Package projectkeys is the one rule of a Dispatch project key and of a list of them, which
// Envoy, Cipher, Dispatch and their clients share: ValidKey reads one key, and Valid and Parse a
// list of at most MaxKeys, the most one broker token names. Pattern, Rule and MaxKeys are
// generated from packages/contracts (generated.go); this file reads them and holds no copy. It
// imports the standard library alone, so a product that reads a key links no other product's
// package through it.
package projectkeys

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var key = regexp.MustCompile(Pattern)

// ValidKey reports whether k is one whole project key. A reader of one key, and an operator's set
// with no bound on its size, holds a key to the rule through it rather than through a list.
func ValidKey(k string) bool { return key.MatchString(k) }

// Parse reads a list of projects as a token's form parameter, its stored claim and
// AGENT_SECRETS_PROJECTS all spell it: project keys separated by white space. It answers the keys
// sorted, each once, and nil for a blank list. A key that is not a project key, a key named twice
// and a list of more than MaxKeys are refused, naming the rule, so a list that is not one is never
// read as some part of it.
func Parse(raw string) ([]string, error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil, nil
	}
	if len(fields) > MaxKeys {
		return nil, fmt.Errorf("%d projects are named, and a token names at most %d", len(fields), MaxKeys)
	}
	for _, k := range fields {
		if !ValidKey(k) {
			return nil, fmt.Errorf("%q is not a project key: %s", k, Rule)
		}
	}
	slices.Sort(fields)
	for i := 1; i < len(fields); i++ {
		if fields[i] == fields[i-1] {
			return nil, fmt.Errorf("%s is named twice, and a list names each project once", fields[i])
		}
	}
	return fields, nil
}

// Valid holds a list to exactly what Parse answers: at most MaxKeys project keys, sorted, each
// once. It is how a reader of a list it did not parse itself, such as an introspection answer,
// refuses one no exchange could have minted.
func Valid(keys []string) error {
	if len(keys) > MaxKeys {
		return fmt.Errorf("%d projects are named, and a token names at most %d", len(keys), MaxKeys)
	}
	for i, k := range keys {
		if !ValidKey(k) {
			return fmt.Errorf("%q is not a project key: %s", k, Rule)
		}
		if i > 0 && k <= keys[i-1] {
			return fmt.Errorf("the projects %q and %q are not sorted and named once each", keys[i-1], k)
		}
	}
	return nil
}
