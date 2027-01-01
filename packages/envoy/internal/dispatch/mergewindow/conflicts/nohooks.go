//go:build !testhooks

package conflicts

type workerHooks struct{}

func (workerHooks) runBeforeBaseEntered(Request) {}

func (workerHooks) runAfterPut(int, bool) {}

type repositoryHooks struct{}

func (repositoryHooks) runBeforeRepack() {}

func (repositoryHooks) runBeforeBaseMove(string) {}

func (repositoryHooks) runBeforeRemerge(string) {}
