//go:build citoolsproof_native

package citoolsproof

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type nmMountEntry struct {
	ID        int    `json:"id"`
	Parent    int    `json:"parent"`
	Target    string `json:"target"`
	Options   string `json:"vfs-options"`
	FSType    string `json:"fstype"`
	FSOptions string `json:"fs-options"`
}

type nmMount struct {
	path          string
	tmpfsID       int
	overlayID     int
	bindAttempted bool
	overlaid      bool
	cleaned       bool
	record        map[string]any
}

func nmNewMount(t *testing.T, path string, env []string, caseDir string) *nmMount {
	t.Helper()
	var err error
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	options := fmt.Sprintf("size=128k,mode=0700,uid=%d,gid=%d", os.Geteuid(), os.Getegid())
	mount := &nmMount{path: path, record: map[string]any{"path": path, "options": options}}
	before, err := mount.kernelStack()
	if err != nil || len(before) != 0 {
		t.Fatalf("mount path must start unmounted: stack=%v error=%v", before, err)
	}
	t.Cleanup(func() { mount.cleanup(t, env, caseDir) })
	result := procRun(t, procSpec{Args: []string{"sudo", "-n", "mount", "-t", "tmpfs", "-o", options, "tmpfs", path}, Dir: caseDir, Env: env, Timeout: 10 * time.Second})
	nmProcessEvidence(t, "mount", []string{"sudo", "-n", "mount", "-t", "tmpfs", "-o", options, "tmpfs", path}, result)
	mount.record["mount_exit"], mount.record["mount_timed_out"] = result.Status, result.TimedOut
	// Read the kernel table even after a failed or timed-out command: a mount may have taken effect.
	stack, err := mount.stack(t, "mounts-after-tmpfs", env, caseDir, true)
	if len(stack) > 0 {
		mount.tmpfsID = stack[0].ID
	}
	spEvidenceJSON(t, "mount.json", mount.record)
	if result.Status != 0 || result.TimedOut || err != nil || len(stack) == 0 || stack[0].FSType != "tmpfs" {
		t.Fatalf("required tmpfs mount failed: exit=%d timed_out=%v stack=%v error=%v", result.Status, result.TimedOut, stack, err)
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		t.Fatal(err)
	}
	size := stat.Blocks * uint64(stat.Bsize)
	mount.record["bytes"], mount.record["read_only"] = size, stat.Flags&1 != 0
	mount.record["mounted"], mount.record["tmpfs_id"] = true, mount.tmpfsID
	spEvidenceJSON(t, "mount.json", mount.record)
	if size > 128*1024 || stat.Flags&1 != 0 {
		t.Fatalf("tmpfs must start writable and <=128 KiB: %v", mount.record)
	}
	return mount
}

func (mount *nmMount) stack(t *testing.T, label string, env []string, caseDir string, allowAbsent bool) ([]nmMountEntry, error) {
	findmnt, err := exec.LookPath("findmnt")
	if err != nil {
		return nil, err
	}
	command := []string{findmnt, "--kernel", "--all", "--list", "--json", "--mountpoint", mount.path, "--output", "ID,PARENT,TARGET,VFS-OPTIONS,FSTYPE,FS-OPTIONS"}
	result := procRun(t, procSpec{Args: command, Dir: caseDir, Env: env, Timeout: 10 * time.Second})
	nmProcessEvidence(t, label, command, result)
	if allowAbsent && result.Status == 1 && !result.TimedOut && len(result.Stderr) == 0 {
		return nil, nil
	}
	if result.Status != 0 || result.TimedOut {
		return nil, fmt.Errorf("findmnt exit=%d timed_out=%v: %s", result.Status, result.TimedOut, result.Stderr)
	}
	var table struct {
		Filesystems []nmMountEntry `json:"filesystems"`
	}
	if err := json.Unmarshal(result.Stdout, &table); err != nil {
		return nil, err
	}
	if len(table.Filesystems) == 0 {
		return nil, fmt.Errorf("findmnt returned no mounts at %s", mount.path)
	}
	parents := map[int]bool{}
	for _, entry := range table.Filesystems {
		if entry.Target != mount.path {
			return nil, fmt.Errorf("findmnt returned another target: %s", entry.Target)
		}
		parents[entry.Parent] = true
	}
	sort.SliceStable(table.Filesystems, func(i, j int) bool { return !parents[table.Filesystems[i].ID] && parents[table.Filesystems[j].ID] })
	return table.Filesystems, nil
}

