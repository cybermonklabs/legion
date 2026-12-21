package runnerserver

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// stagingUser is the user a staging's code runs as: its Bazel clients, the table's checks and the
// history step's scripts. It writes the working tree, the Bazel output bases and its run's own
// directory, and reads none of the server's credentials.
type stagingUser struct {
	uid, gid int
	// credential is the one each of its commands starts with, nil where the user is the server's
	// own, as in the package's tests.
	credential *syscall.Credential
	// chown is os.Lchown, a field so that a test without root sees each change of owner.
	chown func(path string, uid, gid int) error
}

// lookupStagingUser is the staging user of that name.
func lookupStagingUser(name string) (stagingUser, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return stagingUser{}, fmt.Errorf("the staging user %q: %w", name, err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return stagingUser{}, fmt.Errorf("the staging user %q has the user id %q: %w", name, u.Uid, err)
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return stagingUser{}, fmt.Errorf("the staging user %q has the group id %q: %w", name, u.Gid, err)
	}
	s := stagingUser{uid: uid, gid: gid, chown: os.Lchown}
	if uid == os.Getuid() {
		return s, nil
	}
	ids, err := u.GroupIds()
	if err != nil {
		return stagingUser{}, fmt.Errorf("the groups of the staging user %q: %w", name, err)
	}
	groups := make([]uint32, 0, len(ids))
	for _, id := range ids {
		g, err := strconv.ParseUint(id, 10, 32)
		if err != nil {
			return stagingUser{}, fmt.Errorf("the staging user %q is in the group %q: %w", name, id, err)
		}
		groups = append(groups, uint32(g))
	}
	s.credential = &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid), Groups: groups}
	return s, nil
}

// other says the staging user is not the server's own, so the server hands it what it writes.
func (u stagingUser) other() bool { return u.credential != nil }

// own makes path a directory of the staging user's, made where it is missing.
func (u stagingUser) own(path string, mode os.FileMode) error {
	return u.dir(path, u.uid, mode)
}

// share makes path a directory of the server's that the staging user's group writes into, sticky,
// so the staging user writes into it but can neither rename nor delete an entry of the server's
// in it: the checkout's .git, or a directory of a run's that the server writes a file into.
func (u stagingUser) share(path string) error {
	return u.dir(path, os.Getuid(), 0o770|os.ModeSticky)
}

// dir makes path a directory, owned by uid and the staging user's group, with mode. It changes
// the directory through a descriptor opened without following a link, so a link the staging user
// left where a directory should be is refused, and never makes the server change what it names.
func (u stagingUser) dir(path string, uid int, mode os.FileMode) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("%s is no directory: %w", path, err)
	}
	defer f.Close()
	if u.other() {
		if err := f.Chown(uid, u.gid); err != nil {
			return err
		}
	}
	return f.Chmod(mode)
}

// writeRunFile writes a file of the server's into a directory of the staging user's run, never
// through a link the staging user left at its name.
func writeRunFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

// ownTree makes every file and directory under root the staging user's, without following a link.
// It changes the owner only of an entry whose owner or group is not the staging user's already: a
// change of owner changes the entry's ctime, which Bazel's warm server and git's index read as a
// change of the file.
func (u stagingUser) ownTree(root string, skip string) error {
	if !u.other() {
		return nil
	}
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == skip {
			return filepath.SkipDir
		}
		if path == root {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if owner := info.Sys().(*syscall.Stat_t); int(owner.Uid) == u.uid && int(owner.Gid) == u.gid {
			return nil
		}
		return u.chown(path, u.uid, u.gid)
	})
}
