package main

import (
	"encoding/json"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

var fullCommit = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

func newJob(dir string, stdout io.Writer) *cobra.Command {
	var opts buildjob.Options
	var stage string
	var selectors, labels []string
	cmd := &cobra.Command{Use: "job MODEL", Short: "Print a Kubernetes Job for the exhaustive or inductive stage",
		Long: "Print a Kubernetes Job for the exhaustive or inductive stage. Example --image: " + buildjob.Image,
		Args: usageArgs(cobra.ExactArgs(1)), RunE: func(cmd *cobra.Command, args []string) error {
			return writeJob(cmd, dir, stdout, args[0], opts, stage, selectors, labels)
		}}
	flags := cmd.Flags()
	flags.StringVar(&opts.Depth, "depth", "", "depth profile: ci or deep")
	flags.StringVar(&stage, "stage", "", "stage to run: exhaustive or inductive")
	flags.StringVar(&opts.Image, "image", "", "Debian or Ubuntu image (pin by digest)")
	flags.StringVar(&opts.Commit, "commit", "", "full commit SHA (defaults to HEAD)")
	flags.StringArrayVar(&selectors, "node-selector", nil, "pod node selector KEY=VALUE (repeatable)")
	flags.StringVar(&opts.RuntimeClass, "runtime-class", "", "pod runtime class")
	flags.StringArrayVar(&labels, "label", nil, "pod template label KEY=VALUE (repeatable)")
	return cmd
}

func writeJob(cmd *cobra.Command, dir string, stdout io.Writer, id string, opts buildjob.Options, stage string, selectors, labels []string) error {
	refuse := func(message string) error { return &selection.Error{Message: "job: " + message} }
	ctx := cmd.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := selection.CheckDepth("job", opts.Depth); err != nil {
		return err
	}
	if stage != "exhaustive" && stage != "inductive" {
		return refuse("--stage must be exhaustive or inductive")
	}
	opts.Stage = stage
	if opts.Image == "" {
		return refuse("--image is required")
	}
	var err error
	if opts.NodeSelector, err = buildjob.ParsePlacement(selectors); err != nil {
		return refuse("--node-selector: " + err.Error())
	}
	if opts.Labels, err = buildjob.ParsePlacement(labels); err != nil {
		return refuse("--label: " + err.Error())
	}
	explicitCommit := cmd.Flags().Changed("commit")
	if explicitCommit && !fullCommit.MatchString(opts.Commit) {
		return refuse("--commit must be a full commit SHA")
	}
	root, catalog, err := loadCatalog(ctx, dir)
	if err != nil {
		return err
	}
	models := catalog.Models()
	i := slices.IndexFunc(models, func(m manifest.Model) bool { return m.ID == id })
	if i < 0 || models[i].Kind != "quint" {
		return refuse("select a Quint model with an " + stage + " check at this depth")
	}
	model := selection.Model{Model: models[i], Stages: []string{stage}}
	if model.RunsFamilies(opts.Depth) {
		return refuse("families run in " + selection.FamilyCIRoute)
	}
	if stage == "exhaustive" && model.Depths[opts.Depth].Exhaustive == nil || stage == "inductive" && model.Depths[opts.Depth].Inductive == nil {
		return refuse("select a Quint model with an " + stage + " check at this depth")
	}
	if !explicitCommit {
		out, err := selection.Git(ctx, root, "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		opts.Commit = strings.TrimSpace(out)
		if !fullCommit.MatchString(opts.Commit) {
			return refuse("--commit must be a full commit SHA")
		}
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	// The Job's script runs the stage with --jobs 1 (buildjob), so its worst case is the serial one.
	return encoder.Encode(buildjob.Manifest(model.Model, manifest.WorstCase(model.Model, opts.Depth, model.Stages, 1), opts))
}