// readOnly covers the private directories only once mise's native request proves they exist.
// The bind owns its read-only flag independently of the writable files open on the lower tmpfs.
func (mount *nmMount) readOnly(t *testing.T, env []string, caseDir string) {
	mount.overlaid = true
	transition := map[string]any{"request_client": "native-mise"}
	mount.record["overlay"] = transition
	defer func() { spEvidenceJSON(t, "mount.json", mount.record) }()
	var directories []string
	err := filepath.WalkDir(mount.path, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && path != mount.path {
			directories = append(directories, path)
		}
		return nil
	})
	if err != nil || len(directories) == 0 {
		t.Errorf("EROFS request preceded private download directories: %v", err)
		return
	}
	before, err := mount.stack(t, "mounts-before-bind", env, caseDir, false)
	if err != nil {
		t.Error(err)
		return
	}
	below := map[int]bool{}
	for _, entry := range before {
		below[entry.ID] = true
	}
	command := []string{"sudo", "-n", "mount", "--bind", mount.path, mount.path}
	mount.bindAttempted = true
	bound := procRun(t, procSpec{Args: command, Dir: caseDir, Env: env, Timeout: 10 * time.Second})
	nmProcessEvidence(t, "overlay", command, bound)
	stack, err := mount.stack(t, "mounts-after-bind", env, caseDir, false)
	if len(stack) > 0 && !below[stack[0].ID] {
		mount.overlayID = stack[0].ID
		transition["mount_id"] = mount.overlayID
	}
	transition["bind_exit"], transition["bind_timed_out"] = bound.Status, bound.TimedOut
	if bound.Status != 0 || bound.TimedOut || err != nil || mount.overlayID == 0 {
		t.Errorf("owned bind failed: exit=%d stack=%v error=%v", bound.Status, stack, err)
		return
	}
	command = []string{"sudo", "-n", "mount", "-o", "remount,bind,ro", mount.path}
	remounted := procRun(t, procSpec{Args: command, Dir: caseDir, Env: env, Timeout: 10 * time.Second})
	nmProcessEvidence(t, "remount", command, remounted)
	stack, err = mount.stack(t, "mounts-after-remount", env, caseDir, false)
	transition["remount_exit"], transition["remount_timed_out"], transition["mounts"] = remounted.Status, remounted.TimedOut, stack
	var stat syscall.Statfs_t
	statErr := syscall.Statfs(mount.path, &stat)
	transition["bytes"], transition["read_only"] = stat.Blocks*uint64(stat.Bsize), stat.Flags&1 != 0
	observations := make([]map[string]any, 0, len(directories))
	for _, directory := range directories {
		errno := nmProbeErrno(directory, nil)
		observations = append(observations, map[string]any{"path": directory, "write_errno": int(errno)})
		if errno != syscall.EROFS {
			t.Errorf("private download directory write errno=%d, want EROFS", errno)
		}
	}
	transition["directories"] = observations
	if remounted.Status != 0 || remounted.TimedOut || err != nil || statErr != nil || len(stack) == 0 || stack[0].ID != mount.overlayID || !strings.Contains(","+stack[0].Options+",", ",ro,") || stat.Flags&1 == 0 || stat.Blocks*uint64(stat.Bsize) > 128*1024 {
		t.Errorf("read-only bind transition not established: %v errors=%v/%v", transition, err, statErr)
	}
}

func (mount *nmMount) observeFull(t *testing.T) {
	t.Helper()
	// The native writer may remove its temporary file on failure. A new real write still
	// crosses this mounted filesystem's capacity and must return errno 28, not an inferred label.
	errno := nmProbeErrno(mount.path, make([]byte, nmFileLimit))
	mount.record["write_errno"] = int(errno)
	spEvidenceJSON(t, "mount.json", mount.record)
	if errno != syscall.ENOSPC {
		t.Errorf("owned tmpfs write errno=%d, want ENOSPC", errno)
	}
}

