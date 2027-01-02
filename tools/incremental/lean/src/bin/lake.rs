//! `lake`: stands in for the `lake` of a toolchain, whose path `LAKE_PACK_LAKE` has. It takes Lake's arguments.
//!
//! - `lake build` with modules, libraries or no target goes to `leanplug run --as-lake` beside this program, which prints what Lake
//!   prints. It holds Lake's lock of the workspace, so a second build waits as with Lake.
//! - `lake env` with `lean` and sources goes to Lake too, and before that `leanplug bring` brings the modules that the sources import,
//!   where a build of `leanplug` left their files on the build service.
//! - Every other command, every option that is not listed here and every project that `leanplug` does not build go to Lake, in this
//!   process, with the same arguments and the same environment.
//! - So does a build in which `leanplug` itself fails. What a build with Lake needs is never taken away by one with `leanplug`.
//!
//! It stays as the parent of `leanplug`, and ends by the signal by which that ends.

use sha2::{Digest as _, Sha256};
use std::ffi::{OsStr, OsString};
use std::fs::{File, OpenOptions, TryLockError};
use std::io::Read as _;
use std::os::fd::AsRawFd as _;
use std::os::unix::fs::MetadataExt as _;
use std::os::unix::process::{CommandExt as _, ExitStatusExt as _};
use std::path::{Path, PathBuf};
use std::process::{Command, ExitCode};
use std::sync::atomic::{AtomicI32, Ordering};

/// The variable with the path of Lake.
const LAKE: &str = "LAKE_PACK_LAKE";

/// The variables by which Lake finds another toolchain than its own, and only where it does not lie beside its `lean`. Lake itself
/// does not read them here.
const OF_TOOLCHAINS: [&str; 3] = ["LEAN_SYSROOT", "LEAN", "LAKE_HOME"];

/// The variable with the file in which Lake notes what it kept in this one build. `leanplug` notes nothing there, so a `lake` inside
/// its build may not take the file for its own: who reads it would count that build for this one.
const DECISIONS: &str = "LAKE_USAGE_DECISIONS";

/// A `lake build` that `leanplug` can do.
#[derive(Debug, Default, PartialEq, Eq)]
struct Build {
    dir: Option<OsString>,
    /// The options of `leanplug run` that say how it speaks.
    speaks: Vec<String>,
    targets: Vec<String>,
}

/// The build that these arguments of Lake ask for. None for every other command, and for an option that is not listed.
fn build_of(args: &[OsString]) -> Option<Build> {
    let (mut build, mut is_build) = (Build::default(), false);
    let mut args = args.iter();
    while let Some(arg) = args.next() {
        let word = arg.to_str()?;
        let speaks: &[&str] = match word {
            "-d" | "--dir" => {
                build.dir = Some(args.next()?.clone());
                continue;
            }
            "-q" | "--quiet" => &["--quiet"],
            "-v" | "--verbose" => &["--verbose"],
            "--wfail" => &["--fail-level", "warning"],
            "--iofail" => &["--fail-level", "info"],
            "--ansi" => &["--colors", "yes"],
            "--no-ansi" => &["--colors", "no"],
            _ if word.starts_with('-') => return None,
            "build" if !is_build => {
                is_build = true;
                continue;
            }
            _ if !is_build => return None,
            // A facet, a package or an empty word: Lake knows what it is.
            _ if word.is_empty() || word.contains([':', '@']) => return None,
            _ => {
                build.targets.push(word.to_owned());
                continue;
            }
        };
        build.speaks.extend(speaks.iter().map(|option| (*option).to_owned()));
    }
    // The last of two that say otherwise counts with Lake.
    let is_twice = |one: &str, other: &str| {
        let has = |option: &str| build.speaks.iter().any(|said| said == option);
        has(one) && has(other)
    };
    (is_build && !is_twice("--quiet", "--verbose")).then_some(build)
}

