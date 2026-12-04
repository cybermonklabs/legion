package dispatchstack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// The launcher's output, which its callers read: packages/dispatch/e2e's harness-launcher.ts (and
// through it the stack pool, global setup, dispatch:local and the docs media harness) reads its
// standard output, and the shell callers (docs/site/media/broker/rig.sh, the skill-scenarios rig,
// the scripts under scripts/e2e) read its manifest file with jq.
//
// Standard output carries JSON lines and nothing else, one object per line, each with a "kind":
//
//	{"kind":"stack","index":0,"env":{"DATABASE_URL":"…","FAKE_ENVOY_PORT":"41234",…},"processes":[{"name":"dispatch","pid":4242,"log":"/…/dispatch.log"}]}
//	{"kind":"ready"}
//	{"kind":"exited","name":"dispatch","status":"exit status 1"}
//
//   - "stack": one per stack, in index order, once every service of every stack is ready. "index"
//     is the stack's, from 0, which a Playwright worker selects it by (TEST_PARALLEL_INDEX). "env"
//     is the stack's own variables by name, every value a string: the port of each listener it
//     serves under its port variable, DATABASE_URL, DISPATCH_E2E_FILE_STORE_BUCKET and, with a
//     bus, DISPATCH_E2E_NATS_URLS. It holds what a caller needs to reach the stack and nothing
//     else: a secret a process needs (the App key, the sign-in secrets) reaches that process in
//     its environment, never in an argument and never here; DATABASE_URL is here because the
//     harness's own reset reads the database. "processes" is each process the stack runs, by
//     "name" (dispatch, dispatch-a, dispatch-b, signin-issuer, …), with its "pid" and the file
//     its output goes to in "log", "" when it goes to the launcher's standard error; a service
//     the launcher serves in its own process (Postgres's provider aside, the fakes, the bus) is
//     no process of it.
//   - "ready": once, after every stack line: the stacks are up. A start that fails prints none,
//     and the launcher exits non-zero naming the service and its last lines on standard error.
//   - "exited": after "ready", for a process that ended by itself, naming it and its "status" as
//     Go's os.ProcessState says it ("exit status 1", "signal: killed"). The launcher then stops
//     every other process and exits 1.
//
// --manifest-file <path> writes the same stacks as one JSON document, once ready, for a caller
// that reads a file rather than a stream:
//
//	{"stacks":[{"index":0,"env":{…},"processes":[…]}]}
//
// It is written under a temporary name in the same directory and renamed into place, so a reader
// that sees the file sees all of it, and it is the reader's sign that the stacks are ready. It is
// readable by its owner alone, since DATABASE_URL can carry a password.

// manifestProcess is one process a stack runs, as the output names it.
type manifestProcess struct {
	Name string `json:"name"`
	PID  int    `json:"pid"`
	Log  string `json:"log"`
}

// manifestStack is one stack as the output names it.
type manifestStack struct {
	Index     int               `json:"index"`
	Env       map[string]string `json:"env"`
	Processes []manifestProcess `json:"processes"`
}

// output writes the launcher's lines to its standard output, one whole line per write, whichever
// goroutine writes.
type output struct {
	mu sync.Mutex
	to io.Writer
}

// stackLine is a "stack" line.
type stackLine struct {
	Kind string `json:"kind"`
	manifestStack
}

// exitedLine is an "exited" line.
type exitedLine struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

// stack writes stack's line.
func (o *output) stack(stack manifestStack) error {
	return o.line(stackLine{Kind: "stack", manifestStack: whole(stack)})
}

// ready writes the ready line.
func (o *output) ready() error {
	return o.line(struct {
		Kind string `json:"kind"`
	}{"ready"})
}

// exited writes the line of the process name, which ended with status.
func (o *output) exited(name, status string) error {
	return o.line(exitedLine{Kind: "exited", Name: name, Status: status})
}

func (o *output) line(value any) error {
	encoded, err := jsonLine(value)
	if err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	_, err = o.to.Write(encoded)
	return err
}

// jsonLine is value as one line of JSON with its newline, a URL's & written as itself.
func jsonLine(value any) ([]byte, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

// whole is stack with an empty env and process list written as {} and [] rather than null.
func whole(stack manifestStack) manifestStack {
	if stack.Env == nil {
		stack.Env = map[string]string{}
	}
	if stack.Processes == nil {
		stack.Processes = []manifestProcess{}
	}
	return stack
}

// writeManifestFile writes stacks to path as the manifest document: to a temporary file beside it,
// then renamed into place, so path holds all of it or nothing.
func writeManifestFile(path string, stacks []manifestStack) error {
	document := struct {
		Stacks []manifestStack `json:"stacks"`
	}{Stacks: make([]manifestStack, 0, len(stacks))}
	for _, stack := range stacks {
		document.Stacks = append(document.Stacks, whole(stack))
	}
	encoded, err := jsonLine(document)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("write the manifest file %s: %w", path, err)
	}
	written := false
	defer func() {
		if !written {
			_ = os.Remove(temporary.Name())
		}
	}()
	if _, err := temporary.Write(encoded); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write the manifest file %s: %w", path, err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("write the manifest file %s: %w", path, err)
	}
	if err := os.Rename(temporary.Name(), path); err != nil {
		return fmt.Errorf("write the manifest file %s: %w", path, err)
	}
	written = true
	return nil
}
