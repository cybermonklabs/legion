# shellcheck shell=bash disable=SC2034  # the sourcing script uses these variables
# The POSIX sh programs a live proof runs in an issue pod's `roles` container to reach one role.
# Read by the kind tree rig (packages/daemon/internal/daemon/kind_tree_rig_live_test.go) for
# role_enter_sh and role_kill_sh, and sourced by issue-pod-start-kind.sh for role_enter_sh.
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
# SIGKILL to every process of role-init INIT's process group but INIT itself. role-init is its
# PID namespace's init and leads that group (Setpgid, internal/launcher/roleinit_linux.go
# roleNamespaceAttr), and it runs the role's worker-shim in that group, not in one of its own
# (runRoleShim, since cybermonklabs/legion#5173): the shim, Oh My Pi and every process they start
# without a group of their own are its members. INIT is spared as `kill -- -1` inside the role's
# PID namespace spares it (runRoleShim's comment), so role-init stays to reap the shim, report its
# death and drain the role, as it does for any shim that ends; a process of the role in a group of
# its own is left to that drain. The shim is found first, as role_enter_sh finds it: the child of
# INIT whose argv[1] is worker-shim (role-init reaps every orphan of its namespace, so a process
# the agent detached is a child of it too and is skipped). No shim, two of them, or a shim whose
# process group is not INIT's is refused, naming why, and nothing is signalled, since that group
# is not the one runRoleShim makes. Each member is found in `${proc_root:-/proc}` by the process
# group its stat reads. A process gone between that scan and its kill (its entry no longer reads
# in INIT's group) is not a failure; any other failed kill is named with kill's message, the rest
# are still sent theirs, and the exit is 1. The container's user owns the role's user namespaces,
# so it may signal them. It holds no single quote, since the assignment below quotes it whole.
# shellcheck disable=SC2016  # expanded by the pod's shell
role_kill_sh='
init=$1 shim= failed=0 proc=${proc_root:-/proc}
group_of() { s=; { read -r s <"$1/stat"; } 2>/dev/null; set -- ${s##*) }; echo "${3-}"; }
for d in "$proc"/[0-9]*; do
  [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = "$init" ] || continue
  [ "$(tr "\0" "\n" 2>/dev/null <"$d/cmdline" | sed -n 2p)" = worker-shim ] || continue
  [ -z "$shim" ] || { echo "role-init $init runs two worker-shims: $shim and ${d##*/}" >&2; exit 1; }
  shim=${d##*/}
done
[ -n "$shim" ] || { echo "role-init $init runs no worker-shim" >&2; exit 1; }
group=$(group_of "$proc/$shim")
[ "$group" = "$init" ] || { echo "the shim $shim of role-init $init is in process group $group, not in group $init" >&2; exit 1; }
for d in "$proc"/[0-9]*; do
  [ "${d##*/}" != "$init" ] && [ "$(group_of "$d")" = "$init" ] || continue
  err=$(kill -s KILL -- "${d##*/}" 2>&1) && continue
  [ "$(group_of "$d")" = "$init" ] || continue
  echo "role-init $init: the SIGKILL to ${d##*/} of its process group failed: $err" >&2
  failed=1
done
exit "$failed"'
