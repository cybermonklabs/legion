//! What Lake knows of a project. `lakeside`, a small program in Lean, loads the project as `lake` does and says it once for each
//! run (`programs/lakeside.lean`). It also reads the imports of a source, by Lean's own reader.

use crate::digests::Digests;
use crate::toolchain::Files;
use incremental::{Error, On, Result};
use serde::Deserialize;
use serde::de::DeserializeOwned;
use serde_json::{Value, json};
use sha2::{Digest as _, Sha256};
use std::collections::HashMap;
use std::io::{BufRead, BufReader, Read as _, Write};
use std::os::fd::{AsRawFd as _, FromRawFd as _, OwnedFd};
use std::path::{Component, Path, PathBuf};
use std::process::{Child, ChildStdin, ChildStdout, Command, Stdio};
use std::sync::{Mutex, PoisonError};
use std::thread::JoinHandle;

/// The version of the toolchain's list of modules that this reads.
const GRAPH: u32 = 2;

/// An import line of a module.
#[derive(Clone, Debug, PartialEq, Eq, Deserialize)]
pub struct Import {
    /// The module.
    pub module: String,
    /// `import all`.
    #[serde(default)]
    pub all: bool,
    /// `public import`.
    #[serde(default)]
    pub public: bool,
    /// `meta import`.
    #[serde(default)]
    pub meta: bool,
}

/// What the start of a source says.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Header {
    /// The SHA-256 of the text.
    pub sha256: String,
    /// Its size.
    pub size: u64,
    /// Whether it has the `module` header.
    pub is_module: bool,
    /// Its imports in the order in which they are written, with those that Lean adds.
    pub imports: Vec<Import>,
}

/// A library, with what all its modules share.
#[derive(Clone, Debug, Default, Deserialize)]
#[allow(missing_docs)]
pub struct Lib {
    pub package: String,
    pub name: String,
    /// Whether it is one of the project's own.
    pub project: bool,
    pub package_dir: PathBuf,
    pub package_id: Option<String>,
    pub lib_dir: PathBuf,
    pub ir_dir: PathBuf,
    /// Where a compile writes before its files go to their places.
    pub stages: PathBuf,
    pub lean_args: Vec<String>,
    pub options: Value,
    pub in_server: bool,
    pub elab_in_server: bool,
    pub postpone_compile: bool,
    /// Why its modules can not be compiled here as Lake does.
    pub unsupported: Option<String>,
    /// Each file and directory of its `needs`, with whether it is a directory. Only native code reads them without a
    /// record that says so.
    #[serde(default)]
    pub needs: Vec<(PathBuf, bool)>,
    /// What identifies a compile, without what the source and the imports decide.
    pub identity: Value,
    pub identity_flags: Vec<String>,
    pub identity_flags_module: Vec<String>,
    /// What stands before the name in the values of its modules.
    #[serde(default)]
    pub before: Before,
    /// Its native code.
    #[serde(default)]
    pub native: crate::native::Lib,
}

/// What stands before the name in the values of a library's modules ([`Module::formed`]).
#[derive(Clone, Debug, Default, Deserialize)]
#[allow(missing_docs)]
pub struct Before {
    pub source: String,
    pub source_name: String,
    pub dynlib: String,
}

/// A module that a build could reach.
#[derive(Clone, Debug, Default, PartialEq, Eq, Deserialize)]
#[allow(missing_docs)]
pub struct Module {
    pub name: String,
    /// Its library, by the place in [`Project::libs`].
    pub lib: usize,
    pub components: Value,
    /// Its path below a directory of outputs, without an ending.
    pub path: String,
    pub source: PathBuf,
    /// The source as the compiler gets it.
    pub source_name: String,
    /// Why nobody can say in which library a build takes it.
    pub clash: Option<String>,
    /// Whether several packages have a module of this name.
    pub several: bool,
    /// The name of its own shared library (`Module.dynlibName`).
    #[serde(default)]
    pub dynlib: String,
}

