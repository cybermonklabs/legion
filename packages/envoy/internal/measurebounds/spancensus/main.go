package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

var scopeDirs = []string{"packages/envoy/internal/bus/"}

const envoyPrefix = "packages/envoy/"

func main() {
	repo := flag.String("repo", ".", "path of a clone of cybermonklabs/legion")
	commit := flag.String("commit", "", "commit to read the census at")
	wrappersMode := flag.Bool("wrappers", false, "print the wrappers (P6) instead of the census")
	defaultsMode := flag.Bool("defaults", false, "print the default-bearing APIs (D1-D5) and their setters instead of the census")
	flag.Parse()
	if *commit == "" {
		fail("census: -commit is required")
	}
	if *wrappersMode && *defaultsMode {
		fail("census: -wrappers and -defaults are two modes: give one")
	}

	dirs, pkgs := parsePackages(readCommit(*repo, *commit))
	for _, d := range dirs {
		pkgs[d].analyze()
	}
	if *wrappersMode {
		printWrappers(dirs, pkgs)
		return
	}
	table, err := newDefaultTable(dirs, pkgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "census: %v at %s\n", err, *commit)
		os.Exit(2)
	}
	if *defaultsMode {
		printDefaults(table)
		return
	}
	printCensus(dirs, pkgs, table)
}

// readCommit reads the .go files of the scope directories at commit, and
// exits 2 when the commit's go.mod requires a nats.go other than the version
// whose lines P23 and the defaults D1 through D4 name.
func readCommit(repo, commit string) ([]string, map[string][]byte) {
	var paths []string
	for _, n := range lsTree(repo, commit) {
		if strings.HasSuffix(n, ".go") && inScopeDir(n) {
			paths = append(paths, n)
		}
	}
	blobs := catFile(repo, commit, append(paths[:len(paths):len(paths)], goModPath))
	if pin := natsPin(blobs[goModPath]); pin != natsVersion {
		if pin == "" {
			pin = "no version"
		}
		fmt.Fprintf(os.Stderr, "census: %s at %s requires %s %s, not %s, the version whose lines P23 and the defaults D1-D4 name\n",
			goModPath, commit, natsPath, pin, natsVersion)
		os.Exit(2)
	}
	return paths, blobs
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

func inScopeDir(p string) bool {
	for _, d := range scopeDirs {
		if strings.HasPrefix(p, d) {
			return true
		}
	}
	return false
}

func lsTree(repo, commit string) []string {
	args := append([]string{"-C", repo, "ls-tree", "-r", "-z", "--name-only", commit, "--"}, scopeDirs...)
	cmd := exec.Command("git", args...)
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		fail("census: git ls-tree: %v", err)
	}
	var names []string
	for _, n := range strings.Split(string(b), "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	return names
}

func catFile(repo, commit string, paths []string) map[string][]byte {
	cmd := exec.Command("git", "-C", repo, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		fail("census: %v", err)
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		fail("census: %v", err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fail("census: git cat-file: %v", err)
	}
	go func() {
		bw := bufio.NewWriter(in)
		for _, p := range paths {
			fmt.Fprintf(bw, "%s:%s\n", commit, p)
		}
		bw.Flush()
		in.Close()
	}()
	r := bufio.NewReaderSize(outPipe, 1<<20)
	blobs := make(map[string][]byte, len(paths))
	for _, p := range paths {
		hdr, err := r.ReadString('\n')
		if err != nil {
			fail("census: git cat-file: %v", err)
		}
		fs := strings.Fields(hdr)
		if len(fs) != 3 || fs[1] != "blob" {
			fail("census: git cat-file %s:%s: %q", commit, p, strings.TrimSpace(hdr))
		}
		size, err := strconv.Atoi(fs[2])
		if err != nil {
			fail("census: git cat-file: %q", hdr)
		}
		buf := make([]byte, size+1)
		if _, err := io.ReadFull(r, buf); err != nil {
			fail("census: git cat-file: %v", err)
		}
		blobs[p] = buf[:size]
	}
	if err := cmd.Wait(); err != nil {
		fail("census: git cat-file: %v", err)
	}
	return blobs
}
