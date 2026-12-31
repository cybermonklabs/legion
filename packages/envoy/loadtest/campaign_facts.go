package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const campaignFactsSchema = "loadgen-campaign-facts/1"

type campaignFacts struct {
	Schema        string               `json:"schema"`
	ReadAt        time.Time            `json:"read_at"`
	ServerCommit  string               `json:"server_commit"`
	BaseCommit    string               `json:"base_commit"`
	ProgramSHA256 string               `json:"program_sha256"`
	MergeBase     string               `json:"merge_base"`
	BaseImageTag  string               `json:"base_image_tag"`
	BaseImage     string               `json:"base_image"`
	Migrations    map[string]string    `json:"related_checks_migrations"`
	UnruledTables []string             `json:"unruled_tables"`
	Constants     []string             `json:"constants"`
	MeaningBounds string               `json:"meaning_bounds"`
	NamedChanges  map[string]bool      `json:"named_changes"`
	NeighbourSets []neighbourSchemaSet `json:"neighbour_sets"`
}

func runCampaignFacts(args []string) error {
	return campaignFactsCommand(context.Background(), args, podCampaignTools{})
}

func campaignFactsCommand(ctx context.Context, args []string, tools campaignTools) error {
	fs := newCommandFlagSet("campaign-facts", "-server-commit <commit> -base-commit <commit> -repo <dir> -rules-seed-dsn-file <file> -named-changes <file> -out <file> [flags]",
		`Writes one file with what git, the image registry and the rules database say of a campaign's server
commit, which loadgen campaign -facts, judge -facts and neighbour-schema -facts read in their place on
a pod that reaches none of them: the merge base with origin/main and its image's digest, the store
migrations of related_checks, the tables that no copy rule covers, meaning-bounds' answer with each
depth constant, which named changes the commit holds, and the neighbours' migrations. It holds for that
server commit, base commit and loadgen alone, and each reader refuses another's.`)
	f := campaignFacts{Schema: campaignFactsSchema, ReadAt: time.Now().UTC(), NamedChanges: map[string]bool{}}
	fs.StringVar(&f.ServerCommit, "server-commit", "", "the campaign's -server-commit (required)")
	fs.StringVar(&f.BaseCommit, "base-commit", "", "the campaign's -base-commit (required)")
	repo := fs.String("repo", "", "the git repository that holds both commits and origin/main (required)")
	dsnFile := fs.String("rules-seed-dsn-file", "", "the campaign's -rules-seed-dsn-file (required)")
	namedChanges := fs.String("named-changes", "", "the campaign's -named-changes (required)")
	harness := fs.String("harness-loadgen", "", "the loadgen that the campaign runs, whose SHA-256 the file carries and whose meaning-bounds is asked (default: this one)")
	constants := map[string]string{}
	fs.Func("depth-constant", "NAME=REF, each of the campaign's -depth-constant, repeated", func(v string) error {
		name, constant, ok := strings.Cut(v, "=")
		if !ok || name == "" || constant == "" {
			return fmt.Errorf("%q is not NAME=REF", v)
		}
		constants[name] = constant
		return nil
	})
	profilePath := fs.String("neighbour-profile", "", "the campaign's -neighbour-profile, with -neighbour-schema-args")
	schemaArgs := fs.String("neighbour-schema-args", "", "the campaign's -neighbour-schema-args: the commits that the neighbours' migrations are read at (default: the file holds none)")
	out := fs.String("out", "", "where the file is written (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	for _, p := range []struct{ flag, value string }{{"server-commit", f.ServerCommit}, {"base-commit", f.BaseCommit}, {"repo", *repo},
		{"rules-seed-dsn-file", *dsnFile}, {"named-changes", *namedChanges}, {"out", *out}} {
		if p.value == "" {
			return fmt.Errorf("-%s is required", p.flag)
		}
	}
	if (*profilePath == "") != (*schemaArgs == "") {
		return errors.New("-neighbour-profile and -neighbour-schema-args go together")
	}
	if *harness == "" {
		var err error
		if *harness, err = os.Executable(); err != nil {
			return fmt.Errorf("-harness-loadgen: this loadgen's path: %w", err)
		}
	}
	var err error
	if f.ProgramSHA256, err = programSHA256(*harness); err != nil {
		return err
	}
	if f.MergeBase, f.BaseImageTag, f.BaseImage, err = readCampaignBase(ctx, tools, *repo, f.ServerCommit, f.BaseCommit); err != nil {
		return err
	}
	if f.Migrations, err = tools.StoreMigrations(ctx, *repo, f.ServerCommit); err != nil {
		return fmt.Errorf("the store migrations of %s in %s: %w", f.ServerCommit, *repo, err)
	}
	if f.UnruledTables, err = tools.UnruledTables(ctx, *dsnFile, *repo, f.ServerCommit); err != nil {
		return fmt.Errorf("check the migrated seed's copy rule coverage: %w", err)
	}
	f.Constants = campaignConstants(constants)
	if f.MeaningBounds, err = tools.MeaningBounds(ctx, *harness, *repo, f.ServerCommit, "", f.Constants); err != nil {
		return fmt.Errorf("meaning-bounds at the head's commit %s: %w", f.ServerCommit, err)
	}
	if _, _, err := parseMeaningBounds(f.MeaningBounds); err != nil {
		return err
	}
	changes, err := readNamedChanges(*namedChanges)
	if err != nil {
		return err
	}
	held, err := namedChangesHeld(ctx, *repo, reportRun{ServerCommit: f.ServerCommit}, changes)
	if err != nil {
		return err
	}
	for _, change := range held {
		f.NamedChanges[change.Commit] = change.Held
	}
	if *schemaArgs != "" {
		if f.NeighbourSets, err = readNeighbourSets(*profilePath, *schemaArgs, *repo); err != nil {
			return err
		}
	}
	return writeIndentedJSON(*out, f)
}

