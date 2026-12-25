package record

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

// Format names the shape of Inputs and of the states it holds. A change to either bumps it.
const Format = 1

// Inputs is what one test function used in one run: the files and directories it looked for,
// found or not, the environment of its process and the services it connected to. Complete is
// false when the run cannot show all of that, and Reason then says why: a test without a
// complete record is never reusable. Effects are the paths the test created, changed or removed
// outside its scratch directories; they are no input, but another test that reads one depends
// on this one.
type Inputs struct {
	Format   int       `json:"format"`
	Complete bool      `json:"complete"`
	Reason   string    `json:"reason,omitempty"`
	Files    []File    `json:"files"`
	Env      []Env     `json:"env"`
	Services []Service `json:"services,omitempty"`
	Effects  []string  `json:"effects,omitempty"`
}

// File is one path a test looked at, and what it found there. Path is a slash path from the
// root of the main repository, "@<repository>/<path>" inside the runfiles of another
// repository, or an absolute path. State is one of:
//
//	absent           nothing was there
//	file:<sha256>    a file, by its content
//	dir              a directory the test did not list
//	list:<sha256>    a directory the test listed, by its sorted names
//	link:<target>    a symbolic link the test did not follow
//	other:<mode>     a device, socket or pipe
type File struct {
	Path  string `json:"path"`
	State string `json:"state"`
}

// Env is one variable of the test's environment, by the SHA-256 of its value, or of the image
// of the service whose address it holds.
type Env struct {
	Name string `json:"name"`
	Hash string `json:"hash"`
}

// Service is a server outside the run that the test connected to: the variable through which its
// harness gave the test the server's address, which changes from run to run, and the server's
// image.
type Service struct {
	Var   string `json:"var"`
	Image string `json:"image"`
}

type look int

const (
	lookStat look = iota
	lookLstat
	lookRead
	lookList
)

func probe(path string, how look) string {
	var info fs.FileInfo
	var err error
	if how == lookLstat {
		info, err = os.Lstat(path)
	} else {
		info, err = os.Stat(path)
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return "absent"
		}
		return "error:" + errText(err)
	}
	switch mode := info.Mode(); {
	case mode&fs.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return "error:" + errText(err)
		}
		return "link:" + target
	case mode.IsDir():
		if how != lookList {
			return "dir"
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return "error:" + errText(err)
		}
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		return "list:" + store.Key(names...)
	case mode.IsRegular():
		f, err := os.Open(path)
		if err != nil {
			return "error:" + errText(err)
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return "error:" + errText(err)
		}
		return "file:" + hex.EncodeToString(h.Sum(nil))
	default:
		return "other:" + mode.Type().String()
	}
}

func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// Tree says where the paths of a record are now: Root holds the main repository, Runfiles the
// other repositories, and an absolute path is read where it is. A record path with no place to
// read it from, such as "@repo/x" when Runfiles is empty, has an unknown state.
type Tree struct {
	Root     string
	Runfiles string
}

// State returns what is at a record path now.
func (t Tree) State(f File) (string, bool) {
	var path string
	switch {
	case strings.HasPrefix(f.Path, "@"):
		if t.Runfiles == "" {
			return "", false
		}
		path = filepath.Join(t.Runfiles, filepath.FromSlash(f.Path[1:]))
	case filepath.IsAbs(f.Path):
		path = f.Path
	default:
		if t.Root == "" {
			return "", false
		}
		path = filepath.Join(t.Root, filepath.FromSlash(f.Path))
	}
	return probe(path, lookOf(f.State)), true
}

func lookOf(state string) look {
	switch {
	case strings.HasPrefix(state, "list:"):
		return lookList
	case strings.HasPrefix(state, "link:"):
		return lookLstat
	case strings.HasPrefix(state, "file:"):
		return lookRead
	}
	return lookStat
}

// Change is one input whose state differs between a record and now. Kind is "file", "env" or
// "service"; Was and Now are the two states, and "" for an input one side lacks.
type Change struct {
	Kind string
	What string
	Was  string
	Now  string
}

// Now is what the inputs of a record are in the present run or tree. Seen holds the states the
// present run recorded, by path, and Tree is read for the other paths; Env is the environment
// and Services the images of the declared services, by the variable that holds each address. A
// nil Env or Services means they are unknown, so a record that names any of them cannot be
// confirmed.
type Now struct {
	Tree     Tree
	Seen     map[string]string
	Env      map[string]string
	Services map[string]string
}

func (now Now) state(f File) (string, bool) {
	if seen, ok := now.Seen[f.Path]; ok && (seen == "absent" || f.State == "absent" || lookOf(seen) == lookOf(f.State)) {
		return seen, true
	}
	return now.Tree.State(f)
}

// Compare lists what differs between the inputs a test recorded and the same inputs now, and
// whether every one of them could be read now. A test is reusable only when the record is
// complete, every input could be read and nothing changed.
func Compare(in *Inputs, now Now) (changes []Change, known bool) {
	known = true
	for _, f := range in.Files {
		state, ok := now.state(f)
		if !ok {
			known = false
			continue
		}
		if state != f.State {
			changes = append(changes, Change{"file", f.Path, f.State, state})
		}
	}
	if now.Env == nil {
		known = false
	} else {
		recorded := map[string]string{}
		for _, e := range in.Env {
			recorded[e.Name] = e.Hash
			if now.Env[e.Name] != e.Hash {
				changes = append(changes, Change{"env", e.Name, e.Hash, now.Env[e.Name]})
			}
		}
		for _, name := range sortedKeys(now.Env) {
			if _, ok := recorded[name]; !ok {
				changes = append(changes, Change{"env", name, "", now.Env[name]})
			}
		}
	}
	if len(in.Services) > 0 && now.Services == nil {
		known = false
	} else {
		for _, s := range in.Services {
			if image := now.Services[s.Var]; image != s.Image {
				changes = append(changes, Change{"service", s.Var, s.Image, image})
			}
		}
	}
	return changes, known
}

// EnvMap returns the environment of a record by name.
func (in *Inputs) EnvMap() map[string]string {
	out := make(map[string]string, len(in.Env))
	for _, e := range in.Env {
		out[e.Name] = e.Hash
	}
	return out
}

// ServiceMap returns the images of a record's services by the variable that held each address.
func (in *Inputs) ServiceMap() map[string]string {
	out := make(map[string]string, len(in.Services))
	for _, s := range in.Services {
		out[s.Var] = s.Image
	}
	return out
}

func (in *Inputs) sort() {
	slices.SortFunc(in.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(in.Env, func(a, b Env) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(in.Services, func(a, b Service) int { return strings.Compare(a.Var, b.Var) })
	in.Services = slices.Compact(in.Services)
	slices.Sort(in.Effects)
}
