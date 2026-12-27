package cievents

//lockwaits:exempt ["jobs.go", "applyWorkflowJob", "from ci_workflow_jobs where job_id = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["runs.go", "lockRun", "from ci_check_runs where check_run_id = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["statuses.go", "lockStatus", "from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2 and context = $3 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["suites.go", "lockSuite", "from ci_check_suites where check_suite_id = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["workflow_runs.go", "lockAttempt", "from ci_workflow_runs where run_id = $1 and run_attempt = $2 for update", "a row lock whose answer its caller reads"]
