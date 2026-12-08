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
	"strconv"
	"strings"
)

// DispatchUploader uses file artifacts rather than a second credential or storage service.
type DispatchUploader struct {
	Issue, Dir, Binary string
	Run                CommandRunner
}

type dispatchArtifact struct {
	Name     string            `json:"name"`
	Slug     string            `json:"slug"`
	Kind     string            `json:"kind"`
	Versions []dispatchVersion `json:"versions"`
}

type dispatchVersion struct {
	Number int    `json:"number"`
	Token  string `json:"token"`
}

func (a dispatchArtifact) latestVersion() (dispatchVersion, error) {
	var latest dispatchVersion
	for _, version := range a.Versions {
		if version.Number > latest.Number {
			latest = version
		}
	}
	if latest.Number < 1 {
		return latest, errors.New("Dispatch artifact metadata names no stored version")
	}
	return latest, nil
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
		return nil, fmt.Errorf("dispatch %s: %s", args[0], message)
	}
	return out.Stdout, nil
}
func (d DispatchUploader) Put(ctx context.Context, name, path string, replace bool) error {
	args := []string{"artifact", "--issue", d.Issue, "--name", name, "--path", path}
	if replace {
		artifact, err := d.artifact(ctx, name)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			version, err := artifact.latestVersion()
			if err != nil {
				return err
			}
			args = append(args, "--force")
			if version.Token != "" {
				precondition, _ := json.Marshal(map[string]string{"document": version.Token})
				args = append(args, "--precondition-json", string(precondition))
			}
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

// Only a successful metadata list proves that an artifact is absent. CLI refusals
// are errors, including a missing issue, denied access and failed downloads.
func (d DispatchUploader) artifact(ctx context.Context, name string) (dispatchArtifact, error) {
	base := "/api/v1/issues/" + url.PathEscape(d.Issue)
	raw, err := d.command(ctx, "api", "--path", base+"/artifacts")
	if err != nil {
		return dispatchArtifact{}, err
	}
	var artifacts []dispatchArtifact
	if err = json.Unmarshal(raw, &artifacts); err != nil {
		return dispatchArtifact{}, fmt.Errorf("decode Dispatch artifact metadata: %w", err)
	}
	if artifacts == nil {
		return dispatchArtifact{}, errors.New("Dispatch artifact metadata is not a list")
	}
	if len(artifacts) == 0 {
		// The list route can return [] for an unknown issue as well as an empty one.
		raw, err = d.command(ctx, "api", "--path", base)
		if err != nil {
			return dispatchArtifact{}, err
		}
		var issue struct {
			Key string `json:"key"`
		}
		if err = json.Unmarshal(raw, &issue); err != nil {
			return dispatchArtifact{}, err
		}
		if issue.Key == "" {
			return dispatchArtifact{}, errors.New("Dispatch issue metadata names no issue")
		}
	}
	for _, artifact := range artifacts {
		if artifact.Name == "" || artifact.Slug == "" {
			return dispatchArtifact{}, errors.New("Dispatch artifact metadata names no artifact")
		}
		if artifact.Name == name || artifact.Slug == name {
			if artifact.Kind != "file" {
				return dispatchArtifact{}, errors.New("Dispatch artifact is not a file")
			}
			return artifact, nil
		}
	}
	return dispatchArtifact{}, os.ErrNotExist
}

func (d DispatchUploader) Get(ctx context.Context, name string) ([]byte, error) {
	artifact, err := d.artifact(ctx, name)
	if err != nil {
		return nil, err
	}
	version, err := artifact.latestVersion()
	if err != nil {
		return nil, err
	}
	return d.command(ctx, "api", "--path", "/api/v1/issues/"+url.PathEscape(d.Issue)+"/artifacts/"+url.PathEscape(artifact.Slug)+"/versions/"+strconv.Itoa(version.Number))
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
