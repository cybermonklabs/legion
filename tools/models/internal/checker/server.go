package checker

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type Server struct {
	pid    int
	cmd    *exec.Cmd
	output *os.File
	done   chan struct{}
	err    error
}

func Start(command Command) (*Server, error) {
	path := command.Args[0]
	if !strings.ContainsRune(path, filepath.Separator) {
		var err error
		if path, err = command.Env.LookPath(path); err != nil {
			return nil, err
		}
	}
	output, err := outputFile()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, command.Args[1:]...)
	cmd.Args[0], cmd.Dir = command.Args[0], command.Dir
	if command.Env != nil {
		cmd.Env = make([]string, 0, len(command.Env))
		for key, value := range command.Env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Stdout, cmd.Stderr = output, output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		output.Close()
		return nil, err
	}
	s := &Server{pid: cmd.Process.Pid, cmd: cmd, output: output, done: make(chan struct{})}
	go func() {
		s.err = cmd.Wait()
		close(s.done)
	}()
	return s, nil
}

func (s *Server) Pid() int { return s.pid }

func (s *Server) Done() <-chan struct{} { return s.done }

func (s *Server) Exited() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *Server) Exit() string {
	var exit *exec.ExitError
	if s.err == nil || errors.As(s.err, &exit) {
		return s.cmd.ProcessState.String()
	}
	return s.err.Error()
}

func (s *Server) Tail() string {
	text, err := readOutput(s.output)
	if err != nil {
		return err.Error()
	}
	lines := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' })
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return "no output"
}

func (s *Server) Stop() *time.Duration {
	select {
	case <-s.done:
	default:
		_ = syscall.Kill(-s.pid, syscall.SIGKILL)
		<-s.done
	}
	state := s.cmd.ProcessState
	if state == nil {
		return nil
	}
	cpu := state.UserTime() + state.SystemTime()
	return &cpu
}
