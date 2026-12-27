package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type registeredServer struct {
	Lifetime lifetime
	Nested   bool
	Failed   bool
	Deadline time.Time
}

func registryPath() string { return os.Getenv("LEGION_RETIRE_STATE") + ".servers" }

func publishServer(state *lifetime, nested bool) error {
	deadline := time.Now().Add(sessionWait)
	return publishRegistration(registryPath(), registeredServer{Lifetime: *state, Nested: nested, Deadline: deadline})
}

func publishRegistration(directory string, registration registeredServer) error {
	deadline := registration.Deadline
	body, err := json.Marshal(registration)
	if err != nil {
		return err
	}
	request, err := os.CreateTemp(directory, "request-*")
	if err != nil {
		return err
	}
	name := request.Name()
	defer os.Remove(name)
	defer os.Remove(name + ".ready")
	defer os.Remove(name + ".ack")
	if _, err := request.Write(body); err != nil {
		request.Close()
		return err
	}
	original, err := request.Stat()
	if err != nil {
		request.Close()
		return err
	}
	if err := request.Close(); err != nil {
		return err
	}
	if err := os.Link(name, name+".ready"); err != nil {
		return err
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.After(time.Until(deadline))
	expired := false
	var cancellationErr error
	for {
		data, readErr := os.ReadFile(name + ".ack")
		if readErr == nil {
			if string(data) != "accepted" && !(registration.Failed && string(data) == "no-server-proof") {
				return errors.Join(cancellationErr, fmt.Errorf("server registration refused: %s", data))
			}
			if !time.Now().Before(deadline) {
				return errors.Join(cancellationErr, errors.New("server registration completed after acceptance deadline"))
			}
			if string(data) == "no-server-proof" {
				fmt.Fprintln(os.Stderr, "ci-retire: no matching live adopted nested server observed; no server ownership captured")
			}
			return nil
		}
		if _, readyErr := os.Lstat(name + ".ready"); os.IsNotExist(readyErr) {
			if _, claimErr := os.Lstat(name + ".processing"); os.IsNotExist(claimErr) {
				if _, ackErr := os.Lstat(name + ".ack"); ackErr == nil && os.IsNotExist(readErr) {
					continue
				}
				return errors.Join(cancellationErr, fmt.Errorf("server registration completed without a readable result: %w", readErr))
			}
		}
		if expired {
			cancelled := name + ".cancelled"
			if err := os.Rename(name+".ready", cancelled); err == nil {
				info, err := os.Lstat(cancelled)
				if err == nil && os.SameFile(original, info) {
					os.Remove(cancelled)
					return errors.Join(cancellationErr, errors.New("server registration was not claimed before acceptance deadline"))
				}
				cancellationErr = errors.Join(cancellationErr, err, errors.New("cancelled registration does not match original request"))
			} else if !os.IsNotExist(err) && cancellationErr == nil {
				cancellationErr = fmt.Errorf("cancel unclaimed server registration: %w", err)
			}
		}
		select {
		case <-ticker.C:
		case <-timeout:
			timeout = nil
			expired = true
		}
	}
}

func startServerRegistry(parent *lifetime) (func() error, func() error, error) {
	path := filepath.Join(parent.Scratch, ".ci-retire-state.servers")
	if err := os.Mkdir(path, 0700); err != nil {
		return nil, nil, err
	}
	seal := make(chan struct{})
	sealed := make(chan struct{})
	stop := make(chan struct{})
	done := make(chan struct{})
	var serversMu sync.Mutex
	servers := make(map[int]processIdentity)
	var validation sync.WaitGroup
	validating := make(chan struct{}, 1)
	var failuresMu sync.Mutex
	var failures error
	recordFailure := func(err error) {
		if err == nil {
			return
		}
		failuresMu.Lock()
		failures = errors.Join(failures, err)
		failuresMu.Unlock()
	}
	accept := func() {
		entries, err := os.ReadDir(path)
		if err != nil && !os.IsNotExist(err) {
			recordFailure(err)
		}
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".ready") {
				continue
			}
			ready := filepath.Join(path, entry.Name())
			processing := strings.TrimSuffix(ready, ".ready") + ".processing"
			if err := os.Rename(ready, processing); err != nil {
				if !os.IsNotExist(err) {
					recordFailure(err)
				}
				continue
			}
			validation.Add(1)
			go func() {
				defer validation.Done()
				recordFailure(finishRegistration(processing, func(registration *registeredServer) error {
					expiry := time.NewTimer(time.Until(registration.Deadline))
					defer expiry.Stop()
					select {
					case validating <- struct{}{}:
						defer func() { <-validating }()
					case <-expiry.C:
						return errors.New("server registration validation exceeded bound")
					}
					if err := validateRegisteredServer(parent, registration); err != nil {
						return err
					}
					serversMu.Lock()
					if registration.Lifetime.Server.PID > 1 {
						servers[registration.Lifetime.Server.PID] = registration.Lifetime.Server
					}
					serversMu.Unlock()
					return nil
				}))
			}()
		}
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		accepting := true
		for {
			if accepting {
				accept()
			}
			serversMu.Lock()
			for pid, identity := range servers {
				gone, err := reapServerOnce(identity)
				recordFailure(err)
				if gone {
					delete(servers, pid)
				}
			}
			serversMu.Unlock()
			select {
			case <-stop:
				return
			case <-seal:
				accept()
				accepting = false
				seal = nil
				close(sealed)
			case <-ticker.C:
			}
		}
	}()
	var sealOnce sync.Once
	complete := func() error {
		sealOnce.Do(func() {
			close(seal)
			<-sealed
			validation.Wait()
		})
		failuresMu.Lock()
		defer failuresMu.Unlock()
		return failures
	}
	var stopOnce sync.Once
	return complete, func() error {
		_ = complete()
		stopOnce.Do(func() { close(stop); <-done })
		failuresMu.Lock()
		defer failuresMu.Unlock()
		return failures
	}, nil
}

