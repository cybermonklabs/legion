package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerRecordsSessionUse records a verified or writer-named credential's use before content is
// written. A caller must update the session's cumulative use even when it cannot read that session.
const OwnerRecordsSessionUse ownerrule.Rule = "record a credential's use of a session before content"
