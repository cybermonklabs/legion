//go:build !linux

package runtimeinputs

func machine() (string, error) {
	return output("uname", "-m")
}
