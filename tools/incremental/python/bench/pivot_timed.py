"""Runs `pivot` and notes when each thread changed from one kind of work to another.

It changes no source of Pivot: it wraps functions after their import. The notes go to $LP_OUT as JSON: for each thread the
list of (time, CPU time of the thread, kind) at each change. The time is CLOCK_MONOTONIC, as the engine's (profile.rs), so
the notes of several processes lie on one line.
"""
import time

BEGAN = time.monotonic_ns()
import functools, importlib, json, os, sys, threading

LOG = []
HERE = threading.local()


def push(kind):
    stack = HERE.__dict__.setdefault("stack", ["rest"])
    stack.append(kind)
    LOG.append((threading.get_ident(), time.monotonic_ns(), time.thread_time_ns(), kind))


def pop():
    HERE.stack.pop()
    LOG.append((threading.get_ident(), time.monotonic_ns(), time.thread_time_ns(), HERE.stack[-1]))


class span:
    def __init__(self, kind):
        self.kind = kind

    def __enter__(self):
        push(self.kind)

    def __exit__(self, *_):
        pop()


def wrap(owner, name, kind):
    """`kind`: a text, or what gives it from the arguments."""
    found = owner.__dict__.get(name) if isinstance(owner, type) else getattr(owner, name, None)
    if found is None:
        MISSED.append(f"{getattr(owner, '__name__', owner)}.{name}")
        return
    call = found.__func__ if isinstance(found, staticmethod | classmethod) else found

    @functools.wraps(call)
    def timed(*args, **kwargs):
        push(kind if isinstance(kind, str) else kind(*args, **kwargs))
        try:
            return call(*args, **kwargs)
        finally:
            pop()

    setattr(owner, name, type(found)(timed) if isinstance(found, staticmethod | classmethod) else timed)


MISSED = []
MAIN = threading.get_ident()
LOG.append((MAIN, BEGAN, time.thread_time_ns(), "rest"))
with span("imports"):
    from pivot.cli import _console_main
    import pivot.cli as cli

group = next(one for one in vars(cli).values() if isinstance(one, type) and "get_command" in vars(one))
resolve = group.get_command


def get_command(self, ctx, name):
    with span("imports"):
        found = resolve(self, ctx, name)
        patch()
    return found


group.get_command = get_command
DONE = []


def patch():
    if DONE:
        return
    DONE.append(1)
    if os.environ.get("LP_GC") == "off":  # to see what Python's search for unused memory costs
        import gc

        gc.disable()
    get = importlib.import_module
    wrap(get("pivot.discovery"), "discover_pipeline", "load the project")
    wrap(get("pivot.engine.start"), "plan", "checks of the start")
    engine = get("pivot.engine.engine").Engine
    wrap(engine, "_write_run_history", "history of runs")
    try:
        drive = get("pivot.on_engine.drive")
    except ImportError:
        today(get)
        return
    trial(get, drive)


def today(get):
    wrap(get("pivot.stage_code"), "_fingerprint", "fingerprints")
    wrap(get("pivot.storage.lock").StageLock, "read", "read old results")
    inputs = get("pivot.decision_inputs")
    wrap(inputs, "dependency_hashes", "look at files")
    wrap(inputs, "outputs", "look at files")
    wrap(get("pivot.skip"), "decide", "compare")
    wrap(get("pivot.executor.settle"), "lock", "lock each stage")
    wrap(get("pivot.executor.settle"), "open_step", "open each stage")
    wrap(get("pivot.executor.settle"), "settle_stage", "settle each stage")


def trial(get, drive):
    def kind_of(self, question):
        ((kind, of),) = question.items()
        return f"answer {of[0] if kind == 'own' else kind}"

    wrap(drive.Drive, "__init__", "adapter: begin")
    wrap(drive, "_tool_digest", "adapter: digest of Pivot's source")
    wrap(drive._Project, "_libraries", "adapter: begin")
    wrap(drive.Drive, "settle", "adapter: run")
    wrap(drive._Project, "make_directories", "adapter: make directories")
    if "LP_PROF" in os.environ:  # which functions the answers call, and how often
        import atexit, cProfile

        profile, answer = cProfile.Profile(), drive._Project.answer

        def counted(self, question):
            profile.enable()
            try:
                return answer(self, question)
            finally:
                profile.disable()

        drive._Project.answer = counted
        atexit.register(profile.dump_stats, os.environ["LP_PROF"])
    wrap(drive._Project, "answer", kind_of)
    wrap(drive.Drive, "_tell_expansions", "answer (tell the run)")

    class Json:
        loads = staticmethod(json.loads)
        dumps = staticmethod(json.dumps)

    wrap(Json, "loads", "text")
    wrap(Json, "dumps", "text")
    drive.json = Json
    process = drive.subprocess

    class Subprocess:
        PIPE, DEVNULL = process.PIPE, process.DEVNULL

        class Popen(process.Popen):
            def __init__(self, *args, **kwargs):
                with span("start the engine"):
                    super().__init__(*args, **kwargs)

            def communicate(self, *args, **kwargs):
                with span("engine"):
                    return super().communicate(*args, **kwargs)

    drive.subprocess = Subprocess
    if hasattr(drive, "_library"):
        found = drive._library

        def library():
            with span("load the library"):
                module = found()

            class Module:
                settle = staticmethod(module.settle)

            wrap(Module, "settle", "engine")
            return Module

        drive._library = library
    wrap(get("pivot.on_engine.pool").OwnProcesses, "close", "adapter: end")


if __name__ == "__main__":
    sys.argv[0] = "pivot"
    code = 1
    try:
        _console_main()
    except SystemExit as ended:
        code = ended.code or 0
    finally:
        over = time.monotonic_ns()
        LOG.append((MAIN, over, time.thread_time_ns(), "rest"))
        said = {"began": BEGAN, "over": over, "main": MAIN, "log": LOG, "missed": MISSED}
        with open(os.environ["LP_OUT"], "w") as out:
            json.dump(said, out)
        said = None
        with open(os.environ["LP_OUT"] + ".written", "w") as out:
            out.write(str(time.monotonic_ns()))
    sys.exit(code)
