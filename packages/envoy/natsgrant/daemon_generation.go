package natsgrant

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/consumernames"
)

// A Legion daemon on fresh consumer names gives each creation of each of its durable consumers a
// physical name of its own, legion-go-<P>-<kind>~<generation>, and makes every call on it on a
// connection named for that generation, legion-go-<P>-<kind>/<generation>. It names each creation
// of a Dispatch consumer's probe the same way: <probe>~<generation>, on a connection named
// <probe>/<generation>. Each such connection name may end in one build token, a space and
// legion@<commit> with a whole commit id, as the daemon names each connection of its own
// (DaemonConnectionName). A grant held to the daemon's projects names only the fixed names of
// DaemonConsumers' table (WithinProjects), so the auth service hands the CONNECT's connection name
// in, and WithinProjects grants that one generation's calls beside the fixed ones. Which fixed
// names a generation may belong to is the held scope's own table of the daemon's consumers
// (newHeldScope), so this file reads no project or kind.

// daemonGeneration is a generation as a connection's name carries it: a consumernames.FreshName
// suffix, consumernames.FreshSuffixLength letters and digits, and nothing else.
var daemonGeneration = regexp.MustCompile("^[0-9A-Za-z]{" + strconv.Itoa(consumernames.FreshSuffixLength) + "}$")

// A daemon's build token after a connection's name is buildToken, one space and legion@, then a
// whole commit id, commitLength lower-case hex digits (wholeCommit).
const (
	buildToken   = " legion@"
	commitLength = 40
)

// DaemonConnectionName is the one rule a Legion daemon names a connection by, and the one the held
// grant reads past (withoutBuild): name, then buildToken and commit when commit is a whole commit
// id (wholeCommit), else name alone, a build nothing stamped.
func DaemonConnectionName(name, commit string) string {
	if !wholeCommit(commit) {
		return name
	}
	return name + buildToken + commit
}

// wholeCommit reports whether commit is a whole commit id, commitLength lower-case hex digits: the
// only form of a build a connection name carries.
func wholeCommit(commit string) bool {
	if len(commit) != commitLength {
		return false
	}
	for i := range len(commit) {
		if c := commit[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// DaemonGenerationConnection is the name of the connection a daemon makes every call on physical
// on: for a fresh name <name>~<generation>, cut at its last '~' (consumernames.LogicalOf),
// <name>/<generation>. A fixed name holds no '~' and is no generation, so the connection of a
// fixed name is the name itself.
func DaemonGenerationConnection(physical string) string {
	name := consumernames.LogicalOf(physical)
	if name == physical {
		return physical
	}
	return name + "/" + physical[len(name)+1:]
}

// generationOf reads connection before its build token, when it ends in exactly one
// (withoutBuild), then cuts it at its last '/' into the name before it and the generation after
// it. It is false for a connection that holds no '/' or whose part after the last one is no
// consumernames.FreshName suffix, and so for any text after the generation but one build token:
// a second token, a token whose commit is no whole commit id, any other word, a space, a tab. A
// generation holds no '/', so a connection is a generation of a name exactly when it is that
// name, '/', and a generation, with or without one build token after it.
func generationOf(connection string) (name, generation string, ok bool) {
	connection = withoutBuild(connection)
	i := strings.LastIndexByte(connection, '/')
	if i < 0 || !daemonGeneration.MatchString(connection[i+1:]) {
		return "", "", false
	}
	return connection[:i], connection[i+1:], true
}

// withoutBuild is connection before its build token when it ends in one, buildToken and a whole
// commit id (wholeCommit), as DaemonConnectionName writes it, and connection itself otherwise.
func withoutBuild(connection string) string {
	i := len(connection) - len(buildToken) - commitLength
	if i < 0 || connection[i:i+len(buildToken)] != buildToken || !wholeCommit(connection[i+len(buildToken):]) {
		return connection
	}
	return connection[:i]
}
