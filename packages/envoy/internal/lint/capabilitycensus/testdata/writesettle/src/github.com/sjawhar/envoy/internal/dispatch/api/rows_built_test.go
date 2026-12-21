package api

import "context"

// A test alone hands a read of the steps a rewrite.
var _ = WithStepRewrite(context.Background(), func(query string) string { return query })
