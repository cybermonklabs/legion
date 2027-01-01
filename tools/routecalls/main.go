// Command routecalls finds the requests that Go tests send to the routes that its input names, and
// puts each request that only sets something up onto a helper that sends the same one.
//
// Run it from tools/, with the input file of the routes and the packages to read:
//
//	go run ./routecalls [-write] -input <file> <package pattern> ...
//
// The patterns are relative to the module that holds the input file. Without -write the run changes
// no file; its report is the same.
//
// The input is JSON. packages gives a short name to each package whose functions the tool may read,
// and a function is named as <short name>.<function> or <short name>.<type>.<method>. routes lists
// the routes, as "METHOD /path/{parameter}". senders lists the functions that send a request and give
// its *httptest.ResponseRecorder: target names the parameter that takes the address, method the
// parameter that takes the method, sends the method of a sender that has no such parameter, and
// header the parameter that holds a header of the caller's own. A sender that gives something else
// requires the success itself. decoders lists the functions that decode such an answer into their
// type argument. helpers lists the functions to move requests onto. What a helper sends, and which
// status it requires, the tool reads in the helper's body. leave lists the files that no run
// changes, by their paths in the module.
//
// Each line of the report is one request: moved or left, its place, its kind and route, and the
// helper or the reason to leave it. A request sets something up where the test requires its success
// and at most uses what it answered. It tests the route where the test looks at another status, at a
// header, at the raw answer or at what the route answered, sends a header of its own, or sends such
// a request to the same route. The rest cannot be judged from the code. The count follows, for each
// folder and version of the API.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "routecalls:", err)
		os.Exit(1)
	}
}

type sender struct {
	Func   string `json:"func"`
	Method string `json:"method"`
	Sends  string `json:"sends"`
	Target string `json:"target"`
	Header string `json:"header"`
}

type input struct {
	Packages map[string]string `json:"packages"`
	Tags     []string          `json:"tags"`
	Routes   []string          `json:"routes"`
	Senders  []sender          `json:"senders"`
	Decoders []string          `json:"decoders"`
	Helpers  []string          `json:"helpers"`
	Leave    []string          `json:"leave"`
}

func run(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("routecalls", flag.ContinueOnError)
	name := flags.String("input", "", "the JSON `file` with the routes, senders and helpers")
	write := flags.Bool("write", false, "write the changed files")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *name == "" || flags.NArg() == 0 {
		return errors.New("name the input file with -input, and at least one package pattern")
	}
	path, err := filepath.Abs(*name)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var in input
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return fmt.Errorf("read %s: %w", *name, err)
	}
	prog, err := load(filepath.Dir(path), in, flags.Args())
	if err != nil {
		return err
	}
	r, err := newReader(prog, in)
	if err != nil {
		return err
	}
	sites := r.judge()
	changed, err := r.move(sites, in.Leave)
	if err != nil {
		return err
	}
	report(stdout, sites)
	if !*write {
		return nil
	}
	for name, text := range changed {
		if err := os.WriteFile(name, text, 0o644); err != nil {
			return err
		}
	}
	return nil
}
