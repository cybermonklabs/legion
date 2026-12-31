package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Where the engine records a run, this plug-in is two processes, if the engine agrees (`outside` in tools/incremental/engine/README.md).
// The recorder makes each look at a file slow, and an analysis and a build look at very many. Their files are all in the answers of
// this plug-in, so nobody has to record them.
//
//   - The head is outside, where nobody records: it lists, analyses, builds, answers, and reads what a test process left.
//   - The hands are the plug-in that the engine records: they pass the lines of the engine and of the head on, start each test process
//     and take its directory away again. So all that a test does is recorded as before.
//
// Where the engine does not agree, one process is both, with the same code. The two speak through a socket in a directory that only
// this run has. The first connection holds the lines of the engine and of the head. Each other one is about one test process: when the
// head leaves it, the process ends if it still runs, and its directory goes.

// job is one process of tests that is to be started.
type job struct {
	Units   []string `json:"units"`
	Command []string `json:"command"`
	Dir     string   `json:"dir"`
	// Programs comes first in the PATH.
	Programs string `json:"programs,omitempty"`
	Plain    bool   `json:"plain,omitempty"`
}

// ended is how a process of tests ended.
type ended struct {
	State  string `json:"state"`
	Failed bool   `json:"failed,omitempty"`
}

// going is a process of tests that has started.
type going struct {
	home home
	// wait gives how it ended. What it left is in its home until leave.
	wait  func() (ended, error)
	leave func()
}

// begin starts a job whose output goes to said.
type begin func(ctx context.Context, j job, said *os.File) (*going, error)

// here starts it below this process.
func here(ctx context.Context, j job, said *os.File) (*going, error) {
	at, leave, err := claim(j.Units)
	if err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		leave()
		return nil, err
	}
	arguments := append([]string{"marked", string(at)}, j.Units...)
	cmd := exec.CommandContext(ctx, self, append(append(arguments, "--"), j.Command...)...)
	cmd.Dir, cmd.SysProcAttr = j.Dir, endWithUs()
	cmd.Env = append(os.Environ(), "TMPDIR="+at.temp(), "PWD="+j.Dir)
	if !j.Plain {
		cmd.Env = append(cmd.Env, hookVariables+"RAW="+at.marks(), hookVariables+"WHOLE=1")
	}
	if j.Programs != "" {
		cmd.Env = append(cmd.Env, "PATH="+strings.TrimSuffix(j.Programs+string(filepath.ListSeparator)+os.Getenv("PATH"), string(filepath.ListSeparator)))
	}
	if _, given := os.LookupEnv(counters); !given {
		cmd.Env = append(cmd.Env, counters+"="+at.counters())
	}
	if _, given := os.LookupEnv(arenas); !given {
		cmd.Env = append(cmd.Env, arenas+"=128")
	}
	// Both outputs are one pipe, as under go test. With the standard error of this program, a test would see whether somebody has a
	// terminal there, and a record that was made without one would not hold for them.
	cmd.Stdout, cmd.Stderr = said, said
	if err := cmd.Start(); err != nil {
		leave()
		return nil, err
	}
	return &going{home: at, leave: leave, wait: func() (ended, error) {
		err := cmd.Wait()
		var failed *exec.ExitError
		if err != nil && !errors.As(err, &failed) {
			return ended{}, err
		}
		return ended{State: cmd.ProcessState.String(), Failed: failed != nil}, nil
	}}, nil
}

// meeting is the directory with the socket. A path to a socket has room for some hundred bytes, so it is named through the open
// directory.
type meeting struct {
	dir *os.File
	at  *net.UnixAddr
}

func meet(dir string) (*meeting, error) {
	open, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	return &meeting{dir: open, at: &net.UnixAddr{Net: "unix", Name: "/proc/self/fd/" + strconv.Itoa(int(open.Fd())) + "/socket"}}, nil
}

func (m *meeting) call() (*net.UnixConn, error) { return net.DialUnix("unix", nil, m.at) }

// reply is what the hands say of a job: once its home, and once how it ended. Each of the two can be an error in its place.
type reply struct {
	Home  home   `json:"home,omitempty"`
	Ended *ended `json:"ended,omitempty"`
	Error string `json:"error,omitempty"`
}

func (r reply) err() error {
	if r.Error != "" {
		return errors.New(r.Error)
	}
	return nil
}

