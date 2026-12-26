# step-setting-launchers.sh

- `step-setting-launchers.sh`

  every launcher of Dispatch's server in this checkout passes `DISPATCH_NATIVE_REMOVAL_STEP`, which `envoy-dispatch` refuses to start its server without:
  each file of the launcher list read either sets the step itself, starts the server through a named file that sets it, or starts no server, for a reason the table gives.

```sh
bash scripts/e2e/step-setting-launchers.sh     # → "launcher list read: PASS: <n> files listed, each classified", exit 0
```

It runs from a git checkout with `git` and `bash` 4 or newer, starts nothing, and needs no network.
No CI test runs it: the list read holds a checkout's launchers to the table written for that checkout, so a launcher that a later change adds fails it until a row names it, and it is run at the head it judges.
The labels of `//packages/envoy/cmd/dispatch/stepsetting` hold the rest of the proof, each launcher's cases with their control: `:stepsetting_render_test` the render of `dispatch.compose.yml`, and `:stepsetting_devstack_test`, `:stepsetting_rig_test` and `:stepsetting_loadtest_test` the starts of the server.
The render also checks that a configured NATS token directory gives `NATS_SERVICE_TOKEN_FILE=/run/dispatch-nats/token`, while an empty or unset directory gives an empty value for the entrypoint to remove, with the step off in every case.

The read runs `git grep -l -E 'envoy-dispatch|[.]/cmd/dispatch|dispatchd' -- '*.sh' '*.ts' '*.yml' '*.yaml' ':!**/.changes/**'` from the checkout's root, so it lists the files git tracks, and reads `scripts/e2e/testdata/step-setting-launchers/launchers.tsv`: one tab-separated row of each listed file, `path`, `kind` and `detail`.
A `sets` row prints each line of the file that names the step, a comment's left out; a `via` row prints those lines of the file its detail names, the file that sets the step for that start (a helper, a stack file or a test's helper); a `none` row prints its reason.
The read fails, naming each, on a listed file with no row, a row of a file the read does not list, a `sets` or `via` row whose file holds no such line, a `none` row with no reason, and any other kind.
The exit status is 0 on a pass, 1 on a failure, and 2 for bad arguments.

Its negative control runs on a copy of the tree, such as a clone of the checkout:
remove the step's line from a file a `sets` row names, for example `DISPATCH_NATIVE_REMOVAL_STEP=off` from `packages/envoy/scripts/dev-stack.sh`, and the read fails, naming that file as one that starts the server and holds no line that sets the step.