/// The sources that `lean` gets in a command `lake env` or `lake fetch-imports`, and the directory of the project. Lake brings the
/// imports of the same ones (`fetchEnvImportFiles`).
fn sources_of(args: &[OsString]) -> Option<(PathBuf, Vec<PathBuf>)> {
    let (dir, rest) = match args {
        [option, dir, rest @ ..] if option == "-d" || option == "--dir" => (PathBuf::from(dir), rest),
        _ => (PathBuf::from("."), args),
    };
    let (command, rest) = rest.split_first()?;
    let is_source = |arg: &&OsString| Path::new(arg).extension().is_some_and(|ending| ending == "lean");
    let is_lean = |arg: &OsString| Path::new(arg).file_stem().is_some_and(|name| name == "lean");
    let starts_lean = || rest.iter().take_while(|arg| !is_source(arg)).any(is_lean);
    if !(command == "fetch-imports" || command == "env" && starts_lean()) {
        return None;
    }
    let sources: Vec<PathBuf> =
        rest.iter().filter(is_source).map(PathBuf::from).filter(|file| file.is_file()).collect();
    (!sources.is_empty()).then_some((dir, sources))
}

/// Gives what this process starts the environment that it would have from Lake. Who wraps `lake` names the one to start in a
/// variable, and a `lake` inside a build starts what that variable names. Where it names this program, it names Lake from here on:
/// [`LAKE`] is not handed on, as no compile may see it.
fn as_from_lake(process: &mut Command, lake: &OsStr) {
    process.env_remove(LAKE);
    let Ok(this) = std::env::current_exe() else { return };
    for (name, value) in std::env::vars_os() {
        let named = Path::new(&value);
        if named.is_absolute()
            && named.file_name() == this.file_name()
            && named.canonicalize().is_ok_and(|file| file == this)
        {
            process.env(name, lake);
        }
    }
}

/// Runs Lake in this process. It comes back only where it can not.
fn run_lake(lake: &OsStr, args: &[OsString]) -> ExitCode {
    let mut process = Command::new(lake);
    as_from_lake(&mut process, lake);
    let error = process.args(args).exec();
    eprintln!("lake: {} can not be started: {error}", lake.display());
    ExitCode::from(127)
}

/// Whether the environment asks for something that only Lake does.
fn wants_lake() -> Option<&'static str> {
    let is_set = |name: &str| std::env::var_os(name).is_some_and(|value| !value.is_empty());
    if is_set("LAKE_USAGE_KEEP") {
        return Some("LAKE_USAGE_KEEP is set");
    }
    is_set("LAKE_OVERRIDE_LEAN").then_some("LAKE_OVERRIDE_LEAN is set")
}

fn sha256_of(file: &Path) -> std::io::Result<String> {
    let (mut of, mut digest, mut part) = (File::open(file)?, Sha256::new(), vec![0; 1 << 20]);
    loop {
        match of.read(&mut part)? {
            0 => return Ok(digest.finalize().iter().map(|byte| format!("{byte:02x}")).collect()),
            size => digest.update(&part[..size]),
        }
    }
}

/// Sees to it that the programs of this directory find the libraries of this toolchain, by a link beside them, and that it is the
/// one that they were built for: they are written on Lake's own code. `VERSION` has the SHA-256 of its `libLake_shared.so` as its
/// last word. That file is read once; after that its stamp says that it is the same.
fn bind(here: &Path, toolchain: &Path) -> Result<(), String> {
    let on = |path: &Path| {
        let path = path.display().to_string();
        move |error: std::io::Error| format!("{path}: {error}")
    };
    let link = here.join("toolchain");
    if std::fs::read_link(&link).ok().as_deref() != Some(toolchain) {
        let new = here.join(format!("toolchain.{}", std::process::id()));
        let _ = std::fs::remove_file(&new);
        std::os::unix::fs::symlink(toolchain, &new).map_err(on(&new))?;
        std::fs::rename(&new, &link).map_err(on(&link))?;
    }
    // A build from a source tree has none.
    let Ok(version) = std::fs::read_to_string(here.join("VERSION")) else { return Ok(()) };
    let built_for = version.split_whitespace().last().unwrap_or_default().to_owned();
    let library = toolchain.join("lib/lean/libLake_shared.so");
    let is = library.metadata().map_err(on(&library))?;
    let (ctime, mtime) = ((is.ctime(), is.ctime_nsec()), (is.mtime(), is.mtime_nsec()));
    let stamp = format!("{built_for} {} {} {} {mtime:?} {ctime:?}", library.display(), is.ino(), is.size());
    let seen = here.join("seen");
    if std::fs::read_to_string(&seen).is_ok_and(|seen| seen == stamp) {
        return Ok(());
    }
    if sha256_of(&library).map_err(on(&library))? != built_for {
        return Err(format!("the pack is built for another Lake than the one in {}", toolchain.display()));
    }
    // Who can not write it reads the library again the next time.
    let _ = std::fs::write(&seen, stamp);
    Ok(())
}