impl Module {
    /// The module with this name in the library at the place `lib`, where Lake forms its values as this does. `lakeside` finds
    /// that out for each module: it forms them as Lake and as this does (`formed`), so both have to do the same with the texts.
    fn formed(name: &str, lib: usize, before: &Before) -> Self {
        let path = name.replace('.', "/");
        Self {
            name: name.to_owned(),
            lib,
            components: name.split('.').collect(),
            source: format!("{}{path}.lean", before.source).into(),
            source_name: format!("{}{path}.lean", before.source_name),
            clash: None,
            several: false,
            dynlib: before.dynlib.clone() + &name.replace('_', "__").replace('.', "_"),
            path,
        }
    }

    /// The modules of these lines (`linesOf` in `lakeside`). A module with an empty line is the next one of `whole`.
    fn of_lines(lines: &str, whole: Vec<Self>, libs: &[Lib]) -> Option<Vec<Self>> {
        let mut whole = whole.into_iter();
        let mut of = |line: &str| {
            if line.is_empty() {
                return whole.next();
            }
            let (name, lib) = line.split_once('\t')?;
            let lib = lib.parse().ok()?;
            Some(Self::formed(name, lib, &libs.get(lib)?.before))
        };
        let mut modules = Vec::new();
        for line in lines.split_inclusive('\n') {
            modules.push(of(line.strip_suffix('\n')?)?);
        }
        whole.next().is_none().then_some(modules)
    }
}

/// The names that a library takes for its own modules, whether or not their files are there.
#[derive(Clone, Debug, Deserialize)]
pub struct Claim {
    /// The directory of its sources.
    dir: PathBuf,
    roots: Vec<String>,
    globs: Vec<(String, String)>,
}

impl Claim {
    /// Whether an import of `name` is one of this library's modules (`Lake.LeanLib.isBuildableModule`).
    pub fn has(&self, name: &str) -> bool {
        let is_below = |of: &str, name: &str| name.strip_prefix(of).is_some_and(|rest| rest.starts_with('.'));
        let globs = |name: &str| {
            self.globs.iter().any(|(kind, of)| match kind.as_str() {
                "one" => of == name,
                "below" => is_below(of, name),
                _ => of == name || is_below(of, name),
            })
        };
        globs(name) || self.roots.iter().any(|root| (root == name || is_below(root, name)) && globs(root))
    }
}

/// A module of the toolchain.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct OfToolchain {
    /// Its name.
    pub name: String,
    /// Whether it has the `module` header.
    pub is_module: bool,
    /// Its imports.
    pub imports: Vec<Import>,
}

#[derive(Deserialize)]
struct Loaded {
    root: PathBuf,
    lean: PathBuf,
    sysroot: PathBuf,
    githash: String,
    lean_path: String,
    env: Vec<(String, String)>,
    compiler_digest: String,
    core_contrib_digest: String,
    runtime_digest: Option<String>,
    runtime_stamps: Option<PathBuf>,
    toolchain_digest: String,
    toolchain_files: Option<String>,
    toolchain_graph: PathBuf,
    toolchain_graph_sha256: String,
    places: Vec<(String, String)>,
    targets: Vec<String>,
    others: Vec<String>,
    programs: Vec<String>,
    claims: Vec<Claim>,
    libs: Vec<Lib>,
    modules: Vec<Module>,
    #[serde(default)]
    native: Option<crate::native::Tools>,
    /// The texts that stand behind the line of the reply, each by its name with its size.
    #[serde(default)]
    behind: Vec<(String, usize)>,
}

