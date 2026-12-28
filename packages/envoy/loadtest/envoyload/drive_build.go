package envoyload

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
)

const driveProgramStopWait = 45 * time.Second

func buildFor(builds []BuildSpec, program, drive string) (BuildSpec, bool) {
	for _, name := range []string{drive, ""} {
		if i := slices.IndexFunc(builds, func(b BuildSpec) bool { return b.Program == program && b.Drive == name }); i >= 0 {
			return builds[i], true
		}
	}
	return BuildSpec{}, false
}

func (s BuildSpec) binaryFile() string {
	if s.Drive == "" {
		return s.Program
	}
	return s.Program + "." + s.Drive
}

func (s BuildSpec) revision() string { return cmp.Or(s.Digest, s.Commit) }

func (s BuildSpec) requestWaitSet() string {
	for _, name := range []string{"storeRequestWaitBuild", "sendRequestBudgetBuild"} {
		_, set := s.Flags[name]
		if set || slices.ContainsFunc(s.LDFlags, func(flag string) bool { return strings.Contains(flag, "."+name+"=") }) {
			return name
		}
	}
	return ""
}

func buildName(program, drive string) string {
	if drive == "" {
		return program
	}
	return program + " for drive " + drive
}

func (w *loadWorkload) driveBuild(program, drive string) (binary string, build BuildSpec, err error) {
	build, ok := buildFor(w.oc.Run.Builds, program, drive)
	if !ok {
		return "", build, fmt.Errorf("the run builds no %s for drive %s", program, drive)
	}
	if name := build.requestWaitSet(); drive == failedRequestsDrive && name != "" {
		return "", build, fmt.Errorf("the %s of drive %s sets main.%s: the drive works out when its unanswered read ends from the %s that a build without it waits", program, drive, name, directReadWait)
	}
	return filepath.Join(w.oc.WorkDir, "builds", build.binaryFile()), build, nil
}

// startDriveProgram returns the program once it is ready, and the address it serves on. It holds the
// program's port until then: the program binds it only at the end of its start.
func (w *loadWorkload) startDriveProgram(ctx context.Context, drive, program string, generation RunGeneration, resources map[string]string) (*ProcessSpool, string, error) {
	binary, build, err := w.driveBuild(program, drive)
	if err != nil {
		return nil, "", err
	}
	user, ok := w.auth.User(generation.NATSUser)
	if !ok {
		return nil, "", fmt.Errorf("the authorization has no user %s", generation.NATSUser)
	}
	reservation, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	if err != nil {
		return nil, "", fmt.Errorf("hold a port for the drive's %s: %w", program, err)
	}
	defer func() { _ = syscall.Close(reservation) }()
	generation.Address = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	start, err := w.newProgramStart(RunProgram{Program: program}, generation, build, user.MachineID)
	if err != nil {
		return nil, "", err
	}
	base, env := w.programEnv(start)
	maps.Copy(env, resources)
	if err := os.MkdirAll(env["HOME"], 0o700); err != nil {
		return nil, "", err
	}
	cmd := w.opts.Command(ctx, binary)
	cmd.Env, cmd.Dir = workloadEnv(base, env), w.oc.WorkDir
	w.sampleMu.Lock()
	started := time.Now().UTC()
	child, err := w.oc.Recorder.StartChild(context.WithoutCancel(ctx), program, generation.InstanceID, cmd)
	if err == nil {
		w.programMu.Lock()
		w.children[generation.InstanceID] = child
		w.programMu.Unlock()
		w.unmeasured[generation.InstanceID] = true
	}
	w.sampleMu.Unlock()
	if err != nil {
		return nil, "", err
	}
	entry := map[string]any{
		"program": program, "mode": nil, "measured": false, "instance_id": generation.InstanceID, "machine_id": user.MachineID,
		"address": generation.Address, "inbox_prefix": generation.InboxPrefix, "nats_user": generation.NATSUser, "account": AccountENVOY,
		"connection_names": []string{}, "pid": child.PID(),
		"started_at": started, "ended_at": nil, "build": program, "drive": drive, "r7_process_id": nil,
	}
	w.recordMu.Lock()
	w.programs = append(w.programs, entry)
	w.recordMu.Unlock()
	if err := w.waitProgram(ctx, ReplicaProcess{InstanceID: generation.InstanceID, Address: generation.Address}, program); err != nil {
		return child, "", err
	}
	return child, generation.Address, w.emit(ctx, processStartRow, entry)
}

func (w *loadWorkload) stopDriveProgram(ctx context.Context, child *ProcessSpool) error {
	if err := child.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	stopping, cancel := context.WithTimeout(ctx, driveProgramStopWait)
	defer cancel()
	select {
	case <-child.Done():
	case <-stopping.Done():
		if err := child.Signal(syscall.SIGKILL); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		<-child.Done()
	}
	output := child.Output()
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	for _, program := range w.programs {
		if program["instance_id"] == output.InstanceID && output.WaitResult != nil {
			program["ended_at"] = output.WaitResult.At
		}
	}
	return nil
}
