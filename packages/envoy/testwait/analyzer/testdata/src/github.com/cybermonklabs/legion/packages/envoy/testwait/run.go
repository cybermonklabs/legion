package testwait

import "testing"

func Run(m *testing.M) int { return m.Run() }

func bypass(m *testing.M) int {
	return m.Run() // want "use testwait.Run"
}
