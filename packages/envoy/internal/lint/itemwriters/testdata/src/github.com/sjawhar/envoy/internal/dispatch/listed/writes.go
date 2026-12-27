package listed

func listed() string { return "insert into comments (id) values ($1)" }

func stale() {}

func unlisted() string { return "delete from messages where id = $1" }

type first struct{}
type second struct{}

func (first) same() string { return "update asks set body = $1" }

func (second) same() {}