func readNeighbourSets(profilePath, argsPath, repo string) ([]neighbourSchemaSet, error) {
	args, err := readNeighbourSchemaArgs(argsPath)
	if err != nil {
		return nil, err
	}
	fs := newCommandFlagSet("neighbour-schema", "", "")
	at, releases, _ := neighbourSchemaFlags(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return nil, fmt.Errorf("-neighbour-schema-args %s: %w", argsPath, err)
	}
	profile, _, err := readNeighbourProfile(profilePath)
	if err != nil {
		return nil, err
	}
	var sets []neighbourSchemaSet
	_, err = readNeighbourSchemas(profile, func(name, commit string) (neighbourSchemaSet, error) {
		set, err := readNeighbourMigrationSet(repo, name, commit)
		if err == nil {
			sets = append(sets, set)
		}
		return set, err
	}, *at, releases, nil)
	return sets, err
}

func campaignConstants(constants map[string]string) []string {
	return slices.Compact(slices.Sorted(maps.Values(constants)))
}

func readCampaignBase(ctx context.Context, tools campaignTools, repo, server, base string) (mergeBase, tag, image string, err error) {
	if mergeBase, err = tools.MergeBase(ctx, repo, server); err != nil {
		return "", "", "", fmt.Errorf("git merge-base %s origin/main in %s: %w", server, repo, err)
	}
	if mergeBase != base {
		return "", "", "", fmt.Errorf("-base-commit %s is not the main commit the head's build merged: git merge-base %s origin/main in %s is %s", base, server, repo, mergeBase)
	}
	image, err = tools.ImageDigest(ctx, campaignEnvoyImages, base)
	if err == nil {
		return mergeBase, base, image, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", "", "", fmt.Errorf("the base's image %s:%s: %w; build the base commit's image before the campaign", campaignEnvoyImages, base, err)
	}
	tag = "test-" + base
	if image, err = tools.ImageDigest(ctx, campaignEnvoyImages, tag); err != nil {
		return "", "", "", fmt.Errorf("the base's image %s:%s was not found; %s:%s: %w; build the base commit's image before the campaign", campaignEnvoyImages, base, campaignEnvoyImages, tag, err)
	}
	return mergeBase, tag, image, nil
}

func programSHA256(program string) (string, error) {
	if !strings.Contains(program, string(filepath.Separator)) {
		found, err := exec.LookPath(program)
		if err != nil {
			return "", fmt.Errorf("-harness-loadgen: %w", err)
		}
		program = found
	}
	sum, err := sha256File(program)
	if err != nil {
		return "", fmt.Errorf("-harness-loadgen: %w", err)
	}
	return sum, nil
}

func readCampaignFacts(path string) (campaignFacts, error) {
	var f campaignFacts
	b, err := os.ReadFile(path)
	if err != nil {
		return f, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		return f, fmt.Errorf("%s is no file of loadgen campaign-facts: %w", path, err)
	}
	if f.Schema != campaignFactsSchema {
		return f, fmt.Errorf("%s is a file of the schema %q, and this loadgen campaign-facts writes %s", path, f.Schema, campaignFactsSchema)
	}
	return f, nil
}

func (f campaignFacts) refuse(path, server, base, harness string) error {
	program, err := programSHA256(harness)
	if err != nil {
		return err
	}
	for _, p := range []struct{ what, held, want string }{{"server commit", f.ServerCommit, server}, {"base commit", f.BaseCommit, base}, {"program of SHA-256", f.ProgramSHA256, program}} {
		if p.held != p.want {
			return fmt.Errorf("%s holds the facts of the %s %s, not of the campaign's %s: write them again with loadgen campaign-facts and give the file as -facts", path, p.what, p.held, p.want)
		}
	}
	return nil
}

