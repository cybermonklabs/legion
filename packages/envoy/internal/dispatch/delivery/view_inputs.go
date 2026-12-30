package delivery

// WindowPullRequestsSQL selects the repo, number and sessions of each pull request that was merged in the window, and of
// each one of the repository waitingIn that waited for its deploy at the window's start.
func WindowPullRequestsSQL(from, to, waitingIn string) string {
	return `select pr.repo, pr.number, pr.sessions from delivery_pull_requests pr where pr.merged_at >= ` + from + ` and pr.merged_at < ` + to + `
		union all
		select pr.repo, pr.number, pr.sessions from delivery_pull_requests pr
		` + pullRequestShipJoin("pr") + `
		where lower(pr.repo) = lower(` + waitingIn + `) and pr.merged_at < ` + from + ` and (ship.ship_at is null or ship.ship_at >= ` + from + `)`
}

// CheckedPullRequestsSQL selects the repo and number of each pull request whose checks started in the window.
func CheckedPullRequestsSQL(repo, from, to string) string {
	return `select run.repo, run.pr_number as number from delivery_runs run
		where run.repo = ` + repo + ` and run.kind = '` + string(DeliveryRunKindPRChecks) + `'
			and run.started_at >= ` + from + ` and run.started_at < ` + to + ` and run.pr_number is not null`
}

// WindowRunsSQL selects the repo and run_id of each run that a view of the window can show and that names no pull
// request. A deploy after the window can ship a pull request of the window, so the deploys have no upper bound.
func WindowRunsSQL(repo, from, to string) string {
	return `select run.repo, run.run_id from delivery_runs run
		where run.repo = ` + repo + ` and run.kind = '` + string(DeliveryRunKindDeploy) + `'
			and (run.started_at >= ` + from + ` or coalesce(run.created_at, run.started_at) >= ` + from + `)
		union all
		select run.repo, run.run_id from delivery_runs run
		where run.repo = ` + repo + ` and run.kind = '` + string(DeliveryRunKindPRChecks) + `' and run.pr_number is null
			and run.started_at >= ` + from + ` and run.started_at < ` + to
}
