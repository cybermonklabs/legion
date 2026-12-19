//go:build linux

package storetest

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// runRecordForm is the first line of a run record. A record of another form, an older or a newer
// storetest's, is one this sweep cannot read, so it keeps the databases of that record's run.
const runRecordForm = "storetest run record 1"

// runRecord is this binary's run record (claimRun): the path of the file, and a descriptor of it
// that holds its flock. Nothing closes or unlocks that descriptor. flock(2) lets a lock go only
// once every descriptor of its open file is closed, and this one stays open across exec, so each
// process this binary starts, and each that one starts in turn, holds the lock too: a child that
// still uses a private database keeps its run from every sweep after this binary has ended.
var runRecord struct {
	fd   int
	path string
}

// runRecords is the directory of the effective user's run records: storetest-runs-<uid> in the
// temporary directory, so a sweep reads the records of the binaries that ran beside it under the
// same TMPDIR, and no other's.
func runRecords() string {
	return filepath.Join(os.TempDir(), "storetest-runs-"+strconv.Itoa(os.Geteuid()))
}

// claimRun draws this binary's run and makes its record in runRecords (makeRunRecord), whose
// descriptor it then leaves open across exec (runRecord), before any private database of the run
// exists (openAdmin). A run that already has a record is drawn again. The directory must be a
// directory of this user's alone: in a shared temporary directory another user could make it
// first, open to every user, and plant or remove records.
func claimRun() (string, error) {
	dir := runRecords()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("make the run records' directory: %w", err)
	}
	if why := foreignRecords(dir); why != "" {
		return "", fmt.Errorf("make this binary's run record: %s: remove %s", why, dir)
	}
	boot, err := bootID()
	if err != nil {
		return "", err
	}
	for range 3 {
		run, err := randomSuffix()
		if err != nil {
			return "", err
		}
		fd, path, err := makeRunRecord(dir, run, boot)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
			_ = unix.Close(fd)
			_ = os.Remove(path)
			return "", fmt.Errorf("leave the run record %s open across exec: %w", path, err)
		}
		runRecord.fd, runRecord.path = fd, path
		return run, nil
	}
	return "", errors.New("make this binary's run record: three random runs each had one")
}

// makeRunRecord makes run's record in dir and answers a descriptor of it, closed on exec, that
// holds its exclusive flock, and its path. Under a name no sweep reads, it creates the file, takes
// the lock without waiting, and writes runRecordForm, the run and boot, each on a line of its own;
// then it links the file to the run's own name, which a sweep reads, and fails where that name is
// taken. So a sweep never finds a record unlocked or half written while its maker runs.
func makeRunRecord(dir, run, boot string) (int, string, error) {
	making := filepath.Join(dir, ".making-"+run)
	fd, err := unix.Open(making, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return -1, "", fmt.Errorf("make the run record %s: %w", making, err)
	}
	fail := func(err error) (int, string, error) {
		_ = unix.Close(fd)
		_ = os.Remove(making)
		return -1, "", err
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fail(fmt.Errorf("lock the run record %s: %w", making, err))
	}
	content := []byte(runRecordForm + "\n" + run + "\n" + boot + "\n")
	if n, err := unix.Write(fd, content); err != nil || n != len(content) {
		return fail(fmt.Errorf("write the run record %s: wrote %d of %d bytes: %v", making, n, len(content), err))
	}
	path := filepath.Join(dir, run)
	if err := os.Link(making, path); err != nil {
		return fail(err)
	}
	_ = os.Remove(making)
	return fd, path, nil
}

// removeRunRecord removes this binary's run record (Run, once no database of its run is left).
// Its descriptor stays open and locked until this process and every process that holds it end.
func removeRunRecord() {
	if runRecord.path != "" {
		_ = os.Remove(runRecord.path)
	}
}

// bootID is the boot id of the running kernel, which a record carries: a flock is a lock of one
// kernel's open file, so only a sweep on the kernel that made a record can read its lock.
func bootID() (string, error) {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("read the kernel's boot id: %w", err)
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		return "", errors.New("read the kernel's boot id: /proc/sys/kernel/random/boot_id is empty")
	}
	return id, nil
}

