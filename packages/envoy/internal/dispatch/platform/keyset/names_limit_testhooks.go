//go:build testhooks

package keyset

// NamesLimit reports whether the request says how many rows the page holds.
func (p Page) NamesLimit() bool { return p.query.Has(limitKey) }
