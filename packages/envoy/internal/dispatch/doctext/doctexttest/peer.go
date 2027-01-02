package doctexttest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testcheckout"
)

const peerScript = "packages/proof-editor/scripts/edit-peer.ts"

// Peer is the document editor's own code in a Bun process, which runs
// packages/proof-editor/scripts/edit-peer.ts.
type Peer struct {
	turn    sync.Mutex
	stop    func()
	request io.Writer
	replies *bufio.Reader
}

// StartPeer starts the process, which ends with the test.
func StartPeer(t testing.TB) *Peer {
	t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	root := checkoutRoot(t)
	command := exec.Command(bun, filepath.Join(root, filepath.FromSlash(peerScript)))
	command.Dir, command.Stderr = root, os.Stderr
	request, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	replies, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	stop := func() { _ = command.Process.Kill() }
	t.Cleanup(func() {
		stop()
		_ = command.Wait()
	})
	return &Peer{stop: stop, request: request, replies: bufio.NewReader(replies)}
}

// Install gives the editor's code the block schema of each later Call.
func (p *Peer) Install(blockSchemaJSON []byte) error {
	request, err := json.Marshal(map[string]json.RawMessage{"install": blockSchemaJSON})
	if err != nil {
		return err
	}
	_, err = p.Call(context.Background(), request)
	return err
}

// Call answers one request of the script with the JSON of its answer. A context that ends during the
// call stops the process, and each later call then fails too.
func (p *Peer) Call(ctx context.Context, request []byte) (string, error) {
	var line bytes.Buffer
	if err := json.Compact(&line, request); err != nil {
		return "", fmt.Errorf("the request to %s: %w", peerScript, err)
	}
	line.WriteByte('\n')
	p.turn.Lock()
	defer p.turn.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	defer context.AfterFunc(ctx, p.stop)()
	_, err := p.request.Write(line.Bytes())
	var written []byte
	if err == nil {
		written, err = p.replies.ReadBytes('\n')
	}
	if err != nil {
		return "", fmt.Errorf("%s gave no answer: %w", peerScript, errors.Join(ctx.Err(), err))
	}
	var reply struct {
		Answer json.RawMessage `json:"answer"`
		Failed string          `json:"failed"`
	}
	if err := json.Unmarshal(written, &reply); err != nil {
		return "", fmt.Errorf("the answer of %s: %w", peerScript, err)
	}
	if reply.Failed != "" {
		return "", fmt.Errorf("%s: %s", peerScript, reply.Failed)
	}
	return string(reply.Answer), nil
}

func checkoutRoot(t testing.TB) string {
	t.Helper()
	here := testcheckout.Dir(t)
	for directory := here; ; {
		if _, err := os.Stat(filepath.Join(directory, filepath.FromSlash(peerScript))); err == nil {
			return directory
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no %s in a directory above %s", peerScript, here)
		}
		directory = parent
	}
}
