package main

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/deepjobs"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func newDeepJobs(dir string, stdout io.Writer) *cobra.Command {
	return newDeepJobsWithGoogle(dir, stdout, deepjobs.NewGoogle)
}

// The factory keeps command tests on local HTTP servers without test-only deployment flags.
func newDeepJobsWithGoogle(dir string, stdout io.Writer, google func() *deepjobs.Google) *cobra.Command {
	var options deepjobs.Options
	var provider, account, project, location, cluster, namespace, computeClass, summary string
	cmd := &cobra.Command{Use: "deep-jobs", Short: "Enroll or reconcile standalone deep proof Jobs", Args: usageArgs(cobra.NoArgs)}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		refuse := func(message string) error { return usageError{errors.New("deep-jobs: " + message)} }
		if options.Mode != "enroll" && options.Mode != "reconcile" {
			return refuse("--mode must be enroll or reconcile")
		}
		for _, required := range []struct{ flag, value string }{
			{"provider", provider}, {"gcp-service-account", account}, {"gcp-project", project},
			{"cluster-location", location}, {"cluster", cluster}, {"namespace", namespace},
			{"compute-class", computeClass}, {"job-service-account", options.Job.ServiceAccount},
			{"checkpoint-bucket", options.Job.CheckpointBucket}, {"ephemeral-storage", options.Job.EphemeralStorage},
		} {
			if strings.TrimSpace(required.value) == "" {
				return refuse("--" + required.flag + " is required")
			}
		}
		if options.Row != "" && len(options.Models) != 1 {
			return refuse("--row requires exactly one --model")
		}
		if cmd.Flags().Changed("commit") && !fullCommit.MatchString(options.Commit) {
			return refuse("--commit must be a full commit SHA")
		}
		// The runner records git's canonical lowercase SHA in outcome.json.
		options.Commit = strings.ToLower(options.Commit)
		if options.Job.Image == "" {
			return refuse("--image must not be empty")
		}
		prefix := options.Job.CheckpointPrefix
		if prefix != "" && (path.IsAbs(prefix) || path.Clean(prefix) != prefix || prefix == "." || prefix == ".." || strings.HasPrefix(prefix, "../")) {
			return refuse("--checkpoint-prefix must be a clean relative bucket path")
		}
		ctx := cmd.Context()
		root, catalog, err := loadCatalog(ctx, dir)
		if err != nil {
			return err
		}
		models := catalog.Models()
		ids, err := deepModelIDs(models, options.Models)
		if err != nil {
			return refuse(err.Error())
		}
		options.Models = ids
		head, err := selection.Git(ctx, root, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		head = strings.TrimSpace(head)
		if !fullCommit.MatchString(head) {
			return errors.New("deep-jobs: git rev-parse HEAD did not return a full commit SHA")
		}
		if options.Mode == "enroll" && options.Commit == "" {
			options.Commit = head
		}
		loader := deepCatalogs{root: root, catalogs: map[string][]manifest.Model{head: models}}
		// Validate an explicitly targeted row/model at its commit before authenticating.
		if options.Commit != "" {
			for _, id := range ids {
				_, rows, err := loader.rows(ctx, options.Commit, id)
				if err != nil {
					return err
				}
				if options.Row != "" && !slices.ContainsFunc(rows, func(row manifest.Row) bool { return row.Name == options.Row }) {
					return refuse(id + " has no deep row " + options.Row + " at the target commit")
				}
			}
		}
		oidcURL, requestToken, err := deepjobs.OIDCEnvironment(os.Getenv)
		if err != nil {
			return refuse(err.Error())
		}
		var markdown *os.File
		if summary != "" {
			markdown, err = os.OpenFile(summary, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				return err
			}
			defer markdown.Close()
		}
		g := google()
		defer g.HTTP.CloseIdleConnections()
		token, err := g.Authenticate(ctx, provider, account, oidcURL, requestToken)
		if err != nil {
			return err
		}
		kube, err := g.Kubernetes(ctx, token, project, location, cluster, namespace)
		if err != nil {
			return err
		}
		defer kube.HTTP.CloseIdleConnections()
		options.Job.NodeSelector = map[string]string{"cloud.google.com/compute-class": computeClass}
		reconciler := deepjobs.Reconciler{
			Kubernetes: kube,
			Store:      &deepjobs.Store{Google: g, Token: token, Bucket: options.Job.CheckpointBucket, Prefix: prefix},
			Load:       loader.rows,
		}
		results := reconciler.Run(ctx, options)
		var summaryWriter io.Writer
		if markdown != nil {
			summaryWriter = markdown
		}
		failed, err := deepjobs.WriteResults(stdout, summaryWriter, results)
		if err != nil {
			return err
		}
		if failed {
			return runExit(1)
		}
		return nil
	}
	flags := cmd.Flags()
	flags.StringVar(&options.Mode, "mode", "", "enroll a target commit or reconcile discovered commits")
	flags.StringArrayVar(&options.Models, "model", nil, "select this deep exhaustive Quint model (repeatable; default all eligible models)")
	flags.StringVar(&options.Row, "row", "", "select one row (requires exactly one --model)")
	flags.StringVar(&options.Commit, "commit", "", "full commit SHA (enroll defaults to HEAD; reconcile discovers durable commits)")
	flags.StringVar(&provider, "provider", "", "required Google workload identity provider resource")
	flags.StringVar(&account, "gcp-service-account", "", "required Google submitter service account email")
	flags.StringVar(&project, "gcp-project", "", "required manager cluster project")
	flags.StringVar(&location, "cluster-location", "", "required manager cluster location")
	flags.StringVar(&cluster, "cluster", "", "required manager cluster name")
	flags.StringVar(&namespace, "namespace", "", "required Kubernetes namespace")
	flags.StringVar(&computeClass, "compute-class", "", "required pod compute class (no runtime class is set)")
	flags.StringVar(&options.Job.ServiceAccount, "job-service-account", "", "required proof Job service account")
	flags.StringVar(&options.Job.EphemeralStorage, "ephemeral-storage", "", "required proof container scratch request and limit")
	flags.StringVar(&options.Job.CheckpointBucket, "checkpoint-bucket", "", "required checkpoint and outcome bucket")
	flags.StringVar(&options.Job.CheckpointPrefix, "checkpoint-prefix", "", "optional relative directory in the checkpoint bucket")
	flags.StringArrayVar(&options.Job.CheckpointMountOptions, "checkpoint-mount-option", []string{"implicit-dirs"}, "checkpoint mount option (repeatable)")
	flags.StringVar(&options.Job.Image, "image", buildjob.Image, "proof Job image")
	flags.BoolVar(&options.DryRun, "dry-run", false, "read Jobs and outcomes but only report proposed Job submissions and deletions")
	flags.StringVar(&summary, "summary", "", "append a Markdown summary to this file")
	return cmd
}

