package pgx

type Batch struct{}

type QueuedQuery struct {
	SQL string
	Fn  func() error
}

func (*Batch) Queue(query string, arguments ...any) *QueuedQuery {
	return &QueuedQuery{SQL: query}
}

func (q *QueuedQuery) Exec(fn func() error) {
	q.Fn = fn
}
