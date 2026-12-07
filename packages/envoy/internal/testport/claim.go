package testport

import (
	"os"
	"path/filepath"
	"strconv"
)

// ClaimDir is the directory every claim of this user is a file in: one fixed path, read from no
// variable, so two stacks whose environments differ (a script runs natsd under `env -i`, and a
// run sets TMPDIR to a directory of its own) still see each other's claims. It is in the shared
// /tmp, so Claim uses it only as a directory of this user's, which no other user may enter.
func ClaimDir() string {
	return filepath.Join("/tmp", "legion-loopback-hosts-"+strconv.Itoa(os.Getuid()))
}
