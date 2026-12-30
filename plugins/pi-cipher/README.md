# Pi Cipher

`@sjawhar/pi-cipher` is the Oh My Pi plugin for Cipher.
It ships the `agent-secrets` skill under the OMP skills path `dist/skills`.

## What it ships

- The skills at `dist/skills/`: each skill of the repository's `skills/` whose front matter lists `pi-cipher` in `metadata.plugins`.
  `bun scripts/plugin-skills.ts pi-cipher`, run from the repository root, prints the front-matter members.

## Packing

To pack the tarball from this checkout, run from this directory:

```sh
bun pm pack --destination "$(mktemp -d)"
```

The prepack, `scripts/pi-plugin-prepack.sh` (at the repository root), stages the front-matter skills to `dist/skills`; the postpack removes them.

## Local checks

From this directory:

```sh
bun test --timeout 50000 test/pack.test.ts
```
