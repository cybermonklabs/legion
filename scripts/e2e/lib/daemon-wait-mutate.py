#!/usr/bin/env python3
import argparse
import difflib
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys


BASE = "49c6a355c8d3758573cd917e23fd7599fdb0198b"
CONTACT = "packages/daemon/internal/supervise/contactlease.go"
HEALTH = "packages/daemon/internal/apihealth/health.go"
PLUGIN = "packages/pi-legion/extensions/legion.ts"
OVERLAY = tuple("packages/daemon/internal/daemon/" + name for name in (
    "w1_daemon_wait_live_test.go", "w1_core_evidence_live_test.go",
    "rig_live_test.go", "rig_runtime_live_test.go", "localruntime_live_test.go",
    "w1_contact_proxy_live_test.go", "rig_nats_live_test.go",
)) + ("packages/daemon/internal/testenvoy/pinned.go",)
FROZEN_PRODUCTION = (
    "packages/pi-shared/src/daemon-client.ts",
    "packages/pi-shared/src/legion-claim-core.ts",
    "packages/pi-shared/src/claim-contact.ts",
    "packages/pi-shared/src/daemon-wait.ts",
    PLUGIN,
    "packages/daemon/internal/daemon/daemon.go",
    "packages/daemon/internal/daemon/daemon_launch.go",
    "packages/daemon/internal/daemon/daemon_supervision.go",
    "packages/daemon/internal/daemon/supervisor.go",
    "packages/daemon/internal/daemon/apihealth.go",
    "packages/daemon/internal/api/claims.go",
    "packages/daemon/internal/api/owed.go",
    "packages/daemon/internal/api/requests.go",
    "packages/daemon/internal/supervise/machine.go",
    "packages/daemon/internal/supervise/table.go",
    "packages/daemon/internal/supervise/rebuild.go",
    "packages/daemon/internal/supervise/owed.go",
    CONTACT,
    HEALTH,
    "packages/daemon/internal/runtime/runtime.go",
    "packages/daemon/internal/runtime/spawnspec.go",
)
MUTATIONS = (
    "client-one-hour", "no-lease", "reready-resets-lease", "count-inside-episodes",
    "no-boot-lease", "capped-credit", "nonrenewing-read", "every-owed-renews",
    "turn-end-only",
)


def git(root, *args):
    return subprocess.check_output(
        ["git", "-C", str(root), *args],
        env={**os.environ, "GIT_TERMINAL_PROMPT": "0"},
    )


def sha(data):
    return hashlib.sha256(data).hexdigest()


