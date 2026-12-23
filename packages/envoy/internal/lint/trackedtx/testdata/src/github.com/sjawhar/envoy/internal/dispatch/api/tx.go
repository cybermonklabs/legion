package api

type trackedTx struct{ name string }

func begin() trackedTx {
	return trackedTx{name: "another package's type of the same name"}
}
