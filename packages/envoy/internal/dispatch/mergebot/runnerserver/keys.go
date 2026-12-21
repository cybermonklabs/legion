package runnerserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

// keyStorePath is the key store of client c, beside its output base in the server's directory of
// output bases, which the staging user reads and cannot write.
func (r *Runner) keyStorePath(c client) string { return r.archDir("ob", string(c)+".keys.json") }

// store is the key store of the run's test client, whose action cache serves its results again.
// A store whose file cannot be read starts empty, and a result it would have keyed has no key.
func (p *pass) store() *keyStore {
	if p.keys != nil {
		return p.keys
	}
	path := p.r.keyStorePath(p.testClient())
	s, err := openKeyStore(path)
	if err != nil {
		slog.Error("merge bot runner: the store of test keys cannot be read, and starts empty", "path", path, "error", err)
		s = &keyStore{path: path, keys: map[string]loggedKey{}}
	}
	p.keys = s
	return s
}

// keysOf runs bazel-cache test-keys on the run's tools client over dir, the directory of step's
// bazel test, which holds its bep.json and execution-log.binpb.zst, and answers each target's keys
// there, nil where the command failed.
func (p *pass) keysOf(ctx context.Context, step, dir string) map[string]testKeys {
	exit, stdout, detail := p.bazel(ctx, p.toolClient(), step+"-keys", filepath.Join(p.temp, step+"-keys", "bep.json"),
		append(append([]string{"run"}, p.build()...), "//tools/bazelci/cmd/bazel-cache", "--", "test-keys", dir)...)
	if exit != 0 {
		slog.Warn("merge bot runner: bazel-cache test-keys failed, and the step's results keep no key", "run", p.req.Run, "step", step, "exit", exit, "detail", detail)
		return nil
	}
	keys, err := readTestKeys(stdout)
	if err != nil {
		slog.Warn("merge bot runner: the step's results keep no key", "run", p.req.Run, "step", step, "error", err)
		return nil
	}
	return keys
}

// testKeys is one test target's keys in one run's compact execution log, as bazel-cache test-keys
// prints them: the sorted distinct input keys of its own test spawns, and whether each of its test
// results has a spawn there. A result the client's own action cache served has none, so its key is
// in the log of the run that last ran it.
type testKeys struct {
	Keys   []string
	Logged bool
}

// readTestKeys reads bazel-cache test-keys' standard output, by each target's canonical label.
func readTestKeys(stdout []byte) (map[string]testKeys, error) {
	var report struct {
		Targets *[]struct {
			Label  string   `json:"label"`
			Keys   []string `json:"keys"`
			Logged bool     `json:"logged"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(stdout, &report); err != nil {
		return nil, fmt.Errorf("bazel-cache test-keys printed no report: %w", err)
	}
	if report.Targets == nil {
		return nil, errors.New("bazel-cache test-keys printed no targets")
	}
	keys := make(map[string]testKeys, len(*report.Targets))
	for _, target := range *report.Targets {
		keys[runner.CanonicalLabel(target.Label)] = testKeys{Keys: target.Keys, Logged: target.Logged}
	}
	return keys, nil
}

// keyStore is the last key one Bazel client logged for each passing test label, with the run whose
// compact execution log holds it: the client's action cache serves a passing result again with no
// spawn in a later run's log. That cache is its output base's own, so each client has a store of
// its own, a file of the server's at path, written whole. One run at a time applies it.
type keyStore struct {
	path string
	keys map[string]loggedKey
}

// loggedKey is a test's key and the run whose log holds it.
type loggedKey struct {
	Key string `json:"key"`
	Run string `json:"run"`
}

// openKeyStore opens the store at path; a store with no file holds no key.
func openKeyStore(path string) (*keyStore, error) {
	s := &keyStore{path: path, keys: map[string]loggedKey{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var keys map[string]loggedKey
	if err := json.Unmarshal(data, &keys); err != nil {
		return nil, fmt.Errorf("%s holds no store of test keys: %w", path, err)
	}
	if keys == nil {
		return nil, fmt.Errorf("%s holds null, not a store of test keys", path)
	}
	s.keys = keys
	return s, nil
}

// apply answers a run's targets, each with its key. A target the run's log holds spawns of takes
// their keys, sorted, distinct and joined by a space; a passing one's key is the store's from then
// on, since only a passing result is served again. A target the log holds none of takes the
// store's key, and KeyRun names the run that logged it; one the store lacks has no key. Where
// test-keys failed (keys nil), no target has a key, and the store forgets each target's label: the
// run may have left a result of it in the client's cache under a key no log of the store's holds.
func (s *keyStore) apply(run string, targets []runner.TargetResult, keys map[string]testKeys) []runner.TargetResult {
	out := slices.Clone(targets)
	changed := false
	for i := range out {
		label := runner.CanonicalLabel(out[i].Label)
		out[i].Key, out[i].KeyRun = "", ""
		if keys == nil {
			if _, ok := s.keys[label]; ok {
				delete(s.keys, label)
				changed = true
			}
			continue
		}
		if own := keys[label]; own.Logged {
			out[i].Key = strings.Join(slices.Compact(slices.Sorted(slices.Values(own.Keys))), " ")
			if out[i].Status == "PASSED" || out[i].Status == "FLAKY" {
				s.keys[label] = loggedKey{Key: out[i].Key, Run: run}
				changed = true
			}
			continue
		}
		if logged, ok := s.keys[label]; ok {
			out[i].Key, out[i].KeyRun = logged.Key, logged.Run
		}
	}
	if changed {
		if err := s.save(); err != nil {
			slog.Error("merge bot runner: the test keys cannot be kept", "path", s.path, "run", run, "error", err)
		}
	}
	return out
}

// save writes the store whole: a reader finds the file before or after the write, never part of it.
func (s *keyStore) save() error {
	data, err := json.Marshal(s.keys)
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(s.path), ".keys-*")
	if err != nil {
		return err
	}
	_, err = temp.Write(data)
	err = errors.Join(err, temp.Close())
	if err == nil {
		err = os.Rename(temp.Name(), s.path)
	}
	if err != nil {
		_ = os.Remove(temp.Name())
	}
	return err
}
