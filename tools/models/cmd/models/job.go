package main

import (
	"cmp"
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
	var stage, row string
	var selectors, labels []string
	cmd := &cobra.Command{Use: "job MODEL", Short: "Print the exhaustive stage's Kubernetes Jobs",
		Long: "Print the exhaustive stage's Kubernetes Jobs: at deep, a List of one Job for each row of the stage; otherwise one Job. Example --image: " + buildjob.Image,
		Args: usageArgs(cobra.ExactArgs(1)), RunE: func(cmd *cobra.Command, args []string) error {
			return writeJob(cmd, dir, stdout, args[0], opts, stage, row, selectors, labels)
		}}
	flags := cmd.Flags()
	flags.StringVar(&opts.Depth, "depth", "", "depth profile: ci or deep")
	flags.StringVar(&stage, "stage", "", "stage to run: exhaustive (the default for the rows of deep)")
	flags.StringVar(&row, "row", "", "print only this row's Job, at deep")
	flags.StringVar(&opts.Image, "image", "", "Debian or Ubuntu image (pin by digest)")
	flags.StringVar(&opts.Commit, "commit", "", "full commit SHA (defaults to HEAD)")
	flags.StringArrayVar(&selectors, "node-selector", nil, "pod node selector KEY=VALUE (repeatable)")
	flags.StringVar(&opts.RuntimeClass, "runtime-class", "", "pod runtime class")
	flags.StringVar(&opts.ServiceAccount, "service-account", "", "pod service account")
	flags.StringVar(&opts.EphemeralStorage, "ephemeral-storage", "", "models container ephemeral-storage request and limit")
	flags.StringArrayVar(&labels, "label", nil, "pod template label KEY=VALUE (repeatable)")
	flags.StringVar(&opts.CheckpointBucket, "checkpoint-bucket", "", "bucket where every row keeps its outcome and checkpoints")
	flags.StringVar(&opts.CheckpointPrefix, "checkpoint-prefix", "", "directory of the checkpoint bucket that holds each model's outcomes and checkpoints")
	flags.StringArrayVar(&opts.CheckpointMountOptions, "checkpoint-mount-option", nil, "mount option of the checkpoint bucket, beside the row's only-dir (repeatable)")
	return cmd
}

func writeJob(cmd *cobra.Command, dir string, stdout io.Writer, id string, opts buildjob.Options, stage, row string, selectors, labels []string) error {
	refuse := func(message string) error { return &selection.Error{Message: "job: " + message} }
	ctx := cmd.Context()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := selection.CheckDepth("job", opts.Depth); err != nil {
		return err
	}
	if stage != "exhaustive" && (stage != "" || opts.Depth != "deep") {
		return refuse("--stage must be exhaustive")
	}
	if row != "" && opts.Depth != "deep" {
		return refuse("--row needs --depth deep, whose exhaustive stage runs one Job for each row")
	}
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
		return refuse("select a Quint model with an exhaustive check at this depth")
	}
	model := selection.Model{Model: models[i], Stages: []string{"exhaustive"}}
	if model.RunsFamilies(opts.Depth) {
		return refuse("families run in " + selection.FamilyCIRoute)
	}
	if model.Depths[opts.Depth].Exhaustive == nil {
		return refuse("select a Quint model with an exhaustive check at this depth")
	}
	rows := model.Rows(opts.Depth)
	if opts.Depth != "deep" {
		rows = nil // Only deep runs its exhaustive stage one row a Job.
	}
	if row != "" {
		j := slices.IndexFunc(rows, func(r manifest.Row) bool { return r.Name == row })
		if j < 0 {
			var names []string
			for _, r := range rows {
				names = append(names, r.Name)
			}
			return refuse(id + " has no row " + row + " at deep; its rows: " + cmp.Or(strings.Join(names, ", "), "none"))
		}
		rows = rows[j : j+1]
	}
	if len(rows) == 0 && stage == "" {
		return refuse("--stage must be exhaustive")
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
	var document any
	if len(rows) == 0 {
		document = buildjob.Manifest(model.Model, catalog.ExhaustiveBudget(id, opts.Depth), opts)
	} else if document, err = buildjob.List(model.Model, rows, opts); err != nil {
		return refuse(err.Error())
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(document)
}
