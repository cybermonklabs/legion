//! What the C compiler and the linker are, a port of `Lake.CcIdentity` (`Lake/Build/CcIdentity.lean` of the toolchain's
//! Lake). The same C source and flags give other bytes under another compiler, so an object's identity holds the
//! compiler's: its `--version` text and the bytes of its driver, the bytes of every program that the driver runs for the
//! compile (its `-###` output) with the shared libraries each loads, the headers in each directory that it searches outside
//! the toolchain, and the macros that it predefines. A link's identity holds the driver, every program that it runs for
//! the link with `collect2`'s linkers, and the files that the link reads outside the toolchain. The toolchain's own files
//! are in its digest. Each is found once for a run, and once more before what a step made is recorded.
//!
//! A change that comes and is undone between two of these times is not seen, where the step ran in between: then what another
//! C compiler made is kept. Only a program or a shared library is seen then, by its stamp ([`replaced`]). To close this, each
//! step would have to say what it read. Lake does not see such a change either.
//!
//! Where a program or a file can not be told, there is no identity: the step runs each time and says why.

use super::Tools;
use crate::digests::Digests;
use crate::project::hex;
use crate::toolchain::{Stamp, stamp_of};
use sha2::{Digest, Sha256};
use std::cell::RefCell;
use std::collections::HashMap;
use std::io::Read as _;
use std::os::unix::process::CommandExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Output, Stdio};
use std::sync::atomic::AtomicU64;
use std::sync::atomic::Ordering::Relaxed;
use std::sync::{Arc, Condvar, LazyLock, Mutex, MutexGuard, PoisonError};

type Res<T> = std::result::Result<T, String>;

/// An answer, or that a thread finds it now.
#[derive(Clone)]
enum Slot {
    Finding,
    Found(Res<String>),
}

/// What was found of the tools, each thing once.
#[derive(Default)]
struct Found {
    /// By what was asked.
    memo: Mutex<HashMap<String, Slot>>,
    /// Tells those that wait for an answer that one was found.
    ready: Condvar,
    /// The questions of other modules, each with how its answer is found.
    asked: Mutex<HashMap<String, Find>>,
    /// Whether the file at a real path is machine code, read once for each path ([`is_machine_code`]).
    is_code: Mutex<HashMap<PathBuf, bool>>,
    /// The stamp of each program and shared library whose bytes an identity holds, as it was before they were read.
    stamps: Mutex<Vec<(PathBuf, Option<Stamp>)>>,
}

/// Finds an answer with the tools of a project and its toolchain.
type Find = Arc<dyn Fn(&Tools, &Path) -> Res<String> + Send + Sync>;

/// What this run goes by.
static NOW: LazyLock<Arc<Found>> = LazyLock::new(Arc::default);

thread_local! {
    /// Where the answer goes that this thread finds.
    static HERE: RefCell<Arc<Found>> = RefCell::default();
}

fn locked<T>(it: &Mutex<T>) -> MutexGuard<'_, T> {
    it.lock().unwrap_or_else(PoisonError::into_inner)
}

fn here() -> Arc<Found> {
    HERE.with_borrow(Arc::clone)
}

/// How often the bytes at the start of a tool were read, for a test that holds it against the number of steps.
static LOOKS: AtomicU64 = AtomicU64::new(0);

/// How often [`is_another`] was asked, for the same test.
static AGAIN: AtomicU64 = AtomicU64::new(0);

/// How often this process found all once more before it recorded what steps made ([`AGAIN`]).
pub(super) fn found_again() -> u64 {
    AGAIN.load(Relaxed)
}

/// How many tools this process read the start of ([`LOOKS`]). It is the number of files, not of the steps that ask.
pub(super) fn looks() -> u64 {
    LOOKS.load(Relaxed)
}

/// The answer for `key`, found once: where another thread finds it now, this one waits for that answer.
fn memo(key: String, find: impl FnOnce() -> Res<String>) -> Res<String> {
    let here = here();
    let mut held = locked(&here.memo);
    while let Some(slot) = held.get(&key) {
        match slot {
            Slot::Found(known) => return known.clone(),
            Slot::Finding => held = here.ready.wait(held).unwrap_or_else(PoisonError::into_inner),
        }
    }
    held.insert(key.clone(), Slot::Finding);
    drop(held);
    /// Takes the mark away where the finding ends without an answer, so that nobody waits for it for ever.
    struct Mark<'a>(&'a Found, Option<String>);
    impl Drop for Mark<'_> {
        fn drop(&mut self) {
            if let Some(key) = self.1.take() {
                locked(&self.0.memo).remove(&key);
                self.0.ready.notify_all();
            }
        }
    }
    let mut mark = Mark(&here, Some(key));
    let found = find();
    let key = mark.1.take().expect("the key stays until the answer is there");
    locked(&here.memo).insert(key, Slot::Found(found.clone()));
    here.ready.notify_all();
    found
}

/// The answer to a question of another module, by which this run goes.
fn asked(
    key: String,
    tools: &Tools,
    sysroot: &Path,
    find: impl Fn(&Tools, &Path) -> Res<String> + Send + Sync + 'static,
) -> Res<String> {
    let find = locked(&NOW.asked).entry(key.clone()).or_insert_with(|| Arc::new(find)).clone();
    HERE.set(NOW.clone());
    memo(key, || find(tools, sysroot))
}

/// Finds the answers to these questions for this run on threads of their own, one for each, beside what comes next. A
/// module that asks one of them later waits for that answer. Nothing counts as asked until a module asks it: what
/// [`is_another`] finds once more is what the modules asked.
fn beside(questions: Vec<(String, Find)>, tools: &Tools, sysroot: &Path) {
    beside_in(&NOW, questions, tools, sysroot);
}

/// [`beside`], where the threads keep what they find, and the stamps of what they read, in `found`.
fn beside_in(found: &Arc<Found>, questions: Vec<(String, Find)>, tools: &Tools, sysroot: &Path) {
    for (key, find) in questions {
        let (found, tools, sysroot) = (found.clone(), tools.clone(), sysroot.to_path_buf());
        let begun = std::thread::Builder::new().name("the C compiler".to_owned()).spawn(move || {
            HERE.set(found);
            let _ = memo(key, || find(&tools, &sysroot));
        });
        // Where no thread begins, the module that asks finds the answer itself, as it would without this.
        drop(begun);
    }
}

