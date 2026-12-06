package storetest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ServerTemplateUse is what ServerTemplate answers of the server's migrated template: its name,
// the server's host and port or socket directory and port (never the credential the URL carries),
// whether the template was found rather than made, and how long the look, or the build, took.
type ServerTemplateUse struct {
	Name   string
	Server string
	Found  bool
	Took   time.Duration
}

// ServerTemplate finds or makes Open's template, the server's one migrated template (INFRA-7309
// R1), on the server serverURL names, for a process that is not a test binary: dispatch-seed's
// template step clones a shape's template from it. It runs Open's own find-or-make path
// (findOrMakeOpenOn: the process's template connection, serverTemplate, buildUnderLock), so the
// template it finds is the one every test process of that server and login clones, and one it
// makes is the one they would make; and the process keeps its hold on the template on that
// connection (openConn) until it exits, as a test binary keeps it. The URL's database is not read:
// the template connection is to the server's postgres database.
//
// ctx's deadline is the end each bounded wait of the path takes (the connect, the wait for the
// build lock, the migrate's connects), in place of a test binary's -timeout less testwait's
// margin, which a process outside go test does not have. ctx's end returns the call at once with
// ctx's cause, and leaves the path to the process's exit, which closes its connections. A process
// that calls it parses flag.CommandLine first, with no arguments where its own flags are on a flag
// set of its own: the build's wait for its last sessions (endSessionsOn) reads its bound through
// testwait.MainGiveUpAt, which parses flag.CommandLine where nothing has, and would exit 2 on an
// argument it does not define.
//
// It refuses a server or a login other than those the process's template connection is already
// open on, since that connection answers for its own (templateConnection), and a URL that does not
// parse, in words that quote none of it.
func ServerTemplate(ctx context.Context, serverURL string) (ServerTemplateUse, error) {
	server, err := url.Parse(serverURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		return ServerTemplateUse{}, errors.New("the server's URL does not parse")
	}
	config, err := pgx.ParseConfig(databaseURL(*server, "postgres"))
	if err != nil {
		// ParseConfig errors can also carry credentials; quote none of the input.
		return ServerTemplateUse{}, errors.New("the server's connection settings are invalid")
	}
	use := ServerTemplateUse{Server: serverTemplateAddress(*server, config)}
	openConn.Lock()
	open := openConn.conn
	openConn.Unlock()
	if open != nil {
		open.mu.Lock()
		held := open.conn.Config()
		open.mu.Unlock()
		if !sameServerTemplateConnection(held, config) {
			return use, fmt.Errorf("the process's template connection is open on %s, and the URL names %s, or another login: that connection answers for its own server and login alone", serverTemplateAddress(open.server, held), use.Server)
		}
	}
	end, bounded := ctx.Deadline()
	type answer struct {
		name string
		made bool
		err  error
	}
	answered := make(chan answer, 1)
	began := time.Now()
	go func() {
		name, made, _, err := findOrMakeOpenOn(server, end, bounded)
		answered <- answer{name, made, err}
	}()
	select {
	case got := <-answered:
		use.Took = time.Since(began)
		if got.err != nil {
			return use, got.err
		}
		use.Name, use.Found = got.name, !got.made
		return use, nil
	case <-ctx.Done():
		use.Took = time.Since(began)
		return use, fmt.Errorf("find or make the migrated template on %s: %w", use.Server, context.Cause(ctx))
	}
}

// serverTemplateAddress names the effective host pgx reads, with the port where the URL supplies
// one, without its login, database or other query parameters.
func serverTemplateAddress(server url.URL, config *pgx.ConnConfig) string {
	if server.Port() != "" || server.Query().Has("port") {
		return net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port)))
	}
	if strings.Contains(config.Host, ":") {
		return "[" + config.Host + "]"
	}
	return config.Host
}

// sameServerTemplateConnection compares pgx's effective endpoints and login, including query
// overrides and defaults. TLS fallbacks to the same endpoint do not name a different server.
func sameServerTemplateConnection(first, second *pgx.ConnConfig) bool {
	if first.User != second.User {
		return false
	}
	firstHost, firstPort := first.Host, first.Port
	secondHost, secondPort := second.Host, second.Port
	firstIndex, secondIndex := 0, 0
	for {
		if firstHost != secondHost || firstPort != secondPort {
			return false
		}
		for firstIndex < len(first.Fallbacks) && first.Fallbacks[firstIndex].Host == firstHost && first.Fallbacks[firstIndex].Port == firstPort {
			firstIndex++
		}
		for secondIndex < len(second.Fallbacks) && second.Fallbacks[secondIndex].Host == secondHost && second.Fallbacks[secondIndex].Port == secondPort {
			secondIndex++
		}
		if firstIndex == len(first.Fallbacks) || secondIndex == len(second.Fallbacks) {
			return firstIndex == len(first.Fallbacks) && secondIndex == len(second.Fallbacks)
		}
		firstHost, firstPort = first.Fallbacks[firstIndex].Host, first.Fallbacks[firstIndex].Port
		secondHost, secondPort = second.Fallbacks[secondIndex].Host, second.Fallbacks[secondIndex].Port
	}
}
