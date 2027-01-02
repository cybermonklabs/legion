package dispatchcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"syscall"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
)

const stateLockFile = "state.lock"

var sessionDirectoryName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

type localState struct {
	getenv func(string) string
	clock  dispatchclient.Clock
}

// SessionMemory is the persisted state of one session.
type SessionMemory struct {
	Advice   []string `json:"advice"`
	Pictures []string `json:"pictures"`
	Follows  []string `json:"follows"`
}

// ResultEntry is one line in a session's local result ledger.
type ResultEntry struct {
	At      string `json:"at"`
	Tool    string `json:"tool"`
	Details any    `json:"details,omitempty"`
	Error   string `json:"error,omitempty"`
}

func (s localState) HeldRights() ([]clikit.Right, bool) { return readHeldRights(s.getenv) }

func (s localState) SaveRights(rights []clikit.Right) error {
	if rights == nil {
		rights = []clikit.Right{}
	}
	return s.withLock(func(root string) error { return writeJSON(filepath.Join(root, heldRightsFile), rights) })
}

func (s localState) withLock(update func(root string) error) error {
	root := stateRoot(s.getenv)
	if root == "" {
		return errors.New("set DISPATCH_STATE_DIR, XDG_STATE_HOME or HOME to store Dispatch state")
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(root, stateLockFile), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		return err
	}
	return update(root)
}

func sessionDirectory(root, session string) (string, error) {
	if root == "" {
		return "", errors.New("Dispatch state directory is unknown")
	}
	if !sessionDirectoryName.MatchString(session) || session == "." || session == ".." {
		return "", fmt.Errorf("the session id %q is not a valid state directory name", session)
	}
	return filepath.Join(root, "sessions", session), nil
}

func (s localState) UpdateSession(session string, update func(*SessionMemory) error, entry *ResultEntry) error {
	return s.withLock(func(string) error { return s.updateSession(session, update, entry) })
}

func (s localState) updateSession(session string, update func(*SessionMemory) error, entry *ResultEntry) error {
	dir, err := sessionDirectory(stateRoot(s.getenv), session)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	path := filepath.Join(dir, "state.json")
	state := SessionMemory{Advice: []string{}, Pictures: []string{}, Follows: []string{}}
	var kept map[string]json.RawMessage
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &state); err != nil {
			return fmt.Errorf("cannot read %s: %w", path, err)
		}
		if err := json.Unmarshal(raw, &kept); err != nil {
			return fmt.Errorf("cannot read %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if update != nil {
		if err := update(&state); err != nil {
			return err
		}
	}
	if entry != nil {
		line := *entry
		line.At = s.clock.Now().UTC().Format("2006-01-02T15:04:05.000Z")
		if err := appendResult(dir, line); err != nil {
			return err
		}
	}
	if len(kept) == 0 {
		return writeJSON(path, state)
	}
	for key, values := range map[string][]string{"advice": state.Advice, "pictures": state.Pictures, "follows": state.Follows} {
		data, err := json.Marshal(values)
		if err != nil {
			return err
		}
		kept[key] = data
	}
	return writeJSON(path, kept)
}

func appendResult(dir string, entry ResultEntry) error {
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "results.jsonl")
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	_, write := file.Write(append(data, '\n'))
	return errors.Join(write, file.Close())
}

func writeJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".dispatch-state-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, write := temp.Write(append(data, '\n'))
	if err := errors.Join(write, temp.Close()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), path)
}

func (x *commandExec) State() State { return localState{getenv: x.getenv, clock: x.clock} }
