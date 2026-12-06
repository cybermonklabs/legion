package storetest

import (
	"net/url"
	"os"
	"os/exec"
)

// PostgresCommand is a command of tool, a PostgreSQL client such as pg_dump, pg_restore or psql,
// over the database at, which it is given as its first argument, --dbname, without the URL's
// password, and the password in PGPASSWORD, as packages/envoy/scripts/lib/pg-url.sh hands a URL to
// one, so no argument shows it; args follow.
func PostgresCommand(at *url.URL, tool string, args ...string) *exec.Cmd {
	withoutPassword := *at
	var environment []string
	if password, ok := at.User.Password(); ok {
		withoutPassword.User = url.User(at.User.Username())
		environment = append(environment, "PGPASSWORD="+password)
	}
	command := exec.Command(tool, append([]string{"--dbname=" + withoutPassword.String()}, args...)...)
	command.Env = append(os.Environ(), environment...)
	return command
}
