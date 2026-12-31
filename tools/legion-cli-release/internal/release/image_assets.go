package release

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

type cliPlan struct {
	State   string          `json:"state"`
	Version string          `json:"resolved_version"`
	Sums    json.RawMessage `json:"sums"`
}

func readPlan(env string) (cliPlan, error) {
	var plan struct {
		CLI cliPlan `json:"legion_cli"`
	}
	raw, err := requiredEnv(env)
	if err != nil {
		return plan.CLI, err
	}
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		return plan.CLI, usage("%s: %v", env, err)
	}
	return plan.CLI, nil
}

func (p cliPlan) checksums(env string) (string, error) {
	raw := p.Sums
	switch p.State {
	case "reserved":
		raw = json.RawMessage(os.Getenv(env))
	case "skipped":
	default:
		return "", fmt.Errorf("the plan neither releases nor resolves the Legion CLI %s", p.Version)
	}
	var sums string
	if len(raw) != 0 && !json.Valid(raw) {
		return "", usage("%s is not valid JSON", env)
	}
	if len(raw) != 0 {
		_ = json.Unmarshal(raw, &sums)
	}
	if sums == "" {
		return "", fmt.Errorf("this run has no SHA256SUMS of the Legion CLI %s", p.Version)
	}
	return sums, nil
}

func (a *application) imageAssetsCommand() *cobra.Command {
	return a.command("image-assets DIR", "Stage the platform packages for the worker image", "::error::", 1, a.imageAssets)
}

func (a *application) imageAssets(ctx context.Context, args []string) error {
	dir := args[0]
	list, err := a.loadList()
	if err != nil {
		return err
	}
	if len(list.binaries) == 0 {
		_, err := fmt.Fprintln(a.stdout, "The list names no Legion CLI binary, so the image takes none.")
		return err
	}
	plan, err := readPlan("RELEASE_PLAN")
	if err != nil {
		return err
	}
	if plan.Version == "" {
		return fmt.Errorf("the plan resolves no Legion CLI version for the image")
	}
	if err := checkPathElement("version", plan.Version); err != nil {
		return err
	}
	if plan.State == "reserved" {
		if result := os.Getenv("LEGION_CLI_BUILD"); result != "success" {
			return fmt.Errorf("the build of the Legion CLI %s ended in '%s', so the image has no checked assets to take", plan.Version, result)
		}
	}
	sums, err := plan.checksums("LEGION_CLI_SUMS")
	if err != nil {
		return err
	}
	output, err := requiredEnv("GITHUB_OUTPUT")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
		return err
	}
	if plan.State == "skipped" {
		if err := a.downloadImageAssets(ctx, dir, plan.Version); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(output, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "build-contexts=legion-cli-assets=%s\n", dir)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (a *application) downloadImageAssets(ctx context.Context, dir, version string) error {
	repo, err := requiredEnv("GITHUB_REPOSITORY")
	if err != nil {
		return err
	}
	server := strings.TrimRight(os.Getenv("GITHUB_SERVER_URL"), "/")
	if server == "" {
		server = "https://github.com"
	}
	const mainRef = "refs/heads/main"
	identity := server + "/" + repo + "/.github/workflows/worker-image.yaml@" + mainRef
	const prefix = "sjawhar-legion-cli-linux-"
	suffix := "-" + version + ".tgz"
	out, err := a.runner.Run(ctx, "", nil, "gh", "release", "download", "legion-cli-v"+version, "--pattern", prefix+"*"+suffix, "--dir", dir)
	if err != nil {
		return err
	}
	if _, err := a.stdout.Write(out); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	count := 0
	for _, f := range entries {
		if !strings.HasPrefix(f.Name(), prefix) || !strings.HasSuffix(f.Name(), suffix) {
			continue
		}
		if !f.Type().IsRegular() {
			return fmt.Errorf("expected an asset file, found %s", f.Name())
		}
		out, err := a.runner.Run(ctx, "", nil, "gh", "attestation", "verify", filepath.Join(dir, f.Name()), "--repo", repo,
			"--cert-identity", identity, "--cert-oidc-issuer", "https://token.actions.githubusercontent.com",
			"--source-ref", mainRef, "--deny-self-hosted-runners")
		if err != nil {
			return err
		}
		if _, err := a.stdout.Write(out); err != nil {
			return err
		}
		count++
	}
	if count == 0 {
		return fmt.Errorf("%s holds no Linux packages for the Legion CLI %s", dir, version)
	}
	return nil
}
