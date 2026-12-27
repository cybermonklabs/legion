// Command plant prints what each of its two packages was built with.
package main

import (
	"fmt"

	"github.com/google/shlex"
)

func main() { fmt.Println("own", own, "foreign", shlex.Planted) }