/// A project as Lake loads it.
#[derive(Default)]
#[allow(missing_docs)]
pub struct Project {
    pub root: PathBuf,
    /// The compiler.
    pub lean: PathBuf,
    pub sysroot: PathBuf,
    pub githash: String,
    pub lean_path: String,
    /// The environment of a compile, without `LEAN_PATH`.
    pub env: Vec<(String, String)>,
    pub compiler_digest: String,
    pub core_contrib_digest: String,
    pub runtime_digest: Option<String>,
    pub runtime_stamps: Option<PathBuf>,
    /// The digest of all that the toolchain has ([`Files::name`]).
    pub toolchain_digest: String,
    /// Its files.
    pub toolchain_files: Files,
    /// The toolchain's modules.
    pub toolchain: Vec<OfToolchain>,
    /// Directories of outputs by a name, from the root.
    pub places: Vec<(String, String)>,
    /// What a build without a target builds.
    pub targets: Vec<String>,
    /// What such a build makes beside modules.
    pub others: Vec<String>,
    /// The roots of programs that are in no library.
    pub programs: Vec<String>,
    /// Which names the libraries take for their own.
    pub claims: Vec<Claim>,
    pub libs: Vec<Lib>,
    pub modules: Vec<Module>,
    /// What the native compiles and links use.
    pub native: Option<crate::native::Tools>,
    /// What was read of the files that many compiles and steps use.
    pub(crate) digests: Digests,
    names: HashMap<String, usize>,
    side: Mutex<Option<Side>>,
    ending: Mutex<Option<Ending>>,
}

/// The program `lakeside`, until [`Project::wait_for_lakeside`].
struct Side {
    child: Child,
    to: Option<ChildStdin>,
    from: BufReader<ChildStdout>,
}

/// `lakeside` after [`Project::end_lakeside`]: the thread that waits for its end, and a handle of the process itself
/// (`pidfd_open`), where the kernel gives one. Unlike its number, the handle never names another process.
struct Ending {
    thread: JoinHandle<()>,
    handle: Option<OwnedFd>,
}

impl Side {
    fn ask<T: DeserializeOwned>(&mut self, request: &Value) -> Result<T> {
        #[derive(Deserialize)]
        struct Failed {
            error: String,
        }
        let gone = || Error::new("lakeside ended before it answered");
        writeln!(self.to.as_mut().ok_or_else(gone)?, "{request}").map_err(|_| gone())?;
        let mut line = String::new();
        if self.from.read_line(&mut line).map_err(|_| gone())? == 0 {
            return Err(gone());
        }
        if line.starts_with("{\"error\":") {
            let failed: Failed = serde_json::from_str(&line)
                .map_err(|error| Error::new(format!("lakeside gave no reply that can be read: {error}")))?;
            return Err(Error::new(failed.error));
        }
        serde_json::from_str(&line)
            .map_err(|error| Error::new(format!("lakeside gave no reply that can be read: {error}")))
    }

    /// A text of so many bytes that stands behind the line of a reply.
    fn text(&mut self, size: usize) -> Result<String> {
        let mut text = vec![0; size];
        self.from.read_exact(&mut text).map_err(|_| Error::new("lakeside ended before it answered"))?;
        String::from_utf8(text).map_err(|_| Error::new("lakeside gave no text that can be read"))
    }
}

