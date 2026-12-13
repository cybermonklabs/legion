package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

const stageUsage = `usage: loadgen envoy-stage <subcommand> [flags]
  bundle -bucket <bucket> -results-folder <folder> -run <run id> -commit <commit> [-repo <checkout>]
         stage a git bundle of the harness commit as
         gs://<bucket>/in/<folder>/envoy-harness/<run id>/harness-<commit>.bundle, written once;
         pass its object, generation and SHA-256 to envoy-job render -bundle-*, with -run-id <run id>
  corpus -dir <corpus-dir> -bucket <bucket> -results-folder <folder> -name <name>
         verify every corpus file, then stage it under in/<folder>/envoy-harness/corpus/<name>/`

// stageCommands are the subcommands of `loadgen envoy-stage`, each staging one kind of input a run
// reads.
var stageCommands = map[string]func(args []string) error{
	"bundle": runStageBundle,
	"corpus": runStageCorpus,
}

// RunStageCommand is `loadgen envoy-stage`: it stages an input of a run under the run's input
// folder of the bucket, through the metadata credential.
func RunStageCommand(args []string) error {
	if len(args) == 0 {
		return errors.New(stageUsage)
	}
	run, ok := stageCommands[args[0]]
	if !ok {
		return fmt.Errorf("envoy-stage: unknown subcommand %q\n%s", args[0], stageUsage)
	}
	return run(args[1:])
}

// StagedObject is one staged input: its object name in the bucket, its generation, its size and
// its SHA-256, which the run reads back and checks.
type StagedObject struct {
	Object     string `json:"object"`
	Generation string `json:"generation"`
	Bytes      uint64 `json:"bytes"`
	SHA256     string `json:"sha256"`
}

// StageInputPrefix is the folder of a run's staged inputs in the bucket.
func StageInputPrefix(folder, run string) string {
	return "in/" + folder + "/envoy-harness/" + run + "/"
}

// StageObject writes data once (ifGenerationMatch=0) as name under the run's input folder.
func StageObject(ctx context.Context, client *StorageClient, bucket, folder, run, name string, data []byte) (StagedObject, error) {
	object := StageInputPrefix(folder, run) + name
	obj, err := client.InsertOnce(ctx, bucket, object, octetStream, data)
	if err != nil {
		return StagedObject{}, err
	}
	return StagedObject{Object: object, Generation: strconv.FormatInt(obj.Generation, 10), Bytes: obj.Size, SHA256: sha256Hex(data)}, nil
}

// GitBundle writes to out a git bundle of commit and its history in the repository at repo. A
// bundle carries refs, never a bare commit, so a ref outside refs/heads names the commit while the
// bundle is made and is deleted after.
func GitBundle(ctx context.Context, run Runner, repo, commit, out string) (err error) {
	run = runnerOr(run)
	ref := "refs/envoy-stage/" + commit
	if err := run(ctx, repo, "git", "update-ref", ref, commit); err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, run(context.WithoutCancel(ctx), repo, "git", "update-ref", "-d", ref))
	}()
	if err := run(ctx, repo, "git", "bundle", "create", out, ref); err != nil {
		return err
	}
	return run(ctx, repo, "git", "bundle", "verify", "--quiet", out)
}

func runStageBundle(args []string) error {
	fs := flag.NewFlagSet("envoy-stage bundle", flag.ContinueOnError)
	bucket := fs.String("bucket", "", "the build farm's bucket (required, no default)")
	folder := fs.String("results-folder", "", "the <folder> of in/<folder>/envoy-harness/ (required)")
	run := fs.String("run", "", "the run id the render gives with -run-id (required)")
	commit := fs.String("commit", "", "the harness commit (required)")
	repo := fs.String("repo", ".", "the checkout that holds the commit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var errs []error
	if fs.NArg() > 0 {
		errs = append(errs, fmt.Errorf("unexpected arguments %q", fs.Args()))
	}
	if !bucketPattern.MatchString(*bucket) {
		errs = append(errs, fmt.Errorf("-bucket %q is required and must be a bucket name", *bucket))
	}
	if !folderPattern.MatchString(*folder) {
		errs = append(errs, fmt.Errorf("-results-folder %q is required and must be one plain folder name", *folder))
	}
	if !runIDPattern.MatchString(*run) {
		errs = append(errs, fmt.Errorf("-run %q is required and must be a run id", *run))
	}
	if !commitPattern.MatchString(*commit) {
		errs = append(errs, fmt.Errorf("-commit %q is required and must be a full commit", *commit))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("envoy-stage bundle: %w\n%s", err, stageUsage)
	}

	ctx := context.Background()
	scratch, err := os.MkdirTemp("", "envoy-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	file := filepath.Join(scratch, "harness.bundle")
	if err := GitBundle(ctx, nil, *repo, *commit, file); err != nil {
		return fmt.Errorf("envoy-stage bundle: %w", err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	client := &StorageClient{Tokens: MetadataTokenSource{}}
	staged, err := StageObject(ctx, client, *bucket, *folder, *run, "harness-"+*commit+".bundle", data)
	if err != nil {
		return fmt.Errorf("envoy-stage bundle: %w", err)
	}
	out, err := json.Marshal(staged)
	if err != nil {
		return err
	}
	fmt.Printf("%s\nrender with: -run-id %s -bundle-object %s -bundle-generation %s -bundle-sha256 %s\n", out, *run, staged.Object, staged.Generation, staged.SHA256)
	return nil
}

func runStageCorpus(args []string) error {
	fs := flag.NewFlagSet("envoy-stage corpus", flag.ContinueOnError)
	dir := fs.String("dir", "", "the corpus directory (required)")
	bucket := fs.String("bucket", "", "the destination bucket (required)")
	folder := fs.String("results-folder", "", "the input folder (required)")
	name := fs.String("name", "", "the staged corpus folder name (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *dir == "" {
		return fmt.Errorf("envoy-stage corpus: -dir is required and positional arguments are not accepted\n%s", stageUsage)
	}
	client := &StorageClient{Tokens: MetadataTokenSource{}}
	staged, err := stageCorpus(context.Background(), client, *dir, *bucket, *folder, *name)
	if err != nil {
		return fmt.Errorf("envoy-stage corpus: %w", err)
	}
	out, err := json.Marshal(staged)
	if err != nil {
		return err
	}
	fmt.Printf("%s\n", out)
	return nil
}

// stageCorpus uploads only the byte snapshot LoadAndVerifyCorpus checked. It
// writes the manifest last, after all of its files were accepted with InsertOnce.
func stageCorpus(ctx context.Context, client *StorageClient, dir, bucket, folder, name string) ([]StagedObject, error) {
	if !bucketPattern.MatchString(bucket) || !folderPattern.MatchString(folder) || !folderPattern.MatchString(name) {
		return nil, errors.New("corpus staging requires a bucket, one plain results folder and one plain corpus name")
	}
	_, files, err := LoadAndVerifyCorpus(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		if name != "manifest.json" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	names = append(names, "manifest.json")
	staged := make([]StagedObject, 0, len(names))
	for _, file := range names {
		object := StageInputPrefix(folder, "corpus/"+name) + file
		contentType := octetStream
		if file == "manifest.json" {
			contentType = "application/json"
		}
		data := files[file]
		obj, err := client.InsertOnce(ctx, bucket, object, contentType, data)
		if err != nil {
			return nil, err
		}
		staged = append(staged, StagedObject{
			Object: object, Generation: strconv.FormatInt(obj.Generation, 10),
			Bytes: obj.Size, SHA256: sha256Hex(data),
		})
	}
	return staged, nil
}
