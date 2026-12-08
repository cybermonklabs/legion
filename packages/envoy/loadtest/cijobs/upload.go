package cijobs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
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

// Upload runs separately from GitHub readers, after the installation's batch has exited.
func (e *Engine) Upload(ctx context.Context, o UploadOptions) error {
	if o.Dir == "" || !installationID.MatchString(o.Installation) {
		return errors.New("set -dir and a numeric -installation")
	}
	if e.Uploader == nil {
		return errors.New("set a Dispatch uploader")
	}
	if err := os.MkdirAll(o.Dir, 0700); err != nil {
		return err
	}
	local := Options{Dir: o.Dir, Installation: o.Installation}
	s, err := LoadState(filepath.Join(o.Dir, StateName(o.Installation)))
	imported := errors.Is(err, os.ErrNotExist)
	if imported {
		raw, getErr := e.Uploader.Get(ctx, StateName(o.Installation))
		if getErr != nil {
			return getErr
		}
		err = json.Unmarshal(raw, &s)
	}
	if err != nil {
		return err
	}
	if s.Version != 1 || s.Installation != o.Installation {
		return errors.New("state version or installation differs from the requested upload")
	}
	if imported || o.Restore || s.RestorePending {
		if s.OpenPart != nil {
			return errors.New("cannot restore over a local open part; upload -flush first")
		}
		for _, p := range s.Parts {
			if !p.Uploaded {
				return errors.New("cannot restore over unuploaded local parts; upload them first")
			}
		}
		meter, err := e.charges(o.Dir, o.Installation, s.Pace, s.Seq, s.PodID, s.Unclean, imported)
		if err != nil {
			return err
		}
		s.charges = &meter
		s.PodID = meter.PodID
		s.Unclean = false
		copyRecovery(&s.Pace, meter.Pace)
		if meter.Pace.PauseUntil.After(s.NextAt) {
			s.NextAt = meter.Pace.PauseUntil
		}
		s.RestorePending = true
		// Save the recovery guard before fetching parts, just as before a GitHub read.
		if err = e.saveState(local, &s); err != nil {
			return err
		}
		for _, p := range s.Parts {
			if filepath.Base(p.Name) != p.Name {
				return errors.New("invalid part path in state")
			}
			path := filepath.Join(o.Dir, p.Name)
			if _, err = os.Stat(path); errors.Is(err, os.ErrNotExist) {
				var raw []byte
				raw, err = e.Uploader.Get(ctx, p.Name)
				if err == nil {
					err = os.WriteFile(path, raw, 0600)
				}
			}
			if err != nil {
				return err
			}
			if err = verifyPart(o.Dir, p); err != nil {
				return err
			}
		}
		if err = e.restoreUploadedParts(ctx, local, &s); err != nil {
			return err
		}
	}
	if o.Flush {
		if err = e.closePart(ctx, local, &s); err != nil {
			return err
		}
	}
	return e.uploadCheckpoint(ctx, local, &s)
}
