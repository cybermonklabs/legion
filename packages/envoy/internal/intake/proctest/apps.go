//go:build unix

package proctest

import (
	"maps"

	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
)

// ExampleApp is a GitHub App an installation could configure: its entry on the processor's hook
// list and the webhook secret the installation gives the receiver for it
// (ENVOY_GITHUB_WEBHOOK_SECRET).
type ExampleApp struct {
	Hook          hooks.Hook
	WebhookSecret string
}

// FirstApp and SecondApp are intaketest's two example Apps as an installation's hook list names
// them, test values and no App of any deployment: each has a slug, a webhook id, an App id,
// installations, a Cipher profile entry and a webhook secret of its own, and each App id differs
// from its webhook id. SecondApp's App id is FirstApp's webhook id, so a test that reads both reads
// an App id equal to another hook's webhook id. The rig configures FirstApp
// (HookList, intaketest.GitHubSecret).
var (
	FirstApp = ExampleApp{
		Hook: hooks.Hook{
			Kind: hooks.App, Owner: intaketest.FirstAppOwner, ID: intaketest.FirstAppHookID,
			AppID: intaketest.FirstAppID, Profile: intaketest.FirstAppProfile,
			Installations: map[string]int64{"example-account-one": 100000001},
		},
		WebhookSecret: intaketest.GitHubSecret,
	}
	SecondApp = ExampleApp{
		Hook: hooks.Hook{
			Kind: hooks.App, Owner: intaketest.SecondAppOwner, ID: intaketest.SecondAppHookID,
			AppID: intaketest.SecondAppID, Profile: intaketest.SecondAppProfile,
			Installations: map[string]int64{"example-account-two": 100000002},
		},
		WebhookSecret: intaketest.SecondAppGitHubSecret,
	}
)

// ExampleApps is both example Apps, with independent installation maps for each caller.
func ExampleApps() []ExampleApp {
	apps := []ExampleApp{FirstApp, SecondApp}
	for i := range apps {
		apps[i].Hook.Installations = maps.Clone(apps[i].Hook.Installations)
	}
	return apps
}

// HookList is the example hook list the rig's processors read: FirstApp's hook alone,
// with an independent installation map.
func HookList() hooks.List {
	hook := FirstApp.Hook
	hook.Installations = maps.Clone(hook.Installations)
	return hooks.List{hook}
}

// GitHubHeaders are the hook headers a delivery from hook, an App's webhook, carries
// (intaketest.AppHeaders): X-GitHub-Hook-Installation-Target-Type integration,
// X-GitHub-Hook-Installation-Target-ID its App id and X-GitHub-Hook-ID its webhook id.
func GitHubHeaders(hook hooks.Hook) map[string]string {
	return intaketest.AppHeaders(hook.ID, hook.AppID)
}
