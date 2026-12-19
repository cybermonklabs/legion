package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

const jobLabelRule = `^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$`

var jobLabel = regexp.MustCompile(jobLabelRule)
var fullCommit = regexp.MustCompile(`^(?:[0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

func newJob(dir string, stdout io.Writer) *cobra.Command {
	var opts buildjob.Options
	var stage string
	var selectors, labels []string
	cmd := &cobra.Command{Use: "job MODEL", Short: "Print an exhaustive-stage Kubernetes Job",
		Long: "Print an exhaustive-stage Kubernetes Job. Set --label owner=LOGIN and --label project=KEY (or LEGION_PROJECT). Both values must match " + jobLabelRule + ". Example --image: " + buildjob.Image,
		Args: usageArgs(cobra.ExactArgs(1)), RunE: func(cmd *cobra.Command, args []string) error {
			return writeJob(cmd, dir, stdout, args[0], opts, stage, selectors, labels)
		}}
	flags := cmd.Flags()
	flags.StringVar(&opts.Depth, "depth", "", "depth profile: ci or deep")
	flags.StringVar(&stage, "stage", "", "stage to run: exhaustive")
	flags.StringVar(&opts.Image, "image", "", "Debian or Ubuntu image (pin by digest)")
	flags.StringVar(&opts.Commit, "commit", "", "full commit SHA (defaults to HEAD)")
	flags.StringArrayVar(&selectors, "node-selector", nil, "pod node selector KEY=VALUE (repeatable)")
	flags.StringVar(&opts.RuntimeClass, "runtime-class", "", "pod runtime class")
	flags.StringArrayVar(&labels, "label", nil, "Job and pod template label KEY=VALUE (repeatable; owner required; project defaults to LEGION_PROJECT)")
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
	if stage != "exhaustive" {
		return refuse("--stage must be exhaustive")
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
	projectInput := "--label project"
	if _, explicit := opts.Labels["project"]; !explicit {
		opts.Labels["project"] = os.Getenv("LEGION_PROJECT")
		projectInput = "LEGION_PROJECT (or --label project)"
	}
	for _, label := range []struct{ input, value string }{
		{"--label owner", opts.Labels["owner"]},
		{projectInput, opts.Labels["project"]},
	} {
		if !jobLabel.MatchString(label.value) {
			return refuse(fmt.Sprintf("%s=%q is required and must match %s", label.input, label.value, jobLabelRule))
		}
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
	model := selection.Model{Model: models[i], Stages: []string{stage}}
	if model.RunsFamilies(opts.Depth) {
		return refuse("families run in " + selection.FamilyCIRoute)
	}
	if model.Depths[opts.Depth].Exhaustive == nil {
		return refuse("select a Quint model with an exhaustive check at this depth")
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
	return encoder.Encode(buildjob.Manifest(model.Model, catalog.ExhaustiveBudget(id, opts.Depth), opts))
}
