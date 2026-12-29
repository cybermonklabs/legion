//go:build linux

package processtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/tools/quality/internal/process"
)

const marker = "quality-session-test"

type Member struct {
	PID, Group, Session int
	start               string
	handle              *os.Process
}

type ready struct {
	Role string
	PID  int
}

type Fixture struct {
	t        *testing.T
	root     string
	listener *net.TCPListener
	conns    []net.Conn
	members  []Member
}

func New(t *testing.T) *Fixture {
	t.Helper()
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	f := &Fixture{t: t, root: t.TempDir(), listener: listener}
	t.Cleanup(f.Close)
	return f
}

func (f *Fixture) Args(testName, mode string) []string {
	return []string{"-test.run=^" + testName + "$", "--", marker, testName, f.listener.Addr().String(), "parent", mode, f.root}
}

func (f *Fixture) Wait(t *testing.T) (parent, child Member) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	if err := f.listener.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for len(seen) < 2 {
		conn, err := f.listener.Accept()
		if err != nil {
			t.Fatalf("wait for helper readiness: %v", err)
		}
		f.conns = append(f.conns, conn)
		if err := conn.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		var r ready
		if err := json.NewDecoder(conn).Decode(&r.Role); err != nil {
			t.Fatalf("read helper readiness: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(f.root, r.Role+".ready"))
		if err != nil {
			t.Fatal(err)
		}
		r.PID, err = strconv.Atoi(string(data))
		if err != nil {
			t.Fatal(err)
		}
		if r.PID <= 1 || (r.Role != "parent" && r.Role != "child") || seen[r.Role] {
			t.Fatalf("unexpected readiness: %+v", r)
		}
		fields, _, err := process.StatAfterComm("/proc", r.PID)
		if err != nil || len(fields) < 20 {
			t.Fatalf("read ready pid %d: %v, fields %v", r.PID, err, fields)
		}
		handle, err := os.FindProcess(r.PID)
		if err != nil {
			t.Fatal(err)
		}
		m := Member{PID: r.PID, start: fields[19], handle: handle}
		f.members = append(f.members, m)
		m.Group, err = strconv.Atoi(fields[2])
		if err != nil {
			t.Fatal(err)
		}
		m.Session, err = strconv.Atoi(fields[3])
		if err != nil {
			t.Fatal(err)
		}
		seen[r.Role] = true
		if r.Role == "parent" {
			parent = m
		} else {
			child = m
		}
	}
	return parent, child
}

func (f *Fixture) Close() {
	_ = f.listener.Close()
	for _, conn := range f.conns {
		_ = conn.Close()
	}
	for _, m := range f.members {
		live, err := alive(m)
		if err != nil {
			f.t.Errorf("check owned pid %d during cleanup: %v", m.PID, err)
		} else if live {
			err := m.handle.Kill()
			if err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
				f.t.Errorf("kill owned pid %d during cleanup: %v", m.PID, err)
			}
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for _, m := range f.members {
		for {
			live, err := alive(m)
			if err != nil {
				f.t.Errorf("check owned pid %d after cleanup: %v", m.PID, err)
				break
			}
			if !live {
				break
			}
			if !time.Now().Before(deadline) {
				f.t.Errorf("owned pid %d is still live after cleanup", m.PID)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = m.handle.Release()
	}
	f.conns = nil
	f.members = nil
}

func Alive(t *testing.T, m Member) bool {
	t.Helper()
	live, err := alive(m)
	if err != nil {
		t.Fatalf("read owned pid %d: %v", m.PID, err)
	}
	return live
}

func stat(m Member) ([]string, error) {
	fields, _, err := process.StatAfterComm("/proc", m.PID)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(fields) < 20 {
		return nil, fmt.Errorf("pid %d stat holds only %d fields after comm", m.PID, len(fields))
	}
	if m.start == "" || fields[19] != m.start {
		return nil, nil
	}
	return fields, nil
}

func alive(m Member) (bool, error) {
	fields, err := stat(m)
	if err != nil || fields == nil {
		return false, err
	}
	return fields[0] != "Z" && fields[0] != "X" && fields[0] != "x", nil
}

func WaitExited(t *testing.T, m Member) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for Alive(t, m) {
		if !time.Now().Before(deadline) {
			t.Fatalf("owned pid %d is still live", m.PID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func WaitReaped(t *testing.T, m Member) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		fields, err := stat(m)
		if err != nil {
			t.Fatalf("read owned pid %d: %v", m.PID, err)
		}
		if fields == nil {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("owned pid %d is still in /proc (state %s), want it reaped", m.PID, fields[0])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func WaitReparented(t *testing.T, m, leader Member) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		fields, err := stat(m)
		if err != nil {
			t.Fatalf("read owned pid %d: %v", m.PID, err)
		}
		if fields == nil {
			t.Fatalf("owned pid %d is gone before it was reparented", m.PID)
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatalf("owned pid %d's parent %q is not a pid", m.PID, fields[1])
		}
		if parent != leader.PID {
			grand, _, err := process.StatAfterComm("/proc", parent)
			switch {
			case errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH):
			case err != nil || len(grand) < 2:
				t.Fatalf("read pid %d's parent: %v, %v", parent, grand, err)
			case grand[1] != strconv.Itoa(leader.PID):
				return
			}
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("owned pid %d is still in leader %d's tree (parent %s), want it reparented", m.PID, leader.PID, fields[1])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func Helper(t *testing.T) {
	t.Helper()
	for i, arg := range os.Args {
		if arg == "--" && len(os.Args[i+1:]) == 6 && os.Args[i+1] == marker {
			args := os.Args[i+1:]
			if args[1] != t.Name() {
				t.Fatal("helper marker does not name this test")
			}
			if err := helper(args); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
}

func helper(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	if args[3] == "launcher" {
		cmd := childCommand(exe, dir, args, "child")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return cmd.Start()
	}
	conn, err := net.DialTimeout("tcp", args[2], 5*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := os.WriteFile(filepath.Join(args[5], args[3]+".ready"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		return err
	}
	if err := json.NewEncoder(conn).Encode(args[3]); err != nil {
		return err
	}
	if args[3] == "child" {
		_, _ = io.Copy(io.Discard, conn)
		return nil
	}
	if args[4] == "orphan" {
		if err := childCommand(exe, dir, args, "launcher").Run(); err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, conn)
		return nil
	}
	cmd := childCommand(exe, dir, args, "child")
	switch args[4] {
	case "group":
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	case "session":
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	default:
		return fmt.Errorf("unknown child mode %q", args[4])
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	closed := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		close(closed)
	}()
	select {
	case err := <-done:
		return err
	case <-closed:
		_ = cmd.Process.Kill()
		<-done
		return nil
	}
}

func childCommand(exe, dir string, args []string, role string) *exec.Cmd {
	childArgs := append([]string(nil), args...)
	childArgs[3] = role
	cmd := exec.Command(exe, append([]string{"-test.run=^" + args[1] + "$", "--"}, childArgs...)...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd
}
