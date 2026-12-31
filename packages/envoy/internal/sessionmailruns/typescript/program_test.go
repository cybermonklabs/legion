package typescript_test

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	bundles = "SESSION_MAIL_RUNS_PROGRAMS"
	builder = "packages/envoy-client/test/native/session-mail-runs/build.ts"
)

// program is one process of the TypeScript library. It plays one run after the other, each from nothing.
type program struct {
	in   io.WriteCloser
	from *bufio.Reader

	mu sync.Mutex
	// plays is the client whose library runs in the program now. An older one is as good as gone.
	plays *client
}

func bun(t testing.TB) string {
	t.Helper()
	path, err := hosttool.Path("bun")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// built is the directory that holds each build of the library.
func built(t testing.TB) string {
	t.Helper()
	if bundle := os.Getenv(bundles); bundle != "" {
		return filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(bundle))
	}
	dir := t.TempDir()
	build := exec.Command(bun(t), builder, dir)
	build.Dir = testcheckout.RepositoryRoot(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return dir
}

// starts starts count processes of a build before any bubble does, and hands them out.
func starts(t testing.TB, dir, build string, count int) chan *program {
	t.Helper()
	pool := make(chan *program, count)
	for range count {
		c := exec.Command(bun(t), filepath.Join(dir, build+".js"))
		c.Stderr = os.Stderr
		in, err := c.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := c.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = in.Close()
			if err := c.Wait(); err != nil {
				t.Errorf("the program of the library ends with %v", err)
			}
		})
		pool <- &program{in: in, from: bufio.NewReader(out)}
	}
	return pool
}

func (p *program) say(o order) error {
	line, err := json.Marshal(o)
	if err != nil {
		return err
	}
	_, err = p.in.Write(append(line, '\n'))
	return err
}

func (p *program) hear() (act, error) {
	line, err := p.from.ReadBytes('\n')
	if err != nil {
		return act{}, err
	}
	return readAct(line)
}
