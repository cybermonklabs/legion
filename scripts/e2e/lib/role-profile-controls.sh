# shellcheck shell=bash
# The negative controls of role-profile-tmux.sh whose driver is built from a changed copy of the
# checkout: the one change each makes (control_mutation) and the build of its driver
# (build_control_driver), which role-profile-tmux.sh and scripts/e2e/README.md's bundle recipe
# both run. Sourced, never run. The caller defines `note MESSAGE` and `fail MESSAGE` (ends the
# run) before it calls copy_control_tree or build_control_driver.

# control_mutation CONTROL sets the one change CONTROL's driver is built with, and fails for a
# control that runs the proof's own driver: mutation_file, below the checkout, is rewritten by the
# sed script mutation_sed, after which mutation_count of its lines hold mutation_mark.
control_mutation() {
  case $1 in
    unread-setting)
      mutation_file=packages/daemon/internal/config/stage3.go
      mutation_sed='s|^\t\tproject\.RoleProfile = RoleProfile(word)$|\t\t_ = word // the negative control: the setting is read and dropped|'
      mutation_mark='_ = word // the negative control'
      mutation_count=1
      ;;
    unread-role-file)
      mutation_file=packages/daemon/internal/daemon/specs.go
      mutation_sed='s#^\tif s\.roleProfile != config\.RoleProfileRebuilt {$#\tif true || s.roleProfile != config.RoleProfileRebuilt { // the negative control: no launch reads its repository role file#'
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
      mutation_file=packages/daemon/internal/prompts/roles/implementer.md
      mutation_sed='$s#$#\n\n- **CI lanes (the negative control).** Add a `lane:<output>` label only for a need that the body names.#'
      mutation_mark='- **CI lanes (the negative control).**'
      mutation_count=1
      ;;
    *) return 1 ;;
  esac
}

# copy_control_tree ROOT TREE copies what a driver's build reads of the checkout ROOT, the Go
# workspace and its two modules, into TREE, an empty directory, with no node_modules.
copy_control_tree() {
  (
    set -o pipefail
    tar -C "$1" --exclude=node_modules -cf - go.work go.work.sum packages/daemon packages/envoy | tar -C "$2" -xf -
  ) || fail "could not copy the Go workspace of $1 into $2"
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
