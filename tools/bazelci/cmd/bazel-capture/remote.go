package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// bazelRemote is a running bazel-remote.
type bazelRemote struct {
	cmd      *exec.Cmd
	done     chan error
	stopOnce sync.Once
	grpcURL  string
	httpURL  string
}

// startBazelRemote starts bazel-remote with its store in dir and the flags given after the
// listeners, and waits until both listeners take a connection.
func (o *options) startBazelRemote(ctx context.Context, rec *recorder, dir string, extra ...string) (*bazelRemote, error) {
	if err := freshDir(dir); err != nil {
		return nil, err
	}
	grpcAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(o.grpcPort))
	httpAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(o.httpPort))
	args := o.bazelRemoteArgs()
	args = append(args, "--dir="+dir, "--max_size=1", "--grpc_address="+grpcAddr, "--http_address="+httpAddr)
	args = append(args, extra...)
	c := command{dir: o.scratch, args: args}
	rec.lines = append(rec.lines, c.String()+" &")
	fmt.Fprintf(rec.stderr, "+ %s &\n", c.String())
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Dir = o.scratch
	cmd.Stdout = rec.stderr
	cmd.Stderr = rec.stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	br := &bazelRemote{cmd: cmd, done: make(chan error, 1), grpcURL: "grpc://" + grpcAddr, httpURL: "http://" + httpAddr}
	go func() { br.done <- cmd.Wait() }()
	deadline := time.Now().Add(3 * time.Minute)
	for _, addr := range []string{grpcAddr, httpAddr} {
		for {
			conn, err := net.DialTimeout("tcp", addr, time.Second)
			if err == nil {
				conn.Close()
				break
			}
			select {
			case err := <-br.done:
				return nil, fmt.Errorf("bazel-remote exited before it listened on %s: %v", addr, err)
			case <-ctx.Done():
				br.stop()
				return nil, ctx.Err()
			case <-time.After(200 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				br.stop()
				return nil, fmt.Errorf("bazel-remote did not listen on %s within 3 minutes", addr)
			}
		}
	}
	return br, nil
}

func (o *options) bazelRemoteArgs() []string {
	if o.bazelRemote != "" {
		return []string{o.bazelRemote}
	}
	return []string{"go", "run", "github.com/buchgr/bazel-remote/v2@" + bazelRemoteVersion}
}

// stop ends bazel-remote (its whole process group, so a go run's child ends too); a second stop
// does nothing.
func (br *bazelRemote) stop() {
	if br == nil || br.cmd.Process == nil {
		return
	}
	br.stopOnce.Do(func() {
		_ = syscall.Kill(-br.cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-br.done:
		case <-time.After(30 * time.Second):
			_ = syscall.Kill(-br.cmd.Process.Pid, syscall.SIGKILL)
			<-br.done
		}
	})
}

// seed puts every entry of a Bazel disk cache (cas/<xx>/<hash>, ac/<xx>/<hash>) into
// bazel-remote through its HTTP API, CAS blobs first because bazel-remote checks that an
// ActionResult's blobs are there.
func (br *bazelRemote) seed(ctx context.Context, rec *recorder, diskCache string) error {
	count := map[string]int{}
	for _, kind := range []string{"cas", "ac"} {
		root := filepath.Join(diskCache, kind)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			url := br.httpURL + "/" + kind + "/" + d.Name()
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, bytes.NewReader(body))
			if err != nil {
				return err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			msg, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode/100 != 2 {
				return fmt.Errorf("PUT %s: %s: %s", url, resp.Status, msg)
			}
			count[kind]++
			return nil
		})
		if err != nil {
			return err
		}
	}
	rec.note("PUT each file of %s into bazel-remote's HTTP API at %s/cas/<hash> (%d) and then %s/ac/<hash> (%d)", diskCache, br.httpURL, count["cas"], br.httpURL, count["ac"])
	return nil
}