/// Whether the tools are others than this run goes by. All is found once more from nothing. No list of what was looked at
/// serves for that: a C compiler does not say what it looked for and did not find, and that can have come.
pub(super) fn is_another(tools: &Tools, sysroot: &Path) -> bool {
    AGAIN.fetch_add(1, Relaxed);
    HERE.set(Arc::default());
    let asked = locked(&NOW.asked).clone();
    asked.into_iter().any(|(key, find)| {
        let was = match locked(&NOW.memo).get(&key) {
            Some(Slot::Found(was)) => Some(was.clone()),
            Some(Slot::Finding) | None => None,
        };
        was != Some(memo(key, || find(tools, sysroot)))
    })
}

fn stamp(file: &Path) {
    let here = here();
    let mut stamps = locked(&here.stamps);
    if !stamps.iter().any(|(known, _)| known == file) {
        stamps.push((file.to_path_buf(), stamp_of(file)));
    }
}

/// A program or shared library of a C compiler or a linker that is not as it was when this process read its bytes for an
/// identity. An output that a tool made after that is not of the tool that its identity says, also where the tool is there
/// again as it was, which [`is_another`] does not see.
pub(super) fn replaced() -> Option<PathBuf> {
    let stamps = locked(&NOW.stamps);
    stamps.iter().find(|(file, then)| stamp_of(file) != *then).map(|(file, _)| file.clone())
}

fn real(path: &Path) -> PathBuf {
    path.canonicalize().unwrap_or_else(|_| path.to_path_buf())
}

fn is_file(path: &Path) -> bool {
    path.metadata().is_ok_and(|meta| !meta.is_dir())
}

/// The file of `prog` on the search path `path`, as `execvp` looks it up.
fn on_path(prog: &str, path: &str) -> Option<PathBuf> {
    path.split(':')
        .map(|dir| if dir.is_empty() { PathBuf::from(prog) } else { Path::new(dir).join(prog) })
        .find(|f| is_file(f))
}

/// The file that the spawn of `prog` runs (`findProgram?`): a name with a directory names a file, and a bare name is
/// looked up on this process's `PATH`.
pub(super) fn find_program(prog: &str) -> Option<PathBuf> {
    if prog.contains('/') {
        return is_file(Path::new(prog)).then(|| PathBuf::from(prog));
    }
    on_path(prog, &std::env::var("PATH").ok()?)
}

/// The `PATH` of a native action (`nativeSearchPath`).
fn native_path(tools: &Tools) -> String {
    let path = tools.env.iter().find(|(name, _)| name == "PATH");
    path.map_or_else(|| "/usr/local/bin:/usr/bin:/bin".to_owned(), |(_, value)| value.clone())
}

/// The file of a program that the driver runs (`resolveDriverProgram`).
fn driver_program(tools: &Tools, prog: &str) -> Res<PathBuf> {
    if prog.contains('/') {
        return if is_file(Path::new(prog)) {
            Ok(PathBuf::from(prog))
        } else {
            Err(format!("the program '{prog}' that the driver runs does not exist"))
        };
    }
    on_path(prog, &native_path(tools))
        .ok_or_else(|| format!("the driver runs '{prog}', which is on no directory of its PATH"))
}

/// Runs the C compiler with `args` and a native action's environment (`runCompiler`), in `dir`, which is then its
/// temporary directory too, else in `cwd`.
fn run(tools: &Tools, args: &[String], dir: Option<&Path>, cwd: &Path) -> Res<Output> {
    let driver =
        find_program(&tools.cc).ok_or_else(|| format!("cannot tell which file the driver '{}' runs", tools.cc))?;
    let mut command = Command::new(driver);
    command.arg0(&tools.cc).args(args).env_clear().envs(tools.env.iter().map(|(k, v)| (k, v)));
    if let Some(dir) = dir {
        command.envs([("TMPDIR", dir), ("TMP", dir), ("TEMP", dir)]).current_dir(dir);
    } else {
        command.current_dir(cwd);
    }
    command
        .stdin(Stdio::null())
        .output()
        .map_err(|error| format!("failed to execute '{} {}': {error}", tools.cc, args.join(" ")))
}

fn text(output: &Output) -> String {
    format!("{}\n{}", String::from_utf8_lossy(&output.stdout), String::from_utf8_lossy(&output.stderr))
}

/// The SHA-256 of each file, read once for as long as the file has the same stamp, however often all is found.
static BYTES: LazyLock<Digests> = LazyLock::new(Digests::default);

/// The SHA-256 of a file's bytes, by its real path.
fn file_hash(file: &Path) -> Res<String> {
    let file = real(file);
    memo(format!("file {}", file.display()), || {
        let digest = BYTES.of(&file).map_err(|error| format!("failed to read '{}': {error}", file.display()));
        #[cfg(test)]
        tests::after_read(&file);
        digest
    })
}

/// The shared libraries that the program `file` loads, as the loader lists them with a native action's environment
/// (`loadedLibraries`): each by the path it resolves to, or by its line where it is not found.
fn loaded_libraries(tools: &Tools, file: &Path) -> Vec<String> {
    let mut command = Command::new(file);
    command.env_clear().envs(tools.env.iter().map(|(k, v)| (k, v))).env("LD_TRACE_LOADED_OBJECTS", "1");
    let Ok(output) = command.stdin(Stdio::null()).output() else { return Vec::new() };
    if !output.status.success() {
        return Vec::new();
    }
    let mut libs = Vec::new();
    for line in String::from_utf8_lossy(&output.stdout).lines().map(str::trim).filter(|line| !line.is_empty()) {
        let head = |text: &str| text.split(" (").next().unwrap_or(text).to_owned();
        match line.split_once(" => ") {
            Some((_, rest)) => libs.push(head(rest)),
            None if line.starts_with('/') => libs.push(head(line)),
            None => {}
        }
    }
    libs
}

