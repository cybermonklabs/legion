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
// <probe>/<generation>. A grant held to the daemon's projects names only the fixed names of
// DaemonConsumers' table (WithinProjects), so the auth service hands the CONNECT's connection name
// in, and WithinProjects grants that one generation's calls beside the fixed ones. Which fixed
// names a generation may belong to is the held scope's own table of the daemon's consumers
// (newHeldScope), so this file reads no project or kind.

// daemonGeneration is a generation as a connection's name carries it: a consumernames.FreshName
// suffix, consumernames.FreshSuffixLength letters and digits, and nothing else.
var daemonGeneration = regexp.MustCompile("^[0-9A-Za-z]{" + strconv.Itoa(consumernames.FreshSuffixLength) + "}$")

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

// generationOf cuts connection at its last '/' into the name before it and the generation after
// it, and is false for a connection that holds no '/' or whose part after the last one is no
// consumernames.FreshName suffix. A generation holds no '/', so a connection is a generation of a
// name exactly when it is that name, '/', and a generation.
func generationOf(connection string) (name, generation string, ok bool) {
	i := strings.LastIndexByte(connection, '/')
	if i < 0 || !daemonGeneration.MatchString(connection[i+1:]) {
		return "", "", false
	}
	return connection[:i], connection[i+1:], true
}
