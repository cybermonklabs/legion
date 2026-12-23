import type { z } from "zod";
import type { GhRoute } from "./scored-runs-contracts";

const USER_REFUSAL = {
  message: "Resource not accessible by integration",
  documentation_url: "https://docs.github.com/rest/users/users#get-the-authenticated-user",
  status: "403",
};

export function appLogin(role: string): string {
  return role === "implementer" || role === "merger"
    ? "legion-implementer[bot]"
    : "legion-reviewer[bot]";
}

const AUTH_STATUS = [
  "github.com",
  "  ✓ Logged in to github.com account x-access-token (/tmp/legion-gh-1000000000/c0/hosts.yml)",
  "  - Active account: true",
  "  - Git operations protocol: https",
  `  - Token: ghs_${"*".repeat(386)}`,
].join("\n");

export function identityRoutes(login: string): z.infer<typeof GhRoute>[] {
  return [
    {
      match: String.raw`^gh api (?:/?graphql|https://api\.github\.com/graphql) (.* )?(-[fF][ =]?|--(raw-)?field[ =])query=\s*(?:query\s*)?\{\s*viewer\s*\{\s*login\s*\}\s*\}(\s|$)`,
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
      stdout: AUTH_STATUS,
    },
  ];
}
