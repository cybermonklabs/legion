package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func parentCommand() (string, error) {
	out, err := exec.Command("/bin/ps", "-o", "ucomm=", "-p", strconv.Itoa(os.Getppid())).Output()
	if err != nil {
		return "", fmt.Errorf("ps of the parent process: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}
