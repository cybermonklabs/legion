// scripts/e2e/lib/app-installation.ts: whether each Legion role App a legion.yaml configures is
// installed on a repository, and the installation tokens a live proof's own GitHub writes act
// under. A live proof that works on a repository through the Apps checks the installation before
// it relies on one there.
//
//   bun scripts/e2e/lib/app-installation.ts --roles <role>[,<role>] <legion.yaml> <owner/repo> [<GitHub API URL>]
//     prints {"<role>":{"installed":true,"installation":<id>,"account":"<login>"}} or, for an App
//     the repository lacks, {"<role>":{"installed":false,"reason":"<why>"}}, and exits 0; it names
//     what it could not read on stderr and exits 1, and exits 2 with its usage.
//
// Every credential comes from the role's `github_apps.<role>` credential field, the one source
// lib/app-logins.ts reads too, and each is run as the daemon runs it (internal/appauth,
// runTokenCommand; internal/config, executePrivateKeyCommand): `sh -c`, stdin closed, the
// environment less the NATS seed variables. A `token_command` also drops every inherited
// LEGION_GITHUB_ variable, then gets LEGION_GITHUB_OWNER and LEGION_GITHUB_READ_ONLY for this
// request. A `private_key_command` keeps its inherited LEGION_GITHUB_ variables and reads a key
// no installation narrows. Releases, keys and App JWTs stay in this process. A command's stderr
// reaches this process's stderr with GitHub tokens masked.
// From a release, `GET /installation/repositories` under the owner's own installation token names
// exactly the repositories the installation is on. From a key, the JWT's
// `GET /app/installations` names the owner's installation and
// `POST /app/installations/<id>/access_tokens` mints its token, read-only ones asking for what
// that installation is granted of the daemon's four read permissions (internal/appauth,
// readPermissions and exchangeGranted), so the same reads run under the same narrowing either
// way.
import { readFileSync } from "node:fs";
import {
  type AppCredentialSource,
  type AppRole,
  appCredentialSources,
  appJwt,
  firstInstallationToken,
  githubRead,
  member,
  runCredentialCommand,
} from "./app-logins";

const usage =
  "usage: bun scripts/e2e/lib/app-installation.ts --roles <role>[,<role>] <legion.yaml> <owner/repo> [<GitHub API URL>]";

/** One installation of a release: the account it is on, its id, and its token. */
export interface AppInstallation {
  readonly token: string;
  readonly installation: number;
  readonly account: string;
}

/** The default GitHub API, the one the daemon calls. */
const defaultApi = "https://api.github.com";

const apiHeaders = { "X-GitHub-Api-Version": "2022-11-28" };

/** What a read-only installation token may do, the four the daemon narrows a read lease to
 * (internal/appauth, readPermissions). A mint asks for what the installation is granted of them
 * and leaves the rest out (exchangeGranted), so an installation whose account has not granted
 * the App Actions gets the other three rather than a 422. */
const readPermissions: Record<string, string> = {
  contents: "read",
  pull_requests: "read",
  actions: "read",
  metadata: "read",
};

/** The installation `owner` holds of the key-configured App `source` names, and a token of it,
 * minted as the daemon mints one from the key its private_key_command prints: the command's
 * trimmed stdout signs an App JWT. The JWT reads pages of `GET /app/installations` until it finds
 * the owner's installation, matched as GitHub matches a login, or reaches the last page.
 * `POST /app/installations/<id>/access_tokens` mints its token — read-only ones asking for the
 * read permissions that installation holds. An App the owner has not installed is undefined.
 * The key, the JWT and the token stay in this process. */
async function keyInstallationFor(
  role: AppRole,
  source: AppCredentialSource,
  owner: string,
  readOnly: boolean,
  api: string
): Promise<AppInstallation | undefined> {
  const app = `the ${role} App (app_id ${source.appId})`;
  const field = `github_apps.${role}.${source.kind}`;
  const base = api.replace(/\/+$/, "");
  const key = (await runCredentialCommand(field, source.command, source.kind)).trim();
  if (key === "") throw new Error(`${field} produced empty output`);
  const jwt = appJwt(key, source.appId, new Date(), app, field);
  const read = `GET /app/installations as ${app}`;
  const pageSize = 100;
  const login = owner.toLowerCase();
  let entry: unknown;
  for (let page = 1; ; page++) {
    const { answer: listed, head } = await githubRead(
      read,
      `${base}/app/installations?per_page=${pageSize}&page=${page}`,
      jwt,
      { headers: apiHeaders },
      "Bearer"
    );
    if (!Array.isArray(listed)) {
      throw new Error(`${read} answered no list of installations: ${head}`);
    }
    entry = listed.find(
      (installation) =>
        String(member(member(installation, "account"), "login")).toLowerCase() === login
    );
    if (entry !== undefined) break;
    if (listed.length < pageSize) return undefined;
  }
  const id = member(entry, "id");
  if (typeof id !== "number" && typeof id !== "string") {
    throw new Error(`${read} answered an installation with no id`);
  }
  const granted = member(entry, "permissions");
  // The read set, narrowed to what this installation was granted of it, as the daemon narrows
  // one (exchangeGranted): an installation whose account has not granted the App Actions is
  // asked for the other three rather than refused. An installation record naming no permissions
  // at all narrows nothing, and the whole set is asked for.
  const permissions =
    granted === null || typeof granted !== "object"
      ? readPermissions
      : Object.fromEntries(
          Object.entries(readPermissions).filter(([name]) => member(granted, name) !== undefined)
        );
  const mint = `POST /app/installations/${id}/access_tokens as ${app}`;
  const { answer: minted, head } = await githubRead(
    mint,
    `${base}/app/installations/${encodeURIComponent(String(id))}/access_tokens`,
    jwt,
    {
      method: "POST",
      headers: apiHeaders,
      ...(readOnly ? { body: JSON.stringify({ permissions }) } : {}),
    },
    "Bearer"
  );
  const token = member(minted, "token");
  if (typeof token !== "string" || token === "") {
    throw new Error(`${mint} answered no installation token: ${head}`);
  }
  return {
    token,
    installation: Number(id),
    account: String(member(member(entry, "account"), "login")),
  };
}

