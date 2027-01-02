package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerJudgesCredential reads the sign-in or the token that a request came with, on the transaction that the answer has to
// hold for. It answers whether the credential still stands, and none of what it read.
const OwnerJudgesCredential ownerrule.Rule = "judge whether the request's own credential still stands"
