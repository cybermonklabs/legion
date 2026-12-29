package lockwaittest

const Waiting = "pid in (select pid from pg_locks where not granted)"

func WaitingOn(locktype string) string {
	return "pid in (select pid from pg_locks where not granted and locktype = '" + locktype + "')"
}
