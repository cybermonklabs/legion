# Verification

:::check{#c-sync-after-import surface="cli" run="bun test" when="before_merge" negative_control="Removing the registered sync command fails the command check."}
Read `prompts/sync.md` and confirm the instruction says to sync after each import. Run the repository's tests and confirm the CLI still registers `acme sync`.
:::
