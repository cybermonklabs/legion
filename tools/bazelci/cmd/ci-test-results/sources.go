package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
)

type fileIdentity struct {
	Kind   string `json:"kind"`
	Source string `json:"source,omitempty"`
	Member string `json:"member,omitempty"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

// Public observations retain execution identities, not branch names, commit titles or
// runner labels: those free-text fields can contain private deployment identifiers.
type runObservation struct {
	ID           int64     `json:"id"`
	RunAttempt   int       `json:"run_attempt"`
	Path         string    `json:"path"`
	Event        string    `json:"event"`
	CreatedAt    time.Time `json:"created_at"`
	HeadSHA      string    `json:"head_sha"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	RepositoryID int64     `json:"repository_id"`
}

func observeRun(r *gh.Run) runObservation {
	return runObservation{r.ID, r.RunAttempt, r.Path, r.Event, r.CreatedAt, r.HeadSHA, r.Status, r.Conclusion, r.Repository.ID}
}

// observeJob keeps a job's steps for the Bun profile alone, whose reader finds a job's wrapper
// artifact by its step that uploads it.
func observeJob(j *gh.Job, profile string) jobObservation {
	o := jobObservation{j.ID, j.RunID, j.RunAttempt, j.HeadSHA, j.Name, j.Status, j.Conclusion, j.StartedAt, j.CompletedAt, nil}
	if profile == "kept-bun-v1" {
		o.Steps = j.Steps
	}
	return o
}

