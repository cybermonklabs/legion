# shellcheck shell=bash
# The negative controls of role-profile-tmux.sh whose driver is built from a changed copy of the
# checkout: the one change each makes (control_mutation) and the build of its driver
# (build_control_driver), which role-profile-tmux.sh and scripts/e2e/docs/role-profile-tmux.md's bundle recipe
# both run. Sourced, never run. The caller defines `note MESSAGE` and `fail MESSAGE` (ends the
# run) before it calls copy_control_tree or build_control_driver.

# control_mutation CONTROL sets the one change CONTROL's driver is built with, and fails for a
# control that runs the proof's own driver: mutation_file, below the checkout, is rewritten by the
# sed script mutation_sed, after which mutation_count of its lines hold mutation_mark.
control_mutation() {
  case $1 in
    unfiltered-community-skills)
      mutation_file=packages/daemon/internal/daemon/role_profile_live_test.go
      mutation_sed='s|^\tinstallProofPlugins(t, r\.root, r\.work, r\.home, r\.profile, r\.omp)$|\tinstallProofPlugins(t, roleProfileEnv(t, "LEGION_E2E_ROLE_PROFILE_PLUGIN_TREE"), r.work, r.home, r.profile, r.omp) // the negative control: install the scratch plugin with no community skill filter|'
      mutation_mark='// the negative control: install the scratch plugin with no community skill filter'
      mutation_count=1
      ;;
    wrong-composition)
      mutation_file=packages/daemon/internal/daemon/specs.go
      mutation_sed='s#^\(func (s specs) rolePromptPaths(.* {\)$#\1\n\tif c.Role == claim.RoleTester { parts, err := s.prompts.Compose(claim.RoleMerger, false); return parts.RolePromptPaths, err } // the negative control: the tester gets the merger composition#'
      mutation_mark='// the negative control: the tester gets the merger composition'
      mutation_count=1
      ;;
    unread-role-file)
      mutation_file=packages/daemon/internal/daemon/specs.go
      mutation_sed='s#^\(func (s specs) repositoryRole(.* {\)$#\1\n\treturn prompts.RepositoryRole{}, nil // the negative control: no launch reads its repository role file#'
      mutation_mark='// the negative control: no launch reads its repository role file'
      mutation_count=1
      ;;
    role-file-first)
      mutation_file=packages/daemon/internal/runtime/systemprompt.go
      mutation_sed='s#^\t\tfragments = append(fragments, RepositoryRolePreamble+"\\n\\n"+strings\.TrimRight(parts\.RepositoryRole, "\\n"))$#\t\tfragments = append([]string{RepositoryRolePreamble + "\\n\\n" + strings.TrimRight(parts.RepositoryRole, "\\n")}, fragments...) // the negative control: the repository text before the role text#'
      mutation_mark='// the negative control: the repository text before the role text'
      mutation_count=1
      ;;
    precedence-reversed)
      mutation_file=packages/daemon/internal/runtime/systemprompt.go
      mutation_sed="s#work it applies over the text above, \" +\$#work the text above applies over it, \" + // the negative control: the precedence reversed#"
      mutation_mark='// the negative control: the precedence reversed'
      mutation_count=1
      ;;
    replace-keeps-role-text)
      mutation_file=packages/daemon/internal/daemon/specs.go
      mutation_sed='s#^\tif mode == prompts\.Replace {$#\tif false \&\& mode == prompts.Replace { // the negative control: replace keeps the role text#'
      mutation_mark='// the negative control: replace keeps the role text'
      mutation_count=2
      ;;
    replace-drops-working-with-legion)
      mutation_file=packages/daemon/internal/prompts/sections.go
      mutation_sed='s#text\.render(workingWithLegion)#text.render(len(roleSections)) /* the negative control: replace keeps no Working with Legion section */#'
      mutation_mark='/* the negative control: replace keeps no Working with Legion section */'
      mutation_count=1
      ;;
    overlay-differs)
      mutation_file=packages/daemon/internal/prompts/repository_role.go
      mutation_sed='s#{"overlay": Overlay, "replace": Replace}$#{"overlay": Replace, "replace": Replace} // the negative control: overlay reads as replace#'
      mutation_mark='// the negative control: overlay reads as replace'
      mutation_count=1
      ;;
    unread-controller-skills)
      mutation_file=packages/daemon/internal/daemon/repository_role.go
      mutation_sed='s#^\tif role == claim\.RoleController {$#\tif false \&\& role == claim.RoleController { // the negative control: the controller is given no repository skill#'
      mutation_mark='// the negative control: the controller is given no repository skill'
      mutation_count=1
      ;;
    guidance-in-generic-prompt)
      # The last line of its own (a letter or a digit, no heading or fence) of this checkout's role
      # file for the implementer that names no skill:// and no agent="…": a name there would join
      # the role prompts' references, which the boot gate asks the load probe for.
      local roles line
      roles=$(dirname "${BASH_SOURCE[0]}")/../../../.legion/roles/implementer.md
      line=$(awk '{ t = $0; sub(/^[ \t]+/, "", t); sub(/[ \t\r]+$/, "", t) }
        t ~ /[[:alnum:]]/ && t !~ /^(#|```|~~~)/ && !index(t, "skill://") && !index(t, "agent=\"") { last = t }
        END { print last }' "$roles")
      mutation_file=packages/daemon/internal/prompts/roles/implementer.md
      mutation_sed='$s#$#\n\n'$(printf '%s\n' "$line" | sed 's/[\\&#]/\\&/g')'#'
      mutation_mark=$line
      mutation_count=1
      ;;
    *) return 1 ;;
  esac
}

