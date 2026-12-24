package testport

import (
	"os"
	"path/filepath"
	"strconv"
)

func ClaimDir() string {
	return filepath.Join("/tmp", "legion-loopback-hosts-"+strconv.Itoa(os.Getuid()))
}

func Claim(dir string, owner int) (string, error) {
	return ClaimFrom(dir, owner, LoopbackIP)
}
