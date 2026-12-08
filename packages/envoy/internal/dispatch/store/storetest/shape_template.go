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

// ServerTemplate finds or makes Open's template, the server's one migrated template, on the
// server serverURL names, for a process that is not a test binary: dispatch-seed's template
// step clones a shape's template from it. It runs Open's own find-or-make path
// (findOrMakeOpenOn: the process's template connection, serverTemplate, buildUnderLock), so the
// template it finds is the one every test process of that server and login clones, and one it
// makes is the one they would make; and the process keeps its hold on the template on that
// connection (openConn) until it exits, as a test binary keeps it. The URL's database is not read:
// the template connection is to the server's postgres database.
//
// ctx bounds the common build path, including migration statements and the wait for the
// build's last sessions. Cancellation ends that work and closes its template connection before
// returning ctx's cause. A successful call keeps the connection and its hold until process exit.
// A test caller supplies a context carrying its test binary's deadline and timeout margin.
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
	if err := lockTemplate(ctx, &openConn.Mutex); err != nil {
		return use, err
	}
	open := openConn.conn
	openConn.Unlock()
	if open != nil {
		if err := lockTemplate(ctx, &open.mu); err != nil {
			return use, err
		}
		held := open.conn.Config()
		open.mu.Unlock()
		if !sameServerTemplateConnection(held, config) {
			return use, fmt.Errorf("the process's template connection is open on %s, and the URL names %s, or another login: that connection answers for its own server and login alone", serverTemplateAddress(open.server, held), use.Server)
		}
	}
	end, bounded := ctx.Deadline()
	began := time.Now()
	name, made, _, err := findOrMakeOpenOn(ctx, server, end, bounded)
	use.Took = time.Since(began)
	if err != nil {
		return use, fmt.Errorf("find or make the migrated template on %s: %w", use.Server, err)
	}
	use.Name, use.Found = name, !made
	return use, nil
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
