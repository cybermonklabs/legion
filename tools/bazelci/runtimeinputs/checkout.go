package runtimeinputs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

func bytesDigest(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

// Checkout reads the facts used by native builds and provenance checks. Git's mutable
// stat cache and ignored files are not facts; jj reads deliberately take the real @ snapshot.
func Checkout(root string) (map[string]any, error) {
	root, err := resolve(root)
	if err != nil {
		return nil, err
	}
	env := environmentWith("GIT_OPTIONAL_LOCKS", "0")
	read := func(optional bool, name string, args ...string) ([]byte, error) {
		out, _, err := command(root, env, name, args...)
		if err != nil {
			var exit *exec.ExitError
			if optional && errors.As(err, &exit) && exit.ExitCode() == 1 {
				return nil, nil
			}
			return nil, inspectionError(err)
		}
		return out, nil
	}
	headBytes, err := read(false, "git", "rev-parse", "HEAD")
	if err != nil {
		return nil, err
	}
	head := string(bytes.TrimSpace(headBytes))
	names, err := read(false, "git", "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	untracked := map[string]any{}
	r := newRunner(Host{})
	for name := range bytes.SplitSeq(names, []byte{0}) {
		if len(name) == 0 {
			continue
		}
		path := filepath.Join(root, string(name))
		info, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		mode, digest := "file", ""
		if info.Mode()&os.ModeSymlink != 0 {
			text, err := os.Readlink(path)
			if err != nil {
				return nil, err
			}
			mode, digest = "symlink", bytesDigest([]byte(text))
		} else if info.Mode().IsRegular() {
			value, err := r.digest(path, info)
			if err != nil {
				return nil, err
			}
			digest = value.sum
			if info.Mode().Perm()&0o111 != 0 {
				mode = "executable"
			}
		} else {
			return nil, errors.New("checkout contains an unsupported untracked entry")
		}
		untracked[string(name)] = map[string]any{"mode": mode, "bytes": digest}
	}
	refBytes, err := read(true, "git", "symbolic-ref", "-q", "HEAD")
	if err != nil {
		return nil, err
	}
	var ref any
	if refBytes != nil {
		ref = string(bytes.Trim(refBytes, " \t\n\r\v\f"))
	}
	shallow, err := read(false, "git", "rev-parse", "--is-shallow-repository")
	if err != nil {
		return nil, err
	}
	facts := map[string]any{"schema": 1, "head": head, "ref": ref, "shallow": string(bytes.TrimSpace(shallow)), "untracked": untracked, "jj": nil}
	for _, probe := range []struct {
		key  string
		args []string
	}{
		{"history", []string{"rev-list", "--parents", "HEAD"}},
		{"index", []string{"ls-files", "--stage", "-v", "-z"}},
		{"status", []string{"status", "--porcelain=v1", "--untracked-files=all", "-z"}},
		{"diff", []string{"diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--"}},
	} {
		value, err := read(false, "git", probe.args...)
		if err != nil {
			return nil, err
		}
		facts[probe.key] = bytesDigest(value)
	}
	if info, err := os.Stat(filepath.Join(root, ".jj")); err == nil && info.IsDir() {
		path, set := os.LookupEnv("PATH")
		if !set {
			path = "/bin:/usr/bin"
		}
		if jj := lookPath("jj", path); jj != "" {
			jj, err := resolve(jj)
			if err != nil {
				return nil, err
			}
			current, err := read(false, jj, "-R", root, "log", "-r", "@", "--no-graph", "-T", `commit_id ++ "\n" ++ parents.map(|p| p.commit_id()).join(" ") ++ "\n" ++ if(empty, "", "yes")`)
			if err != nil {
				return nil, err
			}
			diff, err := read(false, jj, "-R", root, "diff", "--git")
			if err != nil {
				return nil, err
			}
			fromHead, err := read(false, jj, "-R", root, "diff", "--from", head, "--to", "@", "--name-only")
			if err != nil {
				return nil, err
			}
			facts["jj"] = map[string]any{"current": bytesDigest(current), "diff": bytesDigest(diff), "from_git_head": bytesDigest(fromHead)}
		}
	}
	return facts, nil
}

var checkoutIdentity = regexp.MustCompile(`^v1:sha256:[0-9a-f]{64}$`)

// VerifyCheckout is silent on success and never refreshes the inherited identity.
func VerifyCheckout(root, expected string) error {
	if !checkoutIdentity.MatchString(expected) {
		return errors.New("LEGION_CHECKOUT_STATE is missing or invalid; export runtime-inputs checkout before invoking Bazel")
	}
	value, err := Checkout(root)
	if err != nil {
		return err
	}
	actual, err := inputidentity.Identity(value)
	if err != nil {
		return err
	}
	if actual != expected {
		return errors.New("LEGION_CHECKOUT_STATE is stale; refresh it before invoking Bazel")
	}
	return nil
}
