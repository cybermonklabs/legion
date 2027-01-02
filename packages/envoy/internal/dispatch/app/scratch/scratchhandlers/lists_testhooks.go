//go:build testhooks

package scratchhandlers

import "github.com/sjawhar/envoy/internal/dispatch/platform/keyset"

// ByName is the order of a list of made-up names. A fixed order is the list's only one, which no query
// names.
func ByName(fixed bool) keyset.Order {
	return keyset.Order{Name: "name", Fixed: fixed, Columns: []keyset.Column{{SQL: "t.name", Type: keyset.Text}}}
}

// PageOfNames is the page of the names, and the address of the next one.
func PageOfNames(page keyset.Page, names []string) ([]string, *string) {
	return keyset.Sort(page, names, func(name string) keyset.Place { return keyset.Place{keyset.TextValue(name)} })
}
