package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerJudgesCredential reads the current generation of a person's sign-ins and their membership, on the transaction that the
// answer has to hold for. The handler learns whether the sign-in still stands, and nothing of what was read.
const OwnerJudgesCredential ownerrule.Rule = "judge whether the credential that the work runs on still stands"
