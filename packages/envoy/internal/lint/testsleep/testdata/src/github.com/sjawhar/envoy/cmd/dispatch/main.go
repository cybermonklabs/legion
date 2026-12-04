// Command dispatch is the server.
package main

import "time"

func main() {
	time.Sleep(time.Millisecond) // allowed: the server's own code is no test helper
}
