// Package through holds a function for each way a body can change what a parameter reaches, or
// hand it on, and the forms that change nothing its caller holds.
package through // want `through aliased 0: writes` `through clipped 0: opens slices.Clip@0 own=string returns$` `through cloned 0: opens bytes.Clone@0 own=byte$` `through errorText 0: opens error.Error@-1 marks=error\{Error\}$` `through fieldsOf 0: returns$` `through formatted 0: opens fmt.Errorf@1 own=github.com/sjawhar/envoy/internal/through/helpers.Counter$` `through iface 0: opens context.Context.Done@-1 marks=context.Context\{Deadline Done Err Value\}$` `through method 0: writes` `through opened 0: opens sort.Strings@0 own=string$` `through pointed 0: returns$` `through returned 0: returns` `through scannedInto 0: opens fmt.Sscan@1 own=string$` `through stored 0: writes` `through throughFieldsOf 0: writes$` `through throughHeld 0: writes` `through throughPointed 0: writes$` `through throughPointedAtOnce 0: writes$` `through throughWrapped 0: writes` `through trimmed 0: opens bytes.TrimSpace@0 own=byte returns$` `through valued 0: opens context.WithValue@0 marks=context.Context\{Deadline Done Err Value\} others=string returns$` `through valued 1: opens context.WithValue@2 own=string returns$` `through value 0: writes` `through viaHelper 0: writes` `through wrappedError 0: opens fmt.Errorf@1 marks=error\{Error\} returns$` `through wrapped.Unwrap -1: returns` `type call: objects=github.com/sjawhar/envoy/internal/through.fields,string$` `type fields: objects=string$` `type held: objects=string$` `type pair: objects=string$` `type sourced: marks=~github.com/sjawhar/envoy/internal/through.source\{state\}$` `type wrapped: marks=error\{Error\} methods=github.com/sjawhar/envoy/internal/through.wrapped.Unwrap$`

import (
	"bytes"
	"context"
	"fmt"
	"slices"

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

// errorText calls the Error method of the error it is handed, whose dynamic type the summary
// cannot tell.
func errorText(err error) string { return err.Error() }

// returned answers what a function of another package returns of its labels.
func returned(c call) []string { return helpers.Keep(c.labels) }

// stored stores its labels in a package-level variable.
func stored(c call) { global = c.labels }

// value hands its labels to a call of a func value.
func value(c call, f func([]string)) { f(c.labels) }

// counted reads its labels' length alone.
func counted(c call) int { return helpers.Read(c.labels) }

// held is a value a body makes that holds its parameter's rank.
type held struct {
	key  string
	rank *string
}

// heldMap stores its rank in a map it makes, which writes only the map.
func heldMap(c call) {
	ranks := map[string]*string{}
	ranks[c.key] = c.fields.rank
}

// heldField writes a field of a value it makes that holds its rank.
func heldField(c call) {
	h := &held{rank: c.fields.rank}
	h.key = "other"
}

// throughHeld writes its rank through a value it makes that holds it.
func throughHeld(c call) {
	h := &held{rank: c.fields.rank}
	*h.rank = "first"
}

// scannedAside scans into a field of a value it makes beside its rank, which holds the rank below
// its own storage, deeper than a *string reaches.
func scannedAside(c call) {
	h := &held{rank: c.fields.rank}
	fmt.Sscan("other", &h.key)
}

// scannedInto scans into its rank.
func scannedInto(c call) {
	fmt.Sscan("other", c.fields.rank)
}

// formatted formats a counter, whose methods fmt.Errorf can run, and returns the error, which
// holds no counter.
func formatted(c *helpers.Counter) error {
	return fmt.Errorf("counter %v", c)
}

// pair is a value a body makes with a field that holds its parameter's rank and one that holds
// none of it.
type pair struct {
	rank, other *string
}

// pairAside writes through the field of a value it makes that holds none of its rank.
func pairAside(c call) {
	p := pair{rank: c.fields.rank}
	p.other = new(string)
	*p.other = "other"
}

// scannedPair scans into the field of a value it makes that holds none of its rank, as
// unauthorizedCloseRefusal scans into its step.
func scannedPair(c call) {
	p := pair{rank: c.fields.rank}
	fmt.Sscan("other", &p.other)
}

// wrappedLabel writes the label of the wrapper a function makes over its rank, which a
// *helpers.Wrapper holds only below its own storage.
func wrappedLabel(c call) {
	w := helpers.Wrap(c.fields.rank)
	w.Label = "other"
}

// throughWrapped writes its rank through the wrapper a function makes over it.
func throughWrapped(c call) {
	w := helpers.Wrap(c.fields.rank)
	*w.Rank = "first"
}

// wrapped is an error that holds another, whose values can be of any type an error's can.
type wrapped struct{ err error }

func (w wrapped) Unwrap() error { return w.err }

// source is an interface with an unexported method, which only a type of this package can declare.
type source interface{ state() string }

// sourced holds a source.
type sourced struct{ s source }

// clipped answers its labels through slices.Clip, which the table of outside results says holds
// them.
func clipped(c call) []string { return slices.Clip(c.labels) }

// cloned answers a copy of its bytes through bytes.Clone, which the table says holds none of them,
// though its type could.
func cloned(raw []byte) []byte { return bytes.Clone(raw) }

// trimmed answers its bytes through bytes.TrimSpace, which no entry names, so its type says it can
// hold them.
func trimmed(raw []byte) []byte { return bytes.TrimSpace(raw) }

// valueKey is the key valued keeps its rank under.
type valueKey struct{}

// valued answers a context that keeps its rank: an interface, whose value can be of a type the
// callee makes that holds it.
func valued(ctx context.Context, c call) context.Context {
	return context.WithValue(ctx, valueKey{}, c.fields.rank)
}

// wrappedError answers an error that wraps err with %w, which the table says fmt.Errorf holds,
// where formatted's counter, formatted with %v and no error, it does not.
func wrappedError(err error) error { return fmt.Errorf("wrapped: %w", err) }

// pointed answers the pointer pp points to.
func pointed(pp **string) *string { return *pp }

// throughPointed writes its string through what pointed answers of a pointer to it, which holds
// the string nearer below it than the pointer does.
func throughPointed(p *string) {
	pp := &p
	r := pointed(pp)
	*r = "pointed"
}

// throughPointedAtOnce writes its string through what pointed answers, which no variable holds.
func throughPointedAtOnce(p *string) {
	pp := &p
	*pointed(pp) = "pointed"
}

// fieldsOf answers the fields it is handed.
func fieldsOf(f *fields) *fields { return f }

// throughFieldsOf writes its rank through the address of the rank of what fieldsOf answers of it.
func throughFieldsOf(f *fields) {
	rank := &fieldsOf(f).rank
	*rank = nil
}