# copy_control_tree ROOT TREE copies what a driver's build reads of the checkout ROOT, the Go
# workspace and every module it names, into TREE, an empty directory, with no node_modules.
copy_control_tree() {
  local root=$1 tree=$2
  (
    set -o pipefail
    local work
    local -a workspace_paths
    work=$(mktemp -d "${TMPDIR:-/tmp}/role-profile-control-workspace.XXXXXXXX") || exit 1
    trap 'rm -rf "$work"' EXIT
    # shellcheck source-path=SCRIPTDIR source=controller-rig.sh
    . "$root/scripts/e2e/lib/controller-rig.sh" || exit 1
    go -C "$root" work edit -json go.work >"$work/workspace.json" || exit 1
    jq -j '.Use[].DiskPath + "\u0000"' "$work/workspace.json" >"$work/workspace-paths" || exit 1
    mapfile -d '' -t workspace_paths <"$work/workspace-paths" || exit 1
    controller_rig_scratch_copy "$tree" go.work go.work.sum "${workspace_paths[@]}"
  ) || fail "could not copy the Go workspace of $1 into $2"
}

# copy_control_plugin_tree ROOT TREE CONTROL stages pi-legion as pack-plugin.sh does.
# Only CONTROL's behavior changes. The driver reads expectations from ROOT.
copy_control_plugin_tree() {
  local root=$1 tree=$2 control=$3 source=packages/pi-legion/extensions/legion.ts changed
  (
    shopt -s nullglob dotglob
    mkdir -p "$tree/packages/pi-legion" || exit 1
    for path in "$root"/*; do
      case ${path##*/} in
        packages | scripts) ;;
        *) ln -s "$path" "$tree/${path##*/}" || exit 1 ;;
      esac
    done
    for path in "$root"/packages/*; do
      [ "${path##*/}" = pi-legion ] || ln -s "$path" "$tree/packages/${path##*/}" || exit 1
    done
    for path in "$root"/packages/pi-legion/*; do
      case ${path##*/} in
        dist) ;;
        node_modules) ln -s "$path" "$tree/packages/pi-legion/node_modules" || exit 1 ;;
        *) cp -a "$path" "$tree/packages/pi-legion/${path##*/}" || exit 1 ;;
      esac
    done
    cp -a "$root/scripts" "$tree/scripts"
  ) || fail "could not stage pi-legion's source from $root into $tree"
  changed=$tree/$source
  case $control in
    unfiltered-community-skills)
      sed -i 's|^      return { skillPaths: \[skillCollections\.collection(key, skills), \.\.\.repository\] };$|      const selected = { ...skills, superpowers: [], "compound-engineering": [] }; // the negative control: no community skill row filters the package roots\n      return { skillPaths: [skillCollections.collection(key, selected), path.resolve(import.meta.dir, "..", "node_modules", "superpowers", "skills"), path.resolve(import.meta.dir, "..", "node_modules", "compound-engineering", "skills"), ...repository] };|' "$changed" ||
        fail "could not remove the scratch plugin's community skill filter"
      mutation_mark='// the negative control: no community skill row filters the package roots'
      ;;
    *) fail "no plugin mutation for $control" ;;
  esac
  [ "$(grep -cF -- "$mutation_mark" "$changed")" = 1 ] ||
    fail "the scratch plugin's $source holds no unique behavior for $control to change"
  note "the $control plugin's change: $(diff "$root/$source" "$changed" | tr '\n' ' ')"
}

# build_control_driver ROOT TREE CONTROL OUT builds CONTROL's driver, the daemon package's `-tags
# e2e` test binary, into OUT from TREE, ROOT's copy (copy_control_tree), with CONTROL's one change
# (control_mutation) made to TREE's copy of mutation_file, which it notes. It fails where other
# than mutation_count lines of the changed file hold mutation_mark. After the build it puts ROOT's
# file back, so TREE is ROOT's copy again: the builds of every control read one TREE, and Go's
# build cache, whose key holds each package's directory for a build without -trimpath, gives the
# next build every package its change does not reach.
build_control_driver() {
  local root=$1 tree=$2 control=$3 out=$4 changed
  control_mutation "$control" || fail "the $control control builds no driver of its own"
  changed=$tree/$mutation_file
  sed -i "$mutation_sed" "$changed" || fail "sed could not change the scratch copy's $mutation_file"
  [ "$(grep -cF -- "$mutation_mark" "$changed")" = "$mutation_count" ] ||
    fail "the scratch copy's $mutation_file holds no line the $control control changes ($mutation_count lines must hold '$mutation_mark')"
  note "the $control control's change: $(diff "$root/$mutation_file" "$changed" | tr '\n' ' ')"
  go -C "$tree/packages/daemon" test -c -tags e2e -o "$out" ./internal/daemon || fail "the $control control's driver did not build"
  cp "$root/$mutation_file" "$changed" || fail "could not put $root/$mutation_file back in the scratch copy"
}
