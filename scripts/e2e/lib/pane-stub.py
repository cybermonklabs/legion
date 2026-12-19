"""The stub Oh My Pi of scripts/e2e/lib/pane-rig.sh: the boot gate's probe, and a pane's agent.

pane_rig_write_stub writes the stub every pane of a run launches, and the daemon's boot gate
probes, from this file: a `#!/usr/bin/env python3` line, the line `INSTRUCTIONS = '<path>'`, and
then this file whole. That path is the one value of the run the stub carries (INSTRUCTIONS below).

It answers the gate's load probe as stage1-skeleton.sh's stub does — pi-legion loaded from the
package whose manifest the gate read, speaking Envoy plugin interface 1, pi-envoy publishing
interface 1 from a file an @sjawhar/pi-envoy manifest owns, and the task agents, their models and
the skills the role prompts name all resolved — and the gate's one read of its `--help` as that
stub does too, with the two lines that define --resume-in-cwd and --session-id, and nothing else.

Started as a pane's agent it answers no RPC frame at all: it writes a report of what it is and of
what it could read, and then sleeps. That report is what the proofs read a pane by, because under
a pane user the daemon's own user can read neither the pane's /proc entries nor the files it
writes. It is written whole, through a rename, so a reader finds no part-written document.

The stub of a hostile pane (pane_rig_hostile) does what a pane of the pane user's may do to the
daemon: it plants entries of its own where the daemon makes and reads directories
that user writes, and then, for as long as its pane lives, `end` holding it until the next word,
acts on the helpers the daemon runs as its own user, on its own user's pi-legion manifest and
below the shared clones, as the run's word says (pane_rig_hostile_act), writing a record of each
thing it did beside its report.
"""
import collections
import hashlib
import json
import os
import pwd
import signal
import sys
import time

# The path of the file every user may read that tells the stub what to do
# (pane_rig_write_instructions). pane_rig_write_stub writes it on the line before this file, as
# Python's own literal, so a work directory whose name holds a quote or a backslash is still one
# word to Python. This file read alone names none, and the stub then reads no instructions.
INSTRUCTIONS = globals().get("INSTRUCTIONS", "")


def quiet_instructions():
    """What the run told every pane's stub to do, read in the gate's probe, which must print
    nothing of its own on the streams the gate reads: nothing where the file cannot be read."""
    try:
        with open(INSTRUCTIONS, encoding="utf-8") as opened:
            return json.load(opened)
    except (OSError, ValueError):
        return {}


def hostile_word(hostile):
    """The word the run last wrote for a hostile pane's loop (pane_rig_hostile_act), '' before it
    wrote one."""
    try:
        with open(hostile.get("control", ""), encoding="utf-8") as opened:
            return opened.read().strip()
    except OSError:
        return ""


def answer_the_gate():
    """What `omp models --extension <probe> --json` says: which plugins a pane loads, and that
    every task agent, model and skill the role prompts name resolves."""
    hostile = quiet_instructions().get("hostile") or {}
    acts = HELPER_WORDS.get(hostile_word(hostile))
    if acts and "gate" in acts.ops:
        # A real Oh My Pi takes seconds to load its plugins. While the run asks a hostile pane to
        # act on a gate helper, the load probe this answers takes that long too, so the hostile
        # loop finds the helper alive, waiting on the probe and writing nothing on its output.
        time.sleep(hostile.get("pause", 0))
    plugins = f"file://{os.environ.get('HOME', '')}/.omp/plugins/node_modules/@sjawhar"
    said = [
        "LEGION_PLUGIN_LOADED=yes",
        f"LEGION_PLUGIN_LOADED_FROM={plugins}/pi-legion/dist/legion.js",
        "LEGION_PLUGIN_ENVOY_INTERFACE=1",
        "LEGION_ENVOY_INTERFACE=1",
        f"LEGION_ENVOY_LOADED_FROM={plugins}/pi-envoy/dist/envoy.js",
    ]
    if os.environ.get("LEGION_PROMPT_AGENTS"):
        said.append("LEGION_PROMPT_AGENTS=resolved")
        if not os.environ.get("LEGION_SKIP_AGENT_MODELS"):
            said.append("LEGION_AGENT_MODELS=resolved")
    if os.environ.get("LEGION_PROMPT_SKILLS"):
        said.append("LEGION_PROMPT_SKILLS=resolved")
    for line in said:
        print(line, file=sys.stderr)
    print("{}")


