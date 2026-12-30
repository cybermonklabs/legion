package pace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
)

// The files of a directory that a run shares with the replica in a container beside its own.
const (
	sharedAlive  = "alive"
	sharedPlan   = "plan.json"
	sharedStop   = "stop"
	sharedLimits = "limits.json"
	sharedRun    = "replica.json"
	sharedLog    = "replica.log"
	sharedEnd    = "end.json"
)

const (
	sharedPoll = 50 * time.Millisecond
	// aliveWithin bounds the wait for a replica that should already stand there, and stopWithin that for
	// its end once it was told to stop.
	aliveWithin = time.Minute
	stopWithin  = 30 * time.Second
)

// NoWord is the exit code of a replica that left no word of its end: it was killed, or it crashed.
const NoWord = -1

type replicaEnd struct {
	ExitCode int `json:"exit_code"`
}

// Neighbour starts the replica that waits in a container beside the run's, where the run cannot start,
// inspect or kill a container. The two meet in Dir, which both containers share: the replica holds a lock
// there while it lives, which its end by any cause sets free. Out takes the replica's log.
type Neighbour struct {
	Dir, Out string
	Result   *Result
}

// Start gives the waiting replica its plan.
func (n Neighbour) Start(ctx context.Context, plan fanouttest.ReplicaConfig) (func() (fanouttest.ReplicaRun, error), error) {
	for _, name := range []string{sharedPlan, sharedEnd} {
		if _, err := os.Stat(filepath.Join(n.Dir, name)); err == nil {
			return nil, fmt.Errorf("%s already holds %s: each run needs a replica of its own", n.Dir, name)
		}
	}
	alive, err := os.OpenFile(filepath.Join(n.Dir, sharedAlive), os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		return nil, fmt.Errorf("meet the replica: %w", err)
	}
	waiting, stop := context.WithTimeout(ctx, aliveWithin)
	defer stop()
	if err := await(waiting, func() (bool, error) { ended, err := lockFree(alive); return !ended, err }); err != nil {
		return nil, errors.Join(fmt.Errorf("no replica waits in %s: %w", n.Dir, err), alive.Close())
	}
	if err := putJSON(filepath.Join(n.Dir, sharedPlan), plan); err != nil {
		return nil, errors.Join(fmt.Errorf("give the replica its plan: %w", err), alive.Close())
	}
	n.Result.Replica.Beside = true
	began := time.Now()
	return func() (fanouttest.ReplicaRun, error) {
		run, err := n.wait(ctx, alive, began)
		return run, errors.Join(err, alive.Close())
	}, nil
}

func (n Neighbour) wait(ctx context.Context, alive *os.File, began time.Time) (fanouttest.ReplicaRun, error) {
	var run fanouttest.ReplicaRun
	ended := func() (bool, error) { return lockFree(alive) }
	stopped := await(ctx, ended)
	if stopped != nil {
		stopped = fmt.Errorf("wait for the replica: %w", stopped)
		stopping, stop := context.WithTimeout(context.WithoutCancel(ctx), stopWithin)
		defer stop()
		if err := errors.Join(os.WriteFile(filepath.Join(n.Dir, sharedStop), nil, 0o644), await(stopping, ended)); err != nil {
			return run, errors.Join(stopped, fmt.Errorf("stop the replica: %w", err))
		}
	}
	r := n.Result
	r.Replica.WallSeconds = time.Since(began).Seconds()
	failed := stopped
	if stopped == nil {
		var end replicaEnd
		switch err := getJSON(filepath.Join(n.Dir, sharedEnd), &end); {
		case errors.Is(err, fs.ErrNotExist):
			r.Replica.ExitCode, failed = NoWord, errors.New("the replica left no word of its end: it was killed, or it crashed")
		case err != nil:
			failed = err
		case end.ExitCode != 0:
			r.Replica.ExitCode, failed = end.ExitCode, fmt.Errorf("the replica exited %d", end.ExitCode)
		}
	}
	text, err := os.ReadFile(filepath.Join(n.Dir, sharedLog))
	if err := errors.Join(err, os.WriteFile(filepath.Join(n.Out, sharedLog), text, 0o644)); err != nil {
		return run, errors.Join(failed, fmt.Errorf("keep the replica's log: %w", err))
	}
	var limits Limits
	if err := getJSON(filepath.Join(n.Dir, sharedLimits), &limits); err != nil {
		return run, errors.Join(failed, fmt.Errorf("the replica left no limits: %w", err))
	}
	r.Limits.Program, r.Limits.Before, r.Limits.After, r.Limits.SwapTotal, r.Limits.Use = limits.Program, limits.Before, limits.After, limits.SwapTotal, limits.Use
	maps.Copy(r.Limits.Cores, limits.Cores)
	maps.Copy(r.Limits.Procs, limits.Procs)
	if failed != nil {
		return run, failed
	}
	if err := getJSON(filepath.Join(n.Dir, sharedRun), &run); err != nil {
		return run, fmt.Errorf("the replica left no record of its run: %w", err)
	}
	return run, nil
}

// ServeBeside waits in dir for the plan of the run beside it, and then runs replica, which reads that plan
// and writes the other two files. It gives replica's exit code once dir holds it, and 0 where the run was
// told to stop before it had a plan.
func ServeBeside(ctx context.Context, dir string, stderr io.Writer, replica func(ctx context.Context, plan, run, limits string, stderr io.Writer) int) (int, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 1, err
	}
	alive, err := os.OpenFile(filepath.Join(dir, sharedAlive), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return 1, err
	}
	defer alive.Close()
	if err := syscall.Flock(int(alive.Fd()), syscall.LOCK_EX); err != nil {
		return 1, fmt.Errorf("lock %s: %w", alive.Name(), err)
	}
	if _, err := os.Stat(filepath.Join(dir, sharedLog)); err == nil {
		return 1, fmt.Errorf("a replica took a run in %s already: each run needs one of its own", dir)
	}
	ctx, end := context.WithCancel(ctx)
	defer end()
	go func() {
		if await(ctx, present(filepath.Join(dir, sharedStop))) == nil {
			end()
		}
	}()
	plan := filepath.Join(dir, sharedPlan)
	if err := await(ctx, present(plan)); errors.Is(err, context.Canceled) {
		return 0, nil
	} else if err != nil {
		return 1, err
	}
	log, err := os.Create(filepath.Join(dir, sharedLog))
	if err != nil {
		return 1, err
	}
	defer log.Close()
	code := replica(ctx, plan, filepath.Join(dir, sharedRun), filepath.Join(dir, sharedLimits), io.MultiWriter(stderr, log))
	return code, putJSON(filepath.Join(dir, sharedEnd), replicaEnd{ExitCode: code})
}

func lockFree(file *os.File) (bool, error) {
	err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the lock %s: %w", file.Name(), err)
	}
	return true, syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}

func present(path string) func() (bool, error) {
	return func() (bool, error) {
		_, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
}

func await(ctx context.Context, done func() (bool, error)) error {
	for {
		if ok, err := done(); ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(sharedPoll):
		}
	}
}

func getJSON(path string, into any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

// putJSON writes v to path whole, so that no reader of path sees a part of it.
func putJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".part", data, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}