/// The hash of a program: its bytes, those of every shared library it loads, and for a script, its interpreter's
/// (`programHash`). The stamp of each such file is kept first, by its path as given and as it is resolved ([`replaced`]).
fn program_hash(tools: &Tools, file: &Path) -> Res<String> {
    stamp(file);
    let file = real(file);
    memo(format!("program {}", file.display()), || {
        let binary = |file: &Path| -> Res<String> {
            stamp(file);
            let mut text = file_hash(file)?;
            for lib in loaded_libraries(tools, file) {
                if lib.starts_with('/') {
                    stamp(Path::new(&lib));
                }
                text.push('\n');
                text.push_str(&if lib.starts_with('/') { file_hash(Path::new(&lib))? } else { lib });
            }
            Ok(text)
        };
        let mut text = binary(&file)?;
        let mut head = [0u8; 256];
        let read = std::fs::File::open(&file).and_then(|mut from| from.read(&mut head)).unwrap_or(0);
        let head = String::from_utf8_lossy(&head[..read]);
        if let Some(line) = head.strip_prefix("#!")
            && let Some(interp) = line.lines().next().and_then(|line| line.split_whitespace().next())
        {
            text.push('\n');
            text.push_str(&binary(&real(Path::new(interp)))?);
        }
        Ok(hex(&Sha256::digest(text.as_bytes())))
    })
}

/// The hash of every file below `dir`, by its path from there and its bytes, in the order of those paths
/// (`dirTreeHash`).
fn tree_hash(dir: &Path) -> Res<String> {
    let dir = real(dir);
    memo(format!("tree {}", dir.display()), || {
        if !dir.is_dir() {
            return Ok(format!("no directory {}", dir.display()));
        }
        fn walk(dir: &Path, out: &mut Vec<PathBuf>) -> Res<()> {
            let entries =
                std::fs::read_dir(dir).map_err(|error| format!("failed to list '{}': {error}", dir.display()))?;
            for entry in entries.flatten() {
                let path = entry.path();
                if path.is_dir() {
                    walk(&path, out)?;
                } else {
                    out.push(path);
                }
            }
            Ok(())
        }
        let mut files = Vec::new();
        walk(&dir, &mut files)?;
        files.sort();
        let mut text = String::new();
        for (file, hash) in files.iter().zip(hashes(&files)) {
            let rel = file.strip_prefix(&dir).unwrap_or(file).display().to_string();
            let hash = hash.unwrap_or_else(|_| "unreadable".to_owned());
            text.push_str(&format!("{rel}\t{hash}\n"));
        }
        Ok(hex(&Sha256::digest(text.as_bytes())))
    })
}

/// How many threads read files for [`hashes`], this one among them.
const READERS: usize = 8;

/// [`file_hash`] of each file, in their order. [`READERS`] threads read them, and each keeps what it finds where this one
/// does.
fn hashes(files: &[PathBuf]) -> Vec<Res<String>> {
    let (here, next) = (here(), std::sync::atomic::AtomicUsize::new(0));
    let read = || {
        HERE.set(here.clone());
        let mut got = Vec::new();
        loop {
            let at = next.fetch_add(1, Relaxed);
            let Some(file) = files.get(at) else { return got };
            got.push((at, file_hash(file)));
        }
    };
    let mut all: Vec<Option<Res<String>>> = vec![None; files.len()];
    std::thread::scope(|scope| {
        let others = (1..READERS.min(files.len())).map(|_| std::thread::Builder::new().spawn_scoped(scope, read));
        // A thread that does not begin leaves its part to the others, and this one reads too.
        let others: Vec<_> = others.flatten().collect();
        let mine = read();
        let theirs =
            others.into_iter().flat_map(|other| other.join().unwrap_or_else(|panic| std::panic::resume_unwind(panic)));
        for (at, hash) in mine.into_iter().chain(theirs) {
            all[at] = Some(hash);
        }
    });
    all.into_iter().map(|hash| hash.expect("each file was read")).collect()
}

/// Whether `path` is `root` or below it, both with their links resolved where they exist (`isUnder`).
pub(super) fn is_under(path: &Path, root: &Path) -> bool {
    if root.as_os_str().is_empty() {
        return false;
    }
    let (path, root) = (real(path), real(root));
    path == root || path.starts_with(&root)
}

/// The arguments of a line of a driver's `-###` output (`parseDriverLine`).
fn driver_line(line: &str) -> Vec<String> {
    let (mut args, mut cur, mut in_arg, mut quoted, mut escaped) = (Vec::new(), String::new(), false, false, false);
    for c in line.chars() {
        if escaped {
            cur.push(c);
            escaped = false;
        } else if quoted {
            match c {
                '\\' => escaped = true,
                '"' => quoted = false,
                _ => cur.push(c),
            }
        } else if c == ' ' || c == '\t' || c == '\r' {
            if in_arg {
                args.push(std::mem::take(&mut cur));
                in_arg = false;
            }
        } else if c == '"' {
            quoted = true;
            in_arg = true;
        } else {
            cur.push(c);
            in_arg = true;
        }
    }
    if in_arg {
        args.push(cur);
    }
    args
}

/// `arg` with each path below the probe's directory `dir` made `<tmp>/N`, `N` the place of that file's name in `seen`
/// (`normalizeTempPaths`).
fn tmp_paths(dir: &str, seen: &mut Vec<String>, arg: &str) -> String {
    let mut parts = arg.split(dir);
    let mut out = parts.next().unwrap_or_default().to_owned();
    for part in parts {
        if let Some(rest) = part.strip_prefix('/') {
            let end = rest.find(|c: char| !(c.is_alphanumeric() || ".-_+".contains(c))).unwrap_or(rest.len());
            let name = rest[..end].to_owned();
            let at = seen.iter().position(|one| *one == name).unwrap_or_else(|| {
                seen.push(name);
                seen.len() - 1
            });
            out.push_str(&format!("<tmp>/{at}{}", &rest[end..]));
        } else {
            out.push_str("<tmp>");
            out.push_str(part);
        }
    }
    out
}

/// The probe's own directory (`probeDir`), made once.
fn probe_dir() -> Res<PathBuf> {
    let dir = std::env::temp_dir().join("leanplug-cc-probe");
    std::fs::create_dir_all(&dir).map_err(|error| format!("failed to make '{}': {error}", dir.display()))?;
    Ok(dir)
}