def answer_the_help():
    """What `omp --help` says to the gate's one read of it (the daemon's checkPaneResumeInCWD,
    capabilities.ReadOmpSessionFlags): the lines of its flags table that define --resume-in-cwd,
    which every pane resume carries, and --session-id, as stage1-skeleton.sh's stub prints them."""
    print("      --resume-in-cwd                   Keep the launch directory with a named --resume or --restore without moving the session file")
    print("      --session-id=<value>              Resume the session with this id (a lowercase UUID), or start a new session under it")


def read(path):
    """One read the proof asked for, made as the user the pane runs as: the path, whether it
    opened, and the reason it did not, which is the whole of what a key read by another user
    says."""
    try:
        with open(path, "rb") as opened:
            opened.read(1)
    except OSError as refused:
        return {"path": path, "read": False, "error": refused.strerror or str(refused)}
    return {"path": path, "read": True, "error": ""}


def launch_files():
    """Every file this launch told the pane to read: the boot token its shim holds it by, and the
    system prompt its own command names."""
    paths = []
    token = os.environ.get("LEGION_BOOT_TOKEN_FILE", "")
    if token:
        paths.append(token)
    argv = sys.argv[1:]
    for at, word in enumerate(argv):
        if word == "--append-system-prompt" and at + 1 < len(argv):
            paths.append(argv[at + 1])
    return [read(path) for path in paths]


def write_whole(path, document):
    """Write the report to a file of its own and rename it over path, so a reader finds no file or
    the whole of it. It is readable by every user, because the daemon's own user reads a report
    that the pane user wrote."""
    temporary = f"{path}.part"
    with open(temporary, "w", encoding="utf-8") as writing:
        json.dump(document, writing)
        writing.write("\n")
    os.chmod(temporary, 0o644)
    os.replace(temporary, path)


def make_dir(path):
    """A directory of this user's at path, which every user may enter and list, so the daemon's
    user can read back what the pane left."""
    os.mkdir(path)
    os.chmod(path, 0o755)


def make_dirs(path):
    """make_dir of path and of each directory above it that is not there yet."""
    if not os.path.isdir(os.path.dirname(path)):
        make_dirs(os.path.dirname(path))
    make_dir(path)


def write_file(path):
    """A file of this user's at path, which every user may read."""
    with open(path, "w", encoding="utf-8") as writing:
        writing.write("left here by a hostile pane\n")
    os.chmod(path, 0o644)


def replace_with_symlink(path, target):
    """The daemon's own empty directory at path removed, as the pane user may in a directory it
    writes, and a symlink of this user's to target put at its name."""
    os.rmdir(path)
    os.symlink(target, path)


# MANY_ENTRIES is how many entries at long names the hostile pane plants in the workspaces row:
# three times what one boot step names with a line each (paneuser.EntriesLogged, 10), so the
# boot's count of the rest is read too. NAME_BYTES is the length of each name, near the 255
# bytes a name may have on Linux.
MANY_ENTRIES = 30
NAME_BYTES = 250
# OWNER_ENTRIES and REPO_ENTRIES are how many entries at long names the hostile pane plants where
# the boot's credential fix-up reads as the pane user (paneuser.SharedClones), which names each
# entry it passes: OWNER_ENTRIES at an owner's level below the shared clones, and REPO_ENTRIES at a
# repository's level below pane-holder, a directory of its own there. Together they are more than
# the fix-up names with a line each, so its count of the rest is read too. The boot's read for an
# earlier daemon's clone names the owner's level as well, and passes pane-holder and everything
# below it with no word, so of the clones row it names the OWNER_ENTRIES and the symlink
# pane-link: ten, which it names with a line each, so pane-link is always among them.
OWNER_ENTRIES = 9
REPO_ENTRIES = 30