func deepModelIDs(models []manifest.Model, requested []string) ([]string, error) {
	var ids []string
	for _, model := range models {
		if len(requested) != 0 && !slices.Contains(requested, model.ID) {
			continue
		}
		probe := selection.Model{Model: model, Stages: []string{"exhaustive"}}
		if model.Kind == "quint" && model.Depths["deep"].Exhaustive != nil && !probe.RunsFamilies("deep") {
			ids = append(ids, model.ID)
		}
	}
	for _, id := range requested {
		if !slices.Contains(ids, id) {
			return nil, fmt.Errorf("%s is not a deep exhaustive Quint model without input families", id)
		}
	}
	return ids, nil
}

// deepCatalogs caches immutable model metadata once per commit. Historical archives and
// extracted checkouts live only until loading finishes; temporary files follow TMPDIR.
type deepCatalogs struct {
	root     string
	catalogs map[string][]manifest.Model
}

func (l *deepCatalogs) rows(ctx context.Context, commit, id string) (manifest.Model, []manifest.Row, error) {
	models, ok := l.catalogs[commit]
	if !ok {
		var err error
		models, err = l.load(ctx, commit)
		if err != nil {
			return manifest.Model{}, nil, err
		}
		l.catalogs[commit] = models
	}
	for _, model := range models {
		if model.ID == id {
			if _, err := deepModelIDs(models, []string{id}); err != nil {
				return manifest.Model{}, nil, err
			}
			return model, model.Rows("deep"), nil
		}
	}
	return manifest.Model{}, nil, fmt.Errorf("deep-jobs: model %s is absent at commit %s", id, commit)
}

func (l *deepCatalogs) load(ctx context.Context, commit string) ([]manifest.Model, error) {
	if !fullCommit.MatchString(commit) {
		return nil, errors.New("deep-jobs: target commit is not a full SHA")
	}
	if _, err := selection.Git(ctx, l.root, "cat-file", "-e", commit+"^{commit}"); err != nil {
		if _, err := selection.Git(ctx, l.root, "fetch", "--no-tags", "--depth=1", "origin", commit); err != nil {
			return nil, err
		}
	}
	temporary, err := os.MkdirTemp("", "models-deep-jobs-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temporary)
	tree := filepath.Join(temporary, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		return nil, err
	}
	archive := filepath.Join(temporary, "commit.tar")
	if _, err := selection.Git(ctx, l.root, "archive", "--format=tar", "--output="+archive, commit); err != nil {
		return nil, err
	}
	if err := extractDeepArchive(ctx, tree, archive); err != nil {
		return nil, err
	}
	catalog, err := manifest.Load(ctx, tree)
	if err != nil {
		return nil, err
	}
	return catalog.Models(), nil
}

// os.Root prevents an archive entry from writing outside its temporary checkout, including
// through a symlink in an earlier entry. Symlinks themselves remain intact for manifest validation.
func extractDeepArchive(ctx context.Context, tree, archive string) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	root, err := os.OpenRoot(tree)
	if err != nil {
		return err
	}
	defer root.Close()
	reader := tar.NewReader(file)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(header.Name, 0o700)
		case tar.TypeSymlink:
			err = root.Symlink(header.Linkname, header.Name)
		case tar.TypeReg, tar.TypeRegA:
			var output *os.File
			output, err = root.OpenFile(header.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, header.FileInfo().Mode().Perm())
			if err == nil {
				_, err = io.Copy(output, reader)
				if closeErr := output.Close(); err == nil {
					err = closeErr
				}
			}
		default:
			err = fmt.Errorf("deep-jobs: unsupported archive entry type %d", header.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}
