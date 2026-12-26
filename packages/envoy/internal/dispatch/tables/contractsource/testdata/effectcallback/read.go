package effectcallback

var db Executor

func ReadLabel() {
	_ = db.Exec(nil, "SELECT label FROM entries")
}
