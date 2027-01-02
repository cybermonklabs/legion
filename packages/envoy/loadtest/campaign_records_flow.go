package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

func (c *campaign) startRecords(ctx context.Context) error {
	st := c.st
	name := campaignRecordsName(st.ID)
	store := c.recordsStore(st.Config.Namespace, st.ID)
	if err := store.Make(ctx, campaignRecordsOwner{Campaign: st.ID, Issue: st.Config.Issue, StateDir: c.dir, Image: st.Config.Image}); err != nil {
		return fmt.Errorf("making the campaign's records claim and pod %s in %s, before anything else: %w", name, st.Config.Namespace, err)
	}
	st.Records = &campaignRecordsClaim{Name: name, Bytes: campaignRecordsClaimBytes}
	c.records = newCampaignRecords(ctx, store, c.dir, st.ID)
	if err := c.save(); err != nil {
		return err
	}
	c.say("its records are kept off this pod on the claim %s; if this pod is lost, take the campaign up with: %s", name, campaignResumeCommand(c.dir, st.Config.Namespace, st.Config.Context, st.ID))
	return nil
}

// inCluster refuses a campaign whose cluster is not the one of kubectl's current context. In another cluster a
// create may fail, but a read answers that nothing is there, which a deletion would take as its proof.
func (c *campaign) inCluster(ctx context.Context, want string) error {
	current, err := c.tools.KubeContext(ctx)
	switch {
	case err != nil:
		return err
	case current == "" && c.googleLater:
		c.say("no kubeconfig names a cluster here: kubectl and cluster.sh reach the cluster of this pod, with the pod's own ServiceAccount")
	case current == "" || current != want:
		return fmt.Errorf("nothing was made: kubectl and cluster.sh act in the current context %q, and the campaign's cluster is the context %q: give a KUBECONFIG whose current context that is", current, want)
	}
	return nil
}

func (c *campaign) takeUpRecords(ctx context.Context, namespace, kubeContext, id string) error {
	empty, err := emptyCampaignDir(c.dir)
	if err != nil {
		return err
	}
	if empty {
		if namespace == "" || id == "" || (kubeContext == "" && !c.googleLater) {
			return fmt.Errorf("%s holds no campaign: give -namespace, -context and -campaign, which the campaign's start printed, to restore its records there", c.dir)
		}
		if err := c.inCluster(ctx, kubeContext); err != nil {
			return err
		}
		if err := c.restoreRecords(ctx, c.recordsStore(namespace, id), id); err != nil {
			return err
		}
	}
	if c.st, err = readCampaignState(c.dir); err != nil {
		return err
	}
	if (id != "" && id != c.st.ID) || (namespace != "" && namespace != c.st.Config.Namespace) || (kubeContext != "" && kubeContext != c.st.Config.Context) {
		return fmt.Errorf("%s holds the campaign %s in %s of the context %s, not %s in %s of %s", c.dir, c.st.ID, c.st.Config.Namespace, c.st.Config.Context,
			cmp.Or(id, c.st.ID), cmp.Or(namespace, c.st.Config.Namespace), cmp.Or(kubeContext, c.st.Config.Context))
	}
	if !empty {
		if err := c.inCluster(ctx, c.st.Config.Context); err != nil {
			return err
		}
	}
	c.records = newCampaignRecords(ctx, c.recordsStore(c.st.Config.Namespace, c.st.ID), c.dir, c.st.ID)
	return c.records.adopt()
}

func (c *campaign) restoreRecords(ctx context.Context, store campaignRecordsStore, id string) error {
	ctx, cancel := context.WithTimeout(ctx, campaignRecordsBound)
	defer cancel()
	owner, err := store.Owner(ctx)
	if err != nil {
		return err
	}
	if owner.StateDir != c.dir {
		return wrongRecordsDir(id, owner.StateDir, c.dir)
	}
	if _, err := store.Open(ctx); err != nil {
		return err
	}
	if err := restoreCampaignRecords(ctx, store, id, c.dir, func(restored string, held campaignRecordsMarker) error {
		st, err := readCampaignState(restored)
		if err != nil {
			return err
		}
		cfg := st.Config
		if c.googleLater {
			cfg.Repo, cfg.RulesSeedDSNFile = "", ""
		}
		if missing := missingCampaignInputs(cfg); len(missing) > 0 {
			return fmt.Errorf("the campaign needs inputs outside -state that are not on this pod, each at its path: %s", strings.Join(missing, "; "))
		}
		return writeCampaignRecordsMarker(restored, held)
	}); err != nil {
		return err
	}
	c.say("restored the campaign %s from the claim %s into %s", id, campaignRecordsName(id), c.dir)
	return nil
}

func missingCampaignInputs(cfg campaignConfig) []string {
	var missing []string
	for _, p := range []struct{ flag, value string }{{"cluster-sh", cfg.ClusterSh}, {"harness-loadgen", cfg.HarnessLoadgen}} {
		if _, err := exec.LookPath(p.value); err != nil && !errors.Is(err, fs.ErrPermission) {
			missing = append(missing, "-"+p.flag+" "+p.value)
		}
	}
	lock := ""
	if cfg.RecallBuildLock != "" {
		lock = filepath.Dir(cfg.RecallBuildLock)
	}
	for _, p := range []struct{ flag, value string }{{"repo", cfg.Repo}, {"rules-seed-dsn-file", cfg.RulesSeedDSNFile}, {"recall-build-lock's directory", lock}} {
		if _, err := os.Stat(p.value); p.value != "" && err != nil {
			missing = append(missing, "-"+p.flag+" "+p.value)
		}
	}
	return missing
}