impl Drop for Side {
    fn drop(&mut self) {
        // It has answered, or nobody reads any more what it still writes, and then it would never come to its end.
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

/// These bytes in hexadecimal.
pub fn hex(bytes: &[u8]) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    bytes.iter().flat_map(|byte| [byte >> 4, byte & 15]).map(|digit| char::from(DIGITS[usize::from(digit)])).collect()
}

/// The SHA-256 of these bytes, as Lean writes it.
pub fn sha256(bytes: &[u8]) -> String {
    hex(&Sha256::digest(bytes))
}

/// One import as the lists of modules have it: its flags, a colon and its name.
pub fn import_of(text: &str) -> Option<Import> {
    let (flags, module) = text.split_once(':')?;
    let is_known = flags == "-" || !flags.is_empty() && flags.chars().all(|flag| "apm".contains(flag));
    is_known.then(|| Import {
        module: module.to_owned(),
        all: flags.contains('a'),
        public: flags.contains('p'),
        meta: flags.contains('m'),
    })
}

/// The text of an import in such a list.
pub fn text_of(import: &Import) -> String {
    let flags = [(import.all, 'a'), (import.public, 'p'), (import.meta, 'm')];
    let flags: String = flags.iter().filter(|(is, _)| *is).map(|(_, flag)| flag).collect();
    format!("{}:{}", if flags.is_empty() { "-" } else { &flags }, import.module)
}

/// Lake joins the settings of a package (`buildDir`, `leanLibDir`, `irDir`) to its directory by their text, so a directory of
/// outputs can have `..` in its path. Each such directory of the libraries, and each place, is given by its text without `..`
/// where that leads to the same directory as the path itself. After a link it need not: the file system goes up from where the
/// link leads, and Lake writes the files there and reads some of them by the text, so it fails itself. Such a directory, one
/// outside the project, and one that goes through a link that leads nowhere are no places, and their library is not built here
/// ([`Lib::unsupported`]). A checkout beside this one would write the same files outside it, as it does with Lake.
fn settle(root: &Path, libs: &mut [Lib], places: &mut Vec<(String, String)>) {
    for lib in libs {
        let mut why = None;
        for dir in [&mut lib.lib_dir, &mut lib.ir_dir, &mut lib.stages, &mut lib.native.shared_file] {
            match settled(root, dir) {
                Ok(None) => {}
                Ok(Some(at)) => {
                    if below(root, &at).is_none() {
                        why.get_or_insert_with(|| outside(&at));
                    }
                    *dir = at;
                }
                Err(nowhere) => {
                    why.get_or_insert(nowhere);
                }
            }
        }
        if let Some(why) = why {
            lib.unsupported.get_or_insert_with(|| why.clone());
            lib.native.unsupported.get_or_insert(why);
        }
    }
    // A place outside the project, or one that leads nowhere, names no directory of a library that is built here.
    places.retain_mut(|(_, rel)| match settled(root, Path::new(rel)) {
        Ok(None) => true,
        Ok(Some(at)) => {
            let Some(path) = below(root, &at) else { return false };
            *rel = path;
            true
        }
        Err(_) => false,
    });
}

/// Why the files of a library are not made here, whose directory is outside the project.
fn outside(at: &Path) -> String {
    let why = "a checkout of it beside this one writes its files there too, and Lake overwrites them in turn";
    let keeps = "the engine keeps only files below the project";
    format!("the directory {} of its outputs is outside the project: {why}; {keeps}", at.display())
}

/// `path`, whole or from the root, by its text without `..`, or `None` where it has no `..`. An error where it goes through a
/// link that leads nowhere, or where its text leads elsewhere than the path itself.
fn settled(root: &Path, path: &Path) -> std::result::Result<Option<PathBuf>, String> {
    if !path.components().any(|part| part == Component::ParentDir) {
        return Ok(None);
    }
    let whole = root.join(path);
    let nowhere = || format!("its directory {} goes through a link that leads nowhere", whole.display());
    let (text, real) = (incremental::place::lexical(&whole), really(&whole).ok_or_else(nowhere)?);
    if really(&text).as_ref() != Some(&real) {
        let (at, by) = (real.display(), text.display());
        return Err(format!(
            "its directory {} has `..` after a link: Lake writes its files at {at}, and its importers read them at {by}",
            whole.display()
        ));
    }
    Ok(Some(text))
}

/// A path as the file system finds it, part by part: a link is followed, and `..` goes up from where the part before it really
/// is. Parts that are not there yet go by their text, since nothing below them is there either. `None` where a link leads
/// nowhere.
fn really(path: &Path) -> Option<PathBuf> {
    let mut at = PathBuf::new();
    for part in path.components() {
        match part {
            Component::CurDir => {}
            Component::ParentDir => {
                at.pop();
            }
            part => {
                at.push(part);
                if at.symlink_metadata().is_ok_and(|meta| meta.file_type().is_symlink()) {
                    at = std::fs::canonicalize(&at).ok()?;
                }
            }
        }
    }
    Some(at)
}

/// The path of `at` from the root, where it is below it.
fn below(root: &Path, at: &Path) -> Option<String> {
    let path = at.strip_prefix(root).ok()?;
    let is_below =
        path.components().next().is_some() && path.components().all(|part| matches!(part, Component::Normal(_)));
    is_below.then(|| path.display().to_string())
}

/// Reads the list of the toolchain's modules.
fn toolchain(file: &Path, sha: &str) -> Result<Vec<OfToolchain>> {
    let text = std::fs::read_to_string(file).on(file.display())?;
    let damaged = || Error::new(format!("{}: this is not the list that lakeside wrote", file.display()));
    let (first, rest) = text.split_once('\n').ok_or_else(damaged)?;
    if first != format!("lakeside toolchain {GRAPH} {sha}") || sha256(rest.as_bytes()) != sha {
        return Err(damaged());
    }
    let one = |line: &str| {
        let mut parts = line.split('\t');
        let (name, is_module) = (parts.next()?.to_owned(), parts.next()? == "1");
        Some(OfToolchain { name, is_module, imports: parts.map(import_of).collect::<Option<_>>()? })
    };
    rest.lines().map(|line| one(line).ok_or_else(damaged)).collect()
}

impl Project {
    /// A project of these modules, for a test.
    #[cfg(test)]
    pub(crate) fn of(modules: Vec<Module>) -> Self {
        let names = modules.iter().enumerate().map(|(at, module)| (module.name.clone(), at)).collect();
        Self { modules, names, ..Self::default() }
    }

