//go:build testhooks

package keyset

// NamesLimit reports whether the request says how many rows the page holds.
func (p Page) NamesLimit() bool { return p.query.Has(limitKey) }

// OpenedIn reports whether the page was opened in order.
func (p Page) OpenedIn(order Order) bool { return p.order.Name == order.Name }
