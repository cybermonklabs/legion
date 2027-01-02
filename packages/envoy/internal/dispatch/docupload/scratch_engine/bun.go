// Package scratchengine runs the editor's code under Bun for the comparisons of this branch.
package scratchengine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type process struct {
	mu   sync.Mutex
	in   *bufio.Writer
	out  *bufio.Reader
	lost error
}

// Open starts the editor's code of ENGINE_DIR.
func Open() (doctext.Codec, error) {
	dir := os.Getenv("ENGINE_DIR")
	if dir == "" {
		return nil, errors.New("no ENGINE_DIR")
	}
	run := exec.Command("bun", dir+"/serve.ts", dir+"/engine.js")
	run.Stderr = os.Stderr
	in, err := run.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := run.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &process{in: bufio.NewWriter(in), out: bufio.NewReaderSize(out, 1<<20)}
	return editorcode.New(p, pmdoc.ServedSchema), run.Start()
}

func (p *process) Install(schema []byte) error {
	answer, err := p.exchange(append([]byte(`{"install":`), append(schema, '}')...))
	if err == nil && answer != `"installed"` {
		err = fmt.Errorf("the schema is not installed: %s", answer)
	}
	return err
}

func (p *process) Call(_ context.Context, request []byte) (string, error) { return p.exchange(request) }

func (p *process) exchange(request []byte) (string, error) {
	var line []byte
	if !json.Valid(request) {
		return "", fmt.Errorf("the request is no JSON: %.300s", request)
	}
	for _, char := range request {
		if char != '\n' {
			line = append(line, char)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lost != nil {
		return "", p.lost
	}
	p.in.Write(append(line, '\n'))
	if p.lost = p.in.Flush(); p.lost != nil {
		return "", p.lost
	}
	answer, err := p.out.ReadString('\n')
	if p.lost = err; err != nil {
		return "", err
	}
	answer = answer[:len(answer)-1]
	var failed struct {
		Error *struct{ Message, Stack string }
	}
	if json.Unmarshal([]byte(answer), &failed) == nil && failed.Error != nil {
		return "", fmt.Errorf("the editor's code failed: %s\n%.700s", failed.Error.Message, failed.Error.Stack)
	}
	return answer, nil
}

var shared struct {
	next   atomic.Int64
	mu     sync.Mutex
	codecs [4]doctext.Codec
}

// Shared is one of four codecs of the process.
func Shared() (doctext.Codec, error) {
	index := int(shared.next.Add(1)) % len(shared.codecs)
	shared.mu.Lock()
	defer shared.mu.Unlock()
	if shared.codecs[index] == nil {
		codec, err := Open()
		if err != nil {
			return nil, err
		}
		shared.codecs[index] = codec
	}
	return shared.codecs[index], nil
}
