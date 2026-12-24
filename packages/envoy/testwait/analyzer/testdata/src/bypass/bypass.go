package bypass

import gotest "testing"

type testMain = gotest.M

type local struct{}

func (local) Run() int { return 0 }

func simulate(m *testMain) {
	m.Run() // want "use testwait.Run"
	alias := m
	_ = alias.Run       // want "use testwait.Run"
	_ = (*gotest.M).Run // want "use testwait.Run"
	_ = local{}.Run
}
