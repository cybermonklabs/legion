package planted

import (
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func opens() error { return store.Open() }

func takes() error { return store.TransactScoped(nil, nil, treelock.Exclusive(), func() {}) }