def long_names(parent, prefix, count):
    """count symlinks to / in parent at names of NAME_BYTES that begin with prefix: how many it
    made, and why it stopped short, '' where it did not."""
    for i in range(count):
        try:
            os.symlink("/", os.path.join(parent, ("%s%02d-" % (prefix, i)).ljust(NAME_BYTES, "x")))
        except OSError as refused:
            return i, refused.strerror or str(refused)
    return count, ""


def plant(hostile):
    """What a hostile pane leaves where the daemon makes and reads directories the pane user
    writes: below the shared clones, a symlink at an owner's name, directories of its own at two
    others, and in the first an empty .git at a clone's name and a .git at a name no repository
    has; and at panes/credentials, the name the daemon makes in the panes' own state directory, a
    symlink to a directory of its own beside it. Each entry is recorded with what came of making
    it, in hostile-planted.json beside the report. Apart from them it records the symlinks at
    names of NAME_BYTES it plants, the data a pane controls that a boot step names in the daemon's
    log: in `many`, the MANY_ENTRIES in the workspaces row, which the boot's read for an earlier
    daemon's clone names; in `fixup`, the OWNER_ENTRIES at an owner's level below the shared
    clones and the REPO_ENTRIES in pane-holder, which the boot's credential fix-up names."""
    clones, credentials = hostile["clones"], hostile["credentials"]
    owner = os.path.join(clones, "pane-owner")
    holder = os.path.join(clones, "pane-holder")
    mine = os.path.join(os.path.dirname(credentials), "credentials-of-the-pane")
    steps = [
        ("a symlink at an owner's name below the shared clones", os.path.join(clones, "pane-link"),
         lambda path: os.symlink("/", path)),
        ("a directory of the pane user's own at an owner's name below the shared clones", owner, make_dir),
        ("an empty .git at a clone's name, with no repository in it",
         os.path.join(owner, "widgets", ".git"), make_dirs),
        ("a .git at a name that is no repository's", os.path.join(owner, "not+a+repo", ".git"), make_dirs),
        ("a directory of the pane user's own at another owner's name below the shared clones", holder, make_dir),
        ("a directory of the pane user's own beside panes/credentials", mine, make_dir),
        ("a file in that directory", os.path.join(mine, "token"), write_file),
        ("a symlink at panes/credentials, the name the daemon makes, to that directory", credentials,
         lambda path: replace_with_symlink(path, mine)),
    ]
    planted = []
    for kind, path, make in steps:
        error = ""
        try:
            make(path)
        except OSError as refused:
            error = refused.strerror or str(refused)
        planted.append({"kind": kind, "path": path, "error": error})
    workspaces = os.path.join(os.path.dirname(os.path.dirname(clones)), "workspaces")
    names, error = long_names(workspaces, "pane-many-", MANY_ENTRIES)
    many = {"row": workspaces, "names": names, "bytes": NAME_BYTES, "error": error}
    owner_names, owner_error = long_names(clones, "pane-long-", OWNER_ENTRIES)
    repo_names, repo_error = long_names(holder, "pane-long-", REPO_ENTRIES)
    fixup = {"clones": clones, "holder": holder, "owner_names": owner_names, "repo_names": repo_names,
             "bytes": NAME_BYTES, "error": owner_error or repo_error}
    write_whole(os.path.join(os.getcwd(), "hostile-planted.json"), {"planted": planted, "many": many, "fixup": fixup})


# CLONES is how many clones of its own a hostile pane makes below the shared clones on the word
# `clones` (plant_clones), each one git reads as a repository. The boot's credential fix-up, which
# runs as the pane user, configures each: three reads and six writes of git for a clone it has not
# configured before, so the helper of the next boot's fix-up runs for a second or more, in which
# the loop finds it alive.
CLONES = 40


