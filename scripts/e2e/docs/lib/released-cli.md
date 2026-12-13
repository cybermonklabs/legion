# lib/released-cli.sh

Puts the previous released `dispatch` command, `@sjawhar/pi-envoy@21.115.0`, into a directory for [`issue-create-clients.sh`](../issue-create-clients.md) and [`dispatch-inline-clients.sh`](../dispatch-inline-clients.md), which run it as an old client.
Sourced, never run; it sets `released_cli_version` and defines `released_cli`, and the caller defines `fail`, which exits.
It needs curl (for the download), openssl, tar and bun.

```sh
. "$root/scripts/e2e/lib/released-cli.sh"
released_cli "$work/release" "${RELEASED_CLI_TGZ:-}"
"$old_cli" artifact --issue CORE-1 --name notes.md --content 'Notes.'
```

`released_cli DIR SUPPLIED` copies the archive SUPPLIED names into DIR, or downloads `https://registry.npmjs.org/@sjawhar/pi-envoy/-/pi-envoy-21.115.0.tgz` there when SUPPLIED is empty.
Before it extracts anything, it holds the archive to the SHA-512 integrity digest `sha512-iDbSXee8QG900/jx+Y40aPp9HnapRW9UbBJ4ueBUjZpjpg11muy//PwT1BmcLP8BjW2R7gMcjWP7cnhaxTa+ng==`, so a supplied archive and a download run the same bytes.
It then requires `package/bin/dispatch` to be executable, `package/dist/dispatch.js` to exist, and `package/package.json` to name `@sjawhar/pi-envoy` at `21.115.0`.

It sets `archive` (the copy in DIR), `integrity` (its SHA-512 in base64, for the caller's provenance) and `old_cli` (`DIR/package/bin/dispatch`, which runs `package/dist/dispatch.js` and sends `User-Agent: dispatch/21.115.0 (@sjawhar/pi-envoy)`).

Each refusal calls `fail` with the step that refused:

- `copy supplied released CLI archive`;

- `download pinned released CLI`;

- `released CLI integrity mismatch; archive not extracted`, with nothing extracted into DIR;

- `extract verified released CLI`;

- `released CLI package lacks its executable or bundle`;

- `wrong released package name/version`.

[`lib/released-cli.test.ts`](../../lib/released-cli.test.ts) runs the helper on a constructed archive of the package's layout and holds it to the integrity refusal, with nothing extracted, and to the refusal of a supplied path that names no file.
