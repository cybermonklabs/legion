# Check the definition used by a terminal session

This check is separate from the terminal-kit matrix. Run it on the developer machine with the real agent files so it proves what the running client used, not merely what the resolver could read.

Use a private PostgreSQL database, and the `legion-harness` and `legion-toolwrap` binaries from the candidate under test. Do not use the database of an existing terminal session. Install the two pinned stock clients into a private tool directory as described in [the client kit](harness-acp-clients.md). Keep each client's config and local history in private directories.

1. Run `env -u LEGION_TEST_AGENT_DEFINITIONS go -C packages/daemon test ./internal/agentsession/agentdef -run '^TestTheDevBoxDefinitionsResolve$' -count=1 -v`. Require the resolver to report the real agent directory and the expected 24 definitions. The resolver's fixture fallback does not count as a dev-box read.
2. Prepare two harness configuration files with the private database connection, `harness.stdio_actor`, `harness.gateway.agent: sol`, and a model table that can serve the definition. Point `harness.agents_dir` at `~/.dotfiles/omp/agents` in the first config. In the second, point it at a new private directory containing a byte-identical copy of `sol.md`. Leave the resolver and the real file unchanged.
3. For each stock client, start a new session using the real config, prompt once, and save the visible reply and the Legion session identifier. Start a new session with the same client and the fixture config, prompt once, and save that reply and identifier separately. Use `legion-harness run --stdio --config "$CFG"` as the agent command for either configuration. If a client prints only its local session identifier, use `legion-harness tap` or the harness's `session/list` to read the Legion identifier.
4. Check each client's pair:

   ```sh
   bash scripts/e2e/harness-terminal-definition-proof.sh "$BIN/legion-harness" \
     "$REAL_CFG" "$REAL_SESSION" "$HOME/.dotfiles/omp/agents/sol.md" \
     "$FIXTURE_CFG" "$FIXTURE_SESSION" "$FIXTURE_DIR/sol.md"
   ```

The script requires state records for both exact session identifiers. It first establishes that the fixture session really ran the copied definition and that the real-file check rejects it despite equal file bytes. It then checks the real origin and the `sha256:` digest of the exact file bytes. Lastly it alters only the observed digest in memory and requires the same-origin check to reject it. An unreadable file or absent state record is not a pass. Record the command, candidate revision, both terminal replies, and the script's output. The script proves definition provenance, not that either terminal client displayed a reply.