    /// Loads the project at `root` with the program `lakeside`, which may keep files below `cache`.
    pub fn load(program: &Path, root: &Path, cache: &Path) -> Result<Self> {
        Self::load_as(&json!("short"), program, root, cache)
    }

    /// The same, where Lake's own values of each module come whole. A check compares the two.
    pub fn load_whole(program: &Path, root: &Path, cache: &Path) -> Result<Self> {
        Self::load_as(&Value::Null, program, root, cache)
    }

    fn load_as(what: &Value, program: &Path, root: &Path, cache: &Path) -> Result<Self> {
        std::fs::create_dir_all(cache).on(cache.display())?;
        let cache = cache.canonicalize().on(cache.display())?;
        let mut command = Command::new(program);
        command.arg(&cache).current_dir(root).stdin(Stdio::piped()).stdout(Stdio::piped());
        let mut child = command.spawn().on(program.display())?;
        let (to, from) = (child.stdin.take(), child.stdout.take().expect("it is a pipe"));
        let mut side = Side { child, to, from: BufReader::with_capacity(1 << 20, from) };
        let mut of: Loaded = side.ask(&json!({"load": what}))?;
        for (name, size) in std::mem::take(&mut of.behind) {
            let text = side.text(size)?;
            match name.as_str() {
                "modules" => {
                    let whole = std::mem::take(&mut of.modules);
                    let damaged = || Error::new("lakeside gave no list of modules that can be read");
                    of.modules = Module::of_lines(&text, whole, &of.libs).ok_or_else(damaged)?;
                }
                "toolchain_files" => of.toolchain_files = Some(text),
                _ => return Err(Error::new(format!("lakeside gave a text that nobody knows: {name}"))),
            }
        }
        settle(&of.root, &mut of.libs, &mut of.places);
        let names = of.modules.iter().enumerate().map(|(at, module)| (module.name.clone(), at)).collect();
        let toolchain_files = Files::find(&of.sysroot, of.toolchain_files.as_deref(), &cache)?;
        Ok(Self {
            toolchain: toolchain(&of.toolchain_graph, &of.toolchain_graph_sha256)?,
            toolchain_digest: toolchain_files.name(of.toolchain_digest),
            toolchain_files,
            root: of.root,
            lean: of.lean,
            sysroot: of.sysroot,
            githash: of.githash,
            lean_path: of.lean_path,
            env: of.env,
            compiler_digest: of.compiler_digest,
            core_contrib_digest: of.core_contrib_digest,
            runtime_digest: of.runtime_digest,
            runtime_stamps: of.runtime_stamps,
            places: of.places,
            targets: of.targets,
            others: of.others,
            programs: of.programs,
            claims: of.claims,
            libs: of.libs,
            native: of.native,
            modules: of.modules,
            digests: Digests::default(),
            names,
            side: Mutex::new(Some(side)),
            ending: Mutex::default(),
        })
    }

