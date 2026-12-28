# Dispatch for the Codex CLI

`@sjawhar/codex-dispatch` is Legion's Dispatch plugin for the Codex CLI.
It provides the `dispatch` tool that runs Dispatch commands as the current Codex session,
outside the sandbox.

This plugin requires `@sjawhar/codex-envoy` to be installed: it reads thread identity
from codex-envoy's state directory (host-abi). Without codex-envoy, the dispatch tool
refuses and names the missing dependency.

The tool runs only the explicitly allowed Dispatch subcommands, as the thread Codex names
in `_meta.threadId`. Unknown commands, `proxy`, `login`, `api --method` and
`result --project` are refused before a child starts.

Its `bin/dispatch` is the `dispatch` command for a terminal.

```bash
codex plugin marketplace add cybermonklabs/legion
codex plugin add codex-dispatch@legion-plugins
```