/// Lake's lock of the workspace (`Workspace.withBuildLock`), which `leanplug` and its compiles inherit, as Lake's do. None where
/// `LAKE_NO_BUILD_LOCK` turns it off.
fn lock(root: &Path) -> Result<Option<File>, String> {
    if std::env::var("LAKE_NO_BUILD_LOCK").is_ok_and(|off| ["1", "true", "yes", "on"].contains(&off.as_str())) {
        return Ok(None);
    }
    let (dir, name) = (root.join(".lake"), root.join(".lake/build.lock"));
    let open = std::fs::create_dir_all(&dir).and_then(|()| OpenOptions::new().append(true).create(true).open(&name));
    let file = open.map_err(|error| format!("{}: {error}", name.display()))?;
    match file.try_lock() {
        Ok(()) => {}
        Err(TryLockError::WouldBlock) => {
            let name = name.display();
            eprintln!("waiting for another Lake process building this workspace to finish (lock: {name})");
            file.lock().map_err(|error| format!("{name}: {error}"))?;
        }
        Err(TryLockError::Error(error)) => return Err(format!("{}: {error}", name.display())),
    }
    Ok(Some(file))
}

/// Whether the programs that this process starts get this file too.
fn inherits(file: &File, is_on: bool) {
    // SAFETY: the file is open, and fcntl(2) only changes a flag of it.
    unsafe { libc::fcntl(file.as_raw_fd(), libc::F_SETFD, if is_on { 0 } else { libc::FD_CLOEXEC }) };
}

/// The process that gets the signals of this one; 0 before it is there.
static CHILD: AtomicI32 = AtomicI32::new(0);
/// A signal that came before.
static EARLY: AtomicI32 = AtomicI32::new(0);

const PASSED_ON: [i32; 3] = [libc::SIGTERM, libc::SIGINT, libc::SIGHUP];

extern "C" fn pass_on(signal: i32) {
    match CHILD.load(Ordering::SeqCst) {
        0 => EARLY.store(signal, Ordering::SeqCst),
        // SAFETY: kill(2) may be called in a handler. The child is not waited for yet, so its number is still its own.
        child => unsafe {
            libc::kill(child, signal);
        },
    }
}

fn set_handler(signal: i32, handler: libc::sighandler_t) {
    // SAFETY: the handler does only what one may do in a handler.
    unsafe { libc::signal(signal, handler) };
}

/// How a run of `leanplug` ended.
enum End {
    With(u8),
    /// This signal was for the build: this process ends by it too.
    Stopped(i32),
    /// It can not say what became of the build.
    Broke(String),
}

fn run(mut command: Command) -> End {
    let passed_on: libc::sighandler_t = pass_on as extern "C" fn(i32) as usize;
    PASSED_ON.into_iter().for_each(|signal| set_handler(signal, passed_on));
    let parent = std::process::id();
    // SAFETY: between fork and exec it calls prctl(2), getppid(2) and _exit(2) alone. What is set lives on after exec.
    unsafe {
        command.pre_exec(move || {
            // It does not outlive this process, which a person or a program may kill.
            libc::prctl(libc::PR_SET_PDEATHSIG, libc::SIGTERM);
            if libc::getppid().unsigned_abs() != parent {
                libc::_exit(1);
            }
            Ok(())
        });
    }
    let mut child = match command.spawn() {
        Ok(child) => child,
        Err(error) => return End::Broke(format!("{} can not be started: {error}", command.get_program().display())),
    };
    CHILD.store(child.id().cast_signed(), Ordering::SeqCst);
    if let early @ 1.. = EARLY.load(Ordering::SeqCst) {
        pass_on(early);
    }
    let status = child.wait();
    PASSED_ON.into_iter().for_each(|signal| set_handler(signal, libc::SIG_DFL));
    match status {
        Err(error) => End::Broke(error.to_string()),
        Ok(status) => match (status.code(), status.signal()) {
            (Some(code), _) => End::With(u8::try_from(code).unwrap_or(1)),
            (None, Some(signal)) if PASSED_ON.contains(&signal) => End::Stopped(signal),
            (None, signal) => End::Broke(format!("leanplug was ended by signal {}", signal.unwrap_or(0))),
        },
    }
}

