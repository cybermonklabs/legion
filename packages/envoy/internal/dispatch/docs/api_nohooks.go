//go:build !testhooks

package docs

// hookAPI is empty: the production build declares none of the methods only Dispatch's test hooks
// call. The testhooks build's twin lists them.
type hookAPI interface{}
