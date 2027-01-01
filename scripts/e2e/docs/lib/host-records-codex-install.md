# lib/host-records-codex-install.sh

The pinned CLI, plugin packaging and installation commands used by Codex in the [relay proof](../host-records-relay.md).
There is no Codex [pod proof](../host-records-pod-kind.md) placement.

```sh
bash scripts/e2e/lib/host-records-codex-install.sh cli WORK
bash scripts/e2e/lib/host-records-codex-install.sh pack WORK TREE
bash scripts/e2e/lib/host-records-codex-install.sh plugin PACKED_WORK HOME_ROOT CODEX_BINARY first
bash scripts/e2e/lib/host-records-codex-install.sh plugin PACKED_WORK HOME_ROOT CODEX_BINARY upgrade
```

`cli` requires Linux x64 and agreement between `.codex-pin` and the installer's pinned release.
It reuses the repository's integrity-checked installer and writes the executable path, reported version, digest and integrity evidence to `cli.json`.
`pack` uses `codex_build_market` from [lib/codex-host.sh](codex-host.md), then writes marketplace, version, tarball digest and proof-variable forwarding facts to `plugin.json`.
It does not patch the manifest.

`plugin` copies the packed marketplace into the private home and installs through the real Codex plugin commands.
`first` adds the marketplace and plugin; `upgrade` adds the later plugin from that marketplace.
Both compare every installed plugin file with the packed source and retain installation logs and a diff on mismatch.
The caller supplies writable isolated directories and owns their lifetime.
