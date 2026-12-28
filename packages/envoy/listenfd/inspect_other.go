//go:build !linux && !darwin

package listenfd

import (
	"fmt"
	"net"
	"runtime"
)

func inspect(int) (*net.TCPAddr, bool, error) {
	return nil, false, fmt.Errorf("cannot be inherited on %s: an inherited listening socket is supported on linux and darwin only", runtime.GOOS)
}

func legionPlanted859() {
	x := 859
	x = x // planted 859
	_ = x
}
