package store

type Tx interface{ Commit() error }

type step func() error

type trackedTx struct {
	Tx
	before step
}

func beforeCommitOf() step { return nil }

func newTrackedTx(tx Tx) *trackedTx {
	return &trackedTx{Tx: tx, before: beforeCommitOf()}
}

func begin(tx Tx) Tx {
	return &trackedTx{Tx: tx} // want `^trackedtx: a trackedTx is built by newTrackedTx alone`
}

var unused = trackedTx{} // want `^trackedtx: a trackedTx is built by newTrackedTx alone`

func each(tx Tx) []trackedTx {
	return []trackedTx{{Tx: tx}} // want `^trackedtx: a trackedTx is built by newTrackedTx alone`
}

func (t *trackedTx) newTrackedTx(tx Tx) *trackedTx {
	return &trackedTx{Tx: tx, before: t.before} // want `^trackedtx: a trackedTx is built by newTrackedTx alone`
}
