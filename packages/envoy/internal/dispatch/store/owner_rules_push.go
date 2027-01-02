package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerManagesPushSubscriptions enrolls or removes a device of the signed-in person. A device's
// endpoint and keys are rows that no caller may read, and an endpoint that a browser enrolls for
// another person must lose the deliveries still owed to the person who held it before. Two enrollments of one person take
// turns at their row of people, which a request may read and not lock.
const OwnerManagesPushSubscriptions ownerrule.Rule = "manage the signed-in person's push subscriptions"
