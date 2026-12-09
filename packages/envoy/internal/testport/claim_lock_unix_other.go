//go:build unix && (!linux || android)

package testport

// lockClaims takes no lock here. Off Linux, Android included (it builds _linux files, but its
// runtime.GOOS is android), ClaimFrom gives 127.0.0.1 before it touches the registry, so no claim
// is published or swept for Release to be ordered with. Not every such platform has flock:
// golang.org/x/sys/unix declares no Flock for AIX.
func lockClaims(dir string) (func(), error) {
	return func() {}, nil
}