/** The installation `owner` holds of the App `source` names, and a token of it, read-only when
 * `readOnly`: from the release its token command gives for that owner, or, for an App on a key,
 * minted from that key (keyInstallationFor). The whole release is held to the shape the
 * daemon requires first (firstInstallationToken), so an expired or malformed one is refused here
 * and not at the first call it would fail; the entry taken is the owner's own, matched as GitHub
 * matches a login, not the release's first. A credential that names no installation for the
 * owner is undefined, which is an App the owner has not installed. */
export async function installationFor(
  role: AppRole,
  source: AppCredentialSource,
  owner: string,
  readOnly: boolean,
  api: string = defaultApi
): Promise<AppInstallation | undefined> {
  if (source.kind === "private_key_command") {
    return await keyInstallationFor(role, source, owner, readOnly, api);
  }
  const field = `github_apps.${role}.token_command`;
  const output = await runCredentialCommand(field, source.command, source.kind, owner, readOnly);
  firstInstallationToken(output, field, new Date());
  const installations = member(JSON.parse(output.trim()), "installations");
  const account = Object.keys(installations as object).find(
    (login) => login.toLowerCase() === owner.toLowerCase()
  );
  if (account === undefined) return undefined;
  const entry = member(installations, account);
  return {
    token: member(entry, "token") as string,
    installation: Number(member(entry, "installation_id")),
    account,
  };
}

type Installation =
  | { installed: true; installation: number; account: string }
  | { installed: false; reason: string };

/** Whether the App `source` names is installed on `repo`: `GET /installation/repositories`
 * under its owner's installation token lists membership, even when a public repository
 * outside the installation can be read with that token. */
async function installationOn(
  role: AppRole,
  source: AppCredentialSource,
  repo: string,
  api: string
): Promise<Installation> {
  const owner = repo.split("/")[0] as string;
  const installation = await installationFor(role, source, owner, true, api);
  if (installation === undefined) {
    return {
      installed: false,
      reason: `the ${role} App's ${source.kind} named no installation for ${owner}`,
    };
  }
  let page = 1;
  let seen = 0;
  for (;;) {
    const read = `GET /installation/repositories?page=${page} for the ${role} App on ${owner}`;
    const { answer: body, head } = await githubRead(
      read,
      `${api}/installation/repositories?per_page=100&page=${page}`,
      installation.token,
      { headers: apiHeaders },
      "Bearer"
    );
    const total = member(body, "total_count");
    const listed = member(body, "repositories");
    if (typeof total !== "number" || !Array.isArray(listed)) {
      throw new Error(`${read} named no repositories: ${head}`);
    }
    for (const entry of listed) {
      if (String(member(entry, "full_name")).toLowerCase() === repo.toLowerCase()) {
        return {
          installed: true,
          installation: installation.installation,
          account: installation.account,
        };
      }
    }
    seen += listed.length;
    if (listed.length === 0 || seen >= total) {
      return {
        installed: false,
        reason: `the ${role} App's installation ${installation.installation} on ${installation.account} is on ${total} repositories, and ${repo} is not one of them`,
      };
    }
    page += 1;
  }
}

if (import.meta.main) {
  const args = process.argv.slice(2);
  const roles = args[0] === "--roles" ? args[1]?.split(",") : undefined;
  const [config, repo, api = defaultApi] = args.slice(2);
  if (
    roles === undefined ||
    roles.some((role) => role !== "implement" && role !== "review") ||
    config === undefined ||
    repo === undefined ||
    !/^[A-Za-z0-9-]+\/[A-Za-z0-9._-]+$/.test(repo)
  ) {
    console.error(usage);
    process.exit(2);
  }
  try {
    const sources = appCredentialSources(readFileSync(config, "utf8"), roles as AppRole[]);
    const answer: Record<string, Installation> = {};
    for (const role of roles as AppRole[]) {
      const source = sources[role];
      if (source === undefined) throw new Error(`github_apps.${role} is not configured`);
      answer[role] = await installationOn(role, source, repo, api);
    }
    console.log(JSON.stringify(answer));
  } catch (error) {
    console.error(`app-installation: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}
