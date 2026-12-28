# Envoy for the Codex CLI

`@sjawhar/codex-envoy` is Legion's Envoy plugin for the Codex CLI.
A Codex session that loads it registers with Envoy under its own session id and shows on Dispatch's
Agents page with a live view of its conversation.
Messages sent to it from the Agents page (Aside, BTW and Steer) and messages on Dispatch issues
routed to it arrive in its conversation.

Trust the plugin's hooks when Codex asks. Envoy registers each thread after its first prompt,
including plain `codex` and `codex agents` threads on the shared app server. Each shared thread
gets its own messages, leaves the Agents page when Codex unloads it, and reappears under the same
id when resumed. Sessions in their own process, such as `codex --no-daemon` or `codex exec`, also
register.

The dispatch tool is in the separate `@sjawhar/codex-dispatch` plugin. Install both for
the full experience: `codex-dispatch` requires `codex-envoy` and names it.

```bash
codex plugin marketplace add cybermonklabs/legion
codex plugin add codex-envoy@legion-plugins
codex plugin add codex-dispatch@legion-plugins
```
