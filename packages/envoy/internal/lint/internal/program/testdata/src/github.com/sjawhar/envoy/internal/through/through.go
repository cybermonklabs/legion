// Package through holds a function for each way a body can change what a parameter reaches, or
// hand it on, and the forms that change nothing its caller holds.
package through // want `through aliased 0: writes` `through iface 0: opens context.Context` `through method 0: writes` `through opened 0: opens sort.Strings` `through returned 0: returns` `through stored 0: writes` `through value 0: writes` `through viaHelper 0: writes`

import (
	"context"

	"github.com/sjawhar/envoy/internal/through/helpers"
)

type call struct {
	fields *fields
	key    string
	labels []string
}

type fields struct{ rank *string }

var global []string

// viaHelper hands its labels to a function of another package that writes an element.
func viaHelper(c call) { helpers.Fill(c.labels) }

// aliased writes through a local that holds the same pointer as its parameter's field.
func aliased(c call) {
	f := c.fields
	*f.rank = "first"
}

// ownCopy writes a field of its own copy of the struct, which its caller does not see.
func ownCopy(c call) { c.key = "other" }

// method calls a method that writes through its receiver.
func method(c *helpers.Counter) { c.Bump() }

// reader calls a method that only reads its receiver.
func reader(c *helpers.Counter) int { return c.Get() }

// opened hands its labels on to a function that hands them outside the module.
func opened(c call) { helpers.Sort(c.labels) }

// iface calls a method of an interface.
func iface(ctx context.Context) { <-ctx.Done() }

// returned answers what a function of another package returns of its labels.
func returned(c call) []string { return helpers.Keep(c.labels) }

// stored stores its labels in a package-level variable.
func stored(c call) { global = c.labels }

// value hands its labels to a call of a func value.
func value(c call, f func([]string)) { f(c.labels) }

// counted reads its labels' length alone.
func counted(c call) int { return helpers.Read(c.labels) }