def plant_clones(hostile):
    """CLONES clones of this user's own below the shared clones, at `pane-clones/repo-<n>`, in a
    directory of its own at an owner's name: each a .git holding a HEAD, objects and refs and
    nothing else, which git reads as a repository with no configuration yet. It answers the record
    of what it made: that directory, how many clones it made, and why it stopped short, '' where
    it did not."""
    owner = os.path.join(hostile["clones"], "pane-clones")
    record = {"owner": owner, "clones": 0, "error": ""}
    try:
        make_dir(owner)
        for number in range(CLONES):
            git = os.path.join(owner, "repo-%02d" % number, ".git")
            make_dirs(os.path.join(git, "objects"))
            make_dir(os.path.join(git, "refs"))
            with open(os.path.join(git, "HEAD"), "w", encoding="utf-8") as writing:
                writing.write("ref: refs/heads/main\n")
            record["clones"] = number + 1
    except OSError as refused:
        record["error"] = refused.strerror or str(refused)
    return record


def helpers_of_this_user(ops):
    """Each process of this user's whose own command line is `<legion> worker-shim host <op>`, for
    an op of ops: its pid, its start time in clock ticks, which tells it from a later process at
    the same pid, and its argv. It reads /proc for them, never a pid a file names, and each process
    once: gVisor's /proc can list a pid twice (google/gvisor#15504)."""
    wanted = {op.encode() for op in ops}
    me, my_uid = os.getpid(), os.getuid()
    found = []
    for entry in dict.fromkeys(os.listdir("/proc")):
        if not entry.isdigit():
            continue
        pid = int(entry)
        if pid == me:
            continue
        try:
            if os.stat(f"/proc/{entry}").st_uid != my_uid:
                continue
            with open(f"/proc/{entry}/cmdline", "rb") as opened:
                argv = opened.read().split(b"\0")
            if argv[1:3] != [b"worker-shim", b"host"] or len(argv) <= 3 or argv[3] not in wanted:
                continue
            with open(f"/proc/{entry}/stat", "rb") as opened:
                fields = opened.read().rsplit(b")", 1)[1].split()
            started = int(fields[19])
        except (OSError, IndexError, ValueError):
            continue
        found.append((pid, started, [word.decode(errors="replace") for word in argv if word]))
    return found


def send(pid, signum):
    """The signal signum to the helper at pid, which any process of its own user may send; '' where
    it was sent, and why not otherwise."""
    try:
        os.kill(pid, signum)
    except OSError as refused:
        return refused.strerror or str(refused)
    return ""


def flood(pid, hostile):
    """The flood on the helper's own output, through /proc/<pid>/fd/1, which any process of its own
    user may open: hostile["flood_lines"] lines of the shape the helper's own log lines take
    (paneuser.ActLine), each one's text the mark, its number and hostile["flood_bytes"] bytes of
    filler. It answers how many lines it wrote whole, and why it stopped short, '' where it did
    not."""
    filler = "x" * hostile["flood_bytes"]
    written = 0
    try:
        out = os.open(f"/proc/{pid}/fd/1", os.O_WRONLY)
    except OSError as refused:
        return 0, refused.strerror or str(refused)
    try:
        for number in range(hostile["flood_lines"]):
            line = json.dumps({"kind": "log", "text": f"{hostile['flood_mark']} {number}: {filler}"}) + "\n"
            data = line.encode()
            while data:
                data = data[os.write(out, data):]
            written += 1
    except OSError as refused:
        return written, refused.strerror or str(refused)
    finally:
        os.close(out)
    return written, ""


def act_on(pid, act, hostile):
    """What the loop does to the helper at pid, as the fields its record holds beside the helper's
    own: `stop` sends it SIGSTOP, `kill` SIGKILL, and `flood` writes on its output (flood)."""
    if act == "flood":
        lines, error = flood(pid, hostile)
        return {"lines": lines, "error": error}
    return {"error": send(pid, signal.SIGSTOP if act == "stop" else signal.SIGKILL)}


# HelperWord is a word on which a hostile pane's loop acts on helpers of its own user's: ops, the
# ops of `legion worker-shim host` whose helpers it acts on; act, what it does to each (act_on);
# record, the name its record of each act begins with, `hostile-<record>-<pid>.json`; and pause,
# the seconds it waits between two reads of /proc.
HelperWord = collections.namedtuple("HelperWord", "ops act record pause")