func (mount *nmMount) cleanup(t *testing.T, env []string, caseDir string) {
	t.Helper()
	if mount.cleaned {
		return
	}
	defer func() { spEvidenceJSON(t, "mount.json", mount.record) }()
	// The command may have mounted successfully before findmnt failed to return its ID.
	// The path started unmounted, so recover only a tmpfs and its attempted bind at this path.
	stack, err := mount.cleanupStack(t, "mounts-before-cleanup", env, caseDir)
	if err != nil {
		t.Error(err)
		return
	}
	if len(stack) == 0 {
		if mount.tmpfsID != 0 || mount.record["mount_exit"] == 0 {
			t.Error("owned tmpfs disappeared before cleanup")
		}
		mount.cleaned = true
		mount.record["unmounted"] = true
		return
	}
	bottom := stack[len(stack)-1]
	if len(stack) > 2 || bottom.FSType != "tmpfs" || mount.tmpfsID != 0 && bottom.ID != mount.tmpfsID ||
		len(stack) == 2 && (!mount.bindAttempted || stack[0].Parent != bottom.ID || stack[0].FSType != "tmpfs" || mount.overlayID != 0 && stack[0].ID != mount.overlayID) {
		t.Errorf("refusing to remove mounts not owned by this fixture: stack=%v tmpfs=%d overlay=%d", stack, mount.tmpfsID, mount.overlayID)
		return
	}
	mount.tmpfsID = bottom.ID
	if len(stack) == 2 {
		mount.overlayID = stack[0].ID
	} else {
		mount.overlayID = 0
	}
	for _, owned := range []struct {
		id    int
		label string
	}{{mount.overlayID, "overlay"}, {mount.tmpfsID, "tmpfs"}} {
		if owned.id == 0 {
			continue
		}
		stack, err := mount.cleanupStack(t, "mounts-before-"+owned.label+"-unmount", env, caseDir)
		if err != nil {
			t.Error(err)
			return
		}
		if len(stack) == 0 || stack[0].ID != owned.id {
			t.Errorf("refusing to remove unexpected top mount: want=%d stack=%v", owned.id, stack)
			return
		}
		command := []string{"sudo", "-n", "umount", mount.path}
		result := procRun(t, procSpec{Args: command, Dir: caseDir, Env: env, Timeout: 10 * time.Second})
		nmProcessEvidence(t, owned.label+"-unmount", command, result)
		after, err := mount.cleanupStack(t, "mounts-after-"+owned.label+"-unmount", env, caseDir)
		present := false
		for _, entry := range after {
			present = present || entry.ID == owned.id
		}
		if result.Status != 0 || result.TimedOut || err != nil || present {
			t.Errorf("normal %s unmount failed: exit=%d present=%v error=%v", owned.label, result.Status, present, err)
		}
		if err != nil {
			return
		}
		if present {
			// Detach only the exact owned mount, and never remove the lower tmpfs first.
			if len(after) == 0 || after[0].ID != owned.id {
				return
			}
			command = []string{"sudo", "-n", "umount", "-l", mount.path}
			detached := procRun(t, procSpec{Args: command, Dir: caseDir, Env: env, Timeout: 10 * time.Second})
			nmProcessEvidence(t, owned.label+"-detach", command, detached)
			after, err = mount.cleanupStack(t, "mounts-after-"+owned.label+"-detach", env, caseDir)
			if err != nil {
				t.Error(err)
				return
			}
			for _, entry := range after {
				if entry.ID == owned.id {
					t.Errorf("owned %s remains mounted after cleanup", owned.label)
					return
				}
			}
		}
		mount.record[owned.label+"_unmounted"] = true
	}
	mount.cleaned = true
	mount.record["unmounted"] = true
}

// cleanupStack cross-checks findmnt against the kernel table. A failed or inconsistent
// lookup fails the test but cannot prevent cleanup when the other lookup identifies the mount.
func (mount *nmMount) cleanupStack(t *testing.T, label string, env []string, caseDir string) ([]nmMountEntry, error) {
	stack, lookupErr := mount.stack(t, label, env, caseDir, true)
	kernel, kernelErr := mount.kernelStack()
	if lookupErr != nil {
		t.Errorf("%s: %v", label, lookupErr)
	}
	if kernelErr != nil {
		t.Errorf("%s: read kernel mount identity: %v", label, kernelErr)
		if lookupErr != nil || len(stack) == 0 {
			return nil, fmt.Errorf("%s: cannot establish mount identity: findmnt=%v mountinfo=%v", label, lookupErr, kernelErr)
		}
		return stack, nil
	}
	if lookupErr == nil {
		same := len(stack) == len(kernel)
		if same {
			for i := range stack {
				same = same && stack[i].ID == kernel[i].ID && stack[i].Parent == kernel[i].Parent
			}
		}
		if !same {
			t.Errorf("%s: findmnt disagrees with kernel mount identity: findmnt=%v mountinfo=%v", label, stack, kernel)
		}
	}
	spEvidenceJSON(t, label+".kernel.json", kernel)
	return kernel, nil
}

// kernelStack reads exact mountpoints rather than the containing filesystem. Mountinfo
// also identifies a bind over the tmpfs, whose stat device ID is the same as the lower mount's.
func (mount *nmMount) kernelStack() ([]nmMountEntry, error) {
	file, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var stack []nmMountEntry
	scanner := bufio.NewScanner(file)
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 {
			return nil, fmt.Errorf("malformed kernel mountinfo: %q", scanner.Text())
		}
		if unescape.Replace(fields[4]) != mount.path {
			continue
		}
		separator := 6
		for separator < len(fields) && fields[separator] != "-" {
			separator++
		}
		if separator+3 >= len(fields) {
			return nil, fmt.Errorf("malformed mountinfo at %s: %q", mount.path, scanner.Text())
		}
		id, idErr := strconv.Atoi(fields[0])
		parent, parentErr := strconv.Atoi(fields[1])
		if idErr != nil || parentErr != nil || id <= 0 || parent <= 0 {
			return nil, fmt.Errorf("invalid kernel mount identity at %s: %q", mount.path, scanner.Text())
		}
		stack = append(stack, nmMountEntry{ID: id, Parent: parent, Target: mount.path, Options: fields[5], FSType: fields[separator+1], FSOptions: fields[separator+3]})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	parents := make(map[int]bool, len(stack))
	for _, entry := range stack {
		parents[entry.Parent] = true
	}
	sort.SliceStable(stack, func(i, j int) bool { return !parents[stack[i].ID] && parents[stack[j].ID] })
	return stack, nil
}
