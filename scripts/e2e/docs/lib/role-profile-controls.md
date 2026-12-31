# lib/role-profile-controls.sh

The negative controls of [`role-profile-tmux.sh`](../role-profile-tmux.md#role-profile-tmuxsh) whose driver is built from a changed copy of the checkout:
the script sources it, and so does its bundle recipe, which builds every such driver.

```sh
. "$root/scripts/e2e/lib/role-profile-controls.sh"     # sourced, never run
control_mutation CONTROL                       # sets mutation_file, mutation_sed, mutation_mark and mutation_count
copy_control_tree ROOT TREE                    # the checkout's Go code into TREE
copy_control_plugin_tree ROOT TREE CONTROL     # scratch plugin source with CONTROL's behavior changed
build_control_driver ROOT TREE CONTROL OUT     # CONTROL's driver into OUT
```

The caller defines `note` and `fail`, which exits.
`control_mutation CONTROL` sets the one change `CONTROL`'s driver is built with, and fails for a control that runs the proof's own driver: the `sed` script `mutation_sed` rewrites `mutation_file`, below the checkout, after which `mutation_count` of its lines hold `mutation_mark`.
`copy_control_tree ROOT TREE` copies `go.mod`, `go.sum`, `packages/daemon`, `packages/envoy` and `tools` of `ROOT` into `TREE`, an empty directory, at their original relative paths, with no `node_modules`.
`copy_control_plugin_tree ROOT TREE CONTROL` stages pi-legion's source and the scripts that pack it, linking its `node_modules` and the other workspace entries as `pack-plugin.sh` does.
For `unfiltered-community-skills`, it changes only the scratch copy's `resources_discover` contribution: launches receive both complete community `skills/` roots instead of their role-specific community rows.
The entry script names that tree in `LEGION_E2E_ROLE_PROFILE_PLUGIN_TREE`, and the control driver's one Go change makes `prepareTmux` use it only for plugin installation.
The driver's checkout root and every expected row and agent definition remain unchanged.
`build_control_driver ROOT TREE CONTROL OUT` makes `CONTROL`'s change to `TREE`'s copy of its file and notes it, fails where other than `mutation_count` lines then hold `mutation_mark`, builds the daemon package's `-tags e2e` test binary from `TREE` into `OUT`, and puts `ROOT`'s file back.
So every control's build reads one `TREE`, and Go's build cache, whose key holds each package's directory for a build without `-trimpath`, gives each build after the first every package its change does not reach.