func (c *campaign) endRecords(ctx context.Context) error {
	if err := c.save(); err != nil {
		return err
	}
	if err := c.records.store.Stop(ctx); err != nil {
		return fmt.Errorf("deleting the records' pod %s at the campaign's end: %w", c.st.Records.Name, err)
	}
	for _, left := range c.recordsLeft() {
		c.say("the claim %s stays: %s; once it may go, delete it with: %s", left.Name, left.Why, left.Delete)
	}
	return nil
}

type campaignLeft struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Why         string `json:"why"`
	DeleteAfter string `json:"delete_after,omitempty"`
	Delete      string `json:"delete"`
}

func (c *campaign) recordsLeft() []campaignLeft {
	r := c.st.Records
	if r == nil {
		return []campaignLeft{}
	}
	return []campaignLeft{{Kind: "PersistentVolumeClaim", Name: r.Name, Why: "it holds the campaign's records, which a resume, a comparison and recall-dispose read, and stays while an attempt's evidence claim it names has no recorded deletion",
		Delete: campaignRecordsDeleteCommand(c.st.Config.Namespace, c.st.ID)}}
}

func (c *campaign) recordsText() string {
	var out strings.Builder
	for _, left := range c.recordsLeft() {
		fmt.Fprintf(&out, "\n## The campaign's records off its pod\n\nThe claim `%s` of %d bytes, counted against the campaign's room, stays after the campaign: %s. `%s` deletes it, with a `-disposed` directory for each such claim.\n",
			left.Name, c.st.Records.Bytes, left.Why, left.Delete)
	}
	return out.String()
}

func (c *campaign) refetchCatalogPair(ctx context.Context, p *campaignCatalogPair) error {
	for _, s := range p.Snapshots {
		if _, err := os.Stat(s.File); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		name := filepath.Base(s.File)
		b, err := c.readCatalogSnapshot(ctx, p.Source, name)
		if err != nil {
			return fmt.Errorf("reading the kept catalog snapshot %s again for the neighbour schema: %w", name, err)
		}
		if got := campaignRecordsSHA(b); got != s.SHA256 {
			return fmt.Errorf("the catalog snapshot %s in %s has SHA-256 %s now, not the kept %s", name, p.Source, got, s.SHA256)
		}
		if err := os.MkdirAll(filepath.Dir(s.File), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(s.File, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (c *campaign) readCatalogSnapshot(ctx context.Context, source, name string) ([]byte, error) {
	if !strings.HasPrefix(source, "gs://") {
		return os.ReadFile(filepath.Join(source, name))
	}
	store, err := parseCatalogStore(source)
	if err != nil {
		return nil, err
	}
	tokens, err := c.tokens(ctx)
	if err != nil {
		return nil, err
	}
	return store.object(ctx, &http.Client{Timeout: campaignStoreTimeout}, c.storage, tokens, store.snapshots()+name)
}

var campaignFileFlags = []string{"--mix", "--phase-mix", headroomMixFlag, headroomEditsFlag, headroomItemsFlag, "--mix-top-up", "--" + mixItemsFlag, "--" + mixAgentSessionsFlag, "--search-profile", "--edit-documents", "--schedule", "--reuse-copy", "--chat-sample", "--gateway-sample", "--merge-window-sample", "--identity-sample", "--broker-sample",
	"--embed-sample", "--legion-sample", "--file-store-sample", "--github-fake-graphql-costs", "--webhook-rates", "--background-base", "--hot-set-relations", "--graph-kinds",
	"--embed-query-delays", "--production-answers", "--production-tables", "--before-multiply-sql", "--scope-questions-sql", "--neighbour-profile", "--neighbour-schema", "--instance-file", "--command-file", "--check-input", "--mark-sql", "--guard-sql", "--copy-check-sql", "--graph-reads",
	"--seed-manifest", "--prepare-record", "--production-flags", "--public-projects", "--accept-private-projects", "--ci-backfill-check"}

func checkCampaignGraphQLCosts(upArgs []string) error {
	if argAfterFlag(upArgs, "--github-fake") == "" {
		return nil
	}
	path := argAfterFlag(upArgs, "--github-fake-graphql-costs")
	if path == "" {
		return errors.New("-up-args gives --github-fake and no --github-fake-graphql-costs, so every run would leave GitHub's GraphQL budgets unmeasured: " +
			"name the measured cost table, a JSON array of {kind, query_sha256, variables, cost, source}")
	}
	if _, _, err := githubfake.ReadGraphQLCosts(path); err != nil {
		return fmt.Errorf("-up-args: --github-fake-graphql-costs %w", err)
	}
	return nil
}

func keepArgFiles(dir string, args []string) error {
	kept := map[string]int{}
	for i := 0; i+1 < len(args); i++ {
		if !slices.Contains(campaignFileFlags, args[i]) {
			continue
		}
		flag := strings.TrimPrefix(args[i], "--")
		kept[flag]++
		into := flag
		if n := kept[flag]; n > 1 {
			into = fmt.Sprintf("%s-%d", flag, n)
		}
		i++
		factor, path := "", args[i]
		if slices.Contains(campaignStepFlags, args[i-1]) {
			factor, path, _ = strings.Cut(args[i], "=")
			factor += "="
		}
		var b []byte
		var err error
		if kind, sample := strings.CutSuffix(flag, "-sample"); sample {
			var filtered stubSample
			if filtered, err = filterStandInSample(kind, path); err == nil {
				b, err = json.Marshal(filtered)
			}
		} else {
			b, err = os.ReadFile(path)
		}
		if err != nil {
			return fmt.Errorf("--%s %s, which every Job that takes it carries: %w", flag, path, err)
		}
		dst := filepath.Join(dir, into, filepath.Base(path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return err
		}
		args[i] = factor + dst
	}
	return nil
}
