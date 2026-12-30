// exits ends while its other threads are in the middle of looks. "exits N" starts itself N times. A trial, no product code.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"time"
)

func main() {
	if len(os.Args) > 1 {
		n, _ := strconv.Atoi(os.Args[1])
		from := time.Now()
		for i := 0; i < n; i++ {
			if err := exec.Command(os.Args[0]).Run(); err != nil {
				fmt.Println("start", i, err)
				os.Exit(1)
			}
		}
		fmt.Printf("%d starts, each ended in the middle of looks: %d us each\n", n, time.Since(from).Microseconds()/int64(n))
		return
	}
	for i := 0; i < 8; i++ {
		go func() {
			for {
				os.Stat("/etc/hosts")
			}
		}()
	}
	time.Sleep(2 * time.Millisecond)
	os.Exit(0)
}
