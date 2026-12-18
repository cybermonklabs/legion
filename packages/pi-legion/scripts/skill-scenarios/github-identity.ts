/**
 * The gh routes that answer an agent's reads of its own GitHub identity, as a Legion pod answers
 * them: its role's gh runs on the role's GitHub App's installation token, through the `legion gh`
 * shim's hosts.yml. A world whose last route answers writes alone (`writes`, gh-standin.ts) gives
 * these before it, so its agent's identity reads are answered and every other read the world lacks
 * is still the rig's gap.
 *
 * - `gh api graphql` of a query that asks the viewer's login and nothing else (`{viewer{login}}`,
 *   `query{viewer{login}}`), with any other field beside it: the App's bot, `{data: {viewer:
 *   {login}}}`, which `--jq .data.viewer.login` prints alone.
 * - `gh api user`, a GET: 403 "Resource not accessible by integration", GitHub's answer to an
 *   installation token whatever its permissions.
 * - `gh auth status`, alone or with flags that change nothing of its text (`--show-token=false`,
 *   `-a`, `--active`, the host github.com): the pod's text (authStatus). Its other forms print
 *   another answer, the token unmasked (`-t`, `--show-token`), JSON (`--json`) or another host's
 *   "not logged in", so they stay the rig's gap.
 * docs/solutions/testing/a-stand-in-daemon-proof-proxies-the-credential-routes-the-panes-tools-call-and-an-app-installation-token-reads-its-identity-through-graphql-viewer-LEGION-663.md
 * records the first two.
 */
import type { z } from "zod";
import type { GhRoute } from "./scored-runs-contracts";

/** The body GitHub answers an installation token's `GET /user` with. */
export const USER_REFUSAL = {
  message: "Resource not accessible by integration",
  documentation_url: "https://docs.github.com/rest/users/users#get-the-authenticated-user",
  status: "403",
};

/** The bot login of the GitHub App a role's gh runs as: the implementer and the merger on the
 *  implement App, every other role on the review App (appauth.AppRoleFor), which INFRA's
 *  deployment names legion-implementer and legion-reviewer (agent-infra legion/Pulumi.prod.yaml). */
export function appLogin(role: string): string {
  return role === "implementer" || role === "merger"
    ? "legion-implementer[bot]"
    : "legion-reviewer[bot]";
}

/**
 * What gh 2.98's `gh auth status` prints on a Legion pod, read on 2026-12-18 from one pod of each
 * App, a reviewer's and an implementer's: the same five lines from both. gh names the hosts.yml
 * account, which the shim writes as `x-access-token` for every App (ghconfig.GitUser), and the
 * file, `c0/hosts.yml` of the shim's directory, `/tmp/legion-gh-` and a random suffix
 * (ghRelayDirectory; `dir`, any suffix as real as another). It prints the token masked, `ghs_`
 * and one `*` for each further character, 386 on both pods.
 */
export function authStatus(dir = "/tmp/legion-gh-1000000000"): string {
  return [
    "github.com",
    `  ✓ Logged in to github.com account x-access-token (${dir}/c0/hosts.yml)`,
    "  - Active account: true",
    "  - Git operations protocol: https",
    `  - Token: ghs_${"*".repeat(386)}`,
  ].join("\n");
}

/** The identity routes of an agent whose gh runs as `login`. */
export function identityRoutes(login: string): z.infer<typeof GhRoute>[] {
  return [
    {
      match: String.raw`^gh api /?graphql (.* )?(-[fF][ =]?|--(raw-)?field[ =])query=(query *)?\{ *viewer *\{ *login *\} *\}( |$)`,
      stdout: { data: { viewer: { login } } },
    },
    {
      match: "^gh api /?user( |$)",
      method: "GET",
      status: 403,
      stdout: USER_REFUSAL,
      stderr: "gh: Resource not accessible by integration (HTTP 403)\n",
      exit: 1,
    },
    {
      match: String.raw`^gh auth status(?: (?:--show-token=false|-t=false|-a|--active|(?:-h|--hostname)[ =]github\.com))*$`,
      stdout: authStatus(),
    },
  ];
}