/// The commands that the driver runs with `args`, from its `-###` output, each with its arguments but the program
/// normalized (`driverCommands`, `normalizeProbeArgs`).
fn driver_commands(
    tools: &Tools,
    args: &[String],
    roots: &[(String, &str)],
    cwd: &Path,
) -> Res<Vec<(Vec<String>, Vec<String>)>> {
    let dir = probe_dir()?;
    let mut probe = vec!["-###".to_owned()];
    probe.extend(args.iter().cloned());
    let output = run(tools, &probe, Some(&dir), cwd)?;
    if !output.status.success() {
        return Err(format!("'{} {}' exited with {}", tools.cc, probe.join(" "), output.status));
    }
    let lines = text(&output);
    let commands: Vec<Vec<String>> = lines
        .lines()
        .filter(|line| line.starts_with(' ') && line.trim() != "(in-process)")
        .map(driver_line)
        .filter(|argv| !argv.is_empty())
        .collect();
    if commands.is_empty() {
        return Err(format!("'{} {}' printed no command", tools.cc, probe.join(" ")));
    }
    let dir = dir.display().to_string();
    let mut seen = Vec::new();
    Ok(commands
        .into_iter()
        .map(|argv| {
            let args = argv[1..]
                .iter()
                .map(|arg| {
                    let arg = tmp_paths(&dir, &mut seen, arg);
                    roots
                        .iter()
                        .fold(arg, |arg, (path, name)| if path.is_empty() { arg } else { arg.replace(path, name) })
                })
                .collect();
            (argv, args)
        })
        .collect())
}

/// The hash of a command of a `-###` output: its program, its normalized arguments, and each plugin it loads
/// (`commandHash`, `pluginArgs`). The files that it hashed go to `found`: they are the command's tools.
fn command_hash(tools: &Tools, argv: &[String], args: &[String], found: &mut Vec<PathBuf>) -> Res<String> {
    let prog = argv.first().ok_or("an empty command")?;
    let file = driver_program(tools, prog)?;
    let mut text = program_hash(tools, &file)?;
    found.push(file);
    text.push('\n');
    text.push_str(&args.join("\n"));
    let mut at = 1;
    while at < argv.len() {
        let arg = &argv[at];
        let plugin = if (arg == "-plugin" || arg == "-load") && at + 1 < argv.len() {
            at += 1;
            Some(argv[at].clone())
        } else {
            arg.strip_prefix("-fplugin=").or_else(|| arg.strip_prefix("-fpass-plugin=")).map(str::to_owned)
        };
        if let Some(plugin) = plugin {
            if !plugin.contains('/') || !is_file(Path::new(&plugin)) {
                return Err(format!("'{prog}' loads the plugin '{plugin}', whose file can not be told"));
            }
            text.push('\n');
            text.push_str(&program_hash(tools, Path::new(&plugin))?);
            found.push(PathBuf::from(plugin));
        } else if let Some(opt) = arg.strip_prefix("-plugin-opt=").filter(|opt| opt.starts_with('/'))
            && is_file(Path::new(opt))
        {
            text.push('\n');
            text.push_str(&program_hash(tools, Path::new(opt))?);
            found.push(PathBuf::from(opt));
        }
        at += 1;
    }
    Ok(text)
}

/// The file that the driver runs as `tool` (`findDriverTool?`).
fn driver_tool(tools: &Tools, tool: &str, bare: bool, opts: &[String], cwd: &Path) -> Res<Option<PathBuf>> {
    let mut args = opts.to_vec();
    args.push(format!("-print-prog-name={tool}"));
    let output = run(tools, &args, None, cwd)?;
    let path = String::from_utf8_lossy(&output.stdout).trim().to_owned();
    if !output.status.success() || path.is_empty() || (!bare && !path.contains('/')) {
        return Ok(None);
    }
    if path.contains('/') {
        return Ok(is_file(Path::new(&path)).then(|| PathBuf::from(&path)));
    }
    Ok(on_path(&path, &native_path(tools)))
}

/// Every linker that `gcc`'s `collect2`, run as `argv`, can run, each with its role (`collect2Linkers`).
fn collect2_linkers(tools: &Tools, opts: &[String], argv: &[String], cwd: &Path) -> Res<Vec<(String, PathBuf)>> {
    let ld_path = argv.iter().rev().find_map(|arg| arg.strip_prefix("--ld-path="));
    if let Some(path) = ld_path {
        return Ok(vec![("ld-path".to_owned(), driver_program(tools, path)?)]);
    }
    let flavor = argv.iter().rev().find_map(|arg| arg.strip_prefix("-fuse-ld=")).filter(|flavor| !flavor.is_empty());
    let ld = flavor.map_or_else(|| "ld".to_owned(), |flavor| format!("ld.{flavor}"));
    let mut found = Vec::new();
    for (role, bare) in [("real-ld", false), ("collect-ld", false), (ld.as_str(), true)] {
        if let Some(file) = driver_tool(tools, role, bare, opts, cwd)? {
            found.push((role.to_owned(), file));
        }
    }
    if let Some(flavor) = flavor
        && let Some(default) = driver_tool(tools, "ld", false, opts, cwd)?
    {
        let file = PathBuf::from(format!("{}.{flavor}", default.display()));
        if is_file(&file) {
            found.push((format!("default.{flavor}"), file));
        }
    }
    if found.is_empty() {
        return Err(format!("'{}' runs collect2, which finds no linker '{ld}'", tools.cc));
    }
    Ok(found)
}

/// The driver's `--version` text, without what names where it is installed or the name it is run by, and the hash of
/// its file (`computeDriverHash`, `normalizeVersion`).
fn driver_hash(tools: &Tools, cwd: &Path) -> Res<String> {
    memo(format!("driver {}", tools.cc), || {
        let output = run(tools, &["--version".to_owned()], None, cwd)?;
        if !output.status.success() {
            return Err(format!("'{} --version' exited with {}", tools.cc, output.status));
        }
        let version = String::from_utf8_lossy(&output.stdout).replace("\r\n", "\n");
        let name =
            Path::new(&tools.cc).file_name().map_or(tools.cc.clone(), |name| name.to_string_lossy().into_owned());
        let mut lines: Vec<String> = version
            .split('\n')
            .filter(|line| !line.starts_with("InstalledDir:") && !line.starts_with("Configuration file:"))
            .map(str::to_owned)
            .collect();
        if let Some(rest) = lines.first().and_then(|line| line.strip_prefix(&format!("{name} ")))
            && !rest.starts_with("version ")
        {
            lines[0] = format!("<cc> {rest}");
        }
        let file =
            find_program(&tools.cc).ok_or_else(|| format!("cannot tell which file the driver '{}' runs", tools.cc))?;
        Ok(format!("{}\n{}", lines.join("\n"), program_hash(tools, &file)?))
    })
}

