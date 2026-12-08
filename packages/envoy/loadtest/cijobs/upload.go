package cijobs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// DispatchUploader uses file artifacts rather than a second credential or storage service.
type DispatchUploader struct {
	Issue, Dir, Binary string
	Run                CommandRunner
}

var slugSeparators = regexp.MustCompile(`[^a-z0-9]+`)

func artifactSlug(name string) string {
	return strings.Trim(slugSeparators.ReplaceAllString(strings.ToLower(name), "-"), "-")
}
func (d DispatchUploader) command(ctx context.Context, args ...string) ([]byte, error) {
	binary := d.Binary
	if binary == "" {
		binary = "dispatch"
	}
	run := d.Run
	if run == nil {
		run = runCommand
	}
	out := run(ctx, Command{Binary: binary, Args: args, Dir: d.Dir, Env: os.Environ()})
	if out.Err != nil || out.ExitCode != 0 {
		message := strings.TrimSpace(string(out.Stderr))
		if message == "" {
			message = strings.TrimSpace(string(out.Stdout))
		}
		if strings.Contains(message, "ARTIFACT_NOT_FOUND") {
			return nil, os.ErrNotExist
		}
		return nil, fmt.Errorf("dispatch %s: %s", args[0], message)
	}
	return out.Stdout, nil
}
func (d DispatchUploader) Put(ctx context.Context, name, path string, replace bool) error {
	args := []string{"artifact", "--issue", d.Issue, "--name", name, "--path", path}
	if replace {
		raw, err := d.command(ctx, "doc-read", "--issue", d.Issue, "--artifact", artifactSlug(name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			token := ""
			for _, line := range strings.Split(string(raw), "\n") {
				if value, ok := strings.CutPrefix(line, "Document token:"); ok {
					token = strings.TrimSpace(value)
				}
			}
			if token == "" {
				return errors.New("dispatch doc-read returned no document token")
			}
			precondition, _ := json.Marshal(map[string]string{"document": token})
			args = append(args, "--force", "--precondition-json", string(precondition))
		}
	}
	if !replace {
		existing, err := d.Get(ctx, name)
		if err == nil {
			_, localHash, err := partDigest(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(existing)
			if localHash != fmt.Sprintf("%x", sum) {
				return errors.New("existing part differs from the local part; refusing to replace uploaded evidence")
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_, err := d.command(ctx, args...)
	return err
}
func (d DispatchUploader) Get(ctx context.Context, name string) ([]byte, error) {
	slug := artifactSlug(name)
	raw, err := d.command(ctx, "read", "--issue", d.Issue, "--artifact", slug)
	if err != nil {
		return nil, err
	}
	version := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, "Versions:"); ok {
			version, _ = strconv.Atoi(strings.TrimSpace(value))
		}
	}
	if version < 1 {
		return nil, errors.New("dispatch read returned no artifact version")
	}
	return d.command(ctx, "api", "--path", "/api/v1/issues/"+url.PathEscape(d.Issue)+"/artifacts/"+url.PathEscape(slug)+"/versions/"+strconv.Itoa(version))
}
