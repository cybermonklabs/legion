//go:build eventstorelive

// Package testclickhouse is the rig of the event store's live acceptance: a running docker compose
// project of ClickHouse replicas and their Keeper, whose services it stops, kills, starts, removes
// and runs commands in, and on whose replicas it makes the store as production does: production's
// settings profiles, users and grants, the events database as a Replicated database, and the
// store's schema file applied by the schema loader's user. It is the only package of this module
// outside the other container rigs that drives docker.
package testclickhouse

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Stack is one running compose project.
type Stack struct {
	project string
	file    string
	// profiles are the compose profiles every call names, so a service of one of them is found.
	profiles []string
}

// Open is the running project of the compose file at file, with profiles.
func Open(project, file string, profiles ...string) *Stack {
	return &Stack{project: project, file: file, profiles: profiles}
}

func (s *Stack) compose(args ...string) (string, error) {
	command := []string{"compose", "-p", s.project, "-f", s.file}
	for _, profile := range s.profiles {
		command = append(command, "--profile", profile)
	}
	out, err := exec.Command("docker", append(command, args...)...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker compose %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// Address is the host address, host:port, that the service's port is published on.
func (s *Stack) Address(service, port string) (string, error) {
	return s.compose("port", service, port)
}

// Start starts a stopped service.
func (s *Stack) Start(service string) error {
	_, err := s.compose("start", service)
	return err
}

// Create starts a service of a profile, creating its container unless one exists.
func (s *Stack) Create(service string) error {
	_, err := s.compose("up", "-d", "--no-recreate", service)
	return err
}

// Stop stops a service as a shutdown does, and Kill with SIGKILL, as a crashed node.
func (s *Stack) Stop(service string) error {
	_, err := s.compose("stop", service)
	return err
}

func (s *Stack) Kill(service string) error {
	_, err := s.compose("kill", service)
	return err
}

// Exists reports whether the service has a container, running or not.
func (s *Stack) Exists(service string) (bool, error) {
	ids, err := s.compose("ps", "-a", "-q", service)
	return ids != "", err
}

// Remove stops the service and removes its container.
func (s *Stack) Remove(service string) error {
	_, err := s.compose("rm", "-s", "-f", service)
	return err
}

// Exec runs command in the service's running container, with env's NAME=value pairs set, and
// returns its output.
func (s *Stack) Exec(service string, env []string, command ...string) (string, error) {
	args := []string{"exec", "-T"}
	for _, pair := range env {
		args = append(args, "-e", pair)
	}
	return s.compose(append(append(args, service), command...)...)
}

// Login is a ClickHouse user and its password.
type Login struct{ User, Password string }

// The users of production's users file that the store's acceptance runs as: the writer's, and the
// schema loader's, which applies the store's schema file.
const (
	WriterUser = "events_writer"
	SchemaUser = "ts_schema"
)

// Error is a request a replica refused: its HTTP status, the exception code of
// X-ClickHouse-Exception-Code (0 for none), and the answer.
type Error struct {
	Status string
	Code   int
	Detail string
}

func (e *Error) Error() string { return e.Status + ": " + e.Detail }

var client = &http.Client{Timeout: 3 * time.Minute}

// Query sends body to the replica at address, an http:// URL, as login, with params in the URL.
func Query(address string, login Login, params url.Values, body string) (string, error) {
	endpoint := address + "/"
	if params != nil {
		endpoint += "?" + params.Encode()
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	if err != nil {
		return "", err
	}
	req.SetBasicAuth(login.User, login.Password)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		code, _ := strconv.Atoi(resp.Header.Get("X-ClickHouse-Exception-Code"))
		return "", &Error{Status: resp.Status, Code: code, Detail: strings.TrimSpace(string(answer))}
	}
	return strings.TrimSpace(string(answer)), nil
}

// CreateUsers makes production's settings profiles and users anew on the replica at address, the
// writer's and the schema loader's under the passwords given, each with production's grants.
func CreateUsers(address string, admin Login, writerPassword, schemaPassword string) error {
	for _, statement := range []string{
		"DROP USER IF EXISTS " + WriterUser,
		"DROP USER IF EXISTS " + SchemaUser,
		"DROP SETTINGS PROFILE IF EXISTS events_writer",
		"DROP SETTINGS PROFILE IF EXISTS ts_schema",
		"CREATE SETTINGS PROFILE events_writer SETTINGS max_execution_time = 3600, max_memory_usage = 24000000000, database_replicated_allow_only_replicated_engine = 1 CONST, insert_allow_materialized_columns = 0 CONST",
		"CREATE SETTINGS PROFILE ts_schema SETTINGS max_threads = 2, max_memory_usage = 2000000000 MIN 1 MAX 4000000000, max_execution_time = 600 MIN 1 MAX 1800, database_replicated_allow_only_replicated_engine = 1 CONST",
		"CREATE USER " + WriterUser + " IDENTIFIED BY '" + writerPassword + "' SETTINGS PROFILE 'events_writer'",
		"CREATE USER " + SchemaUser + " IDENTIFIED BY '" + schemaPassword + "' SETTINGS PROFILE 'ts_schema'",
		// The store syncs the replica it reads (SYSTEM SYNC REPLICA ... LIGHTWEIGHT) on each table it
		// reads, before it reads; it reads events.gaps_accepted, an operator's waivers, and never
		// writes it.
		"GRANT SELECT, INSERT, SYSTEM SYNC REPLICA ON events.bus TO " + WriterUser,
		"GRANT SELECT, INSERT, SYSTEM SYNC REPLICA ON events.gaps TO " + WriterUser,
		"GRANT SELECT, INSERT, SYSTEM SYNC REPLICA ON events.bus_accounted TO " + WriterUser,
		"GRANT SELECT, SYSTEM SYNC REPLICA ON events.gaps_accepted TO " + WriterUser,
		"GRANT SELECT, CREATE TABLE, CREATE VIEW, ALTER ADD COLUMN, ALTER MODIFY COLUMN, ALTER SETTINGS ON transcripts.* TO " + SchemaUser,
		"GRANT SELECT, CREATE TABLE, CREATE VIEW, DROP VIEW ON events.* TO " + SchemaUser,
	} {
		if _, err := Query(address, admin, nil, statement); err != nil {
			return fmt.Errorf("%s on %s: %w", statement, address, err)
		}
	}
	return nil
}

// CreateDatabase creates the events database on the replica at address as production makes it, a
// Replicated database whose Keeper path is path, under the replica's {shard} and {replica} macros,
// and waits until it holds every table its other replicas hold.
func CreateDatabase(address string, admin Login, path string) error {
	for _, statement := range []string{
		"CREATE DATABASE events ENGINE = Replicated('" + path + "', '{shard}', '{replica}')",
		"SYSTEM SYNC DATABASE REPLICA events",
	} {
		if _, err := Query(address, admin, nil, statement); err != nil {
			return fmt.Errorf("%s on %s: %w", statement, address, err)
		}
	}
	return nil
}

// LoadSchema applies statements, the store's schema file, to the replica at address as the schema
// loader, twice: every deploy applies the file again over the tables it made, so the second pass
// must change nothing and fail on nothing.
func LoadSchema(address string, schema Login, statements []string) error {
	for pass := 1; pass <= 2; pass++ {
		for _, statement := range statements {
			if _, err := Query(address, schema, url.Values{"distributed_ddl_task_timeout": {"120"}}, statement); err != nil {
				return fmt.Errorf("schema pass %d as %s on %s: %w\n%s", pass, schema.User, address, err, statement)
			}
		}
	}
	return nil
}