/// The include directories of a `-v` report, in their order (`parseSearchDirs`), and those that it skipped because they
/// are not there.
fn search_dirs(report: &str) -> (Vec<PathBuf>, Vec<PathBuf>) {
    let (mut dirs, mut gone, mut inside) = (Vec::new(), Vec::new(), false);
    for line in report.lines().map(str::trim) {
        if line.starts_with("#include") && line.ends_with("search starts here:") {
            inside = true;
        } else if line == "End of search list." {
            inside = false;
        } else if let Some(dir) =
            line.strip_prefix("ignoring nonexistent directory \"").and_then(|rest| rest.strip_suffix('"'))
        {
            gone.push(PathBuf::from(dir));
        } else if inside && !line.is_empty() {
            dirs.push(PathBuf::from(line.split(" (framework directory)").next().unwrap_or(line)));
        }
    }
    (dirs, gone)
}

/// The directories in which the C compiler with `args` searches for headers, in their order, and those that it skips
/// because they are not there.
pub(super) fn search_list(
    tools: &Tools,
    args: &[String],
    sysroot: &Path,
    cwd: &Path,
) -> Res<(Vec<PathBuf>, Vec<PathBuf>)> {
    let (args, cwd) = (args.to_vec(), cwd.to_path_buf());
    let key = format!("list {}\n{}", cwd.display(), args.join("\n"));
    let text = asked(key, tools, sysroot, move |tools, _| search(tools, &args, &cwd))?;
    Ok((searched(&text, '+'), searched(&text, '-')))
}

/// The directories with this mark in what [`search`] gives.
fn searched(text: &str, mark: char) -> Vec<PathBuf> {
    text.lines().filter_map(|line| line.strip_prefix(mark)).map(PathBuf::from).collect()
}

/// What [`search_list`] says: a line for each directory, with `+` before one that is searched and `-` before one that is not
/// there.
fn search(tools: &Tools, args: &[String], cwd: &Path) -> Res<String> {
    memo(format!("search {}\n{}", cwd.display(), args.join("\n")), || {
        let mut probe = args.to_vec();
        probe.extend(["-E", "-v", "-x", "c", "-"].map(str::to_owned));
        let (dirs, gone) = search_dirs(&text(&run(tools, &probe, None, cwd)?));
        if dirs.is_empty() {
            return Err(format!("'{} {}' reports no include search list", tools.cc, probe.join(" ")));
        }
        let lines =
            |dirs: Vec<PathBuf>, mark: char| dirs.into_iter().map(move |dir| format!("{mark}{}", dir.display()));
        Ok(lines(dirs, '+').chain(lines(gone, '-')).collect::<Vec<_>>().join("\n"))
    })
}

/// Each directory that the compiler searches for headers outside the toolchain and the project, with every file in it
/// (`searchDirsHash`).
fn search_dirs_hash(tools: &Tools, args: &[String], sysroot: &Path, cwd: &Path) -> Res<String> {
    let dirs = searched(&search(tools, args, cwd)?, '+');
    let mut text = String::new();
    for dir in dirs.iter().filter(|dir| is_hashed(dir, sysroot, cwd)) {
        text.push_str(&format!("{}\t{}\n", dir.display(), tree_hash(dir)?));
    }
    Ok(text)
}

/// Whether the identity of a compile holds every file below this directory of its search list: one outside the
/// toolchain and the project.
pub(super) fn is_hashed(dir: &Path, sysroot: &Path, cwd: &Path) -> bool {
    !is_under(dir, sysroot) && !is_under(dir, cwd)
}

/// The macros that the compiler predefines for `args` without its `-D` and `-U` (`computeMacrosHash`).
fn macros(tools: &Tools, args: &[String], cwd: &Path) -> Res<String> {
    let mut kept = Vec::new();
    let mut skip = false;
    for arg in args {
        if std::mem::take(&mut skip) {
            continue;
        }
        if arg == "-D" || arg == "-U" {
            skip = true;
        } else if !arg.starts_with("-D") && !arg.starts_with("-U") {
            kept.push(arg.clone());
        }
    }
    kept.extend(["-dM", "-E", "-x", "c", "-"].map(str::to_owned));
    let output = run(tools, &kept, None, cwd)?;
    if !output.status.success() {
        return Err(format!("'{} {}' exited with {}", tools.cc, kept.join(" "), output.status));
    }
    let mut lines: Vec<String> =
        String::from_utf8_lossy(&output.stdout).lines().filter(|l| !l.is_empty()).map(str::to_owned).collect();
    lines.sort();
    Ok(lines.join("\n"))
}

/// The hash of a library file that a link reads: its bytes, and for a linker script, those of each absolute path it
/// names (`linkInputHash`).
fn link_input_hash(file: &Path) -> Res<String> {
    let mut text = file_hash(file)?;
    let mut head = vec![0u8; 4096];
    let read = std::fs::File::open(file).and_then(|mut from| from.read(&mut head)).unwrap_or(0);
    if let Ok(script) = std::str::from_utf8(&head[..read])
        && !script.starts_with("\x7fELF")
        && !script.starts_with("!<arch>")
    {
        for word in script.replace(['(', ')'], " ").split_whitespace().filter(|word| word.starts_with('/')) {
            if Path::new(word).exists() {
                text.push_str(&format!("\n{word}\t{}", file_hash(Path::new(word))?));
            }
        }
    }
    Ok(text)
}

