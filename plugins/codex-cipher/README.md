# Codex Cipher

`@sjawhar/codex-cipher` is the Codex CLI plugin for Cipher.
It ships the `agent-secrets` skill.

## What it ships

- The skills at `skills/`: each skill of the repository's `skills/` whose front matter lists `codex-cipher` in `metadata.plugins`.
  `bun scripts/plugin-skills.ts codex-cipher`, run from the repository root, prints the front-matter members.

## Packing

To pack the tarball from this checkout, run from this directory:

```sh
bun pm pack --destination "$(mktemp -d)"
```

The prepack, `scripts/fronted-pack-skills.sh` (at the repository root), copies each skill whose front matter names `codex-cipher` into `skills/`; the postpack removes them.

## Local checks

From this directory:

```sh
bun test --timeout 50000 test/pack.test.ts
```