/// The directory for results: below Lake's own cache where the environment names one.
fn store() -> Option<PathBuf> {
    let set = |name: &str| std::env::var_os(name).filter(|value| !value.is_empty()).map(PathBuf::from);
    let cache =
        set("LAKE_CACHE_DIR").or_else(|| set("XDG_CACHE_HOME")).or_else(|| Some(set("HOME")?.join(".cache")))?;
    Some(cache.join("leanplug"))
}

/// The directory with the programs of this toolchain. Who wraps `lake` can have a directory with his own, in which `lean` and Lake
/// itself are links, and a lakefile that starts `lake` has to find his: so it is that one where its `lean` is the toolchain's.
fn programs(lake: &Path, toolchain: &Path) -> PathBuf {
    let own = toolchain.join("bin");
    let file = |dir: &Path| dir.join("lean").canonicalize().ok();
    match lake.parent() {
        Some(beside) if file(beside).is_some_and(|lean| file(&own) == Some(lean)) => beside.to_owned(),
        _ => own,
    }
}

/// The start of `leanplug` with this command and these first options, or why it can not be.
fn leanplug(command: &[&str], here: &Path, lake: &Path, root: &Path) -> Result<Command, String> {
    // Lake finds its toolchain from its own file, behind every link, and takes no file of it that lies elsewhere.
    let file = lake.canonicalize().map_err(|error| format!("{}: {error}", lake.display()))?;
    let toolchain = file.parent().and_then(Path::parent).ok_or("nobody knows the toolchain of its Lake")?;
    bind(here, toolchain)?;
    let store = store().ok_or("no variable names a directory for results")?;
    let mut process = Command::new(here.join("leanplug"));
    process.args(command).arg("--store").arg(store).arg("--root").arg(root);
    // Lake takes the toolchain in which it lies itself. The programs of this directory take the first `lean` of the path.
    let path = std::env::var_os("PATH").unwrap_or_default();
    let paths = std::iter::once(programs(lake, toolchain)).chain(std::env::split_paths(&path));
    process.env("PATH", std::env::join_paths(paths).map_err(|error| error.to_string())?);
    OF_TOOLCHAINS.iter().for_each(|name| {
        process.env_remove(name);
    });
    as_from_lake(&mut process, lake.as_os_str());
    process.env_remove(DECISIONS);
    Ok(process)
}

/// Brings what these sources import. Lake runs after it in any case, so it says only what did not come.
fn bring(here: &Path, lake: &Path, root: &Path, sources: &[PathBuf]) {
    let has_service = std::env::var_os("LAKE_REMOTE_EXEC").is_some_and(|service| !service.is_empty());
    if !has_service || !is_project(root) || store().is_none_or(|store| !store.is_dir()) {
        return;
    }
    let ended = leanplug(&["bring"], here, lake, root).map(|mut command| {
        run({
            command.args(sources);
            command
        })
    });
    match ended {
        Ok(End::With(0)) => {}
        Ok(End::Stopped(signal)) => stop(signal),
        Ok(End::With(_)) => eprintln!("lake: not all that these sources import came from the build service"),
        Ok(End::Broke(why)) | Err(why) => eprintln!("lake: what these sources import did not come: {why}"),
    }
}

fn is_project(root: &Path) -> bool {
    ["lakefile.lean", "lakefile.toml"].iter().any(|name| root.join(name).is_file())
}

/// Ends this process by this signal, which has its first action again.
fn stop(signal: i32) {
    // SAFETY: raise(3) has no conditions.
    unsafe { libc::raise(signal) };
}