func finishRegistration(processing string, validate func(*registeredServer) error) error {
	defer os.Remove(processing)
	data, err := os.ReadFile(processing)
	var registration registeredServer
	if err == nil {
		err = json.Unmarshal(data, &registration)
	}
	if err == nil {
		err = validate(&registration)
	}
	if err == nil && !time.Now().Before(registration.Deadline) {
		err = errors.New("server registration validation exceeded acceptance deadline")
	}
	ack := "accepted"
	if err != nil {
		ack = err.Error()
	}
	if err == nil && registration.Failed && registration.Lifetime.Server.PID == 0 {
		ack = "no-server-proof"
	}
	ackPath := strings.TrimSuffix(processing, ".processing") + ".ack"
	if writeErr := publishRegistrationResult(ackPath, []byte(ack)); writeErr != nil {
		return errors.Join(err, writeErr)
	}
	return err
}

func publishRegistrationResult(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".ack-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

func validateRegisteredServer(parent *lifetime, registration *registeredServer) error {
	candidate := &registration.Lifetime
	if registration.Deadline.IsZero() || !time.Now().Before(registration.Deadline) {
		return errors.New("server registration validation exceeded bound")
	}
	ctx, cancel := context.WithDeadline(context.Background(), registration.Deadline)
	defer cancel()
	if candidate.Repository != parent.Repository || candidate.Bazel != parent.Bazel {
		return errors.New("server registry repository or executable mismatch")
	}
	if !registration.Nested && (candidate.Workspace != parent.Workspace || candidate.Head != parent.Head) {
		return errors.New("outer server registry source mismatch")
	}
	if registration.Nested && (candidate.Workspace == parent.Workspace || candidate.Workspace == parent.Repository || candidate.Workspace == os.Getenv("GITHUB_WORKSPACE")) {
		return errors.New("nested server registry names protected source")
	}
	candidate.Protected = append(paths(nil), parent.Protected...)
	if err := candidate.checkProtection(); err != nil {
		return err
	}
	if err := verifyIdentities(candidate.Roots); err != nil {
		return err
	}
	if err := candidate.validateWorktreeWith(func(directory string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = directory
		cmd.WaitDelay = time.Second
		output, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("registered worktree Git: %w", err)
		}
		return strings.TrimSpace(string(output)), nil
	}); err != nil {
		return err
	}
	if registration.Failed {
		if !registration.Nested {
			return errors.New("failed server discovery requires a nested registration")
		}
		if err := candidate.discoverAdoptedServer(); err != nil {
			return err
		}
		return ctx.Err()
	}
	if err := verifyIdentities(candidate.Metadata); err != nil {
		return err
	}
	if err := candidate.validateOutput(true); err != nil {
		return err
	}
	return ctx.Err()
}

func nestedBazel(parent *lifetime, binary string, args []string, cwd string) int {
	command := len(startupArgs(args))
	if command >= len(args) {
		return execute(binary, args, cwd)
	}
	if args[command] == "clean" || args[command] == "shutdown" || args[command] == "version" || args[command] == "help" {
		return execute(binary, args, cwd)
	}
	status := execute(binary, args, cwd)
	for _, arg := range startupArgs(args) {
		if arg == "--batch" {
			return status
		}
	}
	if cwd == parent.Repository || cwd == os.Getenv("GITHUB_WORKSPACE") {
		return status
	}
	head, err := nestedGit(cwd, "rev-parse", "HEAD")
	if err != nil {
		return postCommandError(status, err)
	}
	candidate := *parent
	candidate.Workspace, candidate.Head = cwd, head
	candidate.Roots, candidate.Metadata = nil, nil
	candidate.Protected = append(paths(nil), parent.Protected...)
	candidate.Startup = startupArgs(args)
	candidate.Output, candidate.Execution = "", ""
	candidate.Scratch = parent.Scratch
	candidate.Phase, candidate.Refusal = "attempted", ""
	if err := candidate.registerSource(); err != nil {
		return postCommandError(status, err)
	}
	if status != 0 {
		candidate.Server = processIdentity{}
		if err := publishRegistration(registryPath(), registeredServer{
			Lifetime: candidate, Nested: true, Failed: true, Deadline: time.Now().Add(sessionWait),
		}); err != nil {
			return postCommandError(status, err)
		}
		return status
	}
	if err := candidate.captureInventory(); err != nil {
		return postCommandError(status, fmt.Errorf("nested server capture: %w", err))
	}
	if err := publishServer(&candidate, true); err != nil {
		return postCommandError(status, err)
	}
	return status
}

func nestedGit(directory string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = directory
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	status, err := runNested(cmd, infoCommandWait)
	if err != nil {
		return "", err
	}
	if status != 0 {
		return "", fmt.Errorf("nested Git exited %d", status)
	}
	return strings.TrimSpace(out.String()), nil
}