func (f campaignFacts) refuseConstants(constants []string) error {
	if slices.Equal(f.Constants, constants) {
		return nil
	}
	return fmt.Errorf("the facts of the server commit %s hold the depth constants %q, not the campaign's %q: write them again with loadgen campaign-facts and give the file as -facts",
		f.ServerCommit, f.Constants, constants)
}

func (f campaignFacts) holds(c namedChange, build string) (bool, error) {
	held, ok := f.NamedChanges[c.Commit]
	if build != f.ServerCommit || !ok {
		return false, fmt.Errorf("the named change %s: the facts of the server commit %s do not say whether the build %s holds its commit %s: write them again with loadgen campaign-facts",
			c.Name, f.ServerCommit, build, c.Commit)
	}
	return held, nil
}

func (f campaignFacts) neighbourSet(name, commit string) (neighbourSchemaSet, error) {
	i := slices.IndexFunc(f.NeighbourSets, func(s neighbourSchemaSet) bool { return s.Name == name && s.Commit == commit })
	if i < 0 {
		return neighbourSchemaSet{}, fmt.Errorf("the facts hold no %s migrations at %s: write them again with loadgen campaign-facts, -neighbour-profile and -neighbour-schema-args", name, commit)
	}
	return f.NeighbourSets[i], nil
}

type factsTools struct {
	campaignTools
	c *campaign
}

func (c *campaign) factsPath(server string) string {
	return c.path("inputs", "facts", server+".json")
}

func (c *campaign) keepFacts(file, server string) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	path := c.factsPath(server)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	c.useFacts()
	return nil
}

func (c *campaign) useFacts() {
	if _, ok := c.tools.(factsTools); !ok {
		c.tools = factsTools{campaignTools: c.tools, c: c}
	}
}

func (c *campaign) takeUpFacts(file, server, base string) error {
	if file != "" {
		f, err := readCampaignFacts(file)
		if err == nil {
			err = f.refuse(file, server, base, c.st.Config.HarnessLoadgen)
		}
		if err != nil {
			return fmt.Errorf("-facts: %w", err)
		}
		return c.keepFacts(file, server)
	}
	if !holdsFacts(c.dir) {
		return nil
	}
	c.useFacts()
	f, err := c.tools.(factsTools).at(server)
	if err != nil {
		return err
	}
	return f.refuse(c.factsPath(server), server, base, c.st.Config.HarnessLoadgen)
}

func holdsFacts(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "inputs", "facts"))
	return err == nil
}

func (c *campaign) repoArgs(server string) []string {
	if _, ok := c.tools.(factsTools); ok {
		return []string{"-facts", c.factsPath(server)}
	}
	return []string{"-repo", c.st.Config.Repo}
}

func (t factsTools) at(server string) (campaignFacts, error) {
	f, err := readCampaignFacts(t.c.factsPath(server))
	if errors.Is(err, os.ErrNotExist) {
		return f, fmt.Errorf("the campaign holds no facts of the server commit %s: write them with loadgen campaign-facts and give the file as -facts", server)
	}
	return f, err
}

func (t factsTools) MergeBase(_ context.Context, _, commit string) (string, error) {
	f, err := t.at(commit)
	return f.MergeBase, err
}

func (t factsTools) ImageDigest(_ context.Context, image, tag string) (string, error) {
	f, err := t.at(t.c.st.Config.ServerCommit)
	if err != nil {
		return "", err
	}
	if tag != f.BaseImageTag {
		return "", fmt.Errorf("the facts of the server commit %s name the base's image %s, not %s:%s: %w", f.ServerCommit, f.BaseImageTag, image, tag, os.ErrNotExist)
	}
	return f.BaseImage, nil
}

func (t factsTools) StoreMigrations(_ context.Context, _, commit string) (map[string]string, error) {
	f, err := t.at(commit)
	return f.Migrations, err
}

func (t factsTools) UnruledTables(_ context.Context, _, _, commit string) ([]string, error) {
	f, err := t.at(commit)
	return f.UnruledTables, err
}

func (t factsTools) MeaningBounds(_ context.Context, _, _, commit, out string, constants []string) (string, error) {
	f, err := t.at(commit)
	if err == nil {
		err = f.refuseConstants(constants)
	}
	if err != nil || out == "" {
		return f.MeaningBounds, err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return "", err
	}
	_, record, _ := strings.Cut(f.MeaningBounds, "\n")
	return f.MeaningBounds, os.WriteFile(out, []byte(record), 0o644)
}
