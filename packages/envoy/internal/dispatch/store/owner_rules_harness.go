package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerReadsHarnessRun reads the one open harness run whose bearer hash a call to Dispatch's MCP
// server presents, or whose tool the request runs: its kind, its ask or definition, its session, its
// grant and its rewrite basis, and the agent token that grant names, to judge whether the run may
// still act. It gives access to no other run and returns no bearer hash.
const OwnerReadsHarnessRun ownerrule.Rule = "authenticate a harness run's bearer and read its grant"

// OwnerRecordsHarnessRunResult writes only the result of the open harness run whose tool the
// request runs, once: what its Rewrite applied or the definitions its Define recorded.
const OwnerRecordsHarnessRunResult ownerrule.Rule = "record what a harness run's tool wrote"
