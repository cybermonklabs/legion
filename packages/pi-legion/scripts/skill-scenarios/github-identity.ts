/**
 * The gh routes that answer an agent's reads of its own GitHub identity, as GitHub answers the
 * token a Legion role's gh runs on: its GitHub App's installation token. A world whose last route
 * answers writes alone (`writes`, gh-standin.ts) gives these before it, so its agent's first
 * `viewer{login}` is answered and every other read the world lacks is still the rig's gap.
 *
 * - `gh api graphql` of a query that asks the viewer's login and nothing else (`{viewer{login}}`,
 *   `query{viewer{login}}`), with any other field beside it: the App's bot, `{data: {viewer:
 *   {login}}}`, which `--jq .data.viewer.login` prints alone.
 * - `gh api user`, a GET: 403 "Resource not accessible by integration", GitHub's answer to an
 *   installation token whatever its permissions.
 * docs/solutions/testing/a-stand-in-daemon-proof-proxies-the-credential-routes-the-panes-tools-call-and-an-app-installation-token-reads-its-identity-through-graphql-viewer-LEGION-663.md
 * records both. `gh auth status` has no route: gh prints the token's source and the token itself
 * (masked), which no world holds, so it stays the rig's gap, as does any other read.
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

/** The identity routes of an agent whose gh runs as `login`. */
export function identityRoutes(login: string): z.infer<typeof GhRoute>[] {
  return [
    {
      match: String.raw`^gh api graphql (.* )?(-[fF]|--(raw-)?field)[ =]query=(query *)?\{ *viewer *\{ *login *\} *\}( |$)`,
      stdout: { data: { viewer: { login } } },
    },
    {
      match: String.raw`^gh api /?user( |$)`,
      method: "GET",
      status: 403,
      stdout: USER_REFUSAL,
      stderr: "gh: Resource not accessible by integration (HTTP 403)\n",
      exit: 1,
    },
  ];
}