    /// Tells `lakeside` to end, which it does beside what comes next. Nothing can be asked of it after that. A thread of its
    /// own reads what it still writes and waits for it as soon as it ends. Else this program would have a child that ended
    /// and that nobody waited for, and the recorder, which buries the orphans of the work (`incremental_observer::mem::bury`),
    /// would meet that child after each native step and look through each process of the machine to pass it.
    pub fn end_lakeside(&self) {
        let Some(mut side) = self.side.lock().unwrap_or_else(PoisonError::into_inner).take() else { return };
        side.to = None;
        let pid = libc::pid_t::try_from(side.child.id()).unwrap_or(0);
        // SAFETY: a system call with numbers alone.
        let fd = unsafe { libc::syscall(libc::SYS_pidfd_open, pid, 0) };
        // SAFETY: a descriptor that the call above just gave, and that nothing else owns.
        let handle = i32::try_from(fd).ok().filter(|fd| *fd >= 0).map(|fd| unsafe { OwnedFd::from_raw_fd(fd) });
        let thread = std::thread::spawn(move || {
            let _ = std::io::copy(&mut side.from, &mut std::io::sink());
            let _ = side.child.wait();
        });
        *self.ending.lock().unwrap_or_else(PoisonError::into_inner) = Some(Ending { thread, handle });
    }

    /// Ends `lakeside` and waits for it, so that what it cost counts as this program's. One that still runs is ended, as
    /// [`Side`] ends one that is dropped.
    pub fn wait_for_lakeside(&self) {
        drop(self.side.lock().unwrap_or_else(PoisonError::into_inner).take());
        let Some(Ending { thread, handle }) = self.ending.lock().unwrap_or_else(PoisonError::into_inner).take() else {
            return;
        };
        if let Some(handle) = handle.filter(|_| !thread.is_finished()) {
            let none = std::ptr::null::<libc::siginfo_t>();
            // SAFETY: the handle is open; after the wait the kernel refuses the signal instead of giving it to another process.
            unsafe { libc::syscall(libc::SYS_pidfd_send_signal, handle.as_raw_fd(), libc::SIGKILL, none, 0) };
        }
        let _ = thread.join();
    }

    /// The place of the module with this name in [`Project::modules`].
    pub fn module(&self, name: &str) -> Option<usize> {
        self.names.get(name).copied()
    }

    /// Whether some library has a module of this name, and its source is there.
    pub fn has(&self, name: &str) -> bool {
        let source = name.replace('.', "/") + ".lean";
        self.module(name).is_some()
            || self.claims.iter().any(|claim| claim.has(name) && self.root.join(&claim.dir).join(&source).is_file())
    }

    /// The library of a module.
    pub fn lib(&self, module: &Module) -> &Lib {
        &self.libs[module.lib]
    }

