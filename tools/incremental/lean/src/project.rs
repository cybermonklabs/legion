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
use std::io::{BufRead, BufReader, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, ChildStdout, Command, Stdio};
use std::sync::{Mutex, PoisonError};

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
    /// Its native code.
    #[serde(default)]
    pub native: crate::native::Lib,
}

/// A module that a build could reach.
#[derive(Clone, Debug, Default, Deserialize)]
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
}

/// A project as Lake loads it.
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
    /// The answer of `lakeside` from which all this is, as it came.
    said: String,
    is_kept: bool,
    side: Mutex<Option<Side>>,
}

/// The program `lakeside`, until [`Project::wait_for_lakeside`].
struct Side {
    child: Child,
    to: Option<ChildStdin>,
    from: BufReader<ChildStdout>,
}

impl Side {
    fn ask<T: DeserializeOwned>(&mut self, request: &Value) -> Result<T> {
        Self::read(&self.ask_line(request)?)
    }

    /// The answer as it came, one line.
    fn ask_line(&mut self, request: &Value) -> Result<String> {
        let gone = || Error::new("lakeside ended before it answered");
        writeln!(self.to.as_mut().ok_or_else(gone)?, "{request}").map_err(|_| gone())?;
        let mut line = String::new();
        if self.from.read_line(&mut line).map_err(|_| gone())? == 0 {
            return Err(gone());
        }
        Ok(line)
    }

    /// What such an answer says.
    fn read<T: DeserializeOwned>(line: &str) -> Result<T> {
        #[derive(Deserialize)]
        struct Failed {
            error: String,
        }
        if line.starts_with("{\"error\":") {
            let failed: Failed = serde_json::from_str(line)
                .map_err(|error| Error::new(format!("lakeside gave no reply that can be read: {error}")))?;
            return Err(Error::new(failed.error));
        }
        serde_json::from_str(line)
            .map_err(|error| Error::new(format!("lakeside gave no reply that can be read: {error}")))
    }
}

impl Drop for Side {
    fn drop(&mut self) {
        // Its input ends, and so does it.
        self.to = None;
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
    /// Loads the project at `root` with the program `lakeside`, which may keep files below `cache`.
    pub fn load(program: &Path, root: &Path, cache: &Path) -> Result<Self> {
        std::fs::create_dir_all(cache).on(cache.display())?;
        let cache = cache.canonicalize().on(cache.display())?;
        let mut command = Command::new(program);
        command.arg(&cache).current_dir(root).stdin(Stdio::piped()).stdout(Stdio::piped());
        let mut child = command.spawn().on(program.display())?;
        let (to, from) = (child.stdin.take(), child.stdout.take().expect("it is a pipe"));
        let mut side = Side { child, to, from: BufReader::with_capacity(1 << 20, from) };
        let said = side.ask_line(&json!({"load": null}))?;
        Self::of(Side::read(&said)?, said, Some(side), &cache)
    }

    /// The project at `root` as `lakeside` said it in an earlier run, for a run that begins with it while `lakeside` says it
    /// anew ([`crate::kept`]). Nothing can be asked of `lakeside` through it.
    ///
    /// `None` where that answer can not serve. Where it lists no files of the toolchain, they have to be compared with the
    /// manifest, and that writes below the cache. Where it lists them, one can have been written since. Then the answer of now
    /// has another stamp, and all are looked at once the project is loaded ([`Files::found_another`]). A look here would only
    /// find it sooner, and each run would pay for it.
    pub fn kept(said: String, root: &Path, cache: &Path) -> Option<Self> {
        let of: Loaded = Side::read(&said).ok()?;
        if of.toolchain_files.is_none() || of.root.canonicalize().ok()? != root {
            return None;
        }
        Self::of(of, said, None, cache).ok()
    }

    /// Whether this is what an earlier run kept ([`Project::kept`]).
    pub fn is_kept(&self) -> bool {
        self.is_kept
    }

    /// The answer of `lakeside` from which this project is.
    pub fn said(&self) -> &str {
        &self.said
    }

    fn of(of: Loaded, said: String, side: Option<Side>, cache: &Path) -> Result<Self> {
        let names = of.modules.iter().enumerate().map(|(at, module)| (module.name.clone(), at)).collect();
        let toolchain_files = Files::find(&of.sysroot, of.toolchain_files.as_deref(), cache)?;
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
            said,
            is_kept: side.is_none(),
            side: Mutex::new(side),
        })
    }

    /// Tells `lakeside` to end, which it does beside what comes next. Nothing can be asked of it after that.
    pub fn end_lakeside(&self) {
        if let Some(side) = &mut *self.side.lock().unwrap_or_else(PoisonError::into_inner) {
            side.to = None;
        }
    }

    /// Ends `lakeside` and waits for it, so that what it cost counts as this program's.
    pub fn wait_for_lakeside(&self) {
        drop(self.side.lock().unwrap_or_else(PoisonError::into_inner).take());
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
