# Pi Shared

`@legion/pi-shared` is a private workspace package, never published, that two of the Oh My Pi plugins compile in: `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`.
`ARCHITECTURE.md` holds its design: its parts, the interface between the two plugins, and the invariants both plugins keep, with their reasons.

## Rules

- See [The interface between the plugins](ARCHITECTURE.md#the-interface-between-the-plugins) for lookup, versioning and the daemon load probe.

- Session reducer declarations live in the interface's `sessionReducers` map.
  Only a host whose `sessionReducerReads` is 1 or more is given them.
  The first copy registers each id with the host; later factories and same-interface bundles register it no more and read through that exact object.
  Keep managers and reducer state in the host: each read supplies its own session manager, and no declaration closes over an extension instance.
  The one exception is a host without session reducers (upstream Oh My Pi, older builds, the test stand-ins), which keeps no reducer state: there `readReducer` keeps one fold per reducer over the entry arrays it last folded, and folds from `init()` again on any change it cannot show is an append, so a reader on that host still walks only the entries the session gained.

- Read entries before the newest compaction through a session reducer, never raw.
  Oh My Pi resumes a session from its newest compaction on, and there a raw `getBranch()` or `getEntries()` throws.
  The host catches the error and goes on, so the hook ends half done: a throw in `session_start` leaves the role without its Envoy registration.
  Declare a `SessionReducer` for what the reader needs in the plugin's `src/session-reducers.ts`, and read it with `readReducer()`.
  Do not wrap a raw read in `readHistory()` on a path that every resume takes: it loads the whole transcript each time.
  `packages/pi-envoy/extensions/older-entries.test.ts` drives every hook of both plugins on such a session and names the line that reads; drive each new hook there too.
  A read that has to stay for now goes into its `EXCEPTIONS`, with the function that reads and what ends it.

- When bumping `ENVOY_PLUGIN_INTERFACE_VERSION`, update the expected version in `packages/daemon/internal/daemon/promptreferences_omp_test.go` in the same commit.
