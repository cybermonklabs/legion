package cancel

//lockwaits:exempt ["calls.go", "recordAttempt", "with held as ( select repo, source_guid from merge_group_cancel_events", "a lock inside a larger statement, ahead of the write or the read it guards"]
//lockwaits:exempt ["calls.go", "RecordAttempt", "with held as ( select repo, source_guid from merge_group_cancel_events", "a lock inside a larger statement, ahead of the write or the read it guards"]
