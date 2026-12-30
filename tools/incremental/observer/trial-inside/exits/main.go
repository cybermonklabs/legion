// exits ends while its other threads are in the middle of looks. "exits N" starts itself N times, "exits N P PROGRAM" a program, P at once. A trial, no product code.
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
		if len(os.Args) > 3 {
			many, _ := strconv.Atoi(os.Args[2])
			bad := make(chan error, many)
			for range many {
				go func() {
					for range n / many {
						if err := exec.Command(os.Args[3]).Run(); err != nil {
							bad <- err
							return
						}
					}
					bad <- nil
				}()
			}
			for range many {
				if err := <-bad; err != nil {
					fmt.Println("a start failed:", err)
					os.Exit(1)
				}
			}
			fmt.Printf("%d starts of %s, %d at once: %d us each\n", n, os.Args[3], many, time.Since(from).Microseconds()/int64(n))
			return
		}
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
