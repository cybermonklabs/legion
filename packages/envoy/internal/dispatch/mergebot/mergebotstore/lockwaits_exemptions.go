package mergebotstore

//lockwaits:exempt ["discard.go", "DiscardStaging", "select discarded_at is not null,ended_at is not null from merge_bot_stagings where repo=$1 and id=$2 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["landing.go", "FailLanding", "select landing_failure from merge_bot_stagings where repo=$1 and id=$2 and ended_at is null for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["landing.go", "IntendMerge", "with authority as ( select s.repo,s.id from merge_bot_stagings s", "a lock inside a larger statement, ahead of the write or the read it guards"]
//lockwaits:exempt ["landing.go", "updateMerge", "from merge_bot_merges where id=$1 and staging is not null for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["runner_events.go", "lockRunnerPosition", "select stream_sequence, stream_id from merge_bot_runner_event_positions where durable = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["staging.go", "StartStaging", "select id from merge_bot_stagings where repo=$1 and ended_at is null for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["staging.go", "StartStaging", "where d.repo=$1 for share of d,p,j", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["staging.go", "transition", "select ended_at from merge_bot_stagings where repo=$1 and id=$2 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["staging_half_facts.go", "RetireStagingHalf", "select halves,consumed_halves,members from merge_bot_stagings", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["staging_half_facts.go", "RetireStagingHalf", "select xmin::text from pull_request_heads where repo=$1 and number=$2 for share", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["staging_halves.go", "consumeStartedHalfTx", "select halves,consumed_halves,members from merge_bot_stagings", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["store.go", "RecordGroup", "select judgement from merge_bot_judgements where repo = $1 for update", "a row lock whose answer its caller reads"]