/// The files that a linker command reads outside the toolchain and the project: its absolute files, each `-l` library as
/// the linker finds it on the `-L` directories, and the names in each such directory (`linkInputsHash`).
fn link_inputs_hash(argv: &[String], sysroot: &Path, input: &Path, cwd: &Path) -> Res<String> {
    let outside =
        |path: &Path| path != input && !is_under(path, input) && !is_under(path, sysroot) && !is_under(path, cwd);
    let (mut dirs, mut libs, mut files) = (Vec::new(), Vec::new(), Vec::new());
    let mut at = 1;
    while at < argv.len() {
        let arg = &argv[at];
        if (arg == "-L" || arg == "-l") && at + 1 < argv.len() {
            if arg == "-L" {
                dirs.push(PathBuf::from(&argv[at + 1]))
            } else {
                libs.push(argv[at + 1].clone())
            }
            at += 2;
            continue;
        }
        if let Some(dir) = arg.strip_prefix("-L").filter(|dir| !dir.is_empty()) {
            dirs.push(PathBuf::from(dir));
        } else if let Some(lib) = arg.strip_prefix("-l").filter(|lib| !lib.is_empty()) {
            libs.push(lib.to_owned());
        } else if arg.starts_with('/') && is_file(Path::new(arg)) {
            files.push(PathBuf::from(arg));
        }
        at += 1;
    }
    let mut text = String::new();
    for file in files.iter().filter(|file| outside(file)) {
        text.push_str(&format!("{}\t{}\n", file.display(), link_input_hash(file)?));
    }
    for dir in dirs.iter().filter(|dir| outside(dir)) {
        if !dir.is_dir() {
            continue;
        }
        let mut names: Vec<String> = std::fs::read_dir(dir)
            .map(|entries| entries.flatten().map(|entry| entry.file_name().to_string_lossy().into_owned()).collect())
            .unwrap_or_default();
        names.sort();
        text.push_str(&format!("{}: {}\n", dir.display(), names.join("\n")));
    }
    for lib in &libs {
        let names = match lib.strip_prefix(':') {
            Some(file) => vec![file.to_owned()],
            None => vec![format!("lib{lib}.so"), format!("lib{lib}.a")],
        };
        let found = dirs.iter().find_map(|dir| names.iter().map(|name| dir.join(name)).find(|path| path.exists()));
        match found {
            Some(path) if outside(&path) => {
                text.push_str(&format!("-l{lib}: {}\t{}\n", path.display(), link_input_hash(&path)?))
            }
            Some(_) => {}
            None => text.push_str(&format!("-l{lib}: not found\n")),
        }
    }
    Ok(text)
}

/// What a C compiler or a linker is: the hash of all that its identity holds, and the files of the programs that it runs
/// and the plugins that they load, the driver first.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) struct Identity {
    pub hash: String,
    pub tools: Vec<PathBuf>,
}

impl Identity {
    fn text(&self) -> String {
        std::iter::once(self.hash.clone())
            .chain(self.tools.iter().map(|tool| tool.display().to_string()))
            .collect::<Vec<_>>()
            .join("\n")
    }

    fn of(text: &str) -> Self {
        let mut lines = text.split('\n');
        let hash = lines.next().unwrap_or_default().to_owned();
        Self { hash, tools: lines.map(PathBuf::from).collect() }
    }
}

fn driver_file(tools: &Tools) -> Res<PathBuf> {
    find_program(&tools.cc).ok_or_else(|| format!("cannot tell which file the driver '{}' runs", tools.cc))
}

/// The identity of the C compiler for a compile of C with `args`, all but its input and output files
/// (`computeCompilerHash` and `computeMacrosHash`).
pub(super) fn compiler(tools: &Tools, args: &[String], sysroot: &Path, cwd: &Path) -> Res<Identity> {
    let (key, find) = compiler_question(args, cwd);
    Ok(Identity::of(&asked(key, tools, sysroot, move |tools, sysroot| find(tools, sysroot))?))
}

/// The question of [`compiler`], and how its answer is found.
fn compiler_question(args: &[String], cwd: &Path) -> (String, Find) {
    let key = format!("compiler {}\n{}", cwd.display(), args.join("\n"));
    let (args, cwd) = (args.to_vec(), cwd.to_path_buf());
    let find = move |tools: &Tools, sysroot: &Path| -> Res<String> {
        let (args, cwd) = (&args[..], &*cwd);
        let mut text = driver_hash(tools, cwd)?;
        let mut found = vec![driver_file(tools)?];
        let mut probe = args.to_vec();
        probe.extend(["-x", "c", "-c", "-"].map(str::to_owned));
        let roots = [(sysroot.display().to_string(), "<sysroot>")];
        for (argv, args) in driver_commands(tools, &probe, &roots, cwd)? {
            text.push_str(&format!("\ncommand\n{}", command_hash(tools, &argv, &args, &mut found)?));
        }
        text.push_str(&format!("\nheaders\n{}", search_dirs_hash(tools, args, sysroot, cwd)?));
        text.push_str(&format!("\nmacros\n{}", macros(tools, args, cwd)?));
        Ok(Identity { hash: hex(&Sha256::digest(text.as_bytes())), tools: found }.text())
    };
    (key, Arc::new(find))
}

/// The identity of what the driver runs to link with `opts`, all of the link's arguments but its inputs and output
/// (`computeLinkerHash`).
pub(super) fn linker(tools: &Tools, opts: &[String], sysroot: &Path, cwd: &Path) -> Res<Identity> {
    let (key, find) = linker_question(opts, cwd);
    Ok(Identity::of(&asked(key, tools, sysroot, move |tools, sysroot| find(tools, sysroot))?))
}

/// The question of [`linker`], and how its answer is found.
fn linker_question(opts: &[String], cwd: &Path) -> (String, Find) {
    let key = format!("linker {}\n{}", cwd.display(), opts.join("\n"));
    let (opts, cwd) = (opts.to_vec(), cwd.to_path_buf());
    let find = move |tools: &Tools, sysroot: &Path| -> Res<String> {
        let (opts, cwd) = (&opts[..], &*cwd);
        let input = probe_dir()?.join("input.o");
        if !input.exists() {
            std::fs::write(&input, b"").map_err(|error| format!("failed to make '{}': {error}", input.display()))?;
        }
        let mut text = driver_hash(tools, cwd)?;
        let mut found = vec![driver_file(tools)?];
        let mut probe = opts.to_vec();
        probe.push(input.display().to_string());
        let roots = [(input.display().to_string(), "<input>"), (sysroot.display().to_string(), "<sysroot>")];
        for (argv, args) in driver_commands(tools, &probe, &roots, cwd)? {
            text.push_str(&format!("\ncommand\n{}", command_hash(tools, &argv, &args, &mut found)?));
            text.push_str(&format!("\ninputs\n{}", link_inputs_hash(&argv, sysroot, &input, cwd)?));
            let is_collect2 = Path::new(&argv[0]).file_name().is_some_and(|name| name == "collect2");
            if is_collect2 {
                for (role, file) in collect2_linkers(tools, opts, &argv, cwd)? {
                    text.push_str(&format!("\n{role}\t{}", program_hash(tools, &file)?));
                    found.push(file);
                }
            }
        }
        Ok(Identity { hash: hex(&Sha256::digest(text.as_bytes())), tools: found }.text())
    };
    (key, Arc::new(find))
}