    /// `path` from the root, or whole where it is not below it.
    pub fn name<'a>(&self, path: &'a Path) -> &'a Path {
        path.strip_prefix(&self.root).unwrap_or(path)
    }

    /// What the start of each of these sources says, or why Lean can not read it.
    pub fn headers(&self, sources: &[&Path]) -> Result<Vec<std::result::Result<Header, String>>> {
        #[derive(Deserialize)]
        struct One {
            error: Option<String>,
            #[serde(default)]
            sha256: String,
            #[serde(default)]
            size: u64,
            #[serde(default)]
            module: bool,
            #[serde(default)]
            imports: Vec<Import>,
        }
        #[derive(Deserialize)]
        struct All {
            headers: Vec<One>,
        }
        if sources.is_empty() {
            return Ok(Vec::new());
        }
        let mut side = self.side.lock().unwrap_or_else(PoisonError::into_inner);
        let side = side.as_mut().ok_or_else(|| Error::new("lakeside has ended"))?;
        let all: All = side.ask(&json!({"headers": sources}))?;
        if all.headers.len() != sources.len() {
            return Err(Error::new("lakeside did not answer for each source"));
        }
        let one = |one: One| match one.error {
            Some(error) => Err(error),
            None => Ok(Header { sha256: one.sha256, size: one.size, is_module: one.module, imports: one.imports }),
        };
        Ok(all.headers.into_iter().map(one).collect())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::mpsc::channel;
    use std::time::Duration;

    /// `yes` says without end what no project is, and does not look at its input.
    #[test]
    fn a_program_that_still_writes_after_an_error_holds_nobody_up() {
        let cache = std::env::temp_dir().join(format!("leanplug-writes-{}", std::process::id()));
        let (says, end) = channel();
        let of = cache.clone();
        std::thread::spawn(move || says.send(Project::load(Path::new("yes"), &of, &of).map(drop)));
        let end = end.recv_timeout(Duration::from_secs(20)).expect("it ends");
        assert!(end.unwrap_err().to_string().contains("no reply that can be read"));
        std::fs::remove_dir_all(&cache).unwrap();
    }

    #[test]
    fn a_line_has_the_name_alone_and_an_empty_one_stands_for_a_whole_module() {
        let before = |source: &str| Before { source: source.into(), source_name: "./".into(), dynlib: "p_".into() };
        let lib = |source| Lib { before: before(source), ..Lib::default() };
        let libs = [lib("/p/"), lib("/p/own/")];
        let whole = |name: &str| Module { name: name.into(), several: true, ..Module::default() };
        let modules = Module::of_lines("A\t0\n\nA.b_c\t1\n\n", vec![whole("x"), whole("y")], &libs).unwrap();
        let formed = Module {
            name: "A.b_c".into(),
            lib: 1,
            components: json!(["A", "b_c"]),
            path: "A/b_c".into(),
            source: "/p/own/A/b_c.lean".into(),
            source_name: "./A/b_c.lean".into(),
            clash: None,
            several: false,
            dynlib: "p_A_b__c".into(),
        };
        assert_eq!(modules[1..], [whole("x"), formed, whole("y")]);
        assert_eq!((modules[0].source.to_str(), &*modules[0].dynlib), (Some("/p/A.lean"), "p_A"));
        assert_eq!(Module::of_lines("", Vec::new(), &libs), Some(Vec::new()));
        // A list that breaks off, or does not fit the rest of the reply, is none.
        for lines in ["A\t0\nB\t0", "A\t0", "A\n", "A\t2\n", "A\tx\n", "\n\n", "A\t0\n"] {
            assert_eq!(Module::of_lines(lines, vec![whole("x")], &libs), None, "{lines:?}");
        }
    }

    /// Once it was told to end, `lakeside` is waited for as soon as it ends, not only at the end of the run: else the recorder
    /// meets a child that ended and that nobody waited for after each native step. A stand-in ends when its input ends.
    #[test]
    fn lakeside_is_waited_for_as_soon_as_it_ends() {
        let mut command = Command::new("sh");
        command.args(["-c", "cat > /dev/null; echo said"]).stdin(Stdio::piped()).stdout(Stdio::piped());
        let mut child = command.spawn().unwrap();
        let pid = child.id();
        let (to, from) = (child.stdin.take(), BufReader::new(child.stdout.take().unwrap()));
        let project = Project { side: Mutex::new(Some(Side { child, to, from })), ..Project::of(Vec::new()) };
        project.end_lakeside();
        // Of a child that ended and that nobody waited for, the kernel says that it is there; of one that was waited for,
        // that this process has no such child (`ECHILD`). Of one that runs it says nothing.
        let is_waited_for = || {
            let mut info: libc::siginfo_t = unsafe { std::mem::zeroed() };
            let how = libc::WEXITED | libc::WNOHANG | libc::WNOWAIT;
            unsafe { libc::waitid(libc::P_PID, pid, &raw mut info, how) != 0 }
        };
        let by = std::time::Instant::now() + Duration::from_secs(20);
        while !is_waited_for() && std::time::Instant::now() < by {
            std::thread::sleep(Duration::from_millis(10));
        }
        assert!(is_waited_for(), "lakeside ended, and nobody waited for it");
        project.wait_for_lakeside();
    }

    /// A directory of outputs with `..` is taken by its text where that leads to the same directory, also through a link. One
    /// whose text leads elsewhere after a link, one outside the project, and one behind a link that leads nowhere are no places,
    /// and their library is not built here.
    #[test]
    fn a_directory_with_dots_is_taken_by_its_text_where_that_leads_to_it() {
        let top = std::env::temp_dir().join(format!("leanplug-dots-{}", std::process::id()));
        let root = top.join("p");
        ["p/side", "p/deep", "elsewhere"].iter().for_each(|dir| std::fs::create_dir_all(top.join(dir)).unwrap());
        std::os::unix::fs::symlink("../deep", root.join("side/blink")).unwrap();
        std::os::unix::fs::symlink("../nowhere", root.join("side/gone")).unwrap();
        std::os::unix::fs::symlink("../elsewhere", root.join(".lake")).unwrap();
        let at = |path: &str| settled(&root, Path::new(path));
        assert_eq!(at("side/../.lake/build/lib/lean"), Ok(Some(root.join(".lake/build/lib/lean"))));
        assert_eq!(at(".lake/build/lib/../lib/lean"), Ok(Some(root.join(".lake/build/lib/lean"))));
        assert_eq!(settled(&root, &root.join("side/../.lake/build")), Ok(Some(root.join(".lake/build"))));
        assert!(
            at("side/blink/../build").unwrap_err().contains("after a link"),
            "the text says side/build, the path build"
        );
        assert_eq!(at("../build"), Ok(Some(top.join("build"))));
        assert_eq!(at(".lake/build"), Ok(None));
        assert!(at("side/gone/../build").unwrap_err().contains("leads nowhere"));
        let lib = |dir: &str| Lib {
            lib_dir: root.join(dir).join("lib/lean"),
            ir_dir: root.join(dir).join("ir"),
            ..Lib::default()
        };
        let mut libs = [lib("../build"), lib("side/../.lake/build"), lib("side/gone/../build")];
        let place = |name: &str, rel: &str| (name.to_owned(), rel.to_owned());
        let mut places = vec![
            place("lib top", "../build/lib/lean"),
            place("lib side", "side/../.lake/build/lib/lean"),
            place("ir x", "ir"),
        ];
        settle(&root, &mut libs, &mut places);
        assert!(
            libs[0].unsupported.as_ref().is_some_and(|why| why.contains("is outside the project")),
            "{:?}",
            libs[0].unsupported
        );
        assert!(libs[0].native.unsupported.is_some());
        assert_eq!((&libs[1].unsupported, &libs[1].lib_dir), (&None, &root.join(".lake/build/lib/lean")));
        assert!(libs[2].unsupported.as_ref().is_some_and(|why| why.contains("leads nowhere")));
        assert_eq!(places, [place("lib side", ".lake/build/lib/lean"), place("ir x", "ir")]);
        std::fs::remove_dir_all(&top).unwrap();
    }
}
