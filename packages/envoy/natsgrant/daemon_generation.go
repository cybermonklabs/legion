package natsgrant

import (
	"regexp"
	"strings"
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

// daemonGeneration is a generation as a connection's name carries it: the NUID form, the 22
// letters and digits nuid.Next writes, and nothing else.
var daemonGeneration = regexp.MustCompile(`^[A-Za-z0-9]{22}$`)

// DaemonGenerationConnection is the name of the connection a daemon makes every call on physical
// on: for a fresh name <name>~<generation>, cut at its last '~', <name>/<generation>. A fixed
// name holds no '~' and is no generation, so the connection of a fixed name is the name itself.
func DaemonGenerationConnection(physical string) string {
	i := strings.LastIndex(physical, "~")
	if i < 0 {
		return physical
	}
	return physical[:i] + "/" + physical[i+1:]
}

// generationOf is the fresh name of name that connection is named for, name~<generation>, and
// false for a connection that is no generation of name: it must be exactly name, '/', and a
// generation in NUID form.
func generationOf(name, connection string) (string, bool) {
	generation, ok := strings.CutPrefix(connection, name+"/")
	if !ok || !daemonGeneration.MatchString(generation) {
		return "", false
	}
	return name + "~" + generation, true
}