/// Begins to find what the C compiler is for compiles with each of `compiles`, and what the linker is for links with each
/// of `links`, each on a thread of its own, beside what comes next ([`compiler`], [`linker`]).
pub(super) fn begin(tools: &Tools, compiles: &[Vec<String>], links: &[Vec<String>], sysroot: &Path, cwd: &Path) {
    let compiles = compiles.iter().map(|args| compiler_question(args, cwd));
    beside(compiles.chain(links.iter().map(|opts| linker_question(opts, cwd))).collect(), tools, sysroot);
}

/// Whether the file starts as machine code does: ELF, Mach-O (of one architecture or of several) or PE
/// (`isMachineCodeProgram`). A file that can not be read is not.
///
/// The bytes at the start are read once for each real path ([`Found`]), and the file is stamped before they are read.
/// A tool that is written anew while the build runs is then one that [`replaced`] names, and the engine keeps no record of
/// a step that ended after that, so the answer that is held here can not keep a stale one.
fn is_machine_code(file: &Path) -> bool {
    let path = real(file);
    let here = here();
    let mut held = locked(&here.is_code);
    if let Some(known) = held.get(&path) {
        return *known;
    }
    stamp(file);
    stamp(&path);
    LOOKS.fetch_add(1, Relaxed);
    const MAGICS: [&[u8]; 6] =
        [b"\x7fELF", b"\xcf\xfa\xed\xfe", b"\xce\xfa\xed\xfe", b"\xca\xfe\xba\xbe", b"\xca\xfe\xba\xbf", b"MZ"];
    let mut head = [0u8; 4];
    let read = std::fs::File::open(&path).and_then(|mut from| from.read(&mut head)).unwrap_or(0);
    let is = MAGICS.iter().any(|magic| head[..read].starts_with(magic));
    held.insert(path, is);
    is
}

/// Why no record can hold what these tools of a step run and read, where that is so (`Internal.nativeReuse`): one of
/// them is no machine code and is not the toolchain's own, a script. The programs that a script runs and the files that it
/// reads are in its text alone, and nothing here reads that text as the shell does. The output of such a step is made in
/// each build.
pub(super) fn script(found: &[PathBuf], tools: &Tools, sysroot: &Path) -> Option<String> {
    let (key, found) = (format!("script {found:?}"), found.to_vec());
    let is_none = asked(key, tools, sysroot, move |_, sysroot| {
        match found.iter().find(|tool| !is_machine_code(tool) && !is_under(tool, sysroot)) {
            None => Ok(String::new()),
            Some(script) => Err(format!(
                "'{}' is a script outside the toolchain, and nobody can tell what it runs or reads",
                script.display()
            )),
        }
    });
    is_none.err()
}

#[cfg(test)]
mod tests {
    use super::{Find, Found, HERE, Res, Tools, beside_in, driver_file, locked, memo, program_hash, replaced, script};
    use crate::toolchain::stamp_of;
    use std::fs;
    use std::path::{Path, PathBuf};
    use std::sync::atomic::{AtomicUsize, Ordering::SeqCst};
    use std::sync::{Arc, Mutex};
    use std::time::{Duration, Instant};

    /// What a test does once, right after the bytes of this file were read for their digest ([`after_read`]).
    type AfterRead = (PathBuf, Box<dyn FnOnce() + Send>);
    static AFTER_READ: Mutex<Option<AfterRead>> = Mutex::new(None);

    /// Does what a test asked for right after the bytes of this file were read, on the thread that read them.
    pub(super) fn after_read(file: &Path) {
        let mut held = locked(&AFTER_READ);
        if held.as_ref().is_some_and(|(of, _)| of == file) {
            let (_, then) = held.take().expect("it is there");
            drop(held);
            then();
        }
    }

