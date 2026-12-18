package mergebot

// EntriesJobName is the name of ci.yaml's job group-entries. It runs on the first attempt of a
// merge group in which a job failed, once ci-ok has posted, and names the entries behind each
// failed target; it decides nothing. mergebotgithub.RunFailuresOf, the one rule by which the bot,
// ci-ok's excuse step (merge-bot-check untouched) and merge-bot-check entries read a run's
// failures, leaves it out, so its conclusion changes no cause and no verdict.
// .github/scripts/ci-route.test.sh holds ci.yaml's name for the job equal to this one.
const EntriesJobName = "Name the entries behind each failed target"