// localFilesystems are the filesystems, by the magic statfs(2) answers, whose flocks the running
// kernel keeps for every process that opens the file. A network or FUSE filesystem, and 9p, can
// show one file to two kernels, or to two mounts of one kernel, whose locks never meet
// (flock(2), "NFS details").
var localFilesystems = map[int64]bool{
	unix.TMPFS_MAGIC:           true,
	unix.RAMFS_MAGIC:           true,
	unix.EXT4_SUPER_MAGIC:      true,
	unix.XFS_SUPER_MAGIC:       true,
	unix.BTRFS_SUPER_MAGIC:     true,
	unix.OVERLAYFS_SUPER_MAGIC: true,
	unix.F2FS_SUPER_MAGIC:      true,
	unix.BCACHEFS_SUPER_MAGIC:  true,
	0x2fc12fc1:                 true, // ZFS, which x/sys/unix names no constant for
}

// foreignRecords answers why dir is not a directory of the effective user's alone, or "".
func foreignRecords(dir string) string {
	var stat unix.Stat_t
	if err := unix.Lstat(dir, &stat); err != nil {
		return fmt.Sprintf("the run records' directory %s cannot be read: %v", dir, err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || int(stat.Uid) != os.Geteuid() || stat.Mode&0o777 != 0o700 {
		return fmt.Sprintf("the run records' directory %s is not a directory of uid %d with mode 0700 (mode %#o, owner %d)", dir, os.Geteuid(), stat.Mode, stat.Uid)
	}
	return ""
}

// untrustedRecords answers why a sweep cannot read the locks of the records in dir, or "" where it
// can: dir is the effective user's alone (foreignRecords), on a local filesystem.
func untrustedRecords(dir string) string {
	if why := foreignRecords(dir); why != "" {
		return why
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return fmt.Sprintf("the filesystem of the run records' directory %s cannot be read: %v", dir, err)
	}
	if !localFilesystems[int64(stat.Type)] {
		return fmt.Sprintf("the run records' directory %s is on a filesystem of type %#x, whose locks this kernel may not keep for every process that opens a record", dir, stat.Type)
	}
	return ""
}

// takeEndedRun reads run's record in dir. Where every process that held the record has ended, it
// answers a descriptor that holds the record's lock, which the sweep keeps through each drop of
// the run's databases (sweepRun). Where a process still holds it, it answers live. Otherwise it
// answers why it cannot tell, and the sweep keeps the run's databases: the record is missing, is
// not a regular file of this user's, is of another form or another run, was made on another
// kernel, or was replaced or removed while it was read. It never creates a record.
func takeEndedRun(dir, run, boot string) (fd int, live bool, why string) {
	path := filepath.Join(dir, run)
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return -1, false, "no record of it is in " + dir + ": its binary ran under another TMPDIR or on another machine, or ended before it made one"
	}
	if err != nil {
		return -1, false, fmt.Sprintf("its record %s cannot be opened: %v", path, err)
	}
	keep := func(why string) (int, bool, string) {
		_ = unix.Close(fd)
		return -1, false, why
	}
	var held unix.Stat_t
	if err := unix.Fstat(fd, &held); err != nil {
		return keep(fmt.Sprintf("its record %s cannot be read: %v", path, err))
	}
	if held.Mode&unix.S_IFMT != unix.S_IFREG || int(held.Uid) != os.Geteuid() {
		return keep(fmt.Sprintf("its record %s is not a regular file of this user's", path))
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			_ = unix.Close(fd)
			return -1, true, ""
		}
		return keep(fmt.Sprintf("its record %s cannot be locked: %v", path, err))
	}
	content := make([]byte, 256)
	n, err := unix.Pread(fd, content, 0)
	if err != nil {
		return keep(fmt.Sprintf("its record %s cannot be read: %v", path, err))
	}
	lines := strings.Split(string(content[:n]), "\n")
	if len(lines) != 4 || lines[0] != runRecordForm || lines[1] != run || lines[3] != "" {
		return keep(fmt.Sprintf("its record %s is no record of the form %q for run %s", path, runRecordForm, run))
	}
	if lines[2] != boot {
		return keep(fmt.Sprintf("its record %s was made on the kernel of boot %s, not on this one (%s), whose locks say nothing of that kernel's processes", path, lines[2], boot))
	}
	var named unix.Stat_t
	if err := unix.Stat(path, &named); err != nil || named.Dev != held.Dev || named.Ino != held.Ino {
		return keep(fmt.Sprintf("its record %s was replaced or removed while this sweep read it", path))
	}
	return fd, false, ""
}

// releaseEndedRun lets go of the record of run that takeEndedRun took, removing it first where
// removed: once no database of the run is left on the server.
func releaseEndedRun(dir, run string, fd int, removed bool) {
	if removed {
		_ = os.Remove(filepath.Join(dir, run))
	}
	_ = unix.Close(fd)
}
