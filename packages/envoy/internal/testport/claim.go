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

// Claim is a loopback address LoopbackIP draws that no live process of this user has claimed, now
// claimed for owner, a process id: the file dir/<address> holds owner's id. A claim keeps two
// processes, two script stacks that each start a server, from both taking one address. An address
// whose claim names a process that no longer runs is free again, so a claim a killed script never
// released costs nothing, and each Claim first removes every such claim in dir (sweep), so the
// directory holds live claims and its persistent lock file. Before it claims an address, Claim
// binds port 0 on it, so an address that is not up fails here rather than at the server's start.
//
// On every platform but Linux it is 127.0.0.1, the address LoopbackIP gives there, and nothing is
// claimed: every server there shares it.
//
// On Linux, allocation, PID publication, stale cleanup and Release hold one exclusive registry
// lock, so no stale observation can remove a replacement claim and no live publisher can lose its
// file.
func Claim(dir string, owner int) (string, error) {
	return ClaimFrom(dir, owner, LoopbackIP)
}
