//go:build testhooks

package routing

import "github.com/sjawhar/envoy/internal/dispatch/platform/keyset"

// Page is the page that the request asks for of a list whose policy declares its orders (Policy.Orders): its
// rows are read from behind Page.After, and keyset.Cut gives the address of the next page. It is nil where
// the query names its page in the list's own form (Policy.OwnPage).
func (chain *Chain) Page() *keyset.Page { return chain.of().Page }
