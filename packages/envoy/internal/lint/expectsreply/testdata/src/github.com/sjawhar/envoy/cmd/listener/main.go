// Command listener reads every value.
package main

import (
	"fmt"

	"github.com/sjawhar/envoy/listenerwire"
)

func main() {
	fmt.Println(listenerwire.ExpectsReplyNone) // allowed: the listener is no path of the Dispatch server
}