def record(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    with path.open("x", encoding="utf-8") as output:
        json.dump(value, output, indent=2, sort_keys=True)
        output.write("\n")


def replace(text, old, new, label):
    count = text.count(old)
    if count != 1:
        raise ValueError(f"{label}: expected one exact source anchor, found {count}")
    return text.replace(old, new, 1)


def mutation_changes(root, name):
    changes = {}

    def change(file, old, new):
        text = changes.get(file, (root / file).read_text(encoding="utf-8"))
        changes[file] = replace(text, old, new, f"{name}: {file}")

    if name == "client-one-hour":
        change("packages/pi-shared/src/legion-claim-core.ts",
               '    policy: { kind: "startup" },\n',
               '    policy: { kind: "bounded", budgetMs: 3_600_000 },\n')
    elif name == "no-lease":
        old = '''func (m *Machine) startContactLease(origin time.Time, action string) {
\tif !m.contactEligible() || !SaidReady(m.claim.State) || m.claim.Locator == nil || m.contactStopped() || m.ctx.Err() != nil {
\t\treturn
\t}
\tm.beginContactWindow(TimerContactLease, origin, daemonwait.ContactLease, false)
\tw := m.contact.lease
\tif !m.launchMet() {
\t\tm.armAt(TimerContactLease, w.origin.Add(w.allowance), "")
\t}
\tm.log.Info(ContactLeaseLine, "action", action, "session", m.claim.Session, "generation", w.generation,
\t\t"incarnation", w.incarnation, "window", w.sequence, "origin", w.origin, "due", w.origin.Add(w.allowance), "at", m.deps.Clock.Now())
\tm.pruneContact()
}
'''
        change(CONTACT, old, '''func (m *Machine) startContactLease(origin time.Time, action string) {
\treturn
}
''')
    elif name == "reready-resets-lease":
        old = '''func reready(m *Machine, ctx context.Context, _ Event) error {
\tif m.held != nil {
\t\treturn m.suspendHeld(ctx)
\t}
\treturn finishReady(m, ctx)
}
'''
        change("packages/daemon/internal/supervise/table.go", old,
               old.replace('\treturn finishReady(m, ctx)',
                           '\tm.startContactLease(m.deps.Clock.Now(), "ready")\n\treturn finishReady(m, ctx)'))
    elif name == "count-inside-episodes":
        old = '''\t\tif credit > w.credit {
\t\t\tw.credit = credit
\t\t}
'''
        change(CONTACT, old, '''\t\tif kind != TimerContactLease && credit > w.credit {
\t\t\tw.credit = credit
\t\t}
''')
        change(CONTACT, '\tif snapshot.State == apihealth.Open {\n',
               '\tif kind != TimerContactLease && snapshot.State == apihealth.Open {\n')
        change(CONTACT, '\tif snapshot.State == apihealth.Pending {\n',
               '\tif kind != TimerContactLease && snapshot.State == apihealth.Pending {\n')
    elif name == "no-boot-lease":
        old = '''\t\t} else if event == doubtEventRestart {
\t\t\torigin := m.deps.ContactBoot
\t\t\tif origin.IsZero() {
\t\t\t\torigin = m.deps.Clock.Now()
\t\t\t}
\t\t\tm.startContactLease(origin, "boot")
'''
        change(CONTACT, old, "")
        old = '''\t\tif w := m.contact.lease; w.sequence == 0 {
\t\t\torigin := m.claim.LastReady
\t\t\tif m.deps.ContactBoot.After(origin) {
\t\t\t\torigin = m.deps.ContactBoot
\t\t\t}
\t\t\tif origin.IsZero() {
\t\t\t\torigin = m.deps.Clock.Now()
\t\t\t}
\t\t\tm.startContactLease(origin, "restored")
\t\t} else if _, armed := m.timers[TimerContactLease]; !armed {
\t\t\tm.armAt(TimerContactLease, w.origin.Add(w.allowance+w.credit), "")
\t\t}
'''
        change(CONTACT, old, '''\t\tif w := m.contact.lease; w.sequence != 0 {
\t\t\tif _, armed := m.timers[TimerContactLease]; !armed {
\t\t\t\tm.armAt(TimerContactLease, w.origin.Add(w.allowance+w.credit), "")
\t\t\t}
\t\t}
''')
    elif name == "capped-credit":
        old = '''\t\t\ttotal += clipped(closed.start, end, since, until)
'''
        change(HEALTH, old, '''\t\t\tif cap := closed.start.Add(daemonwait.RestartBudget); end.After(cap) {
\t\t\t\tend = cap
\t\t\t}
\t\t\ttotal += clipped(closed.start, end, since, until)
''')
        change(HEALTH, '\t\t\ttotal += clipped(h.episode.Start, until, since, until)\n',
               '''\t\t\tend := until
\t\t\tif cap := h.episode.Start.Add(daemonwait.RestartBudget); end.After(cap) {
\t\t\t\tend = cap
\t\t\t}
\t\t\ttotal += clipped(h.episode.Start, end, since, until)
''')
        change(CONTACT, '\tif snapshot.State == apihealth.Open {\n',
               '\tif snapshot.State == apihealth.Open && now.Before(snapshot.Episode.Start.Add(daemonwait.RestartBudget)) {\n')
    elif name == "nonrenewing-read":
        change(CONTACT, '''\tif secret && input.Lease && m.contactEligible() && SaidReady(m.claim.State) {
\t\tm.startContactLease(now, "renew")
\t}
''', "")
    elif name == "every-owed-renews":
        change("packages/daemon/internal/api/owed.go",
               '\tobserveHTTPContact(m, c, req.SessionID, c.Generation, req.Lease)\n',
               '\tobserveHTTPContact(m, c, req.SessionID, c.Generation, true)\n')
    elif name == "turn-end-only":
        old = '''      contactSchedule?.stop();
      contactSchedule =
        capabilityClaim === undefined
          ? undefined
          : startClaimContact({
              client: roleDaemon(),
              identity: {
                claimToken: capabilityClaim.claimToken,
                sessionId: capabilityClaim.sessionID,
                secret: capabilityClaim.secret,
              },
              signal: claimSession.signal,
            });
'''
        change(PLUGIN, old, "")
        change(PLUGIN,
               'import { type ClaimContactSchedule, startClaimContact } from "@legion/pi-shared/claim-contact";\n',
               "")
        change(PLUGIN, '''    contactSchedule?.stop();
    contactSchedule = undefined;
''', "")
        old = '''  let contactSchedule: ClaimContactSchedule | undefined;
'''
        change(PLUGIN, old, '''
  pi.on("agent_end", async (_event, context) => {
    if (!readySetup || subagentEvent(context) || claimSession.signal.aborted) return;
    const claim = claimSession.capability(context.sessionManager.getSessionId());
    if (claim === undefined) return;
    try {
      await roleDaemon().owed(
        { claimToken: claim.claimToken, sessionId: claim.sessionID, secret: claim.secret, lease: true },
        { signal: AbortSignal.any([claimSession.signal, AbortSignal.timeout(5_000)]) }
      );
    } catch {
      return;
    }
  });
''')
    else:
        raise ValueError(f"unknown mutation: {name}")
    return changes


def apply_mutation(root, name, manifest, witness_root=None):
    scratch_destination(root)
    changes = mutation_changes(root, name)
    files = []
    patches = []
    for file, text in sorted(changes.items()):
        path = root / file
        before = path.read_bytes()
        after = text.encode("utf-8")
        if before == after:
            raise ValueError(f"{name}: {file}: mutation changed no bytes")
        patch = "".join(difflib.unified_diff(
            before.decode("utf-8").splitlines(keepends=True), text.splitlines(keepends=True),
            fromfile="a/" + file, tofile="b/" + file,
        ))
        files.append({"path": file, "before_sha256": sha(before), "after_sha256": sha(after)})
        patches.append(patch)
    stage = json.loads((root.parent / (root.name + "-source.json")).read_text(encoding="utf-8"))
    witness = None
    if name == "turn-end-only":
        if witness_root is None or witness_root == root:
            raise ValueError("turn-end-only requires a separate unmutated witness root")
        scratch_destination(witness_root)
        witness_source = json.loads((witness_root.parent / (witness_root.name + "-source.json")).read_text(encoding="utf-8"))
        if stage != witness_source or git(root, "rev-parse", "HEAD") != git(witness_root, "rev-parse", "HEAD"):
            raise ValueError("mutant and witness must have identical unmutated source inventories and heads")
        witness = {"root": str(witness_root), "head": witness_source["head"],
                   "working_tree_sha256": witness_source["working_tree_sha256"]}
    for file, text in changes.items():
        (root / file).write_text(text, encoding="utf-8")
    record(manifest, {"base_head": git(root, "rev-parse", "HEAD").decode().strip(),
                      "mutation": name, "files": files, "unified_diff": "".join(patches),
                      "source": stage, "witness": witness})


def module_links(source, destination, source_root, destination_root):
    destination.mkdir(parents=True, exist_ok=True)
    for entry in sorted(source.iterdir()):
        target = destination / entry.name
        if entry.name.startswith("@") and entry.is_dir() and not entry.is_symlink():
            module_links(entry, target, source_root, destination_root)
            continue
        resolved = entry.resolve()
        try:
            relative = resolved.relative_to(source_root)
        except ValueError:
            relative = None
        if relative is not None and relative.parts[0] == "packages" and "node_modules" not in relative.parts:
            resolved = destination_root / relative
        target.symlink_to(resolved, target_is_directory=entry.is_dir())


def scratch_destination(destination):
    temporary = os.environ.get("TMPDIR") or os.environ.get("RUNNER_TEMP")
    if not temporary:
        raise ValueError("set TMPDIR or RUNNER_TEMP before staging a checkout")
    scratch = Path(temporary).resolve()
    if os.environ.get("GITHUB_ACTIONS") != "true" and (
        scratch == Path("/tmp") or Path("/tmp") in scratch.parents
        or scratch == Path.home() or Path.home() in scratch.parents
    ):
        raise ValueError("scratch must be outside /tmp and HOME")
    if scratch not in destination.parents:
        raise ValueError(f"staging destination must be below {scratch}")


def stage_checkout(source, destination, excluded=None):
    scratch_destination(destination)
    if source == destination or source in destination.parents:
        raise ValueError("staging destination must be outside the source checkout")
    if destination.exists():
        raise ValueError(f"staging destination already exists: {destination}")
    head = git(source, "rev-parse", "HEAD").decode().strip()
    git(source, "clone", "--quiet", "--shared", "--no-checkout", str(source), str(destination))
    git(destination, "checkout", "--quiet", "--detach", head)
    paths = sorted(set(git(source, "ls-files", "--cached", "--others", "--exclude-standard", "-z").split(b"\0")) - {b""})
    inventory = []
    for encoded in paths:
        relative = Path(os.fsdecode(encoded))
        origin, target = source / relative, destination / relative
        if excluded is not None and (origin == excluded or excluded in origin.parents):
            continue
        if not origin.exists() and not origin.is_symlink():
            if target.exists() or target.is_symlink():
                target.unlink()
            inventory.append({"path": str(relative), "deleted": True})
            continue
        target.parent.mkdir(parents=True, exist_ok=True)
        if target.is_symlink():
            target.unlink()
        if origin.is_symlink():
            target.unlink(missing_ok=True)
            link = os.readlink(origin)
            target.symlink_to(link)
            inventory.append({"path": str(relative), "symlink": link})
        else:
            shutil.copy2(origin, target)
            inventory.append({"path": str(relative), "sha256": sha(target.read_bytes()),
                              "mode": target.stat().st_mode & 0o777})
    for modules in [source / "node_modules", *sorted((source / "packages").glob("*/node_modules"))]:
        if modules.is_dir():
            module_links(modules, destination / modules.relative_to(source), source, destination)
    record(destination.parent / (destination.name + "-source.json"), {
        "head": head, "files": inventory,
        "working_tree_sha256": sha(json.dumps(inventory, sort_keys=True).encode("utf-8")),
    })


# The frozen base's names for what each overlaid test file reaches outside the overlay, each edit
# one exact source anchor. The base has no RoleApps parameter and no Claude idle bound in its
# runtime hook, keeps the loopback helpers in testnats rather than testport, has no Env option on
# its listener and no seedIssueAt, and its other live tests call the one-argument workDir of its
# own workspace layout, which the overlaid runtime and the W1 driver keep with them.
BASE_ADAPTATIONS = (
    ("packages/daemon/internal/daemon/rig_live_test.go", (
        ('\tlocal.claudeMCPIdleBoundFor = func(role claim.Role) time.Duration { return r.cfg.StallLadderFor(role) }\n', ""),
        ("address string, apps appauth.Source, roleApps appauth.RoleApps,\n", "address string, apps appauth.Source,\n"),
        ("build(ctx, listener, address, apps, roleApps, repository, st, cached)",
         "build(ctx, listener, address, apps, repository, st, cached)"),
        ('\t"github.com/sjawhar/legion/daemon/internal/testport"\n',
         '\t"github.com/sjawhar/legion/daemon/internal/testnats"\n'),
        ("held, err := testport.ListenLoopback()", "held, err := testnats.ListenLoopback()"),
        ("\t\t\tEnv: opts.listenerEnv,\n", ""),
        ("\t\t\tif _, err := seedIssueAt(ctx, tx, r.records, record.Issue{\n",
         "\t\t\tif err := r.records.PutIssue(ctx, tx, record.Issue{\n"),
        ("\t\t\t}, s.phase); err != nil {\n", "\t\t\t}); err != nil {\n"),
    )),
    ("packages/daemon/internal/daemon/rig_runtime_live_test.go", (
        ('\t"github.com/sjawhar/legion/daemon/internal/testport"\n',
         '\t"github.com/sjawhar/legion/daemon/internal/testnats"\n'),
        ("listener, err := testport.ListenLoopback()", "listener, err := testnats.ListenLoopback()"),
    )),
    ("packages/daemon/internal/daemon/w1_contact_proxy_live_test.go", (
        ('\t"github.com/sjawhar/legion/daemon/internal/testport"\n',
         '\t"github.com/sjawhar/legion/daemon/internal/testnats"\n'),
        ("listener, err := testport.ListenLoopback()", "listener, err := testnats.ListenLoopback()"),
    )),
    ("packages/daemon/internal/daemon/rig_nats_live_test.go", (
        ('\t"github.com/sjawhar/legion/daemon/internal/testnkeys"\n\t"github.com/sjawhar/legion/daemon/internal/testport"\n',
         '\t"github.com/sjawhar/legion/daemon/internal/testnats"\n\t"github.com/sjawhar/legion/daemon/internal/testnkeys"\n'),
        ("host: testport.LoopbackIP().String()", "host: testnats.LoopbackIP().String()"),
    )),
    ("packages/daemon/internal/daemon/localruntime_live_test.go", (
        ("address string, _ appauth.Source, _ appauth.RoleApps,\n", "address string, _ appauth.Source,\n"),
        ('\t"github.com/sjawhar/legion/daemon/internal/claudelaunch"\n', ""),
        ('\tclaudeMCPIdleBoundFor func(claim.Role) time.Duration\n', ""),
        ('''\tif r.claudeMCPIdleBoundFor != nil {
\t\tspec.ClaudeMCPIdleBound = r.claudeMCPIdleBoundFor(spec.Role)
\t}
''', ""),
        ('''\tif runtime.Of(spec.Backend) == runtime.BackendClaude {
\t\tidle := claudelaunch.IdleTimeout(spec.ClaudeMCPIdleBound)
\t\tenvironment := cmd.Env[:0]
\t\tfor _, pair := range cmd.Env {
\t\t\tname, value, _ := strings.Cut(pair, "=")
\t\t\tif name == claudelaunch.IdleTimeoutVariable {
\t\t\t\tidle = claudelaunch.IdleTimeout(spec.ClaudeMCPIdleBound, idle, value)
\t\t\t} else {
\t\t\t\tenvironment = append(environment, pair)
\t\t\t}
\t\t}
\t\tcmd.Env = append(environment, claudelaunch.IdleTimeoutVariable+"="+idle)
\t}
''', ""),
        ('''read back. Every other pane runs in the
\t// issue's workspace that the tmux runtime gives it (tmux.WorkspaceDir).
\twindow, workDir := "controller", filepath.Join(r.stateDir, "controller")
\tif spec.Role != claim.RoleController {
\t\tdir, err := tmux.WorkspaceDir(r.stateDir, spec.Repository, spec.Issue)
\t\tif err != nil {
\t\t\treturn runtime.Locator{}, fmt.Errorf("spawn %s: its working directory: %w", spec.Claim, err)
\t\t}
\t\twindow, workDir = strings.ToLower(spec.Issue), dir
\t}
''', '''read back.
\twindow, workDir := strings.ToLower(spec.Issue), r.workDir(spec.Issue)
\tif spec.Role == claim.RoleController {
\t\twindow, workDir = "controller", filepath.Join(r.stateDir, "controller")
\t}
'''),
        ('''// workDir is the working directory launch gives every pane of issue in repository (owner/name),
// the issue's workspace that the tmux runtime starts each of its panes in (tmux.WorkspaceDir): the
// roles of one issue share it, as they share the issue's jj workspace in a pod. A proof makes it
// ready before the first launch.
func (r *localRuntime) workDir(repository, issue string) string {
\tr.t.Helper()
\trepo, err := ghrepo.Parse("the proof's repository", repository)
\tif err != nil {
\t\tr.t.Fatal(err)
\t}
\tdir, err := tmux.WorkspaceDir(r.stateDir, repo, issue)
\tif err != nil {
\t\tr.t.Fatalf("the workspace of %s in %s: %v", issue, repository, err)
\t}
\treturn dir
}
''', '''// workDir is the working directory of every pane of issue, which launch makes: the roles of one
// issue share it, as they share the issue's jj workspace in a pod.
func (r *localRuntime) workDir(issue string) string {
\treturn filepath.Join(r.stateDir, "workspaces", issue)
}
'''),
    )),
    ("packages/daemon/internal/daemon/w1_daemon_wait_live_test.go", (
        ("r.rt.workDir(liveRepo, controlKey)", "r.rt.workDir(controlKey)"),
        ("r.rt.workDir(liveRepo, issue)", "r.rt.workDir(issue)"),
    )),
)


def overlay_changes(source):
    changes = {file: (source / file).read_text(encoding="utf-8") for file in OVERLAY}
    for file, edits in BASE_ADAPTATIONS:
        text = changes[file]
        for old, new in edits:
            text = replace(text, old, new, file)
        changes[file] = text
    return changes


def apply_overlay(source, destination, manifest):
    scratch_destination(destination)
    if git(destination, "rev-parse", "HEAD").decode().strip() != BASE:
        raise ValueError(f"overlay destination must be frozen base {BASE}")
    changes = overlay_changes(source)
    base_paths = set(git(destination, "ls-tree", "-r", "--name-only", "-z", BASE,
                         "--", *FROZEN_PRODUCTION).decode().split("\0"))
    production = []
    for file in FROZEN_PRODUCTION:
        original = git(destination, "show", f"{BASE}:{file}") if file in base_paths else None
        target = destination / file
        final = target.read_bytes() if target.exists() else None
        if original != final:
            raise ValueError(f"frozen production input differs from {BASE}: {file}")
        production.append({"path": file,
                           "base_sha256": sha(original) if original is not None else None,
                           "final_sha256": sha(final) if final is not None else None})
    files = []
    patches = []
    for file, text in changes.items():
        target = destination / file
        before = target.read_bytes() if target.exists() else b""
        original = (source / file).read_bytes()
        after = text.encode("utf-8")
        files.append({"path": file, "source_sha256": sha(original),
                      "base_sha256": sha(before) if target.exists() else None,
                      "overlay_sha256": sha(after)})
        patches.append("".join(difflib.unified_diff(
            before.decode("utf-8").splitlines(keepends=True), text.splitlines(keepends=True),
            fromfile=("a/" + file) if target.exists() else "/dev/null", tofile="b/" + file,
        )))
    for file, text in changes.items():
        target = destination / file
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_text(text, encoding="utf-8")
    record(manifest, {"base_head": BASE, "source_head": git(source, "rev-parse", "HEAD").decode().strip(),
                      "files": files, "unified_diff": "".join(patches),
                      "production_identity": production})


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    stage = commands.add_parser("stage")
    stage.add_argument("source", type=Path)
    stage.add_argument("destination", type=Path)
    stage.add_argument("--exclude", type=Path)
    mutate = commands.add_parser("mutate")
    mutate.add_argument("root", type=Path)
    mutate.add_argument("name", choices=MUTATIONS)
    mutate.add_argument("manifest", type=Path)
    mutate.add_argument("--witness-root", type=Path)
    overlay = commands.add_parser("overlay")
    overlay.add_argument("source", type=Path)
    overlay.add_argument("destination", type=Path)
    overlay.add_argument("manifest", type=Path)
    args = parser.parse_args()
    try:
        if args.command == "stage":
            stage_checkout(args.source.resolve(), args.destination.resolve(),
                           args.exclude.resolve() if args.exclude else None)
        elif args.command == "mutate":
            apply_mutation(args.root.resolve(), args.name, args.manifest.resolve(),
                           args.witness_root.resolve() if args.witness_root else None)
        else:
            apply_overlay(args.source.resolve(), args.destination.resolve(), args.manifest.resolve())
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"daemon-wait-mutate: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
