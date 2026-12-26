package store

// OwnerJudgesCheckStanding reads the deploys, pull requests, CI records and branch commits that
// the checks of an issue its caller sees are compared with, solely to compute whether each pass
// stands. It covers only a repository that a project the caller sees opens. The answer is the
// judgement, its reason, roles and visible results, with no field of a row the caller may not read.
const OwnerJudgesCheckStanding OwnerRule = "judge whether the passes of a visible issue's checks stand"
