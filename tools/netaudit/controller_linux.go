package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var errProbe = errors.New("network probe mismatch")

type controller struct {
	config configuration
	machine *machine
	state sessionState
	failure error
	watchCancel func()
	acquireCancel func()
	ownerDone <-chan error
	acquireDone <-chan error
	openAt time.Time
	activeCase string
	expected map[string]map[string]string
}

func newController(config configuration, m *machine) *controller {
	return &controller{config: config, machine: m, state: sessionState{Phase: "idle", Completed: make(map[string]bool)}}
}

func (c *controller) log(event string, data any) error {
	entry := record{At: time.Now().UTC(), Event: event, Data: data}
	if c.state.Active != nil { entry.Label = c.state.Active.Label; entry.PID = c.state.Active.PID }
	file, err := os.OpenFile(c.machine.path(stateDirectory+"/events.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil { return err }
	err = json.NewEncoder(file).Encode(entry)
	return errors.Join(err, file.Close())
}

func (c *controller) persist() error {
	c.state.Config = c.config
	data, err := json.MarshalIndent(c.state, "", "  ")
	if err != nil { return err }
	if err := c.machine.write(stateDirectory+"/state.next", data, 0o600); err != nil { return err }
	if err := os.Rename(c.machine.path(stateDirectory+"/state.next"), c.machine.path(stateDirectory+"/state.json")); err != nil { return err }
	return nil
}

func (c *controller) arm(ctx context.Context) (err error) {
	if c.config, err = validateConfiguration(c.config); err != nil { return err }
	if err := c.machine.mkdir(stateDirectory, 0o755); err != nil { return err }
	if err := c.check(ctx); err != nil { return err }
	defer func() { if err != nil { err = c.abort(ctx, err) } }()
	if err := c.prepare(ctx); err != nil { return err }
	c.state.Armed, c.state.Phase = true, "prepared"
	if err := c.machine.write(stateDirectory+"/armed", []byte(strconv.Itoa(c.config.Owner)+"\n"), 0o644); err != nil { return err }
	if err := c.persist(); err != nil { return err }
	return c.log("armed", c.config)
}

func (c *controller) handle(ctx context.Context, r request) error {
	if r.Command == "disarm" { return c.disarm(ctx) }
	if !c.state.Armed { return errors.New("audit session is not armed") }
	if c.failure != nil && r.Command != "acquire-close" && r.Command != "end" { return fmt.Errorf("audit session already failed: %w", c.failure) }
	var err error
	switch r.Command {
	case "begin": err = c.begin(ctx, r)
	case "end":
		if c.state.Active == nil || r.PID != c.state.Active.PID || r.Label != c.state.Active.Label || c.state.Active.Kind != "action" { err = errors.New("end does not match the active action") } else { err = c.quiesce(ctx, false) }
	case "probe":
		if c.state.Active == nil { err = errors.New("probe requires a subwindow") } else { err = c.probe(ctx, r.Phase) }
	case "restrict":
		if c.state.Active == nil || c.state.Phase != "probed-before" { err = errors.New("restrict requires a probed-before subwindow") } else { err = c.restrict(ctx) }
	case "acquire-open":
		err = c.acquireOpen(ctx, r)
		if err != nil && c.state.Latch && c.state.Active != nil && c.state.Phase == "running" {
			c.remember(err)
			return errors.Join(err, c.persist())
		}
	case "acquire-close": err = c.acquireClose(ctx, r)
	default: err = fmt.Errorf("unknown controller command %q", r.Command)
	}
	if err != nil { return c.abort(ctx, err) }
	return c.persist()
}

func (c *controller) begin(ctx context.Context, r request) error {
	if c.state.Active != nil { return errors.New("overlapping subwindow or missing end") }
	rows, err := inventory()
	if err != nil { return err }
	row, ok := rows[r.Label]
	if !ok { return fmt.Errorf("unregistered label %s", r.Label) }
	if r.Kind != "test" && r.Kind != "action" { return fmt.Errorf("invalid owner kind %s", r.Kind) }
	if r.Kind == "test" {
		if r.Label != c.config.Label { return fmt.Errorf("test label %s is not this session's target", r.Label) }
		for _, producer := range c.config.Producers { if !c.state.Completed[producer] { return fmt.Errorf("test began before producer %s ended", producer) } }
	} else {
		if row.Mode != "build" || !slices.Contains(c.config.Producers, r.Label) { return fmt.Errorf("unregistered producer %s", r.Label) }
		for _, producer := range row.Producers { if !c.state.Completed[producer] { return fmt.Errorf("producer %s began before %s ended", r.Label, producer) } }
	}
	if c.state.Completed[r.Label] { return fmt.Errorf("duplicate subwindow for %s", r.Label) }
	if r.PID <= 1 || r.PID == os.Getpid() || r.PID == c.config.Owner { return errors.New("cannot attach controller or session supervisor") }
	uid, err := processUID(c.machine, r.PID)
	if err != nil || uid != c.config.UID { return errors.New("attach owner UID differs from the original command UID") }
	original, err := c.machine.membership(r.PID)
	if err != nil { return err }
	if strings.HasPrefix(original, c.state.Snapshot.Slice+"/") { return errors.New("owner is already attached") }
	done, cancel, err := c.machine.watch(r.PID)
	if err != nil { return err }
	c.ownerDone, c.watchCancel = done, cancel
	c.state.Sequence++
	leaf := c.state.Snapshot.Slice+"/owner-"+strconv.Itoa(r.PID)+"-"+strconv.Itoa(c.state.Sequence)
	c.state.Active = &window{Kind: r.Kind, Label: r.Label, Mode: row.Mode, PID: r.PID, Original: original, Leaf: leaf}
	if row.Mode == "runtime+fixture" {
		logPath, offset, err := regularLog(c.machine, r.PID)
		if err != nil { return err }
		c.state.Active.LogPath, c.state.Active.LogOffset = logPath, 0
		if err := c.drainCases(ctx, offset); err != nil { return err }
	}
	if err := c.machine.mkdir("/sys/fs/cgroup"+leaf, 0o755); err != nil { return err }
	inode, err := c.machine.inode("/sys/fs/cgroup"+leaf)
	if err != nil { return err }
	c.state.Active.Inode = inode
	if err := c.persist(); err != nil { return err }
	if err := c.checkDockerObjects(ctx); err != nil { return err }
	if err := c.probe(ctx, "before"); err != nil { return err }
	c.state.Phase = "probed-before"
	if err := c.persist(); err != nil { return err }
	if err := c.restrict(ctx); err != nil { return err }
	if err := c.machine.move(r.PID, leaf); err != nil { return err }
	actual, err := c.machine.membership(r.PID)
	if err != nil || actual != leaf { return fmt.Errorf("owner membership mismatch: got %s: %v", actual, err) }
	select { case <-done: return errors.New("owner exited before attach acknowledgement"); default: }
	c.state.Phase = "running"
	return c.log("running", map[string]any{"pid": r.PID, "original": original, "leaf": leaf, "inode": inode})
}

func (c *controller) ownerExited(ctx context.Context, pid int) error {
	if c.state.Active == nil || c.state.Active.PID != pid { return nil }
	if c.state.Active.Kind == "action" { return c.abort(ctx, errors.New("action owner exited without end")) }
	if c.state.Active.Mode == "runtime+fixture" && (!c.state.Latch || !c.state.AcquisitionClosed) { return c.abort(ctx, errors.New("fixture test exited without one complete acquisition boundary")) }
	if err := c.quiesce(ctx, true); err != nil { return c.abort(ctx, err) }
	if c.failure != nil { return c.abort(ctx, c.failure) }
	return c.persist()
}

func (c *controller) quiesce(ctx context.Context, exited bool) error {
	w := c.state.Active
	if w == nil { return nil }
	if c.state.Phase == "acquiring" {
		if err := c.closeAcquisition(ctx, -1, "owner exited"); err != nil { return err }
	}
	if err := c.readback(ctx); err != nil { return err }
	if err := c.verifyInodes(); err != nil { return err }
	if inode, err := c.machine.inode("/sys/fs/cgroup"+w.Leaf); err != nil || inode != w.Inode { return errors.New("owner leaf inode changed") }
	if !exited && w.Kind == "action" {
		if _, err := c.machine.membership(w.PID); err == nil {
			if err := c.machine.move(w.PID, w.Original); err != nil { return err }
			if actual, err := c.machine.membership(w.PID); err != nil || actual != w.Original { return errors.New("ending action was not restored to its original cgroup") }
		}
	}
	for _, family := range []string{"iptables", "ip6tables"} {
		data, err := c.machine.command(ctx, true, family, "-L", "LNA-OUT", "-v", "-x", "-n")
		if err != nil { return err }
		if err := c.log("counters-"+family, string(data)); err != nil { return err }
	}
	if err := c.log("quiesced-membership", c.leafMembers()); err != nil { return err }
	if err := c.killLeaf(ctx); err != nil { return err }
	if c.watchCancel != nil { c.watchCancel(); c.watchCancel = nil; c.ownerDone = nil }
	if err := c.restoreRules(ctx); err != nil { return err }
	if err := c.checkDockerObjects(ctx); err != nil { return err }
	if err := c.probe(ctx, "after"); err != nil { return err }
	c.state.Completed[w.Label] = true
	c.state.Active, c.expected = nil, nil
	c.state.Phase = "prepared"
	return c.log("quiesced", map[string]any{"label": w.Label, "pid": w.PID})
}

func (c *controller) leafMembers() string {
	if c.state.Active == nil { return "" }
	data, err := c.machine.read("/sys/fs/cgroup"+c.state.Active.Leaf+"/cgroup.procs")
	if err != nil { return err.Error() }
	return string(data)
}

func (c *controller) killLeaf(ctx context.Context) error {
	w := c.state.Active
	if w == nil || !c.machine.exists("/sys/fs/cgroup"+w.Leaf) { return nil }
	if !strings.HasPrefix(w.Leaf, c.state.Snapshot.Slice+"/owner-") { return errors.New("refusing to kill a non-owner leaf") }
	inode, err := c.machine.inode("/sys/fs/cgroup"+w.Leaf)
	if err != nil || inode != w.Inode { return errors.New("refusing to kill a replaced owner leaf") }
	if err := c.machine.kill(w.Leaf); err != nil { return err }
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := waitEmpty(bounded, c.machine.path("/sys/fs/cgroup"+w.Leaf+"/cgroup.events")); err != nil { return err }
	return c.machine.remove("/sys/fs/cgroup"+w.Leaf)
}

func (c *controller) remember(err error) {
	c.failure = errors.Join(c.failure, err)
	c.state.Failure = c.failure.Error()
	_ = c.log("failure", c.state.Failure)
}

func (c *controller) abort(ctx context.Context, cause error) error {
	c.remember(cause)
	return errors.Join(cause, c.disarm(context.WithoutCancel(ctx)))
}

func (c *controller) disarm(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	var problems []error
	if c.acquireCancel != nil { c.acquireCancel(); c.acquireCancel = nil; c.acquireDone = nil }
	if c.watchCancel != nil { c.watchCancel(); c.watchCancel = nil; c.ownerDone = nil }
	if c.state.Active != nil {
		w := c.state.Active
		if w.Kind == "action" {
			if actual, err := c.machine.membership(w.PID); err == nil && actual == w.Leaf { problems = append(problems, c.machine.move(w.PID, w.Original)) }
		}
		problems = append(problems, c.killLeaf(ctx))
	}
	problems = append(problems, c.restoreRules(ctx))
	if c.state.Active != nil && c.state.Snapshot.Slice != "" { problems = append(problems, c.probe(ctx, "after")) }
	if c.state.Snapshot.Slice != "" {
		_, err := c.machine.command(ctx, true, "systemctl", "stop", holderUnit)
		problems = append(problems, err)
		_, err = c.machine.command(ctx, true, "systemctl", "stop", sliceUnit)
		problems = append(problems, err)
		data, err := c.machine.command(ctx, false, "systemctl", "show", sliceUnit, "-p", "ActiveState", "--value")
		if err != nil || strings.TrimSpace(string(data)) != "inactive" { problems = append(problems, fmt.Errorf("slice was not stopped: %s: %v", data, err)) }
	}
	if err := c.machine.remove(stateDirectory+"/armed"); err != nil && !errors.Is(err, os.ErrNotExist) { problems = append(problems, err) }
	c.state.Armed, c.state.Phase = false, "restored"
	problems = append(problems, c.log("restored", map[string]any{"failure": c.state.Failure}), c.persist())
	if c.config.Artifacts != "" {
		problems = append(problems, c.copyRecords())
	}
	return errors.Join(problems...)
}

func (c *controller) copyRecords() error {
	if err := os.MkdirAll(c.config.Artifacts, 0o755); err != nil { return err }
	for _, name := range []string{"state.json", "events.jsonl", "iptables.baseline", "ip6tables.baseline"} {
		data, err := c.machine.read(stateDirectory+"/"+name)
		if errors.Is(err, os.ErrNotExist) { continue }
		if err != nil { return err }
		path := filepath.Join(c.config.Artifacts, "netaudit-"+name)
		if err := os.WriteFile(path, data, 0o600); err != nil { return err }
		if c.machine.root == "" { if err := os.Chown(path, c.config.UID, -1); err != nil { return err } }
	}
	return nil
}