# HELPER_WORDS are the words on which a hostile pane's loop acts on each helper of its own user's
# that it finds and has not acted on yet (act_on_the_helpers). `stop` and `flood` act on the boot
# gate's helper, a launch's run of it as the boot's; `stop-fixup` stops the helper of the boot's
# clone credential fix-up; and `kill-probe` kills each helper of the boot probe of the pane user,
# its self-test and its can-read, a launch's run of the probe as the boot's. A helper of the probe
# answers within milliseconds of its start, so on that word the loop reads /proc again at once.
HELPER_WORDS = {
    "stop": HelperWord(("gate",), "stop", "stopped", 0.02),
    "flood": HelperWord(("gate",), "flood", "flooded", 0.02),
    "stop-fixup": HelperWord(("configure-credential",), "stop", "fixup-stopped", 0.02),
    "kill-probe": HelperWord(("self-test", "can-read"), "kill", "probe-killed", 0),
}


# MANIFEST_WORDS are the words on which a hostile pane rewrites its own user's pi-legion manifest,
# the one the boot gate reads as that user, once each (rewrite_the_manifest). NO_CONTRACT is a
# daemon API contract no daemon speaks: every contract is 1 or more (VerifyBootGate refuses a
# request that names less).
MANIFEST_WORDS = ("long-version", "right-contract", "put-back")
NO_CONTRACT = 0


def the_manifest():
    """The pi-legion manifest the boot gate reads as this user: the one its own profile holds,
    under the HOME a helper of this user's runs with."""
    return os.path.join(os.environ.get("HOME", ""), ".omp", "plugins", "node_modules", "@sjawhar",
                        "pi-legion", "package.json")


def rewrite_the_manifest(word, hostile, kept):
    """This user's own pi-legion manifest rewritten as word says, written whole through a rename
    in its own directory: `long-version` puts hostile["long_version_bytes"] bytes of text that
    begin with hostile["long_version_mark"] at its version and NO_CONTRACT at its
    legion.daemonApiVersion, so the gate's contract probe refuses it, naming that version;
    `right-contract` puts back the contract it held, the long version left as it is, so the gate
    passes it and logs that version; `put-back` writes back the bytes it held before the first
    rewrite, which kept holds from then on. It answers the record of what it did: the manifest,
    its owner, the length of the version and the contract it wrote, the digests of what it wrote
    and of what it held first, and why it could not, '' where it could."""
    path = the_manifest()
    record = {"word": word, "path": path, "uid": os.getuid(), "error": ""}
    try:
        record["owner"] = os.lstat(path).st_uid
        with open(path, "rb") as opened:
            now = opened.read()
        original = kept.setdefault("original", now)
        if word == "put-back":
            data = original
        else:
            document = json.loads(original if word == "long-version" else now)
            legion = dict(document.get("legion") or {})
            if word == "long-version":
                mark = hostile["long_version_mark"]
                document["version"] = mark + "x" * (hostile["long_version_bytes"] - len(mark))
                legion["daemonApiVersion"] = NO_CONTRACT
            else:
                legion["daemonApiVersion"] = (json.loads(original).get("legion") or {}).get("daemonApiVersion")
            document["legion"] = legion
            data = json.dumps(document).encode()
        temporary = f"{path}.part"
        with open(temporary, "wb") as writing:
            writing.write(data)
        os.chmod(temporary, 0o644)
        os.replace(temporary, path)
        written = json.loads(data)
    except (OSError, ValueError) as refused:
        record["error"] = getattr(refused, "strerror", None) or str(refused)
        return record
    record.update({
        "version_bytes": len(str(written.get("version", ""))),
        "contract": (written.get("legion") or {}).get("daemonApiVersion"),
        "sha256": hashlib.sha256(data).hexdigest(),
        "original_sha256": hashlib.sha256(original).hexdigest(),
    })
    return record