fn main() -> ExitCode {
    let args: Vec<OsString> = std::env::args_os().skip(1).collect();
    let Some(lake) = std::env::var_os(LAKE).filter(|lake| !lake.is_empty()) else {
        eprintln!("lake: the variable {LAKE} does not say where Lake is");
        return ExitCode::from(127);
    };
    let here = std::env::current_exe().map(|program| program.with_file_name(""));
    let Some(build) = build_of(&args) else {
        if let (Some((root, sources)), Ok(here)) = (sources_of(&args), &here) {
            bring(here, Path::new(&lake), &root, &sources);
        }
        return run_lake(&lake, &args);
    };
    let root = build.dir.as_ref().map_or_else(|| PathBuf::from("."), PathBuf::from);
    if !is_project(&root) {
        return run_lake(&lake, &args);
    }
    let gives_up = |why: &str| {
        eprintln!("lake: Lake itself runs this build: {why}");
        run_lake(&lake, &args)
    };
    if let Some(why) = wants_lake() {
        return gives_up(why);
    }
    let here = match here {
        Ok(here) => here,
        Err(error) => return gives_up(&error.to_string()),
    };
    let mut command = match leanplug(&["run", "--as-lake"], &here, Path::new(&lake), &root) {
        Ok(command) => command,
        Err(why) => return gives_up(&why),
    };
    command.args(&build.speaks).args(&build.targets);
    let commit = incremental::COMMIT;
    eprintln!("lake: this build runs with the pack (leanplug {})", commit.get(..12).unwrap_or(commit));
    let held = match lock(&root) {
        Ok(held) => held,
        Err(why) => return gives_up(&why),
    };
    held.iter().for_each(|file| inherits(file, true));
    // Who reads the notes after a build that was killed finds none, and not those of the build before.
    let _ = std::fs::remove_file(root.join(".lake").join(leanplug::front::NOTES));
    let end = run(command);
    // A program that the build left behind can have the lock too, so closing it here would not free it.
    if let Some(file) = &held {
        let _ = file.unlock();
        inherits(file, false);
    }
    match end {
        End::With(status @ (0 | 1)) => ExitCode::from(status),
        End::With(leanplug::front::GIVES_TO_LAKE) => run_lake(&lake, &args),
        End::With(status) => gives_up(&format!("leanplug ended with status {status}")),
        End::Broke(why) => gives_up(&why),
        End::Stopped(signal) => {
            stop(signal);
            ExitCode::from(1)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn build(args: &[&str]) -> Option<Build> {
        build_of(&args.iter().map(OsString::from).collect::<Vec<_>>())
    }

    #[test]
    fn modules_libraries_and_no_target_are_builds() {
        assert_eq!(build(&["build"]), Some(Build::default()));
        let two = build(&["-d", "there", "build", "-q", "Look.A", "+Look.B", "--wfail"]).unwrap();
        assert_eq!(two.dir, Some("there".into()));
        assert_eq!(two.speaks, ["--quiet", "--fail-level", "warning"]);
        assert_eq!(two.targets, ["Look.A", "+Look.B"]);
    }

    #[test]
    fn the_sources_are_those_of_which_lake_brings_the_imports() {
        let file = std::env::temp_dir().join(format!("leanplug-lake-{}.lean", std::process::id()));
        std::fs::write(&file, "import Look.A\n").unwrap();
        let name = file.to_str().unwrap();
        let sources = |args: &[&str]| sources_of(&args.iter().map(OsString::from).collect::<Vec<_>>());
        let one = Some((PathBuf::from("."), vec![file.clone()]));
        assert_eq!(sources(&["env", "lean", name]), one);
        assert_eq!(sources(&["env", "timeout", "600", "/there/bin/lean", "-j", "4", name]), one);
        assert_eq!(sources(&["fetch-imports", name]), one);
        assert_eq!(sources(&["-d", "there", "env", "lean", name]), Some(("there".into(), vec![file.clone()])));
        assert_eq!(sources(&["env", "cat", name]), None, "only Lean loads what a source imports");
        assert_eq!(sources(&["env", "lean", "none.lean"]), None);
        assert_eq!(sources(&["env", "printenv"]), None);
        std::fs::remove_file(&file).unwrap();
    }

    #[test]
    fn what_is_not_listed_is_lakes() {
        for args in [
            &["env", "lean", "A.lean"][..],
            &["build", "+A:olean"],
            &["build", "@look/A"],
            &["build", ""],
            &["build", "--no-build"],
            &["build", "-K", "x=1"],
            &["build", "-h"],
            &["build", "-d"],
            &["build", "-q", "-v"],
            &["--version"],
            &["clean"],
            &[],
        ] {
            assert_eq!(build(args), None, "{args:?}");
        }
    }
}