    /// A directory of this test's own, with the files it names.
    fn dir(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("leanplug-cc-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    fn tools() -> Tools {
        Tools {
            cc: "cc".to_owned(),
            cc_flags: Vec::new(),
            link_flags: Vec::new(),
            include_dir: PathBuf::new(),
            lean_lib_dir: PathBuf::new(),
            env: Vec::new(),
        }
    }

    /// Waits until a thread beside has begun to find the answer to `key` in `found`.
    fn begun(found: &Found, key: &str) {
        let until = std::time::Instant::now() + std::time::Duration::from_secs(20);
        while !locked(&found.memo).contains_key(key) {
            assert!(std::time::Instant::now() < until, "the thread beside finds nothing where the run keeps it");
            std::thread::yield_now();
        }
    }

    /// A program that is exchanged right after a thread beside read its bytes is one whose stamp from before that read is
    /// kept where the thread keeps what it finds, as the run keeps it. So [`replaced`] names it, and the engine keeps no
    /// record of a step that ran another program than its identity says.
    #[test]
    fn a_program_exchanged_while_a_thread_beside_reads_it_is_named() {
        let dir = dir("beside");
        let (program, other) = (dir.join("tool"), dir.join("other"));
        fs::write(&program, b"\x7fELF one").unwrap();
        fs::write(&other, b"\x7fELF two").unwrap();
        let program = program.canonicalize().unwrap();
        let exchanged = program.clone();
        *locked(&AFTER_READ) = Some((program.clone(), Box::new(move || fs::rename(&other, &exchanged).unwrap())));
        // What this test alone goes by, as the run goes by its own.
        let found = Arc::new(Found::default());
        let of = program.clone();
        let find: Find = Arc::new(move |tools: &Tools, _: &Path| program_hash(tools, &of));
        beside_in(&found, vec![("the program".to_owned(), find)], &tools(), &dir);
        begun(&found, "the program");
        // A module that asks waits for the answer of the thread, and does not find it itself.
        HERE.set(found.clone());
        let answer = memo("the program".to_owned(), || Err("the module found it itself".to_owned()));
        HERE.set(Arc::default());
        assert!(answer.is_ok(), "{answer:?}");
        assert!(locked(&AFTER_READ).is_none(), "nobody read the program");
        let then = locked(&found.stamps).iter().find(|(file, _)| *file == program).map(|(_, then)| *then);
        assert!(then.is_some(), "the thread beside kept no stamp of the program where the run keeps them");
        assert_ne!(then.flatten(), stamp_of(&program), "the stamp was taken after the bytes were read");
        let _ = fs::remove_dir_all(&dir);
    }

    /// Where a thread beside can not tell what the C compiler is, a module that asks gets the words that it would have
    /// found itself.
    #[test]
    fn a_module_gets_the_words_of_a_thread_beside_that_failed() {
        let tools = Tools { cc: "a-driver-that-is-nowhere".to_owned(), ..tools() };
        let fails: Find = Arc::new(|tools: &Tools, _: &Path| driver_file(tools).map(|file| file.display().to_string()));
        let found = Arc::new(Found::default());
        beside_in(&found, vec![("fails".to_owned(), fails.clone())], &tools, Path::new("/"));
        begun(&found, "fails");
        HERE.set(found.clone());
        let words = memo("fails".to_owned(), || Err("the module found it itself".to_owned()));
        HERE.set(Arc::default());
        assert!(words.is_err(), "{words:?}");
        assert_eq!(words, fails(&tools, Path::new("/")));
    }

    /// How many threads ask one key at once in the tests of [`memo`].
    const ASKERS: usize = 8;

    /// Has [`ASKERS`] threads ask one key of `found` at once, and gives what each got, or the words of its panic. `find`
    /// gets the count of the threads that asked so far. A thread that has no answer after 20 s fails the test.
    fn ask_together(
        found: &Arc<Found>,
        find: impl Fn(&AtomicUsize) -> Res<String> + Send + Sync + 'static,
    ) -> Vec<Result<Res<String>, String>> {
        let (asked, find) = (Arc::new(AtomicUsize::new(0)), Arc::new(find));
        let (to, from) = std::sync::mpsc::channel();
        for _ in 0..ASKERS {
            let (found, asked, find, to) = (found.clone(), asked.clone(), find.clone(), to.clone());
            std::thread::spawn(move || {
                HERE.set(found);
                let got = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| {
                    asked.fetch_add(1, SeqCst);
                    memo("the key".to_owned(), || find(&asked))
                }));
                let said = |panic: Box<dyn std::any::Any + Send>| {
                    panic.downcast_ref::<&str>().map_or_else(|| "a panic".to_owned(), |words| (*words).to_owned())
                };
                let _ = to.send(got.map_err(said));
            });
        }
        let got = (0..ASKERS).map(|_| from.recv_timeout(Duration::from_secs(20)));
        got.map(|got| got.expect("a thread that asked has no answer after 20 s")).collect()
    }

    /// Waits until all [`ASKERS`] threads have asked, and a while longer, so that those that wait for this finding do so.
    fn all_asked(asked: &AtomicUsize) {
        let until = Instant::now() + Duration::from_secs(20);
        while asked.load(SeqCst) < ASKERS {
            assert!(Instant::now() < until, "not all threads asked");
            std::thread::yield_now();
        }
        std::thread::sleep(Duration::from_millis(100));
    }

    /// Threads that ask one key while its answer is being found wait for that finding, and all get its words: the answer
    /// is found once.
    #[test]
    fn threads_that_ask_one_key_at_once_get_one_finding() {
        let found = Arc::new(Found::default());
        let finds = Arc::new(AtomicUsize::new(0));
        let counted = finds.clone();
        let got = ask_together(&found, move |asked| {
            let at = counted.fetch_add(1, SeqCst) + 1;
            all_asked(asked);
            Err(format!("the words of finding {at}"))
        });
        assert_eq!(finds.load(SeqCst), 1, "the answer was found more than once: {got:?}");
        assert!(got.iter().all(|got| *got == Ok(Err("the words of finding 1".to_owned()))), "{got:?}");
    }

    /// Where the thread that finds an answer panics while others wait for it, nobody waits for ever: the next one finds
    /// it anew, and the others get that answer.
    #[test]
    fn a_finding_that_panics_leaves_nobody_waiting() {
        let found = Arc::new(Found::default());
        let finds = Arc::new(AtomicUsize::new(0));
        let counted = finds.clone();
        let got = ask_together(&found, move |asked| {
            if counted.fetch_add(1, SeqCst) == 0 {
                all_asked(asked);
                panic!("the first finding fails");
            }
            Ok("the second finding".to_owned())
        });
        assert_eq!(finds.load(SeqCst), 2, "{got:?}");
        assert_eq!(got.iter().filter(|got| **got == Err("the first finding fails".to_owned())).count(), 1, "{got:?}");
        let second = Ok(Ok("the second finding".to_owned()));
        assert_eq!(got.iter().filter(|got| **got == second).count(), ASKERS - 1, "{got:?}");
    }

    /// A tool that a script takes the place of while the build runs is one that [`replaced`] names, so the engine keeps
    /// no record of a step that ended after it, and the next run reads the file anew. That is what lets the answer be
    /// held for the run.
    #[test]
    fn a_tool_that_a_script_takes_the_place_of_is_named() {
        let dir = dir("replaced");
        let tools = tools();
        let tool = dir.join("cc");
        fs::write(&tool, b"\x7fELFand more").unwrap();
        assert_eq!(
            script(std::slice::from_ref(&tool), &tools, &dir.join("elsewhere")),
            None,
            "machine code is no script"
        );
        assert!(!replaced().is_some_and(|file| file == tool), "nothing changed yet");
        fs::write(&tool, b"#!/bin/sh\nexec cc \"$@\"\n").unwrap();
        assert_eq!(
            script(std::slice::from_ref(&tool), &tools, &dir.join("elsewhere")),
            None,
            "the answer of this run stays"
        );
        assert_eq!(replaced(), Some(tool.canonicalize().unwrap()), "the tool that changed is not named");
        let _ = fs::remove_dir_all(&dir);
    }
}