// A job's steps are kept by name and conclusion; step names are the public workflow files' own.
type jobObservation struct {
	ID          int64     `json:"id"`
	RunID       int64     `json:"run_id"`
	RunAttempt  int       `json:"run_attempt"`
	HeadSHA     string    `json:"head_sha"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Steps       []gh.Step `json:"steps,omitempty"`
}

// artifactObservation is an artifact as GitHub lists it, less its run's branch name.
type artifactObservation struct {
	ID          int64                  `json:"id"`
	Name        string                 `json:"name"`
	SizeInBytes int64                  `json:"size_in_bytes"`
	Expired     bool                   `json:"expired"`
	CreatedAt   time.Time              `json:"created_at"`
	ExpiresAt   time.Time              `json:"expires_at"`
	Digest      string                 `json:"digest"`
	WorkflowRun artifactRunObservation `json:"workflow_run"`
}

type artifactRunObservation struct {
	ID               int64  `json:"id"`
	HeadSHA          string `json:"head_sha"`
	RepositoryID     int64  `json:"repository_id"`
	HeadRepositoryID int64  `json:"head_repository_id"`
}

func observeArtifact(a *gh.Artifact) artifactObservation {
	w := a.WorkflowRun
	return artifactObservation{a.ID, a.Name, a.SizeInBytes, a.Expired, a.CreatedAt, a.ExpiresAt, a.Digest,
		artifactRunObservation{w.ID, w.HeadSHA, w.RepositoryID, w.HeadRepositoryID}}
}

// artifact rebuilds the listing fields that the collection's reads use.
func (o *artifactObservation) artifact() gh.Artifact {
	a := gh.Artifact{ID: o.ID, Name: o.Name, SizeInBytes: o.SizeInBytes, Expired: o.Expired, CreatedAt: o.CreatedAt, ExpiresAt: o.ExpiresAt, Digest: o.Digest}
	a.WorkflowRun.ID, a.WorkflowRun.HeadSHA = o.WorkflowRun.ID, o.WorkflowRun.HeadSHA
	a.WorkflowRun.RepositoryID, a.WorkflowRun.HeadRepositoryID = o.WorkflowRun.RepositoryID, o.WorkflowRun.HeadRepositoryID
	return a
}

type sourceObservation struct {
	Key      string               `json:"key"`
	Status   string               `json:"status"`
	Run      runObservation       `json:"run,omitzero"`
	Attempt  runObservation       `json:"attempt,omitzero"`
	Job      *jobObservation      `json:"job,omitempty"`
	Artifact *artifactObservation `json:"artifact,omitempty"`
	Error    string               `json:"error,omitempty"`
}

type runKey struct {
	run     int64
	attempt int
}

type sourceFiles struct {
	paths map[inputRef]string
	specs map[string]sourceInput
	// archived names every entry of each artifact archive but its directories, declared or not;
	// directories names each directory entry.
	archived, directories map[string][]string
	// runs and jobs are the live API's attempt and its job listing; a diagnostic has neither.
	runs map[runKey]runObservation
	jobs map[runKey][]jobObservation
}

func (f *sourceFiles) get(ref inputRef) (string, error) {
	name, ok := f.paths[ref]
	if !ok {
		return "", fmt.Errorf("input %s:%s was not acquired", ref.Source, ref.Member)
	}
	return name, nil
}

func hashFile(name string) (string, int64, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, errors.Join(err, f.Close())
}

func verifyFile(name, digest string, size int64) error {
	actual, n, err := hashFile(name)
	if err != nil {
		return err
	}
	if actual != digest || n != size {
		return fmt.Errorf("input digest/length mismatch: expected %s/%d, actual %s/%d", digest, size, actual, n)
	}
	return nil
}

func (r *invocation) inventory(kind, source, member, name string) error {
	digest, size, err := hashFile(name)
	if err != nil {
		return err
	}
	r.Files = append(r.Files, fileIdentity{kind, source, member, digest, size})
	return r.save()
}

// Live reads use the existing repository client. Diagnostics never construct a network client.
func acquireSources(ctx context.Context, m *proofManifest, scratch string, captures map[string]string, record *invocation) (*sourceFiles, error) {
	files := &sourceFiles{paths: make(map[inputRef]string), specs: make(map[string]sourceInput), archived: make(map[string][]string), directories: make(map[string][]string), runs: make(map[runKey]runObservation), jobs: make(map[runKey][]jobObservation)}
	var client *gh.Client
	if captures == nil {
		client = gh.NewClient(gh.DefaultAPI(), m.Repository, os.Getenv("GITHUB_TOKEN"))
	}
	for _, s := range m.Sources {
		files.specs[s.Key] = s
		record.Sources = append(record.Sources, sourceObservation{Key: s.Key, Status: "unread"})
	}
	if err := record.save(); err != nil {
		return nil, err
	}
	for i, s := range m.Sources {
		observed := &record.Sources[i]
		observed.Status = "reading"
		if err := record.save(); err != nil {
			return nil, err
		}
		err := acquireSource(ctx, client, s, i, scratch, captures, files, observed, m.Profile, record)
		if err != nil {
			observed.Status, observed.Error = "incomplete", err.Error()
			return nil, errors.Join(fmt.Errorf("source %s: %w", s.Key, err), record.save())
		}
		observed.Status = "verified"
		if err := record.save(); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func acquireSource(ctx context.Context, client *gh.Client, s sourceInput, index int, scratch string, captures map[string]string, files *sourceFiles, observed *sourceObservation, profile string, record *invocation) error {
	local := filepath.Join(scratch, "source-"+strconv.Itoa(index))
	if client != nil {
		run, err := client.Run(ctx, s.RunID)
		if err != nil {
			return err
		}
		observed.Run = observeRun(run)
		if err := record.save(); err != nil {
			return err
		}
		att, err := client.Attempt(ctx, s.RunID, s.Attempt)
		if err != nil {
			return err
		}
		observed.Attempt = observeRun(att)
		if run.ID != s.RunID || att.ID != s.RunID || run.HeadSHA != s.HeadSHA || att.HeadSHA != s.HeadSHA || run.Repository.FullName != proofRepository || att.Repository.FullName != proofRepository || run.Fork() || att.Fork() || run.RunAttempt < s.Attempt || att.RunAttempt != s.Attempt || att.Status != "completed" {
			return fmt.Errorf("run/attempt metadata does not match the declared completed same-repository source")
		}
		jobs, err := client.Jobs(ctx, s.RunID, s.Attempt)
		if err != nil {
			return err
		}
		var j *gh.Job
		for i := range jobs {
			if jobs[i].ID == s.JobID {
				if j != nil {
					return fmt.Errorf("job id repeated in attempt listing")
				}
				j = &jobs[i]
			}
		}
		if j == nil || j.RunID != s.RunID || j.RunAttempt != s.Attempt || j.HeadSHA != s.HeadSHA || j.Name != s.JobName || j.Status != "completed" || j.StartedAt.IsZero() || j.CompletedAt.IsZero() {
			return fmt.Errorf("job is absent, incomplete or does not match run/attempt/head/name")
		}
		observed.Job = new(observeJob(j, profile))
		key := runKey{s.RunID, s.Attempt}
		files.runs[key] = observed.Attempt
		if files.jobs[key] == nil {
			for i := range jobs {
				files.jobs[key] = append(files.jobs[key], observeJob(&jobs[i], profile))
			}
		}
		if err := record.save(); err != nil {
			return err
		}
		if a := s.Artifact; a != nil {
			artifacts, err := client.Artifacts(ctx, s.RunID)
			if err != nil {
				return err
			}
			var actual *gh.Artifact
			for i := range artifacts {
				if artifacts[i].ID == a.ID {
					if actual != nil {
						return fmt.Errorf("artifact id repeated in listing")
					}
					actual = &artifacts[i]
					observed.Artifact = new(observeArtifact(actual))
				}
			}
			if actual == nil || actual.Name != a.Name || actual.WorkflowRun.ID != s.RunID || actual.SizeInBytes != a.Bytes || actual.Expired || actual.WorkflowRun.HeadSHA != s.HeadSHA || actual.CreatedAt.Before(j.StartedAt) || actual.CreatedAt.After(j.CompletedAt) {
				return fmt.Errorf("artifact id/name/run/size/time does not match the producing job's attempt")
			}
			if err := record.save(); err != nil {
				return err
			}
			if err := client.Download(ctx, *actual, local); err != nil {
				return err
			}
		} else if err := client.DownloadJobLog(ctx, s.JobID, local, s.Log.Bytes); err != nil {
			return err
		}
	} else {
		var ok bool
		local, ok = captures[s.Key]
		if !ok || local == "" {
			return fmt.Errorf("diagnostic capture not supplied")
		}
	}
	if s.Log != nil {
		if err := verifyFile(local, s.Log.SHA256, s.Log.Bytes); err != nil {
			return err
		}
		files.paths[inputRef{Source: s.Key}] = local
		record.Files = append(record.Files, fileIdentity{"job-log", s.Key, "", s.Log.SHA256, s.Log.Bytes})
		return record.save()
	}
	a := s.Artifact
	if err := verifyFile(local, a.SHA256, a.Bytes); err != nil {
		return err
	}
	record.Files = append(record.Files, fileIdentity{"artifact-archive", s.Key, "", a.SHA256, a.Bytes})
	if err := record.save(); err != nil {
		return err
	}
	z, err := zip.OpenReader(local)
	if err != nil {
		return err
	}
	readErr := extractMembers(&z.Reader, s, index, scratch, files, record)
	return errors.Join(readErr, z.Close())
}

// Only declared regular members are extracted, to generated names in private scratch.
func extractMembers(z *zip.Reader, s sourceInput, index int, scratch string, files *sourceFiles, record *invocation) error {
	members := make(map[string]*zip.File, len(z.File))
	for _, f := range z.File {
		if members[f.Name] != nil {
			return fmt.Errorf("duplicate archive member %q", f.Name)
		}
		members[f.Name] = f
		if f.Mode().IsDir() {
			files.directories[s.Key] = append(files.directories[s.Key], f.Name)
		} else {
			files.archived[s.Key] = append(files.archived[s.Key], f.Name)
		}
	}
	for i, expected := range s.Artifact.Members {
		f := members[expected.Path]
		if f == nil || !f.Mode().IsRegular() || f.UncompressedSize64 != uint64(expected.Bytes) {
			return fmt.Errorf("member %q is absent, not regular or has the wrong length", expected.Path)
		}
		in, err := f.Open()
		if err != nil {
			return err
		}
		name := filepath.Join(scratch, fmt.Sprintf("member-%d-%d", index, i))
		out, err := openPrivate(name)
		if err != nil {
			return errors.Join(err, in.Close())
		}
		_, err = io.Copy(out, io.LimitReader(in, expected.Bytes+1))
		if err := errors.Join(err, in.Close(), out.Close()); err != nil {
			return err
		}
		if err := verifyFile(name, expected.SHA256, expected.Bytes); err != nil {
			return fmt.Errorf("member %s: %w", expected.Path, err)
		}
		files.paths[inputRef{s.Key, expected.Path}] = name
		record.Files = append(record.Files, fileIdentity{"artifact-member", s.Key, expected.Path, expected.SHA256, expected.Bytes})
		if err := record.save(); err != nil {
			return err
		}
	}
	return nil
}
