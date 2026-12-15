"""The Docker reaper of test-postgres.sh, which starts it in a session of its own.

Usage: TEST_POSTGRES_SCRATCH=<directory> TEST_POSTGRES_HANDSHAKE=<line> python3
           test-postgres-reaper.py <name> <owner label> <removal seconds>
           <docker run argument>...

Its input's first line must be the handshake, which only the launcher's end of that input carries:
it makes nothing until it has read that line, so an input that is not the launcher's lifeline ends
the run before any directory or container exists. It then makes the launcher's scratch directory,
starts the container as <name> with <owner label>, and reports on its output, one line each:
`made`, then the start's status. A line on its input, or the input's end, asks it to remove the
containers that carry the label; it then reports `reaped <status>`. The launcher holds the input's
other end until it ends, so the input's end says that the launcher has ended, whatever process is
this one's parent: a child of the reaper waits for it and then removes the directory. The
directory comes from the environment, which only its owner can read, so another user cannot learn
the name and take it first in a shared temporary directory.
"""
import os
import shutil
import subprocess
import sys
import time

name, owner, removal_seconds, *args = sys.argv[1:]
removal_seconds = float(removal_seconds)
# Neither reaches the Docker client.
scratch = os.environ.pop("TEST_POSTGRES_SCRATCH")
handshake = os.environ.pop("TEST_POSTGRES_HANDSHAKE")
# Opened first, so that no later step needs a new descriptor to stop writing its report.
devnull = os.open(os.devnull, os.O_WRONLY)


def tell(line):
    try:
        print(line, flush=True)
    except BrokenPipeError:
        os.dup2(devnull, sys.stdout.fileno())


# An error output nobody reads drops these messages; the reaper still reaches its report.
def note(line):
    try:
        print(line, file=sys.stderr, flush=True)
    except OSError:
        os.dup2(devnull, sys.stderr.fileno())


def reaped(code):
    tell(f"reaped {code}")
    sys.exit(code)


def remove_scratch():
    """Waits for the end of the input, then removes the scratch directory. A Docker call of the
    launcher's cleanup can hold a file in it for up to 12 s after the launcher ends, and NFS keeps
    an open file as a hidden entry, so the removal is repeated until the path is gone. It removes
    the path only while the path still names the directory this process made: the launcher removes
    that directory as it ends, and whatever another user puts at the name after that is not this
    run's to remove."""
    while os.read(0, 65536):
        pass
    # The removal opens the directory: the descriptor no longer needed leaves it one.
    os.close(0)
    deadline = time.monotonic() + removal_seconds
    while True:
        try:
            if not os.path.samestat(os.stat(scratch), made):
                return
        except OSError:
            return
        shutil.rmtree(scratch, ignore_errors=True)
        if not os.path.lexists(scratch) or time.monotonic() >= deadline:
            return
        time.sleep(0.1)


if sys.stdin.buffer.readline().rstrip(b"\n") != handshake.encode():
    note("test-postgres: the Docker reaper made nothing: its first input line is not the "
         "launcher's handshake, so its input is not the launcher's lifeline and its end would not "
         "say that the launcher has ended (a python3 on PATH that gives it another input, such as "
         "one that runs it as a background job, does this)")
    sys.exit(1)
try:
    os.mkdir(scratch, 0o700)
    made = os.stat(scratch)
except OSError as error:
    note(f"test-postgres: cannot make the scratch directory {scratch}: {error.strerror}")
    sys.exit(1)
start_pipe = None
try:
    tell("made")
    start_pipe = os.dup(sys.stdout.fileno())
    status = subprocess.run(["docker", "run", "-d", "--name", name, "--label", owner, *args],
                            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                            pass_fds=(start_pipe,)).returncode
    os.close(start_pipe)
    start_pipe = None
    tell(status if status >= 0 else 128 - status)
    sys.stdin.buffer.readline()

    listing = subprocess.run(["docker", "ps", "-aq", "--filter", "label=" + owner],
                             stdin=subprocess.DEVNULL, capture_output=True, text=True)
    if listing.returncode:
        note(f"test-postgres: cannot list {owner}: {listing.stderr.strip()}")
        reaped(1)
    ids = listing.stdout.split()
    if ids:
        removal = subprocess.run(["docker", "rm", "-f", "-v", *ids],
                                 stdin=subprocess.DEVNULL, capture_output=True, text=True)
        if removal.returncode:
            note(f"test-postgres: could not remove {name} ({removal.stderr.strip()}); "
                 f"inspect with: docker ps -a --filter label={owner}")
            reaped(1)
        note(f"test-postgres: removed {name} and its anonymous volumes")
    reaped(0)
except Exception as error:
    note(f"test-postgres: the Docker reaper failed: {error}")
    sys.exit(1)
finally:
    # The report ends here, also after an error once the directory is made. A child keeps the
    # directory until the launcher has ended, holding the input of this process's pipes and
    # nothing else, and this process ends: every writer of the report, a forking python3 wrapper
    # among them, then closes, and the launcher's error output ends with the launcher. Where no
    # child can be made, this process waits itself; behind a forking wrapper, the report then
    # stays open, and the launcher's cleanup waits for its end until a second interrupt.
    if start_pipe is not None:
        os.close(start_pipe)
    try:
        child = os.fork()
    except OSError:
        child = 0
    if child == 0:
        try:
            os.dup2(devnull, sys.stdout.fileno())
            os.dup2(devnull, sys.stderr.fileno())
            # A wrapper can leave this child another writer of the report, which would hold the
            # launcher's drain until the launcher's own end.
            os.closerange(3, os.sysconf("SC_OPEN_MAX"))
            remove_scratch()
        finally:
            os._exit(0)
