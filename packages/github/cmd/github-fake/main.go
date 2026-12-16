// Command github-fake serves internal/githubfake's fake GitHub on an address, for a test or a rig
// that runs the gateway or the broker as a process of its own. It takes the App's key from a file,
// so the process under test can sign the JWTs the fake verifies with the same key, and a fixture
// of the installations, repositories and answers to serve. It prints one line,
// "github-fake: listening on <URL>", once it serves the fixture, and serves until SIGINT or SIGTERM.
package main

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/sjawhar/legion/github/internal/githubfake"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// fixture is what -fixture names: the fake's installations, repositories, compares, jobs and
// bodies, each as the Server method of the same name takes it.
type fixture struct {
	Installations []struct {
		ID           int64             `json:"id"`
		Account      string            `json:"account"`
		Permissions  map[string]string `json:"permissions"`
		Repositories []string          `json:"repositories"`
	} `json:"installations"`
	Repositories []struct {
		Owner   string `json:"owner"`
		Name    string `json:"name"`
		ID      int64  `json:"id"`
		Private bool   `json:"private"`
	} `json:"repositories"`
	Compares []struct {
		Base string          `json:"base"`
		Head string          `json:"head"`
		Body json.RawMessage `json:"body"`
	} `json:"compares"`
	Jobs []struct {
		Owner  string `json:"owner"`
		Repo   string `json:"repo"`
		ID     int64  `json:"id"`
		Status string `json:"status"`
		Log    string `json:"log"`
	} `json:"jobs"`
	Bodies []struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Status int             `json:"status"`
		Header http.Header     `json:"header"`
		Body   json.RawMessage `json:"body"`
	} `json:"bodies"`
}

func (f *fixture) apply(s *githubfake.Server) {
	for _, r := range f.Repositories {
		s.SetRepository(r.Owner, r.Name, r.ID, r.Private)
	}
	for _, in := range f.Installations {
		s.SetInstallation(in.ID, in.Account, in.Permissions, in.Repositories...)
	}
	for _, c := range f.Compares {
		s.SetCommitCompare(c.Base, c.Head, c.Body)
	}
	for _, j := range f.Jobs {
		s.SetJob(j.Owner, j.Repo, j.ID, j.Status, []byte(j.Log))
	}
	for _, b := range f.Bodies {
		s.SetBody(b.Method, b.Path, b.Status, b.Header, b.Body)
	}
}

// run serves until ctx ends and answers the exit status: 0 after ctx ended, 2 for a flag, key or
// fixture it refuses, 1 when it cannot listen.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("github-fake", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", "127.0.0.1:0", "the address to serve on")
	appID := flags.String("app-id", "1", "the id of the App whose JWTs the fake takes")
	keyFile := flags.String("app-key-file", "", "a PEM file of the App's RSA private key, PKCS #1 or PKCS #8 (required)")
	fixtureFile := flags.String("fixture", "", "a JSON file of the installations, repositories, compares, jobs and bodies to serve")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "github-fake: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	if *keyFile == "" {
		fmt.Fprintln(stderr, "github-fake: -app-key-file is required")
		return 2
	}
	key, err := readKey(*keyFile)
	if err != nil {
		fmt.Fprintf(stderr, "github-fake: -app-key-file: %v\n", err)
		return 2
	}
	var f fixture
	if *fixtureFile != "" {
		if err := readFixture(*fixtureFile, &f); err != nil {
			fmt.Fprintf(stderr, "github-fake: -fixture: %v\n", err)
			return 2
		}
	}
	s, err := githubfake.Serve(*listen, githubfake.WithAppID(*appID), githubfake.WithAppKey(key))
	if err != nil {
		fmt.Fprintf(stderr, "github-fake: %v\n", err)
		return 1
	}
	defer s.Close()
	f.apply(s)
	fmt.Fprintf(stdout, "github-fake: listening on %s\n", s.URL())
	<-ctx.Done()
	return 0
}

func readKey(path string) (*rsa.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, errors.New("holds no PEM block")
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		return x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, err
		}
		key, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("holds a private key that is not RSA")
		}
		return key, nil
	}
	return nil, fmt.Errorf("holds a PEM block of type %q, not an RSA private key", block.Type)
}

func readFixture(path string, f *fixture) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	return decoder.Decode(f)
}
