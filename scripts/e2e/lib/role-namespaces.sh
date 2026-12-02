# shellcheck shell=bash disable=SC2034  # the sourcing script uses these variables
# The POSIX sh programs a live proof runs in an issue pod's `roles` container to reach one role.
# Read by the kind tree rig (packages/daemon/internal/daemon/kind_tree_rig_live_test.go) for
# role_enter_sh and role_kill_sh, and sourced by issue-pod-start-kind.sh for role_enter_sh.
#
# These programs are for a gVisor issue pod's roles alone: role_shim_sh finds a role's shim as a
# child of its PID namespace's PID 1 (PPid 1), and role_enter_sh enters role-init's PID namespace.
# A microVM pod's role-init has no PID namespace of its own: it runs in the container's, as the
# child subreaper of the role's processes, so neither finds a role there. No e2e runs a microVM pod.
#
# An issue pod has one container, `roles`, whose PID 1 is the launcher of every role; each role's
# generation runs in Linux user, mount, PID and IPC namespaces of its own, whose init is that
# generation's `legion launcher role-init --role <role> …` (internal/launcher/roleinit.go), which
# binds the role's own gh, private, state and agent-secrets directories at the fixed paths under
# /var/run/legion, covers every role's directory of the roles directory, and runs the role's
# `legion worker-shim` (with its Oh My Pi) in a nested user namespace as the image's user.
# role_enter_sh is the POSIX sh, run in the `roles` container as `sh -c "$role_enter_sh" role-enter
# ROLE COMMAND…`, that runs COMMAND as ROLE's agent sees the pod: it finds ROLE's role-init by its
# argv (`launcher role-init`, then `--role ROLE` before the shim's `--`), enters that init's user,
# mount, PID and IPC namespaces (the container's user owns them, so nsenter needs no capability the
# container lacks), finds the role's worker-shim there (the process whose parent is the namespaces'
# PID 1 and whose argv[1] is worker-shim), and enters the shim's own user namespace, the agent's,
# uid 1000. COMMAND then sees the role's /proc (its role-init as PID 1, its shim and agent, nothing
# of another role), its /tmp and its gh bundle; stdin and the exit status pass through. gVisor
# refuses a PID namespace entered through the shim's user namespace, so the two hops are in that
# order (measured in a gVisor pod of the worker image, 2026-10-24). No role-init of ROLE, or two of
# them (a generation still ending as the next starts), is exit 1 naming why, as a wait expects.
# Every program here reads `${proc_root:-/proc}`: the container's own /proc, unless a test points
# proc_root at a fake tree or at a root of its own processes (role-namespaces.test.ts does both),
# since a test scanning the host's /proc would find the worker-shim and Oh My Pi of any Legion role
# running on that host.
# role_shim_sh is role_enter_sh's second hop, run inside the role-init's namespaces as
# `sh -c "$role_shim_sh" role-shim ROLE COMMAND…`: it finds the role's worker-shim (the process
# whose parent is the namespaces' PID 1 and whose argv[1] is worker-shim, and no later argv word)
# and runs COMMAND in the shim's user namespace. No shim, or two, is exit 1 naming why. It holds no
# single quote, since role_enter_sh carries it single-quoted.
# shellcheck disable=SC2016  # expanded by the pod's shell
role_shim_sh='
role=$1
shift
shim=
for d in "${proc_root:-/proc}"/[0-9]*; do
  [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = 1 ] || continue
  [ "$(tr "\0" "\n" 2>/dev/null <"$d/cmdline" | sed -n 2p)" = worker-shim ] || continue
  if [ -n "$shim" ]; then
    echo "two worker-shims run in the namespaces of $role: $shim and ${d##*/}" >&2
    exit 1
  fi
  shim=${d##*/}
done
if [ -z "$shim" ]; then
  echo "no worker-shim runs in the namespaces of $role" >&2
  exit 1
fi
exec nsenter -t "$shim" -U --preserve-credentials -- "$@"
'
# shellcheck disable=SC2016  # expanded by the pod's shell
role_enter_sh='
role=$1
shift
init=
for d in "${proc_root:-/proc}"/[0-9]*; do
  tr "\0" "\n" 2>/dev/null <"$d/cmdline" | awk -v role="$role" "
    NR == 2 && \$0 != \"launcher\" { bad = 1; exit }
    NR == 3 && \$0 != \"role-init\" { bad = 1; exit }
    \$0 == \"--\" { exit }
    after && \$0 == role { found = 1 }
    { after = (\$0 == \"--role\") }
    END { exit bad || !found }" || continue
  if [ -n "$init" ]; then
    echo "two role-init processes of $role run in this container: ${init} and ${d##*/}" >&2
    exit 1
  fi
  init=${d##*/}
done
if [ -z "$init" ]; then
  echo "no role-init of $role runs in this container" >&2
  exit 1
fi
exec nsenter -t "$init" -U -m -p -i --preserve-credentials -- sh -c '"'$role_shim_sh'"' role-shim "$role" "$@"
'
# role_kill_sh, run in the `roles` container as `sh -c "$role_kill_sh" role-kill INIT`, sends
# SIGKILL to the worker-shim role-init INIT runs, and to no other process: the shim is the child of
# role-init whose argv[1] is worker-shim (as role_enter_sh finds it; role-init reaps every orphan
# of its namespace, so a process the agent detached is a child of it too and is skipped). The shim
# runs in role-init's own process group (internal/launcher/roleinit_linux.go runRoleShim), so a
# kill of that group would end role-init too, and the launcher would never read the shim's status.
# Killed alone, the shim's SIGKILL is what role-init reports to the launcher; role-init then sends
# SIGTERM to every other process of the role, Oh My Pi among them, waits up to 2 s for them to go
# (roleNamespaceDrain), kills what is left and ends its namespaces. The container's user owns the
# role's user namespaces, so it may signal them. No shim, or two of them, is refused rather than
# signalled.
# shellcheck disable=SC2016  # expanded by the pod's shell
role_kill_sh='
init=$1 shim= proc=${proc_root:-/proc}
for d in "$proc"/[0-9]*; do
  [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = "$init" ] || continue
  [ "$(tr "\0" "\n" 2>/dev/null <"$d/cmdline" | sed -n 2p)" = worker-shim ] || continue
  [ -z "$shim" ] || { echo "role-init $init runs two worker-shims: $shim and ${d##*/}" >&2; exit 1; }
  shim=${d##*/}
done
[ -n "$shim" ] || { echo "role-init $init runs no worker-shim" >&2; exit 1; }
kill -s KILL -- "$shim"'