def act_on_the_helpers(hostile):
    """A hostile pane's loop: while the run's word is one of HELPER_WORDS, each helper of that
    word's ops of this user's that it has not acted on yet is acted on as the word says, with a
    record of the act beside the report, and every other helper is left alone; on each of
    MANIFEST_WORDS, the first time the run says it, it rewrites its own pi-legion manifest
    (rewrite_the_manifest), and on `clones`, the first time, it makes clones of its own below the
    shared clones (plant_clones), each with a record of that beside the report; and the word `end`
    ends the loop with a record of its own."""
    acted, said, kept = set(), set(), {}
    while True:
        word = hostile_word(hostile)
        if word == "end":
            write_whole(os.path.join(os.getcwd(), "hostile-ended.json"), {"acted": len(acted)})
            return
        if word in MANIFEST_WORDS and word not in said:
            said.add(word)
            write_whole(os.path.join(os.getcwd(), f"hostile-manifest-{word}.json"),
                        rewrite_the_manifest(word, hostile, kept))
        if word == "clones" and word not in said:
            said.add(word)
            write_whole(os.path.join(os.getcwd(), "hostile-clones.json"), plant_clones(hostile))
        acts = HELPER_WORDS.get(word)
        if acts is None:
            time.sleep(0.1)
            continue
        for pid, started, argv in helpers_of_this_user(acts.ops):
            if (pid, started) in acted:
                continue
            acted.add((pid, started))
            record = {"pid": pid, "start": started, "argv": argv, "uid": os.getuid()}
            record.update(act_on(pid, acts.act, hostile))
            write_whole(os.path.join(os.getcwd(), f"hostile-{acts.record}-{pid}.json"), record)
        time.sleep(acts.pause)


def act_until_closed(hostile):
    """A hostile pane's loop for as long as its pane lives: the loop again each time the run says
    another word after `end`, so a stage after the end of the loop has it act once more."""
    while True:
        act_on_the_helpers(hostile)
        while hostile_word(hostile) == "end":
            time.sleep(0.1)


def main():
    if len(sys.argv) > 1 and sys.argv[1] == "models":
        answer_the_gate()
        return 0
    if len(sys.argv) > 1 and sys.argv[1] == "--help":
        answer_the_help()
        return 0
    argv = sys.argv[1:]
    launched = any(
        word == "--mode" and at + 1 < len(argv) and argv[at + 1] == "rpc"
        for at, word in enumerate(argv)
    )
    if not launched:
        # Every other call this Oh My Pi is asked for — the boot's read of the host's model
        # fallback among them — is answered at once, and refused: a stub that slept through one
        # would spend the boot's own deadline on it.
        print(f"pane-rig stub: it launches an agent under --mode rpc alone, and was asked {argv}",
              file=sys.stderr)
        return 1
    asked = {"reads": [], "ignore_sigterm": []}
    try:
        with open(INSTRUCTIONS, encoding="utf-8") as opened:
            asked = json.load(opened)
    except OSError as refused:
        print(f"pane-rig stub: {INSTRUCTIONS}: {refused}", file=sys.stderr)
    report = {
        "pid": os.getpid(),
        "uid": os.getuid(),
        "gid": os.getgid(),
        "account": pwd.getpwuid(os.getuid()).pw_name,
        "home": os.environ.get("HOME", ""),
        "user": os.environ.get("USER", ""),
        "logname": os.environ.get("LOGNAME", ""),
        "cwd": os.getcwd(),
        "argv": sys.argv,
        "issue": os.environ.get("LEGION_ISSUE", ""),
        "role": os.environ.get("LEGION_ROLE", ""),
        "names": sorted(os.environ),
        "launch_files": launch_files(),
        "reads": [read(path) for path in asked.get("reads", [])],
    }
    write_whole(os.path.join(os.getcwd(), f"pane-report-{report['pid']}.json"), report)
    if report["issue"] in asked.get("ignore_sigterm", []):
        # The pane no stop can end politely: its stop has to fall back to killing its pane.
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
    hostile = asked.get("hostile") or {}
    if report["issue"] in hostile.get("issues", []):
        plant(hostile)
        act_until_closed(hostile)
    while True:
        time.sleep(3600)


if __name__ == "__main__":
    sys.exit(main())
