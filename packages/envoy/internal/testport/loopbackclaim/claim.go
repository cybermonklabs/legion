// Package loopbackclaim lets test processes claim distinct loopback addresses.
package loopbackclaim

import (
	"os"
	"path/filepath"
	"strconv"

	"github.com/sjawhar/envoy/internal/testport/testloopback"
)

// ClaimDir is the directory every claim of this user is a file in: one fixed path, read from no
// variable, so two stacks whose environments differ (a script runs natsd under `env -i`, and a
// run sets TMPDIR to a directory of its own) still see each other's claims. It is in the shared
// /tmp, so Claim uses it only as a directory of this user's, which no other user may enter.
func ClaimDir() string {
	return filepath.Join("/tmp", "legion-loopback-hosts-"+strconv.Itoa(os.Getuid()))
}

// Claim is a loopback address testloopback.LoopbackIP draws that no live process of this user has claimed, now
// claimed for owner, a process id: the file dir/<address> holds its positive canonical decimal PID
// followed by one newline. A claim keeps two processes, two script stacks that each start a
// server, from both taking one address. An address whose record is abandoned or whose owner no
// longer runs is free again, so a stopped or failed script costs nothing, and each Claim first
// removes every such claim in dir (sweep). Before it claims an address, Claim binds port 0 on it,
// so an address that is not up fails here and names itself rather than at the server's start.
//
// Off Linux, including on Android, it is 127.0.0.1, the address testloopback.LoopbackIP gives there, and nothing
// is claimed: every server there shares it.
//
// On Linux, each read, write and removal of a claim in dir holds an exclusive flock(2) on dir,
// which every claim, sweep and release of this package takes: two processes that meet one stale
// claim at once cannot both take its address.
func Claim(dir string, owner int) (string, error) {
	return ClaimFrom(dir, owner, testloopback.LoopbackIP)
}
