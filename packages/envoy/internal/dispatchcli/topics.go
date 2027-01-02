package dispatchcli

const environmentHelp = `Dispatch server
  DISPATCH_URL overrides the server address. Without it, the command checks
  the checkout's .envoy/envoy.json, then dispatch.serverUrl in envoy.json.
  An enabled configuration without an address uses http://localhost:8766.
  dispatch.enabled=false turns Dispatch off in the configuration that applies.
  DISPATCH_PUBLIC_URL supplies the public origin for broker proofs.

Settings file
  Check ENVOY_CONFIG_FILE first when DISPATCH_HOST names a host or no host is
  found. For a detected host, check its profile directory first. If neither
  setting chooses a file, check the user's legion/envoy.json.
  Oh My Pi uses PI_CODING_AGENT_DIR if OMP_PROFILE names a non-default profile.
  Claude Code uses CLAUDE_CONFIG_DIR. Codex has no profile override.
  The user's file is under XDG_CONFIG_HOME, or HOME/.config when unset.

Dispatch credential, in order
  1. DISPATCH_BROKER_TOKEN_FILE and DISPATCH_BROKER_DPOP_KEY_FILE together
     with DISPATCH_URL supply a token and its proof key.
  2. DISPATCH_TOKEN_BROKER=1 requires a broker trade.
  3. DISPATCH_TOKEN_BROKER_READ=1 requires a read-only trade. Set
     DISPATCH_TOKEN_BROKER_AS_OF beside it to read at an RFC 3339 time.
  4. A checkout address and token use that checkout's credential. Otherwise
     take DISPATCH_TOKEN_FILE, then DISPATCH_TOKEN, then dispatch.token in
     envoy.json. A token starting with ! runs a local command for the token.
  5. Trade through AGENT_SECRETS_URL with AGENT_SECRETS_MACHINE_IDENTITY.
     The trade names the detected session, then AGENT_SECRETS_SESSION.
     The broker uses the signed-in person or the configured machine identity.
  No credential source means a refusal. The sessionless project reporter
  uses DISPATCH_RESULTS_TOKEN. Legion daemon commands use LEGION_DAEMON_URL
  and the process key in LEGION_PROCESS_KEY_FILE or AGENT_SECRETS_KEY_DIR.

Session and local state
  ENVOY_LAUNCHER_SOCKET supplies the managed worker's session. The launcher
  and terminal session must agree when both supply a name.
  LEGION_CODEX_THREAD_FILE or LEGION_CODEX_PANE_RECEIPT mark a Codex session.
  CODEX_THREAD_ID selects Codex unless the process ancestry identifies the
  actual host of an inherited value. DISPATCH_HOST selects the terminal host.
  CLAUDE_CODE_CHILD_SESSION=1 selects Claude Code when no host is set.
  Oh My Pi uses DISPATCH_SESSION_ID. Claude Code uses ENVOY_SESSION_ID,
  then CLAUDE_CODE_SESSION_ID. Codex uses AGENT_SESSION_OMP_ID, then
  CODEX_THREAD_ID. Outside a managed worker, a command that acts as a session
  needs a host and its session variable. With no host, search, read, api and
  auth view run with any session or none, and artifact upload and artifact
  edit act as DISPATCH_SESSION_ID. DISPATCH_SESSION_TITLE takes precedence
  over the saved title.
  ENVOY_MACHINE_ID sets the machine name. TMUX and TMUX_PANE locate the pane.
  DISPATCH_STATE_DIR sets the state directory. Otherwise use XDG_STATE_HOME/dispatch,
  or HOME/.local/state/dispatch. Offline help reads its held-rights.json only.`

const outputHelp = `Successful commands write their result to stdout. --json prints the JSON
result whole, and --fields selects declared fields. Failures write one problem
to stderr. With --json, that problem is an RFC 9457 JSON object.`