// there starts a job below the hands.
func (m *meeting) there(ctx context.Context, j job, said *os.File) (*going, error) {
	c, err := m.call()
	if err != nil {
		return nil, fmt.Errorf("the plug-in that starts the tests is gone: %w", err)
	}
	// Where the run is over, the hands end the process once nobody is here any more.
	over := context.AfterFunc(ctx, func() { _ = c.Close() })
	leave := func() {
		over()
		// The next process of the same tests gets the same directory only if this one is gone, so this waits for it.
		_ = c.CloseWrite()
		_, _ = io.Copy(io.Discard, c)
		_ = c.Close()
	}
	if err := send(c, j, said); err != nil {
		leave()
		return nil, err
	}
	from := json.NewDecoder(c)
	next := func() (r reply, err error) {
		if err := from.Decode(&r); err != nil {
			return r, errors.Join(context.Cause(ctx), fmt.Errorf("the plug-in that starts the tests says no more: %w", err))
		}
		return r, r.err()
	}
	first, err := next()
	if err != nil {
		leave()
		return nil, err
	}
	return &going{home: first.Home, leave: leave, wait: func() (ended, error) {
		last, err := next()
		if err == nil && last.Ended == nil {
			err = errors.New("the plug-in that starts the tests did not say how one ended")
		}
		if err != nil {
			return ended{}, err
		}
		return *last.Ended, nil
	}}, nil
}

// send gives the job and the file for its output. The file goes with one byte of its own: with more, the kernel may take only a part of
// them.
func send(c *net.UnixConn, j job, said *os.File) error {
	// Fd makes writes to the pipe wait where it is full. Without that, a test that prints much would lose some of it.
	if _, _, err := c.WriteMsgUnix([]byte{' '}, syscall.UnixRights(int(said.Fd())), nil); err != nil {
		return err
	}
	return json.NewEncoder(c).Encode(j)
}

func receive(c *net.UnixConn) (j job, said *os.File, err error) {
	one, with := make([]byte, 1), make([]byte, syscall.CmsgSpace(4))
	_, n, _, _, err := c.ReadMsgUnix(one, with)
	if err != nil {
		return j, nil, err
	}
	messages, err := syscall.ParseSocketControlMessage(with[:n])
	if err != nil {
		return j, nil, err
	}
	if len(messages) != 1 {
		return j, nil, errors.New("a job came without the file for its output")
	}
	files, err := syscall.ParseUnixRights(&messages[0])
	if err != nil {
		return j, nil, err
	}
	said = os.NewFile(uintptr(files[0]), "the output of a test")
	if err := json.NewDecoder(c).Decode(&j); err != nil {
		_ = said.Close()
		return j, nil, err
	}
	return j, said, nil
}

// serve does one job for the head.
func serve(ctx context.Context, c *net.UnixConn) {
	defer c.Close()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	to := json.NewEncoder(c)
	j, said, err := receive(c)
	if err != nil {
		_ = to.Encode(reply{Error: err.Error()})
		return
	}
	one, err := here(ctx, j, said)
	_ = said.Close()
	if err != nil {
		_ = to.Encode(reply{Error: err.Error()})
		return
	}
	defer one.leave()
	_ = to.Encode(reply{Home: one.home})
	left := make(chan struct{})
	go func() {
		defer close(left)
		// Nothing more comes, so this ends when the head leaves: it has read what the process left, or it is gone, or its run is over.
		_, _ = io.Copy(io.Discard, c)
		stop()
	}()
	end, err := one.wait()
	if err != nil {
		_ = to.Encode(reply{Error: err.Error()})
	} else {
		_ = to.Encode(reply{Ended: &end})
	}
	<-left
}

// headWait is how long the hands wait until the head says something for the first time. It does so before it does any work.
const headWait = 2 * time.Minute

// hands is the plug-in where its head is outside. The listener was there before the engine heard of the head.
func (p *plugin) hands(ctx context.Context, listener *net.UnixListener, engine io.Reader) error {
	early := func(why string) error {
		why = "the part of this plug-in that builds the tests where nobody records it ended too early, so no result of this run counts: " + why
		return errors.Join(p.say.tell("failed", why), errors.New(why))
	}
	if err := listener.SetDeadline(time.Now().Add(headWait)); err != nil {
		return err
	}
	head, err := listener.AcceptUnix()
	if err != nil {
		return early(err.Error())
	}
	defer head.Close()
	if err := listener.SetDeadline(time.Time{}); err != nil {
		return err
	}
	var jobs sync.WaitGroup
	defer jobs.Wait()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer listener.Close()
	jobs.Go(func() {
		for {
			c, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			jobs.Go(func() { serve(ctx, c) })
		}
	})
	var over atomic.Bool
	go func() {
		// Where the engine says no more, the head ends its work and leaves.
		_, _ = io.Copy(head, engine)
		over.Store(true)
		_ = head.CloseWrite()
	}()
	from := bufio.NewReader(head)
	for {
		// Only whole lines go to the engine: the head can end in the middle of one.
		line, err := from.ReadBytes('\n')
		if err != nil {
			if over.Load() {
				return nil
			}
			return early(err.Error())
		}
		if err := p.say.pass(line); err != nil {
			return err
		}
	}
}
