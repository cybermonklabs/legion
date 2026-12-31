package lockwaittest

const Waiting = "pid in (select pid from pg_locks where not granted)"

const CountWaiting = "select count(*) from pg_stat_activity where datname = current_database() and " + Waiting

func WaitingOn(locktype string) string {
	return "pid in (select pid from pg_locks where not granted and locktype = '" + locktype + "')"
}
