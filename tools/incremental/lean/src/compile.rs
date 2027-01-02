//! One compile of a module, as `lake build` runs it (`Lake.Module.buildLean`): the setup file with the parts of each module
//! that the compile loads, `lean` with the flags that Lake gives by default, the files put in their places, and what the
//! compile's read record says that it used.
//!
//! The setup file has the bytes of Lake's (`Lake.setupText`): Lean's JSON printer is ported here, and the lines of a
//! module in it are written once and copied into every setup that names the module so.

use crate::dec::Dec;
use crate::graph::{Edge, Graph, Node};
use crate::opens::{self, Began};
use crate::project::{Lib, Module, Project, hex, sha256};
use incremental::message::{Answer, Asked, Left, Output, Question};
use incremental::place::{Below, ROOT};
use incremental::world::{Object, content};
use incremental::{Error, On as _, Result};
use serde_json::Value;
use sha2::{Digest as _, Sha256};
use std::cell::LazyCell;
use std::cmp::Reverse;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::fmt::Write as _;
use std::io::{ErrorKind, Write as _};
use std::os::unix::fs::MetadataExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::rc::Rc;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex, OnceLock, PoisonError};
use std::time::{Duration, Instant};

/// What one compile gives.
#[derive(Clone, Debug, Default)]
pub struct Compiled {
    /// Why it failed: Lean's errors, joined by `; `.
    pub failed: Option<String>,
    /// What `lean` said, as Lake logs it: the level of each entry and its text. None where no `lean` ran to its end.
    pub log: Option<Vec<(&'static str, String)>>,
    /// Its files by part (`olean`, `ilean`, `c`, `olean.server`, `olean.private`, `ir.sig`, `ir`, `qcontrib`, `log`), each
    /// as the engine names it. With the full record of the compile (`qtrace`) its key record (`qkeys`) is one too. Where files of
    /// it stayed on a build service, `there` says which ([`away`]).
    pub outputs: BTreeMap<String, Output>,
    /// What the compile left at each output that is here, by the same name: the digest of the bytes that it wrote, read before
    /// they came to their place, or, for a file that came from the build service, the digest that the service's answer names.
    /// The store keeps an output only where it reads those ([`incremental::message::Ran::left`]).
    pub left: BTreeMap<String, Left>,
    /// What its read record says that it used besides its imports, its source and its own directory.
    pub asked: Vec<Asked>,
    /// The paths below the root that it made, took away or renamed, and that no output of it stands for: what
    /// compile-time code wrote (`IO.FS.writeFile`, `createDir`, `removeFile`). The engine takes them for the order
    /// alone ([`incremental::message::Ran::touched`]).
    pub touched: Vec<String>,
    /// Whether it may have written elsewhere too, by itself or by a program ([`incremental::message::Own::changed`]).
    pub wrote_unsaid: bool,
    /// The bytes of its key record, whose file goes with the compile's directory where it is no output.
    pub keys: Option<Vec<u8>>,
    /// What may be missing from what it says that it used, each a sentence.
    pub missing: Vec<String>,
    /// How long it took, all included.
    pub took_ms: u64,
    /// Why it has to be decided once more, where an import was not there or another build wrote it while `lean` read it: it
    /// put nothing in its place ([`incremental::message::Ended::Again`]).
    pub again: Option<String>,
}

impl Compiled {
    fn failed(why: impl Into<String>, start: Instant) -> Self {
        Self { failed: Some(why.into()), took_ms: millis(start), ..Self::default() }
    }
}

pub(crate) fn millis(start: Instant) -> u64 {
    u64::try_from(start.elapsed().as_millis()).unwrap_or(u64::MAX)
}

/// The version of the read record that `lean` writes (`Lean.ReadRecord.version`).
const READ_RECORD: u64 = 10;

/// The width of the lines of a setup file (`Lean.Json.pretty`).
const WIDTH: usize = 80;

/// A compile that can begin: all that `lean` gets, wherever it runs, and the directory to which its files go first.
pub(crate) struct Ready<'a> {
    pub(crate) project: &'a Project,
    pub(crate) graph: &'a Graph,
    pub(crate) node: usize,
    pub(crate) module: &'a Module,
    pub(crate) lib: &'a Lib,
    /// The text that it compiles.
    pub(crate) source: Vec<u8>,
    setup: Setup,
    /// The files that stay where it compiles: the part of each, and its digest as the build service names it.
    away: Vec<(&'static str, String)>,
    /// What its key record has to name.
    pub(crate) identity: String,
    files: Files,
    stage: Stage,
    setup_file: PathBuf,
    start: Instant,
    /// Each file of a module below it that it was handed, or whose digest the build service got, and that somebody else
    /// wrote in this run ([`Entries::is_foreign`]).
    foreign: Mutex<Vec<String>>,
}

/// What `lean` left at each file that it wrote, by part, and the bytes of its contribution record ([`Ready::left_now`]).
type LeftNow = (BTreeMap<&'static str, Left>, Option<Vec<u8>>);

impl<'a> Ready<'a> {
    /// The compile of the module at `node` of `graph`, whose imports are compiled, or why there can be none.
    pub(crate) fn of(
        project: &'a Project,
        graph: &'a Graph,
        node: usize,
    ) -> Result<std::result::Result<Self, Compiled>> {
        let start = Instant::now();
        let me = graph.nodes.get(node).ok_or_else(|| Error::new(format!("there is no module {node}")))?;
        let Some(at) = me.module else {
            return Err(Error::new(format!("{} is a module of the toolchain", me.name)));
        };
        let module = &project.modules[at];
        let lib = project.lib(module);
        if let Some(why) = lib.unsupported.as_ref().or(module.clash.as_ref()).or(me.problem.as_ref()) {
            return Ok(Err(Compiled::failed(why.clone(), start)));
        }
        // The text that `lean` gets, which its identity holds; the imports are of the text that the header was read from.
        let source = std::fs::read(&module.source).map_err(|error| on(&module.source, error))?;
        if sha256(&source) != me.sha256 || source.len() as u64 != me.size {
            return Ok(Err(Compiled::failed("its source changed since its header was read", start)));
        }
        let mut setup = match Setup::of(project, graph, node) {
            Ok(setup) => setup,
            Err(why) => return Ok(Err(Compiled::failed(why, start))),
        };
        let libs = match loaded(project, graph, node) {
            Ok(libs) => libs,
            Err(why) => return Ok(Err(Compiled::failed(why, start))),
        };
        setup.libs = libs.iter().map(|(load, _)| load.clone()).collect();
        let identity = identity(project, graph, node, &me.sha256, &libs)?;
        let files = Files::of(lib, module);
        let stage = Stage::new(lib, &module.name)?;
        let setup_file = stage.file(&files.setup);
        // One that compiles elsewhere gets another text ([`Ready::setup_there`]), and then this file is there for its time alone.
        let text = if project.is_elsewhere { String::new() } else { setup.text() };
        std::fs::write(&setup_file, text).map_err(|error| on(&setup_file, error))?;
        let away = Vec::new();
        Ok(Ok(Self {
            project,
            graph,
            node,
            module,
            lib,
            source,
            setup,
            away,
            identity,
            files,
            stage,
            setup_file,
            start,
            foreign: Mutex::default(),
        }))
    }

    /// Whether its code is left for later, as Lake does for some modules with the `module` header.
    pub(crate) fn is_postponed(&self) -> bool {
        self.graph.nodes[self.node].is_module && self.lib.postpone_compile
    }

    /// The moment before it begins. `written` is the file that was written last.
    fn began(&self, written: &Path) -> Result<Began> {
        Began::now(&self.project.root, written)
    }

    /// The same for one that runs elsewhere.
    pub(crate) fn begins(&self) -> Result<Began> {
        self.began(&self.setup_file)
    }

    /// Where the file of this part goes first.
    pub(crate) fn staged(&self, part: &str) -> PathBuf {
        self.stage.file(&match part {
            "qkeys" => self.files.qkeys.clone(),
            "qtimes" => self.files.qtimes.clone(),
            "reads" => return self.stage.dir.join("reads.lean.json"),
            part => self.files.part(part),
        })
    }

    /// The setup of this compile elsewhere ([`There`]), in which each library that it loads has the name that `name` gives it.
    pub(crate) fn setup_there(&self, name: impl Fn(&crate::native::Load) -> String) -> String {
        self.setup.text_there(name)
    }

    /// The libraries that it loads.
    pub(crate) fn loads(&self) -> &[crate::native::Load] {
        &self.setup.libs
    }

    /// The directories there that hold the files of these modules, each once, in their order.
    pub(crate) fn packages_there(&self) -> BTreeSet<&str> {
        self.setup.entries.iter().map(|entry| entry.there.package.as_str()).collect()
    }

    /// A line for each file of a module below it: its name there, and the digest that `digests` gives for it, in their order. Most
    /// of these files are of many compiles, so the lines of each module are kept. The digests come from the results that the
    /// build knows ([`crate::known`]), so no file here is handed, and none is looked at.
    pub(crate) fn inputs_there(&self, digests: impl Fn(&There) -> Result<Vec<String>>) -> Result<String> {
        let mut text = String::new();
        for there in self.setup.entries.iter().map(|entry| &entry.there) {
            // Who holds it asks, and the others wait for that.
            let mut lines = there.lines.lock().unwrap_or_else(PoisonError::into_inner);
            if lines.is_none() {
                let mut of = String::new();
                for ((name, _), digest) in there.files.iter().zip(digests(there)?) {
                    let _ = writeln!(of, "{name}\t{digest}");
                }
                // The digests are taken, from the results that the build knows: what lies here is not handed, so nobody who
                // writes there meanwhile changes what the compile gets.
                crate::hold::at("digests are taken");
                *lines = Some(of.into());
            }
            if let Some(of) = &*lines {
                text.push_str(of);
            }
        }
        Ok(text)
    }

    /// Each module below it.
    pub(crate) fn modules_there(&self) -> impl Iterator<Item = (&str, &There)> {
        self.setup.entries.iter().map(|entry| (entry.name.as_str(), &entry.there))
    }

    /// Says which of its files stay where it compiles, each with its digest.
    pub(crate) fn leaves(&mut self, away: Vec<(&'static str, String)>) {
        self.away = away;
    }

    /// Where the file of this part goes at the end.
    pub(crate) fn place(&self, part: &str) -> PathBuf {
        self.files.part(part)
    }

    /// Why `lean` failed, where it did.
    pub(crate) fn failed(&self, ran: &Ran) -> Option<Compiled> {
        let log = Log::of(ran, &self.module.source_name);
        Some(Compiled { log: Some(log.entries.clone()), ..Compiled::failed(log.failed()?, self.start) })
    }

    /// What `lean` left at each file that it wrote, by part: the digest of its bytes in the compile's directory
    /// ([`left_in`]). A part that it did not write has none. Also the bytes of its contribution record, which is read once for
    /// both.
    fn left_now(&self, is_full: bool) -> Result<LeftNow> {
        let (mut left, mut record) = (BTreeMap::new(), None);
        for part in LEAN_PARTS.into_iter().chain(FULL.into_iter().filter(|_| is_full)) {
            let new = self.staged(part);
            let read = match part {
                "qcontrib" => std::fs::read(&new).map(|bytes| {
                    let digest = Left::Digest(sha256(&bytes));
                    record = Some(bytes);
                    digest
                }),
                _ => left_in(&new),
            };
            match read {
                Ok(digest) => {
                    left.insert(part, digest);
                }
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
                Err(error) => return Err(on(&new, error)),
            }
        }
        Ok((left, record))
    }

    /// Why the new file of a part is not what `lean` wrote, where its contribution record has `recorded` and the file `now`
    /// ([`not_as_recorded`]). `there` is for a compile on the build service.
    pub(crate) fn not_as_written(&self, part: &str, recorded: &str, now: &str, there: bool) -> String {
        let file = self.project.name(&self.files.part(part)).display().to_string();
        match there {
            false => format!(
                "its new {file} is not what `lean` wrote: its contribution record has the SHA-256 {recorded}, and the file has \
                 {now}; somebody wrote into it after `lean` did"
            ),
            true => format!(
                "its {file} on the build service is not what `lean` wrote there: its contribution record has the SHA-256 \
                 {recorded}, and the service names {now}, also in a run past its stored results"
            ),
        }
    }

    /// The same for a reason that `lean` did not give.
    pub(crate) fn fails(&self, why: impl Into<String>) -> Compiled {
        Compiled::failed(why, self.start)
    }

    /// The lock of the module or the library whose file this is ([`crate::lock`]).
    fn lock_of(&self, path: &str) -> Option<PathBuf> {
        if let Some(load) = self.setup.libs.iter().find(|load| load.file.as_os_str() == path) {
            return Some(crate::lock::of_native(self.project, &load.file));
        }
        let entry = self.setup.entries.iter().find(|entry| entry.paths().any(|one| one == path))?;
        let module = &self.project.modules[self.graph.nodes[self.graph.node(&entry.name)?].module?];
        Some(crate::lock::of_module(self.project.lib(module), &module.name))
    }

    /// A reason with the lock of the file that it names.
    fn with_lock(&self, why: String, path: &str) -> String {
        match self.lock_of(path) {
            Some(lock) => format!("{why} (its lock: {})", self.project.name(&lock).display()),
            None => why,
        }
    }

    /// From its second try on ([`Compiled::again`]), shared holds of the locks of the modules that it imports from packages
    /// outside the project, and of those that another build wrote in this run, so that nobody writes one while `lean` reads it.
    /// It waits for them a while ([`crate::lock::READS_AFTER`]). Else why it has to be decided once more.
    fn reading(&self) -> Result<std::result::Result<Option<crate::lock::Reading>, String>> {
        if self.setup.shared.tries(self.node) == 0 {
            return Ok(Ok(None));
        }
        let (project, graph) = (self.project, self.graph);
        let shared = self.setup.entries.iter().filter_map(|entry| {
            let module = &project.modules[graph.nodes[graph.node(&entry.name)?].module?];
            let lib = project.lib(module);
            let is_shared = !lib.project || entry.is_shared.load(Ordering::Relaxed);
            is_shared.then(|| crate::lock::of_module(lib, &module.name))
        });
        let files: Vec<PathBuf> = shared.collect::<BTreeSet<_>>().into_iter().collect();
        Ok(match crate::lock::Reading::take(&project.locks, &files, crate::lock::READS_AFTER)? {
            Ok(reading) => Ok(Some(reading)),
            Err(lock) => {
                Err(format!("another build writes an import of it (its lock: {})", project.name(&lock).display()))
            }
        })
    }

    /// Why a failure of `lean` may be none of this module: a file that it was handed (`given`, the stamps that `lean` got) is not
    /// there now, or not as it was, as another build wrote there while `lean` ran, or an `.olean` was not there when it began.
    /// That takes a look at each file of each module below this one, so a compile that ended well is held against what `lean`
    /// says of them ([`other_than_handed`]), and looked at with others later ([`Entries::disturbed`]). One of a module that
    /// somebody disturbed in this build already looks here.
    fn moved(&self, given: &str) -> Option<String> {
        let stamps: HashMap<&str, &str> =
            given.lines().filter_map(|line| line.strip_prefix("lib\t").unwrap_or(line).split_once('\t')).collect();
        let name = |path: &str| self.project.name(Path::new(path)).display().to_string();
        for path in self.setup.paths() {
            let now = std::fs::metadata(&path).ok();
            let why = match (stamps.get(path.as_str()), now) {
                (Some(was), Some(meta)) if *was == format!("{}\t{}\t{}", meta.dev(), meta.ino(), state_of(&meta)) => {
                    continue;
                }
                (Some(_), Some(_)) => format!("{} changed while it compiled", name(&path)),
                (Some(_), None) => format!("{} went while it compiled", name(&path)),
                (None, None) if path.ends_with(".olean") => format!("{} was not there", name(&path)),
                (None, _) => continue,
            };
            return Some(self.with_lock(why, &path));
        }
        None
    }

    /// The end of a compile that has to be decided once more ([`Compiled::again`]), or its failure after [`TRIES`] tries. The
    /// next try looks at the files of its imports anew. The engine looks at each output that this run settled before it
    /// decides once more, and puts back what is not as it holds it ([`incremental::engine::Engine::look_again`]). So a file that
    /// another build wrote, and that is still as this look finds it, is accepted at the next try of this module alone
    /// ([`Entries::accept`]). Each other module that is handed it comes back itself, and no compile of it waits for this one.
    fn again(&self, why: String) -> Compiled {
        let shared = &self.setup.shared;
        let tries = shared.tried(self.node);
        self.setup.entries.iter().for_each(|entry| entry.forget());
        let foreign = |path: &str| {
            let meta = std::fs::symlink_metadata(path).ok()?;
            shared.is_foreign(&look_of(&meta), meta.nlink()).then(|| look_of(&meta))
        };
        for entry in &self.setup.entries {
            for path in entry.paths() {
                let look = foreign(path);
                // One that is not there is between two files of another build.
                if look.is_some() || !Path::new(path).exists() {
                    entry.is_shared.store(true, Ordering::Relaxed);
                }
                if let Some(look) = look {
                    shared.accept(self.node, path.clone(), look);
                }
            }
        }
        for path in self.setup.libs.iter().map(|load| load.file.display().to_string()) {
            if let Some(look) = foreign(&path) {
                shared.accept(self.node, path, look);
            }
        }
        if tries >= TRIES {
            return self.fails(format!("{why}, at each of {TRIES} tries"));
        }
        Compiled { again: Some(why), took_ms: millis(self.start), ..Compiled::default() }
    }

    /// What the compile read, as its record says it with the paths of here, besides what it was handed.
    pub(crate) fn reads(&self, record: &Record, is_handed: impl Fn(&str) -> bool, began: &Began) -> Reads {
        reads_of(self.project, record, is_handed, &self.stage.dir, &self.setup_file, began)
    }

    /// Takes what a compile that did not fail left in its directory: says what it used, and puts its files in their places.
    /// `used` is what its read record says. `known` is what the compile left at files of it, by part, as it was known before
    /// they went to their places: here the digest of each file that `lean` wrote, read right after it ended ([`Ready::left_now`]),
    /// and on the build service the digest that the service's answer names for each file that came from there. Any other file is
    /// read here, before it goes to its place ([`left_in`]).
    pub(crate) fn take(
        self,
        ran: &Ran,
        used: Reads,
        is_full: bool,
        mut known: BTreeMap<&str, Left>,
    ) -> Result<Compiled> {
        let (project, lib, files, stage) = (self.project, self.lib, &self.files, &self.stage);
        let staged = |file: &Path| stage.file(file);
        let mut missing = Vec::new();
        let is_another = std::fs::read(&self.module.source).map(|now| now != self.source).unwrap_or(true);
        if is_another {
            missing.push("its source changed while it compiled".to_owned());
        }
        let Reads { mut asked, touched, missing: unread, wrote_unsaid } = used;
        missing.extend(unread);
        if is_another {
            // Its text came to the compile another way, so no list has this file. The engine names it to the user.
            let name = project.name(&self.module.source).display().to_string();
            asked.push(Asked::Alone(Question::File(name)));
        }
        // A file of an import that somebody else wrote in this run can be other bytes than those that the engine knows of it,
        // and the compile got them. The engine names it to the user.
        let mut foreign = std::mem::take(&mut *self.foreign.lock().unwrap_or_else(PoisonError::into_inner));
        foreign.sort_unstable();
        foreign.dedup();
        for path in foreign {
            let name = project.name(Path::new(&path)).display().to_string();
            missing.push(format!("it was handed {name}, which somebody else wrote in this run"));
            let question = Asked::Alone(Question::File(name));
            if !asked.contains(&question) {
                asked.push(question);
            }
        }
        let keys = std::fs::read(staged(&files.qkeys)).ok();
        match &keys {
            Some(keys) => missing.extend(check_keys(keys, &self.identity, project.runtime_digest.as_deref())),
            None => missing.push("it wrote no key record".to_owned()),
        }
        // Each part that the compile wrote. Lean writes the `.olean` and the `.ilean` of each.
        let is_away = |part: &str| self.away.iter().any(|(away, _)| *away == part);
        if let Some(part) = ["olean", "ilean"].iter().find(|part| !staged(&files.part(part)).exists() && !is_away(part))
        {
            return Ok(self.fails(format!("it wrote no .{part}")));
        }
        let mut parts: Vec<&str> = LEAN_PARTS.into_iter().filter(|part| staged(&files.part(part)).exists()).collect();
        if !parts.contains(&"qcontrib") {
            missing.push("it wrote no contribution record".to_owned());
        }
        let log = Log::of(ran, &self.module.source_name);
        std::fs::write(staged(&files.part("log")), log.text()).map_err(|error| on(&stage.dir, error))?;
        parts.push("log");
        if is_full {
            parts.extend(FULL.into_iter().filter(|part| staged(&files.part(part)).exists()));
        }
        let mut outputs = BTreeMap::new();
        for part in &parts {
            outputs.insert((*part).to_owned(), output_of(project, lib, part, &files.part(part))?);
        }
        if !self.away.is_empty() {
            let text = crate::known::stayed_text(self.away.iter().map(|(part, digest)| (*part, digest.as_str())));
            outputs.insert(THERE.to_owned(), Output::Text(text));
        }
        // All its files are in its directory, and none is in its place yet.
        crate::hold::at("files are staged");
        // No other build writes these places until the engine lets the unit go, and what the store reads of them comes
        // before that ([`crate::lock`]).
        project.locks.wait(&crate::lock::of_module(lib, &self.module.name))?;
        files.clear()?;
        // What the compile left at each file is known before it goes to its place, where others can write into it: the store
        // keeps it only where it reads these bytes there. It is looked at right after it came to its place, and the compiles that
        // import it hold it against that look ([`Entries::is_foreign`]). Only the log is read here: this program writes it just
        // above, after `lean` ended, so no earlier read can have it. The files of `lean`, its contribution record (`qcontrib`)
        // among them, were read right after it ended, or came with the build service's digest.
        let (mut placed, mut left) = (Vec::new(), BTreeMap::new());
        for part in &parts {
            let file = files.part(part);
            let new = staged(&file);
            let digest = match known.remove(part) {
                Some(digest) => digest,
                None => left_in(&new).map_err(|error| on(&new, error))?,
            };
            left.insert((*part).to_owned(), digest);
            match publish(project, &new, &file)? {
                Some(meta) => self.setup.shared.made(look_of(&meta), meta.nlink()),
                None => {
                    missing.push(format!("its file {} was written by somebody else", project.name(&file).display()))
                }
            }
            placed.push(file);
            if placed.len() == 1 {
                // The old files are gone, and the first new one is in its place.
                crate::hold::at("one file is in place");
            }
        }
        // The setup file and the times of the commands (`.qtimes`) go with the compile's own directory. Lake keeps them beside
        // the outputs, but nothing reads them there: Lake writes the setup anew for each compile and reads the times from the
        // compile's own directory. No record names them, so they would stay where their module goes, and compile-time code that
        // lists the directory would see files that a module put back from the store does not have.
        incremental::clock::settle(&placed);
        self.setup.shared.forget(self.node);
        let took_ms = millis(self.start);
        let (failed, log, again) = (None, Some(log.entries), None);
        Ok(Compiled { failed, log, outputs, left, asked, touched, wrote_unsaid, keys, missing, took_ms, again })
    }
}

/// Compiles the module at `node` of `graph`, whose imports are compiled. With `is_full`, `lean` also writes the full record of
/// what it asked, with the answers, which is for a check alone ([`crate::check`]). When it returns, the files are in their
/// places and the clock of their file system has moved past them.
pub fn compile(project: &Project, graph: &Graph, node: usize, is_full: bool) -> Result<Compiled> {
    let (compiled, entries) = (compile_once(project, graph, node, is_full)?, Entries::of(graph));
    if compiled.again.is_none() {
        entries.untried(node);
    } else {
        // It holds no lock any more.
        std::thread::sleep(pause(entries.tries(node)));
    }
    Ok(compiled)
}

/// How long a compile waits before it is decided once more: up to 0.1 s for each try so far, by chance. Two builds that hold other
/// versions of one import put it back in turns, each before the other's importer started, and in the same rhythm they would do so
/// until both are at their last try.
fn pause(tries: u32) -> Duration {
    use std::hash::{BuildHasher as _, Hasher as _};
    let chance = std::collections::hash_map::RandomState::new().build_hasher().finish();
    Duration::from_millis(chance % (100 * u64::from(tries) + 1))
}

/// How many times a compile here is decided once more because another build wrote its imports ([`Compiled::again`]), before it
/// fails.
const TRIES: u32 = 8;

fn compile_once(project: &Project, graph: &Graph, node: usize, is_full: bool) -> Result<Compiled> {
    // The engine started it, and nothing of its imports is looked at yet.
    crate::hold::at("a compile is started");
    let ready = match Ready::of(project, graph, node)? {
        Ok(ready) => ready,
        Err(why) => return Ok(why),
    };
    // From the second try on, no other build writes an import outside the project while `lean` reads it. The holds go with
    // the compile.
    let _reading = match ready.reading()? {
        Ok(reading) => reading,
        Err(why) => return Ok(ready.again(why)),
    };
    let stamps = ready.stage.dir.join("reads.stamps");
    let Stamped { text: given, foreign } = ready.setup.stamps();
    // A file that another build wrote sends the module back, but one that it accepted at its last try, as the engine looked at
    // it since. Its record asks for the bytes of those.
    let (accepted, foreign): (Vec<String>, Vec<String>) =
        foreign.into_iter().partition(|path| ready.setup.shared.accepts(ready.node, path));
    if let Some(path) = foreign.first() {
        let why = format!("{} was written by another build", project.name(Path::new(path)).display());
        return Ok(ready.again(ready.with_lock(why, path)));
    }
    *ready.foreign.lock().unwrap_or_else(PoisonError::into_inner) = accepted;
    // From here on a write into one of the files that it is handed is found by a later look ([`Entries::disturbed`]).
    let handed_at = ready.setup.shared.step();
    std::fs::write(&stamps, &given).map_err(|error| on(&stamps, error))?;
    let file = |part: &str| ready.staged(part).display().to_string();
    // The flags of `Lake.Module.buildLean` and `compileLeanModule`, in their order.
    let mut args: Vec<String> = ready.lib.lean_args.clone();
    args.push(format!("--reads={}", file("reads")));
    args.push(format!("--qcontrib={}", file("qcontrib")));
    if is_full {
        args.push(format!("--qtrace={}", file("qtrace")));
    }
    args.push(format!("--qkeys={}", file("qkeys")));
    args.push(format!("--qtimes={}", file("qtimes")));
    args.push(format!("--qtrace-identity={}", ready.identity));
    args.push(format!("--reads-stamps={}", stamps.display()));
    if let Some(file) = &project.runtime_stamps {
        args.push(format!("--runtime-stamps={}", file.display()));
    }
    args.extend(["--stdin".to_owned(), ready.module.source_name.clone()]);
    args.extend(["-o".to_owned(), file("olean"), "-i".to_owned(), file("ilean")]);
    if !ready.is_postponed() {
        args.extend(["-c".to_owned(), file("c")]);
    }
    args.extend(["--setup".to_owned(), ready.setup_file.display().to_string(), "--json".to_owned()]);
    let began = ready.began(&stamps)?;
    // What `lean` is given is looked at, and it has not begun to read.
    crate::hold::at("lean starts");
    let ran = run(project, ready.lib, &args, ready.source.clone())?;
    // Lake's compile publishes nothing where an import changed meanwhile, and the module compiles once more
    // (`Module.withHashedImports`): so here, also where `lean` failed, as it may have found no file there.
    if let Some(failed) = ready.failed(&ran) {
        return Ok(ready.moved(&given).map_or(failed, |why| ready.again(why)));
    }
    // What `lean` left at each of its files, read right after it ended, as `lake build` hashes them right after its compile. A
    // write after this read is found where the store reads the file at its place. The files are read once, and before the wait
    // for the module's lock.
    let (known, record) = ready.left_now(is_full)?;
    // `lean` read each part that an importer loads back right after it wrote it, and put its SHA-256 into its contribution
    // record. A part with other bytes now was written after that, and before the read above: the module compiles once more, as
    // one whose import somebody wrote while it compiled, and fails after the last try. `lake build` keeps such a write.
    let has = |part: &str| match known.get(part) {
        Some(Left::Digest(digest)) => Some(digest.clone()),
        _ => None,
    };
    if let Some((part, recorded, now)) = record.as_deref().and_then(|record| not_as_recorded(record, has)) {
        return Ok(ready.again(ready.not_as_written(&part, &recorded, &now, false)));
    }
    let handed = LazyCell::new(|| ready.setup.paths().collect::<HashSet<String>>());
    let is_handed = |path: &str| handed.contains(path);
    let used = match Record::read(&ready.staged("reads")) {
        Ok(record) => {
            if let Some(path) = other_than_handed(&record, &given) {
                let name = project.name(Path::new(path)).display();
                let why = format!("it ran against {name}, which was another file than the one that it was handed");
                return Ok(ready.again(ready.with_lock(why, path)));
            }
            ready.reads(&record, is_handed, &began)
        }
        Err(why) => Reads::unknown(why),
    };
    let (node, shared) = (ready.node, ready.setup.shared.clone());
    // Somebody disturbed it in this build already, so it looks itself, before anything that imports it starts.
    let is_watched = shared.watched.lock().unwrap_or_else(PoisonError::into_inner).contains(&node);
    if let Some(why) = is_watched.then(|| ready.moved(&given)).flatten() {
        return Ok(ready.again(why));
    }
    let to = HandedTo {
        at: handed_at,
        entries: ready.setup.entries.clone(),
        libs: ready.setup.libs.iter().map(|load| load.file.display().to_string()).collect(),
    };
    let compiled = ready.take(&ran, used, is_full, known)?;
    if compiled.failed.is_none() && !is_watched {
        shared.ran.lock().unwrap_or_else(PoisonError::into_inner).insert(node, to);
    }
    Ok(compiled)
}

/// The output of a module or a native step that says which of its files stayed on the build service that made them: a line for
/// each with its part, and its digest as the service names it. It is a text of the record, and lies at no place.
pub const THERE: &str = "there";

/// The files of this module's result that stayed on the build service, each where it would be here, with its digest there
/// ([`crate::known`]).
pub(crate) fn stayed(project: &Project, module: &Module) -> Result<Vec<(PathBuf, String)>> {
    let files = Files::of(project.lib(module), module);
    let stayed = project.known.stayed(&module.name)?;
    Ok(stayed.into_iter().map(|(part, digest)| (files.part(&part), digest)).collect())
}

/// Where Lake keeps what it knows of its own build of the module.
pub(crate) fn trace_of(lib: &Lib, module: &Module) -> PathBuf {
    Files::of(lib, module).part("trace")
}

/// Takes away what lies at the places of the module's files and is no output of the result that comes back
/// ([`Files::clear_but`]).
pub(crate) fn clear_for(lib: &Lib, module: &Module, outputs: &[&str]) -> Result<()> {
    Files::of(lib, module).clear_but(outputs)
}

/// The text of the setup file that a compile of the module at `node` gives `lean` (`--setup`). Lake writes the same text
/// beside the module's outputs (`ir/<module>.setup.json`), where [`compile`] writes none: this is for a check that holds
/// the text against Lake's file. It says why where the module's setup can not be told.
pub fn setup_text(project: &Project, graph: &Graph, node: usize) -> std::result::Result<String, String> {
    let me = graph.nodes.get(node).ok_or_else(|| format!("there is no module {node}"))?;
    if me.module.is_none() {
        return Err(format!("{} is a module of the toolchain", me.name));
    }
    let mut setup = Setup::of(project, graph, node)?;
    setup.libs = loaded(project, graph, node)?.into_iter().map(|(load, _)| load).collect();
    Ok(setup.text())
}

fn on(path: &Path, error: impl std::fmt::Display) -> Error {
    Error::new(format!("{}: {error}", path.display()))
}

/// The shared libraries that the compile of the module at `node` loads, in their order, each with the SHA-256 of its
/// bytes, or why they are not known.
fn loaded(
    project: &Project,
    graph: &Graph,
    node: usize,
) -> std::result::Result<Vec<(crate::native::Load, String)>, String> {
    let mut libs = Vec::new();
    for load in crate::native::plan(project, graph, node)?.iter() {
        let digest = if project.is_elsewhere {
            let there = crate::native::there::known(project, &load.step, &load.file).ok();
            there.and_then(|there| there.split_once('/').map(|(sha, _)| sha.to_owned()))
        } else {
            project.digests.of(&load.file).ok()
        };
        let digest = digest.ok_or_else(|| format!("it loads {}, which is not there", load.file.display()))?;
        libs.push((load.clone(), digest));
    }
    Ok(libs)
}

/// The compile identity that [`compile`] gives `lean` for the module at `node` (`--qtrace-identity`). With `libs` false it
/// leaves out the libraries that the compile loads: that is only for a check that has to find the difference.
pub fn compile_identity(project: &Project, graph: &Graph, node: usize, libs: bool) -> Result<String> {
    let me = graph.nodes.get(node).filter(|me| me.module.is_some());
    let me = me.ok_or_else(|| Error::new(format!("{node} is no module of the project")))?;
    let libs = if libs { loaded(project, graph, node).map_err(Error::new)? } else { Vec::new() };
    identity(project, graph, node, &me.sha256, &libs)
}

/// The output `file`, the part `part` of a module of `lib`, as the engine names it:
/// the place of its directory, and its path from there. The part says which place it is, since one of the two directories
/// can be inside the other.
pub(crate) fn output_of(project: &Project, lib: &Lib, part: &str, file: &Path) -> Result<Output> {
    let (kind, dir) = if part == "c" { ("ir ", &lib.ir_dir) } else { ("lib ", &lib.lib_dir) };
    let place = project.places.iter().find(|(name, rel)| name.starts_with(kind) && project.root.join(rel) == *dir);
    match (place, file.strip_prefix(dir)) {
        (Some((name, _)), Ok(path)) => {
            Ok(Output::Path(Below { place: name.clone(), path: path.display().to_string() }))
        }
        _ => Err(Error::new(format!("no place of the project holds {}", file.display()))),
    }
}

/// The files of a module's compile, as Lake names them (`Lake.Module.oleanFile` and the others).
pub(crate) struct Files {
    /// The path of the module's files in its library's directory, without an ending.
    lib: String,
    /// The same in the directory of its C files.
    ir: String,
    setup: PathBuf,
    qkeys: PathBuf,
    qtimes: PathBuf,
}

impl Files {
    pub(crate) fn of(lib: &Lib, module: &Module) -> Self {
        let lib_base = lib.lib_dir.join(&module.path).display().to_string();
        let ir = lib.ir_dir.join(&module.path).display().to_string();
        let setup = PathBuf::from(format!("{ir}.setup.json"));
        let qkeys = PathBuf::from(format!("{lib_base}.qkeys"));
        let qtimes = PathBuf::from(format!("{lib_base}.qtimes"));
        Self { lib: lib_base, ir, setup, qkeys, qtimes }
    }

    /// The file of a part.
    pub(crate) fn part(&self, part: &str) -> PathBuf {
        match part {
            "c" | "bc" | "ltar" => PathBuf::from(format!("{}.{part}", self.ir)),
            "log" => PathBuf::from(format!("{}.log.json", self.lib)),
            _ => PathBuf::from(format!("{}.{part}", self.lib)),
        }
    }

    /// Removes what an earlier compile of the module left (`Lake.Module.clearOutputArtifacts`), with the files in which
    /// Lake keeps their hashes and the trace that describes them, so that nothing describes the files that come now.
    /// Lake's record of the outputs' stamps stays: it no longer fits their files, and the trace is gone. The setup file
    /// and the times that Lake, or an earlier version of this program, left beside them go too: no compile here writes
    /// them any more, so they would describe another compile.
    fn clear(&self) -> Result<()> {
        self.clear_but(&[])?;
        gone(&self.part("qtimes"))?;
        gone(&self.setup)
    }

    /// The same, where a result with these outputs comes back: their files stay, as the engine puts back those that are not as
    /// the result has them. So do the setup file and the times: no result names them, nothing reads them, and what lies there
    /// can be a person's.
    pub(crate) fn clear_but(&self, outputs: &[&str]) -> Result<()> {
        let goes = |part: &str| !outputs.contains(&part);
        gone(&self.part("trace"))?;
        let hashed =
            ["ltar", "olean", "olean.server", "olean.private", "ilean", "ir.sig", "ir", "c", "bc", "reads.json"];
        for part in hashed.into_iter().chain(["qcontrib"]) {
            if goes(part) {
                gone(&self.part(part))?;
            }
            gone(Path::new(&format!("{}.hash", self.part(part).display())))?;
        }
        gone(Path::new(&format!("{}.commit", self.part("ltar").display())))?;
        for part in ["qkeys", "qtrace"].into_iter().filter(|part| goes(part)) {
            gone(&self.part(part))?;
        }
        Ok(())
    }
}

/// Removes a file, if it is there.
fn gone(file: &Path) -> Result<()> {
    match std::fs::remove_file(file) {
        Err(error) if error.kind() != ErrorKind::NotFound => Err(on(file, error)),
        _ => Ok(()),
    }
}

/// Puts `staged` at `file` by a rename, or else by a copy that is then renamed over it (`Lake.publishFile`). It gives the look
/// at the file right after the rename, where nobody wrote there in between ([`renamed`]).
fn publish(project: &Project, staged: &Path, file: &Path) -> Result<Option<std::fs::Metadata>> {
    if let Some(dir) = file.parent() {
        std::fs::create_dir_all(dir).map_err(|error| on(dir, error))?;
    }
    if let Ok(after) = renamed(staged, file) {
        return Ok(after);
    }
    let new = crate::ended::beside(project, file, "new");
    std::fs::copy(staged, &new).map_err(|error| on(&new, error))?;
    let after = renamed(&new, file).map_err(|error| on(file, error))?;
    std::fs::remove_file(staged).map_err(|error| on(staged, error))?;
    Ok(after)
}

/// Renames `from` to `to`, with a look at the file right before and right after. It gives the look after, where that finds the
/// same file with the same size and time of a change of its bytes: a rename moves the time of a change alone. Else somebody
/// wrote there in between, and it gives none. A write in between that keeps the size and puts that time back is not seen
/// here: the store finds other bytes than the ones that went there ([`left_in`]).
pub(crate) fn renamed(from: &Path, to: &Path) -> std::io::Result<Option<std::fs::Metadata>> {
    let before = std::fs::symlink_metadata(from)?;
    std::fs::rename(from, to)?;
    // The file is in its place, and nobody looked at it there yet.
    crate::hold::at("a file is renamed");
    let key = |meta: &std::fs::Metadata| (meta.dev(), meta.ino(), meta.len(), meta.mtime(), meta.mtime_nsec());
    Ok(std::fs::symlink_metadata(to).ok().filter(|after| key(after) == key(&before)))
}

/// What a look at a file sees: its device, its inode and its size, and its times of change of the bytes and of anything. A
/// write changes one of them, and a new file in its place too.
type Look = ((u64, u64, u64), [i64; 4]);

fn look_of(meta: &std::fs::Metadata) -> Look {
    ((meta.dev(), meta.ino(), meta.len()), [meta.mtime(), meta.mtime_nsec(), meta.ctime(), meta.ctime_nsec()])
}

/// What a run left at an output, as the digest of the bytes of its new file, read before the file goes to its place
/// ([`incremental::message::Left`]): for a file that `lean` wrote, right after it ended ([`Ready::left_now`]). The store reads the
/// file at its place, and keeps it only where it finds these bytes.
pub(crate) fn left_in(new: &Path) -> std::io::Result<Left> {
    let mut hash = Sha256::new();
    std::io::copy(&mut std::fs::File::open(new)?, &mut hash)?;
    Ok(Left::Digest(hex(&hash.finalize())))
}

/// The first part of a compile's files whose SHA-256 `now` is not the one that its contribution record has, with the record's and
/// `now`'s, in hex. `lean` reads each part that an importer loads back right after it wrote it, and puts that into the record
/// ([`crate::contrib::Head::outputs`]). `now` gives what a part has, where that is known. A record that can not be read, and a part
/// that the record or `now` does not have, hold nothing against the other.
pub fn not_as_recorded(record: &[u8], now: impl Fn(&str) -> Option<String>) -> Option<(String, String, String)> {
    let head = crate::contrib::head(record).ok()?;
    head.outputs.iter().find_map(|(part, sha256)| {
        let (recorded, now) = (hex(sha256), now(part)?);
        (recorded != now).then(|| ((*part).to_owned(), recorded, now))
    })
}

/// The parts of a module that `lean` writes, in the order in which they go to their places. It writes each `.olean` and
/// `.ilean`; the others where the module has them.
const LEAN_PARTS: [&str; 8] = ["olean", "ilean", "c", "olean.server", "olean.private", "ir.sig", "ir", "qcontrib"];

/// The parts that are outputs too where the compile is for a check ([`crate::check`]): the key record, which `lean` always
/// writes, and the full record, which it writes for a check alone.
const FULL: [&str; 2] = ["qkeys", "qtrace"];

/// The directory of one compile, new and empty, which goes when the compile ends.
struct Stage {
    dir: PathBuf,
}

/// How many compiles this process began, for the names of their directories.
static STAGES: AtomicU64 = AtomicU64::new(0);

impl Stage {
    fn new(lib: &Lib, name: &str) -> Result<Self> {
        std::fs::create_dir_all(&lib.stages).map_err(|error| on(&lib.stages, error))?;
        let count = STAGES.fetch_add(1, Ordering::Relaxed);
        let dir = lib.stages.join(format!("{name}.{}.{count}", std::process::id()));
        // One that is there is of an earlier process with this number, which ended.
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir(&dir).map_err(|error| on(&dir, error))?;
        Ok(Self { dir })
    }

    /// Where a file of the module lies before it goes to its place.
    fn file(&self, file: &Path) -> PathBuf {
        self.dir.join(file.file_name().expect("each file has a name"))
    }
}

impl Drop for Stage {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.dir);
    }
}

/// The compile identity (`Lake.Usage.compileIdentity`): the SHA-256 of the canonical JSON of what the library shares with
/// the keys that the source decides.
fn identity(
    project: &Project,
    graph: &Graph,
    node: usize,
    source_sha: &str,
    libs: &[(crate::native::Load, String)],
) -> Result<String> {
    let me = &graph.nodes[node];
    let module = &project.modules[me.module.expect("a module of the project")];
    let lib = project.lib(module);
    let Json::Obj(mut fields) = Json::of(&lib.identity) else {
        return Err(Error::new("lakeside gave an identity that is no object"));
    };
    let import = |edge: &Edge| {
        Json::Obj(BTreeMap::from([
            ("importAll".to_owned(), Json::Bool(edge.all)),
            ("isExported".to_owned(), Json::Bool(edge.public)),
            ("isMeta".to_owned(), Json::Bool(edge.meta)),
            ("module".to_owned(), Json::Str(graph.nodes[edge.node].name.clone())),
        ]))
    };
    let is_init = |edge: Option<&Edge>, meta: bool| {
        edge.is_some_and(|edge| graph.nodes[edge.node].name == "Init" && !edge.all && edge.public && edge.meta == meta)
    };
    let prelude = !(is_init(me.imports.first(), false) && is_init(me.imports.get(1), true));
    let flags = if me.is_module { &lib.identity_flags_module } else { &lib.identity_flags };
    fields.insert("module".to_owned(), Json::of(&module.components));
    fields.insert("source".to_owned(), Json::Str(format!("sha256:{source_sha}:{}", me.size)));
    fields.insert("source_name".to_owned(), Json::Str(module.source_name.clone()));
    fields.insert("is_module".to_owned(), Json::Bool(me.is_module));
    fields.insert("prelude".to_owned(), Json::Bool(prelude));
    fields.insert("imports".to_owned(), Json::Arr(me.imports.iter().map(import).collect()));
    fields.insert("lean_flags".to_owned(), Json::Arr(flags.iter().map(|flag| Json::Str(flag.clone())).collect()));
    // `pluginInitFnName`: from the file's name without `lib` and `_shared`
    let plugin = |(load, sha): &(crate::native::Load, String)| {
        let stem = load.file.file_stem().map(|stem| stem.to_string_lossy().into_owned()).unwrap_or_default();
        let stem = stem.strip_prefix("lib").unwrap_or(&stem);
        let stem = stem.strip_suffix("_shared").unwrap_or(stem);
        Json::Obj(BTreeMap::from([
            ("initFn".to_owned(), Json::Str(format!("initialize_{stem}"))),
            ("sha256".to_owned(), Json::Str(sha.clone())),
        ]))
    };
    let plugins = libs.iter().filter(|(load, _)| load.plugin).map(plugin).collect();
    let dynlibs = libs.iter().filter(|(load, _)| !load.plugin).map(|(_, sha)| Json::Str(sha.clone())).collect();
    fields.insert("plugins".to_owned(), Json::Arr(plugins));
    fields.insert("dynlibs".to_owned(), Json::Arr(dynlibs));
    let mut text = String::new();
    compress(&Json::Obj(fields), &mut text);
    Ok(sha256(text.as_bytes()))
}

/// What a key record says of its compile that has to be as the plug-in gave it, each that is not as a sentence: that it
/// can be read, its identity and its runtime (`Lean.ModuleUsage.Keys.encode`). Whether it loaded each import by its name, and what it says went wrong in the recording, are
/// for the reader of its keys (`crate::plug`).
fn check_keys(bytes: &[u8], identity: &str, runtime: Option<&str>) -> Vec<String> {
    let said = || -> Result<String> {
        let mut from = Dec::open(bytes, b"QKEY", crate::keys::VERSION)?;
        from.take(32)?;
        from.name()?;
        Ok(hex(from.bytes()?))
    };
    let (said, keys) = match (said(), crate::keys::read(bytes)) {
        (Ok(said), Ok(keys)) => (said, keys),
        (Err(error), _) | (_, Err(error)) => {
            return vec![format!("its key record can not be read: {error}")];
        }
    };
    let mut missing = Vec::new();
    if said != identity {
        missing.push(format!("its key record is of the compile {said}, and this one is {identity}"));
    }
    if keys.runtime.map(hex).as_deref() != runtime {
        missing.push("it ran with another Lean runtime than the one that was there when this build began".to_owned());
    }
    missing
}

/// What `lean` did.
pub(crate) struct Ran {
    pub(crate) stdout: String,
    pub(crate) stderr: String,
    pub(crate) code: i64,
}

/// Runs `lean` as `compileLeanModule` runs it: in the package's directory, with no variable but `LEAN_PATH` and those of
/// the project's compiles, and the source on its input.
fn run(project: &Project, lib: &Lib, args: &[String], source: Vec<u8>) -> Result<Ran> {
    let mut command = Command::new(&project.lean);
    command.args(args).current_dir(&lib.package_dir).env_clear().env("LEAN_PATH", &project.lean_path);
    command.envs(project.env.iter().map(|(name, value)| (name, value)));
    command.stdin(Stdio::piped()).stdout(Stdio::piped()).stderr(Stdio::piped());
    // First, since without this thread the compile would read an empty source.
    let (gives, given) = std::sync::mpsc::channel::<std::process::ChildStdin>();
    let writes = move || given.recv().map(|mut to| to.write_all(&source));
    let writer = std::thread::Builder::new().spawn(writes).on("the thread that writes the source")?;
    let mut child = command.spawn().map_err(|error| on(&project.lean, error))?;
    let _ = gives.send(child.stdin.take().expect("it is a pipe"));
    let out = child.wait_with_output().map_err(|error| on(&project.lean, error))?;
    // A compile that ends before it read its input has its own error.
    let _ = writer.join();
    let code = match (out.status.code(), std::os::unix::process::ExitStatusExt::signal(&out.status)) {
        (Some(code), _) => i64::from(code),
        (None, Some(signal)) => 128 + i64::from(signal),
        (None, None) => -1,
    };
    Ok(Ran {
        stdout: String::from_utf8_lossy(&out.stdout).into_owned(),
        stderr: String::from_utf8_lossy(&out.stderr).into_owned(),
        code,
    })
}

/// The log of a compile as Lake makes it from what `lean` printed (`Lake.logLeanOutput`).
struct Log {
    /// Each entry: its level and its text.
    entries: Vec<(&'static str, String)>,
}

impl Log {
    fn of(ran: &Ran, source_name: &str) -> Self {
        let mut entries = Vec::new();
        let mut text = String::new();
        for line in ran.stdout.split('\n') {
            if let Some((level, message)) = message_of(line, source_name) {
                if !text.is_empty() {
                    entries.push(("info", format!("stdout:\n{text}")));
                    text.clear();
                }
                if let Some(level) = level {
                    entries.push((level, message));
                }
            } else if !(text.is_empty() && line.is_empty()) {
                text.push_str(line);
                text.push('\n');
            }
        }
        if !text.is_empty() {
            entries.push(("info", format!("stdout:\n{text}")));
        }
        if !ran.stderr.is_empty() {
            entries.push(("info", format!("stderr:\n{}", ran.stderr.trim_ascii())));
        }
        // Lake fails the compile on either; it says so in an entry of its own but where Lean's errors say it.
        let has_errors = entries.iter().any(|(level, _)| *level == "error");
        if ran.code != 0 && !(ran.code == 1 && has_errors) || ran.code == 0 && has_errors {
            entries.push(("error", format!("Lean exited with code {}", ran.code)));
        }
        Self { entries }
    }

    /// The errors, if it failed.
    fn failed(&self) -> Option<String> {
        let errors: Vec<&str> =
            self.entries.iter().filter(|(level, _)| *level == "error").map(|(_, m)| m.trim()).collect();
        (!errors.is_empty()).then(|| errors.join("; "))
    }

    /// The text of the log file: Lake's entries from `info` on, as JSON.
    fn text(&self) -> String {
        let entry = |(level, message): &(&str, String)| {
            Json::Obj(BTreeMap::from([
                ("level".to_owned(), Json::Str((*level).to_owned())),
                ("message".to_owned(), Json::Str(message.clone())),
            ]))
        };
        let mut text = String::new();
        compress(&Json::Arr(self.entries.iter().map(entry).collect()), &mut text);
        text
    }
}

/// A line of `lean --json` as Lake logs it (`Lake.LogEntry.ofSerialMessage`): its level, or none for a silent message,
/// and its text. None for a line that is no message.
fn message_of(line: &str, source_name: &str) -> Option<(Option<&'static str>, String)> {
    let Ok(Value::Object(message)) = serde_json::from_str::<Value>(line) else {
        return None;
    };
    let level = match message.get("severity")?.as_str()? {
        "information" => "info",
        "warning" => "warning",
        "error" => "error",
        _ => return None,
    };
    let pos = message.get("pos")?;
    let (row, column) = (pos.get("line")?.as_u64()?, pos.get("column")?.as_u64()?);
    let data = message.get("data")?.as_str()?.trim_ascii();
    let caption = message.get("caption").and_then(Value::as_str).unwrap_or("").trim_ascii();
    let text = if caption.is_empty() { data.to_owned() } else { format!("{caption}:\n{data}") };
    let silent = message.get("isSilent").and_then(Value::as_bool).unwrap_or(false);
    Some(((!silent).then_some(level), format!("{source_name}:{row}:{column}: {text}")))
}

/// The parts of a module that a setup names, by the kind of its slot (`Lake.SlotFiles.slot`) and what the setup hands of
/// it (`Lake.HandedSlot.rows?`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
enum Rows {
    /// The `.olean` of a file without the `module` header.
    Legacy,
    /// The public parts of a file with it.
    Public,
    /// All its parts.
    All,
    /// Its `.olean` alone.
    Olean,
    /// Its `.olean` and its IR.
    OleanIr,
    /// Its IR alone.
    IrOnly,
}

/// The kind of a slot (`Lake.SlotKind`).
#[derive(Clone, Copy, PartialEq, Eq)]
enum Kind {
    Legacy,
    Module,
    All,
}

impl Rows {
    /// How many there are.
    const COUNT: usize = Self::IrOnly as usize + 1;

    /// The slot of a module, at the private level or not (`Lake.SlotFiles.slot`).
    fn slot(is_module: bool, all: bool) -> Self {
        match (is_module, all) {
            (false, _) => Self::Legacy,
            (true, true) => Self::All,
            (true, false) => Self::Public,
        }
    }

    fn kind(self) -> Kind {
        match self {
            Self::All => Kind::All,
            Self::Public => Kind::Module,
            _ => Kind::Legacy,
        }
    }

    /// The endings of the parts, in the rows of `setup.json`.
    fn parts(self) -> &'static [&'static [&'static str]] {
        match self {
            Self::Legacy => &[&["olean"]],
            Self::Public => &[&["olean", "olean.server"], &["ir.sig", "ir"]],
            Self::All => &[&["olean", "olean.server", "olean.private"], &["ir.sig", "ir"]],
            Self::Olean => &[&["olean"], &[]],
            Self::OleanIr => &[&["olean"], &["ir.sig", "ir"]],
            Self::IrOnly => &[&[], &["ir.sig", "ir"]],
        }
    }
}

/// The level at which a module imports (`Lake.ImporterLevel`).
#[derive(Clone, Copy, PartialEq, Eq)]
enum Level {
    Legacy,
    Module,
    ModuleAtServer,
}

/// A module that the slot walk has queued (`Lake.SlotQueued`).
struct Queued {
    node: usize,
    all: bool,
    meta: bool,
}

/// The walk of `Lake.walkSlots` for a build's `lean`, on the modules of the project.
struct Walk<'a> {
    graph: &'a Graph,
}

impl Walk<'_> {
    fn is_project(&self, edge: &Edge) -> bool {
        self.graph.nodes[edge.node].module.is_some()
    }

    fn imports(&self, node: usize) -> &[Edge] {
        &self.graph.nodes[node].imports
    }

    fn slot(&self, node: usize, all: bool) -> Rows {
        Rows::slot(self.graph.nodes[node].is_module, all)
    }

    /// `Lake.enqueueSlots`.
    fn enqueue(&self, non_module: bool, all: bool, meta: bool, node: usize, queue: &mut Vec<Queued>) {
        for edge in self.imports(node).iter().filter(|edge| self.is_project(edge)) {
            let reachable = all || edge.public;
            let next_all = non_module || all && edge.all;
            let next_meta = meta || reachable && edge.meta;
            if reachable || next_meta {
                queue.push(Queued { node: edge.node, all: next_all, meta: next_meta });
            }
        }
    }

    /// The slots of every module of the project that the module `root` at `level` loads (`Lake.walkSlots`, for `.build`).
    fn slots(&self, root: usize, level: Level) -> Vec<(usize, Rows)> {
        let non_module = level == Level::Legacy;
        let direct: Vec<&Edge> =
            self.imports(root).iter().filter(|edge| self.is_project(edge) && edge.node != root).collect();
        let count = self.graph.nodes.len();
        let mut slots: Vec<Option<Rows>> = vec![None; count];
        let mut queue = Vec::new();
        for edge in &direct {
            // `addDirectSlotM`: a plain import leaves a slot that is there
            if non_module || edge.all {
                slots[edge.node] = Some(self.slot(edge.node, true));
            } else {
                slots[edge.node].get_or_insert_with(|| self.slot(edge.node, false));
            }
            let meta = level == Level::ModuleAtServer || edge.meta;
            self.enqueue(non_module, non_module || edge.all, meta, edge.node, &mut queue);
        }
        let (mut all_visited, mut meta_visited) = (vec![false; count], vec![false; count]);
        while let Some(Queued { node, all, meta }) = queue.pop() {
            let existing = slots[node];
            let again = existing.is_none_or(|slot| {
                slot.kind() != Kind::Legacy && (all && !all_visited[node] || meta && !meta_visited[node])
            });
            if !again {
                continue;
            }
            all_visited[node] |= all;
            meta_visited[node] |= meta;
            let want_all = all_visited[node] || existing.is_some_and(|slot| slot.kind() == Kind::All);
            slots[node] = Some(self.slot(node, want_all));
            self.enqueue(non_module, all, meta, node, &mut queue);
        }
        let slots = slots.into_iter().enumerate().filter_map(|(node, slot)| Some((node, slot?)));
        if non_module {
            return slots.collect();
        }
        let mut meta_reached = meta_visited;
        direct.iter().filter(|edge| edge.meta).for_each(|edge| meta_reached[edge.node] = true);
        let data_reached = if level == Level::ModuleAtServer {
            self.data(direct.iter().map(|edge| (edge.node, edge.all)).collect())
        } else {
            HashSet::new()
        };
        // `handedSlot` and `HandedSlot.rows?`: only a module-system file's public slot is handed in part
        let hand = |(node, slot): (usize, Rows)| {
            let handed = match (slot.kind(), level) {
                (Kind::Module, Level::ModuleAtServer) if data_reached.contains(&node) => Rows::Public,
                (Kind::Module, Level::ModuleAtServer) => Rows::IrOnly,
                (Kind::Module, _) if meta_reached[node] => Rows::OleanIr,
                (Kind::Module, _) => Rows::Olean,
                _ => slot,
            };
            (node, handed)
        };
        slots.map(hand).collect()
    }

    /// The modules whose data the loader reads at the `.server` level (`Lake.dataWalk`).
    fn data(&self, mut queue: Vec<(usize, bool)>) -> HashSet<usize> {
        let (mut seen, mut seen_all) = (HashSet::new(), HashSet::new());
        while let Some((node, all)) = queue.pop() {
            if (if all { &seen_all } else { &seen }).contains(&node) {
                continue;
            }
            seen.insert(node);
            if all {
                seen_all.insert(node);
            }
            for edge in self.imports(node).iter().filter(|edge| self.is_project(edge)) {
                if edge.public || all {
                    queue.push((edge.node, all && edge.all));
                }
            }
        }
        seen
    }
}

/// The text of a setup file for the module at `node` that names what its compile would load of the project today, without
/// native code, or why it can not be compiled.
pub fn setup_of(project: &Project, graph: &Graph, node: usize) -> std::result::Result<String, String> {
    Setup::of(project, graph, node).map(|setup| setup.text())
}

/// The setup of a compile (`Lake.mkModuleSetup`, `Lean.ModuleSetup`), without what no library that is compiled here has:
/// plugins and shared libraries.
struct Setup {
    name: String,
    package: Option<String>,
    is_module: bool,
    options: Json,
    /// The entry of each module that it loads, from the last name to the first, as Lean prints an object.
    entries: Vec<Arc<Entry>>,
    /// The shared libraries that the compile loads, in their order ([`crate::native::loads`]).
    libs: Vec<crate::native::Load>,
    /// What the setups of the graph share.
    shared: Arc<Entries>,
}

impl Setup {
    /// The setup of the module `node`. Fails, with the reason, where a module that it imports can not be compiled.
    fn of(project: &Project, graph: &Graph, node: usize) -> std::result::Result<Self, String> {
        let me = &graph.nodes[node];
        let module = &project.modules[me.module.expect("a module of the project")];
        let lib = project.lib(module);
        let level = match (me.is_module, lib.in_server) {
            (false, _) => Level::Legacy,
            (true, false) => Level::Module,
            (true, true) => Level::ModuleAtServer,
        };
        let mut slots = Walk { graph }.slots(node, level);
        for other in slots.iter().map(|(at, _)| &graph.nodes[*at]) {
            if let Some(why) = &other.problem {
                return Err(format!("it imports {}, which can not be compiled: {why}", other.name));
            }
        }
        let shared = Entries::of(graph);
        // An object's keys in the order of Lean's `RBNode` of texts, from the last
        slots.sort_unstable_by_key(|(at, _)| Reverse(shared.rank[*at]));
        // `toolchainBoundaryListed`: the graph has an import only of a module of the project or of the toolchain's
        // manifest, and a module with any other has its problem, so each setup made here names all its compile loads.
        let entries = slots.iter().map(|(at, rows)| shared.entry(project, graph, *at, *rows)).collect();
        Ok(Self {
            name: module.name.clone(),
            package: lib.package_id.clone(),
            is_module: me.is_module,
            options: Json::of(&lib.options),
            entries,
            libs: Vec::new(),
            shared,
        })
    }

    /// Every file that it hands the compile, as `Lake.handedName` names them.
    fn paths(&self) -> impl Iterator<Item = String> + '_ {
        let libs = self.libs.iter().map(|load| load.file.display().to_string());
        self.entries.iter().flat_map(|entry| entry.paths().cloned()).chain(libs)
    }

    /// The device, inode and state of each file that it hands the compile, as Lake writes them for `lean --reads-stamps`, and
    /// each file of a module below it among them that somebody else wrote in this run ([`Entries::is_foreign`]).
    fn stamps(&self) -> Stamped {
        let (mut text, mut foreign) = (String::new(), Vec::new());
        // Each library first, where its path is its own real path (`lib` lines of `Lake.Module.recBuildLean`)
        for file in self.libs.iter().map(|load| &load.file) {
            let path = file.display().to_string();
            let is_real = file.canonicalize().is_ok_and(|real| real == *file);
            if let (true, false, Ok(meta)) = (is_real, path.contains(['\t', '\n']), std::fs::metadata(file)) {
                self.shared.saw(&path, &meta);
                let _ = writeln!(text, "lib\t{path}\t{}\t{}\t{}", meta.dev(), meta.ino(), state_of(&meta));
            }
        }
        for entry in &self.entries {
            let stamped = entry.stamps(&self.shared);
            text.push_str(&stamped.text);
            foreign.extend(stamped.foreign.iter().cloned());
        }
        Stamped { text, foreign }
    }

    /// The fields of the setup but `importArts`, by their keys (`ModuleSetup`'s `ToJson`).
    fn fields(&self) -> BTreeMap<String, Json> {
        self.fields_with(|load| load.file.display().to_string())
    }

    /// The same, where each library that the compile loads has this name.
    fn fields_with(&self, name: impl Fn(&crate::native::Load) -> String) -> BTreeMap<String, Json> {
        let path = |load: &crate::native::Load| Json::Str(name(load));
        let plugin = |load: &crate::native::Load| Json::Obj(BTreeMap::from([("path".to_owned(), path(load))]));
        let mut fields = BTreeMap::from([
            ("name".to_owned(), Json::Str(self.name.clone())),
            ("isModule".to_owned(), Json::Bool(self.is_module)),
            ("dynlibs".to_owned(), Json::Arr(self.libs.iter().filter(|load| !load.plugin).map(path).collect())),
            ("plugins".to_owned(), Json::Arr(self.libs.iter().filter(|load| load.plugin).map(plugin).collect())),
            ("options".to_owned(), self.options.clone()),
            ("importArtsComplete".to_owned(), Json::Bool(true)),
            ("toolchainByName".to_owned(), Json::Bool(true)),
        ]);
        if let Some(package) = &self.package {
            fields.insert("package".to_owned(), Json::Str(package.clone()));
        }
        fields
    }

    /// The setup of the same compile in a directory in which each file has the name that [`There`] gives it, on one line.
    fn text_there(&self, name: impl Fn(&crate::native::Load) -> String) -> String {
        let mut fields = self.fields_with(name);
        // its place among the keys
        fields.insert("importArts".to_owned(), Json::Null);
        let mut text = String::new();
        for (at, (key, value)) in fields.iter().enumerate() {
            text.push(if at == 0 { '{' } else { ',' });
            quoted(key, &mut text);
            text.push(':');
            if key == "importArts" {
                text.push('{');
                for (at, entry) in self.entries.iter().rev().enumerate() {
                    if at > 0 {
                        text.push(',');
                    }
                    text.push_str(&entry.there.text);
                }
                text.push('}');
            } else {
                compress(value, &mut text);
            }
        }
        text.push('}');
        text
    }

    /// The whole setup as Lean holds it.
    fn json(&self) -> Json {
        let mut fields = self.fields();
        let arts = self.entries.iter().map(|entry| (entry.name.clone(), entry.json.clone())).collect();
        fields.insert("importArts".to_owned(), Json::Obj(arts));
        Json::Obj(fields)
    }

    /// The text of the setup file (`Lake.setupText`). Where the entries go on lines of their own, as they do once a setup
    /// names more than a few modules, each is copied from its text. Else the setup is printed whole.
    fn text(&self) -> String {
        // `{` and `}`, each entry, and `, ` between two
        let flat = 2 + self.entries.iter().map(|entry| entry.flat + 2).sum::<usize>() - 2;
        // The object of `importArts`, on a line of its own at the column 1, breaks where it does not fit with the comma
        // after it. Then nothing of the setup fits on a line.
        if self.entries.is_empty() || 1 + flat < WIDTH {
            return pretty(&render(&self.json()), WIDTH, 0, 0);
        }
        let mut fields = self.fields();
        // its place among the keys
        fields.insert("importArts".to_owned(), Json::Null);
        let mut text = String::from("{");
        for (at, (key, value)) in fields.iter().rev().enumerate() {
            if at > 0 {
                text.push_str(",\n ");
            }
            if key == "importArts" {
                text.push_str("\"importArts\":\n {");
                for (at, entry) in self.entries.iter().enumerate() {
                    if at > 0 {
                        text.push_str(",\n  ");
                    }
                    text.push_str(if at + 1 == self.entries.len() { &entry.last } else { &entry.inner });
                }
                text.push('}');
            } else {
                let after = if at + 1 == fields.len() { "}" } else { "," };
                text.push_str(&pretty_in(&key_value(key, value), 1, after));
            }
        }
        text.push('}');
        text
    }
}

/// The state of a file as the runtime's read record writes it (`Lake.stateOf`).
fn state_of(meta: &std::fs::Metadata) -> String {
    let kind = if meta.is_dir() {
        "dir"
    } else if meta.is_file() {
        "file"
    } else if meta.file_type().is_symlink() {
        "link"
    } else {
        "other"
    };
    format!("{kind}:{}:{}.{:09}:{}.{:09}", meta.len(), meta.mtime(), meta.mtime_nsec(), meta.ctime(), meta.ctime_nsec())
}

/// The entry of one module in the setups that name it with the same parts: its JSON, and its text, which goes on lines of
/// its own at the column 2, before a comma or before the end of `importArts`.
struct Entry {
    name: String,
    /// The paths of its parts, in their rows.
    rows: Vec<Vec<String>>,
    json: Json,
    /// The width of its text on one line.
    flat: usize,
    /// Its text before a comma.
    inner: String,
    /// Its text as the last of `importArts`.
    last: String,
    /// See [`Entry::stamps`].
    stamps: Mutex<Option<Arc<Stamped>>>,
    /// Whether another build wrote one of its files in this run, or took it away ([`Ready::reading`]).
    is_shared: AtomicBool,
    /// The step of the last look at its files for compiles that ended ([`Entries::disturbed`]).
    looked_at: AtomicU64,
    there: There,
}

/// The lines of the files of an entry in the stamps of a compile, and those of its files that somebody else wrote in this run.
struct Stamped {
    text: String,
    foreign: Vec<String>,
}

/// A module that a compile elsewhere is given: its files lie in one directory there with those of all others.
#[derive(Default)]
pub(crate) struct There {
    /// What stands for it in the setup: its name and its value, on one line.
    text: String,
    /// The first part of the names of its files, which says of which package it is.
    package: String,
    /// The name of each of its files there, and the file here.
    pub(crate) files: Vec<(String, PathBuf)>,
    /// What these names have before the part, and the unit that made the files.
    of: (String, String),
    /// What [`Ready::inputs_there`] says of these files, until the module compiles again or the build knows another result of it
    /// ([`Entries::forget`]).
    lines: Mutex<Option<Arc<str>>>,
}

/// What the setups of a graph share.
pub(crate) struct Entries {
    /// The entry of each module with each of its parts, once a compile was handed it.
    of: Vec<[OnceLock<Arc<Entry>>; Rows::COUNT]>,
    /// The place of each module's name among all.
    rank: Vec<usize>,
    /// The change time of a file that the plug-in wrote in its own directory when it began ([`Entries::begin`]): a file with
    /// this change time or a later one changed in this run.
    began: Mutex<Option<(i64, i64)>>,
    /// What this run made of files, by their device and inode: what a look found right after a compile put one in its place,
    /// and what the store says of one after it gave it another name ([`Entries::named`]).
    ours: Mutex<HashMap<(u64, u64), Made>>,
    /// How many times each module that compiles here was decided once more since it last ended ([`Compiled::again`]).
    tries: Mutex<HashMap<usize, u32>>,
    /// The files that somebody else wrote that each such module accepts at its next try, each as a look found it
    /// ([`Entries::accept`]).
    accepted: Mutex<HashMap<usize, Vec<(String, Look)>>>,
    /// Each file that a compile here was handed in this run, by its path, as the last look found it.
    handed: Mutex<HashMap<String, Saw>>,
    /// The last step: compiles that were handed their files, looks for compiles that ended, and writes that a look found have
    /// numbers in one order.
    steps: AtomicU64,
    /// The step of the last write that a look found.
    last_written: AtomicU64,
    /// Each module that `lean` compiled here, until its record is written ([`Entries::disturbed`]).
    ran: Mutex<HashMap<usize, HandedTo>>,
    /// The modules that somebody disturbed in this run. They start again, and then look themselves ([`Ready::moved`]).
    watched: Mutex<HashSet<usize>>,
}

/// A file that a compile was handed, as the last look found it, with how many names it had then.
struct Saw {
    look: Look,
    names: u64,
    /// The step at which a look found that somebody wrote into it, or 0.
    written: u64,
}

/// What a compile was handed.
struct HandedTo {
    /// The step at which that was.
    at: u64,
    entries: Vec<Arc<Entry>>,
    libs: Vec<String>,
}

/// A file that this run made: what a look at it found, and how many names it had then, where that is known.
#[derive(Clone, Copy)]
struct Made {
    look: Look,
    names: Option<u64>,
}

impl Entries {
    /// Those of `graph`.
    pub(crate) fn of(graph: &Graph) -> Arc<Self> {
        graph.entries.get_or_init(|| Arc::new(Self::new(&graph.nodes))).clone()
    }

    fn new(nodes: &[Node]) -> Self {
        let mut by_name: Vec<usize> = (0..nodes.len()).collect();
        by_name.sort_unstable_by(|one, two| nodes[*one].name.cmp(&nodes[*two].name));
        let mut rank = vec![0; nodes.len()];
        by_name.into_iter().enumerate().for_each(|(place, node)| rank[node] = place);
        let of = nodes.iter().map(|_| std::array::from_fn(|_| OnceLock::new())).collect();
        Self {
            of,
            rank,
            began: Mutex::default(),
            ours: Mutex::default(),
            tries: Mutex::default(),
            accepted: Mutex::default(),
            handed: Mutex::default(),
            steps: AtomicU64::new(0),
            last_written: AtomicU64::new(0),
            ran: Mutex::default(),
            watched: Mutex::default(),
        }
    }

    /// The next step.
    fn step(&self) -> u64 {
        self.steps.fetch_add(1, Ordering::SeqCst) + 1
    }

    /// Takes what a look found at `path`, holds it against the last one, and says whether somebody wrote into the file since.
    /// Another file in its place is no write into the one that a compile has mapped. A new name of the file, or one less, changes
    /// the time of a change too, as another build does that puts the file in its place from the same store.
    fn saw(&self, path: &str, meta: &std::fs::Metadata) -> bool {
        let (look, names) = (look_of(meta), meta.nlink());
        let mut handed = self.handed.lock().unwrap_or_else(PoisonError::into_inner);
        let Some(saw) = handed.get_mut(path) else {
            handed.insert(path.to_owned(), Saw { look, names, written: 0 });
            return false;
        };
        let (((dev, ino, size), [modified, modified_ns, ..]), names_then) = (look, saw.names);
        let ((dev_then, ino_then, size_then), [modified_then, modified_ns_then, ..]) = saw.look;
        let is_named =
            (size, modified, modified_ns) == (size_then, modified_then, modified_ns_then) && names != names_then;
        let is_written =
            (dev, ino) == (dev_then, ino_then) && look != saw.look && !is_named && self.is_foreign(&look, names);
        (saw.look, saw.names) = (look, names);
        if is_written {
            saw.written = self.step();
            self.last_written.store(saw.written, Ordering::SeqCst);
        }
        is_written
    }

    /// Of these modules, whose records are written next, those that `lean` compiled here and that were handed a file which
    /// somebody wrote into after that, each with that file. A `lean` has each file mapped while it runs, so what is written into
    /// it then can reach the compile, and nothing that the compile says shows it ([`other_than_handed`]). The look comes after
    /// the end of each of these compiles, so it finds each such write, and can find one that came after that end too.
    ///
    /// It is one look at each file for all of these compiles together. They share most of their files, and a look for each
    /// compile by itself takes as long as all else that the plug-in does.
    pub(crate) fn disturbed(&self, ended: &[usize]) -> Vec<(usize, String)> {
        let ran: Vec<(usize, HandedTo)> = {
            let mut ran = self.ran.lock().unwrap_or_else(PoisonError::into_inner);
            ended.iter().filter_map(|node| Some((*node, ran.remove(node)?))).collect()
        };
        if ran.is_empty() {
            return Vec::new();
        }
        crate::hold::at("compiles are looked at");
        let now = self.step();
        let look = |path: &String| std::fs::metadata(path).is_ok_and(|meta| self.saw(path, &meta));
        for entry in ran.iter().flat_map(|(_, to)| &to.entries) {
            if entry.looked_at.swap(now, Ordering::Relaxed) == now {
                continue;
            }
            let written: Vec<&String> = entry.paths().filter(|path| look(path)).collect();
            if !written.is_empty() {
                // The next compile is handed it as it is now.
                entry.forget();
            }
        }
        for path in ran.iter().flat_map(|(_, to)| &to.libs).collect::<HashSet<_>>() {
            look(path);
        }
        let last = self.last_written.load(Ordering::SeqCst);
        let handed = self.handed.lock().unwrap_or_else(PoisonError::into_inner);
        let disturbed = ran.iter().filter(|(_, to)| to.at < last).filter_map(|(node, to)| {
            let mut paths = to.entries.iter().flat_map(|entry| entry.paths()).chain(&to.libs);
            let path = paths.find(|path| handed.get(*path).is_some_and(|saw| saw.written > to.at))?;
            Some((*node, path.clone()))
        });
        let disturbed: Vec<(usize, String)> = disturbed.collect();
        let mut watched = self.watched.lock().unwrap_or_else(PoisonError::into_inner);
        watched.extend(disturbed.iter().map(|(node, _)| *node));
        disturbed
    }

    /// How many times the module at `node` was decided once more since it last ended.
    fn tries(&self, node: usize) -> u32 {
        self.tries.lock().unwrap_or_else(PoisonError::into_inner).get(&node).copied().unwrap_or(0)
    }

    /// It is decided once more: how many times now.
    fn tried(&self, node: usize) -> u32 {
        let mut tries = self.tries.lock().unwrap_or_else(PoisonError::into_inner);
        let count = tries.entry(node).or_default();
        *count += 1;
        *count
    }

    /// It ended.
    fn untried(&self, node: usize) {
        self.tries.lock().unwrap_or_else(PoisonError::into_inner).remove(&node);
        self.accepted.lock().unwrap_or_else(PoisonError::into_inner).remove(&node);
    }

    /// The module at `node` is decided once more, and at its next try it accepts the file at `path`, which somebody else wrote,
    /// while a look finds it as now: the engine looks at it before that try. It stays foreign for all others.
    fn accept(&self, node: usize, path: String, look: Look) {
        self.accepted.lock().unwrap_or_else(PoisonError::into_inner).entry(node).or_default().push((path, look));
    }

    /// Whether the module at `node` accepts the file at `path` as it is now ([`Entries::accept`]).
    fn accepts(&self, node: usize, path: &str) -> bool {
        let accepted = self.accepted.lock().unwrap_or_else(PoisonError::into_inner);
        let Some(files) = accepted.get(&node) else { return false };
        let Ok(meta) = std::fs::symlink_metadata(path) else { return false };
        let now = look_of(&meta);
        files.iter().any(|(file, look)| file == path && *look == now)
    }

    /// Takes the time of the kernel's clock from a file that it writes in its own directory, where the compiles write first,
    /// before the engine looks at any file, and removes that file. The local file systems of the build have that clock. A
    /// build directory on a network file system can have another one, and there a write can be seen too late or too soon.
    pub(crate) fn begin(&self, project: &Project) {
        let mut dirs = project.libs.iter().map(|lib| &lib.stages);
        if let Some(dir) = dirs.clone().find(|dir| dir.starts_with(&project.root)).or_else(|| dirs.next()) {
            self.begin_in(dir);
        }
    }

    fn begin_in(&self, dir: &Path) {
        let file = dir.join(format!(".began.{}", std::process::id()));
        if std::fs::create_dir_all(dir).and_then(|()| std::fs::write(&file, b"")).is_err() {
            return;
        }
        if let Ok(meta) = std::fs::symlink_metadata(&file) {
            *self.began.lock().unwrap_or_else(PoisonError::into_inner) = Some((meta.ctime(), meta.ctime_nsec()));
        }
        let _ = std::fs::remove_file(&file);
    }

    /// Whether somebody else wrote the file that a look found so, with this many names, in this run: it is another file than
    /// this run made, or it changed after the plug-in began, and this run did not make it. A file that this run made and that
    /// has more names now, with the same bytes and time of a change of them, got a name from the store, which keeps the
    /// outputs of a unit that ran before the plug-in hears of that ([`Entries::named`]). Until it hears of that, a write into
    /// the file that puts back its size and its time of a change of the bytes is not seen.
    fn is_foreign(&self, found: &Look, names: u64) -> bool {
        let ((dev, ino, size), [modified, modified_ns, changed, changed_ns]) = *found;
        if let Some(made) = self.ours.lock().unwrap_or_else(PoisonError::into_inner).get(&(dev, ino)) {
            let ((_, _, was), [was_modified, was_modified_ns, ..]) = made.look;
            let is_same = (size, modified, modified_ns) == (was, was_modified, was_modified_ns);
            let is_named = is_same && made.names.is_some_and(|had| names > had);
            return made.look != *found && !is_named;
        }
        let began = *self.began.lock().unwrap_or_else(PoisonError::into_inner);
        began.is_some_and(|began| (changed, changed_ns) >= began)
    }

    /// This run put a file in its place, and a look right after that found this, with this many names.
    fn made(&self, found: Look, names: u64) {
        let ((dev, ino, _), _) = found;
        let made = Made { look: found, names: Some(names) };
        self.ours.lock().unwrap_or_else(PoisonError::into_inner).insert((dev, ino), made);
    }

    /// The store gave these files another name, which changed their change time and nothing else. Where this run made one or
    /// did not see it yet, it holds as it is after that, also at each other path of the file. Or it put a file back, and both
    /// stamps are those that its last look found: that can be a copy, a new file that nothing else tells from one that somebody
    /// else wrote. A file that this run knows holds so only where its size and the time of a change of its bytes stayed; else it
    /// changed in this run, and is held as written by somebody else. A file with another stamp at that place is none that the
    /// store put there, so this looks at no file itself.
    pub(crate) fn named(&self, names: &[incremental::plugin::OwnName]) {
        let look = |stamp: &incremental::world::Stamp| -> Look {
            let (dev, ino) = stamp.file;
            ((dev, ino, stamp.size), [stamp.modified.0, stamp.modified.1, stamp.changed.0, stamp.changed.1])
        };
        let mut ours = self.ours.lock().unwrap_or_else(PoisonError::into_inner);
        for name in names {
            let (before, after) = (look(&name.before), look(&name.after));
            let ((_, _, size), [modified, modified_ns, ..]) = after;
            let is_same = |made: &Made| {
                let ((_, _, was), [was_modified, was_modified_ns, ..]) = made.look;
                (size, modified, modified_ns) == (was, was_modified, was_modified_ns)
            };
            let known = ours.get(&name.after.file).copied();
            if known.is_none_or(|made| made.look == before || before == after && is_same(&made)) {
                // Any change of it after this one is seen.
                ours.insert(name.after.file, Made { look: after, names: None });
            }
        }
    }

    /// Whether somebody else wrote a file of the module at `node` in this run ([`Entries::is_foreign`]).
    pub(crate) fn has_foreign(&self, project: &Project, graph: &Graph, node: usize) -> bool {
        let Some(at) = graph.nodes[node].module else { return false };
        let module = &project.modules[at];
        let files = Files::of(project.lib(module), module);
        let parts = ["olean", "olean.server", "olean.private", "ilean", "ir.sig", "ir", "c"];
        let is_foreign = |part: &&str| {
            std::fs::symlink_metadata(files.part(part)).is_ok_and(|meta| self.is_foreign(&look_of(&meta), meta.nlink()))
        };
        parts.iter().any(is_foreign)
    }

    /// Forgets which files the module at `node` has, since it compiled, or its files come back from the store: they are
    /// other files then.
    pub(crate) fn forget(&self, node: usize) {
        for entry in self.of[node].iter().filter_map(OnceLock::get) {
            *entry.there.lines.lock().unwrap_or_else(PoisonError::into_inner) = None;
            *entry.stamps.lock().unwrap_or_else(PoisonError::into_inner) = None;
        }
    }

    fn entry(&self, project: &Project, graph: &Graph, node: usize, rows: Rows) -> Arc<Entry> {
        self.of[node][rows as usize].get_or_init(|| Arc::new(Entry::of(project, &graph.nodes[node], rows))).clone()
    }
}

impl Entry {
    fn of(project: &Project, node: &Node, rows: Rows) -> Self {
        let module = &project.modules[node.module.expect("a module of the project")];
        let base = project.lib(module).lib_dir.join(&module.path).display().to_string();
        let kind = rows;
        let rows: Vec<Vec<String>> =
            rows.parts().iter().map(|row| row.iter().map(|part| format!("{base}.{part}")).collect()).collect();
        let arts = Json::Arr(rows.iter().map(|row| Json::Arr(row.iter().cloned().map(Json::Str).collect())).collect());
        let json = Json::Obj(BTreeMap::from([
            ("arts".to_owned(), arts),
            ("contrib".to_owned(), Json::Str(format!("{base}.qcontrib"))),
            ("origin".to_owned(), Json::Str("workspace".to_owned())),
        ]));
        let doc = key_value(&node.name, &json);
        let there = There::of(project, node, kind);
        Self {
            name: node.name.clone(),
            rows,
            flat: flat(&doc),
            inner: pretty_in(&doc, 2, ","),
            last: pretty_in(&doc, 2, "},"),
            json,
            stamps: Mutex::default(),
            is_shared: AtomicBool::new(false),
            looked_at: AtomicU64::new(0),
            there,
        }
    }

    fn paths(&self) -> impl Iterator<Item = &String> {
        self.rows.iter().flatten()
    }

    /// Its lines in the stamps are looked at anew ([`Entry::stamps`]).
    fn forget(&self) {
        *self.there.lines.lock().unwrap_or_else(PoisonError::into_inner) = None;
        *self.stamps.lock().unwrap_or_else(PoisonError::into_inner) = None;
    }

    /// The lines of its files in the stamps of a compile. A module's files are made before anything imports it, so they are
    /// looked at once, as in Lake, which has the stamps from when it hashed the files, and once more only where the module
    /// compiled again or its files came back ([`Entries::forget`]). Who looks first looks, and the others wait for that. The
    /// same look finds what somebody else wrote in this run ([`Entries::is_foreign`]).
    fn stamps(&self, shared: &Entries) -> Arc<Stamped> {
        let mut known = self.stamps.lock().unwrap_or_else(PoisonError::into_inner);
        if let Some(stamped) = &*known {
            return stamped.clone();
        }
        let (mut text, mut foreign, mut has_all) = (String::new(), Vec::new(), true);
        for path in self.paths().filter(|path| !path.contains(['\t', '\n'])) {
            match std::fs::metadata(path) {
                Ok(meta) => {
                    shared.saw(path, &meta);
                    let _ = writeln!(text, "{path}\t{}\t{}\t{}", meta.dev(), meta.ino(), state_of(&meta));
                    if shared.is_foreign(&look_of(&meta), meta.nlink()) {
                        foreign.push(path.clone());
                    }
                }
                Err(_) => has_all = false,
            }
        }
        let stamped = Arc::new(Stamped { text, foreign });
        if has_all {
            *known = Some(stamped.clone());
        }
        stamped
    }
}

impl There {
    /// The digest of each of its files as the service names it, from the result that the build knows of the module
    /// ([`crate::known`]): never from what lies at the file's place here.
    pub(crate) fn digests(&self, known: &crate::known::Known) -> Result<Vec<String>> {
        let digest = |(name, file): &(String, PathBuf)| {
            let part = name.strip_prefix(&self.of.0).unwrap_or(name);
            Ok(known.digest(&self.of.1, part, file)?.0)
        };
        self.files.iter().map(digest).collect()
    }

    /// Lake does not say there where the contribution record is, which the compile does not read.
    fn of(project: &Project, node: &Node, rows: Rows) -> Self {
        let module = &project.modules[node.module.expect("a module of the project")];
        let lib = project.lib(module);
        if !project.is_elsewhere {
            return Self::default();
        }
        let package = format!("lib/{}", lib.package_there);
        let (base, here) = (format!("{package}/{}", module.path), lib.lib_dir.join(&module.path));
        let name = |part: &&str| format!("{base}.{part}");
        let arts = rows.parts().iter().map(|row| Json::Arr(row.iter().map(|part| Json::Str(name(part))).collect()));
        let mut text = String::new();
        quoted(&node.name, &mut text);
        text.push(':');
        let value = [("arts", Json::Arr(arts.collect())), ("origin", Json::Str("workspace".to_owned()))];
        compress(&Json::Obj(value.map(|(key, value)| (key.to_owned(), value)).into()), &mut text);
        let file = |part: &&str| (name(part), PathBuf::from(format!("{}.{part}", here.display())));
        let files = rows.parts().iter().flat_map(|row| row.iter().map(file)).collect();
        let of = (format!("{base}."), node.name.clone());
        Self { text, package, files, of, lines: Mutex::default() }
    }
}

/// A JSON value as Lean holds it (`Lean.Json`): the keys of an object in the order of their bytes.
#[derive(Clone, Debug, PartialEq)]
enum Json {
    Null,
    Bool(bool),
    Num(String),
    Str(String),
    Arr(Vec<Json>),
    Obj(BTreeMap<String, Json>),
}

impl Json {
    fn of(value: &Value) -> Self {
        match value {
            Value::Null => Self::Null,
            Value::Bool(value) => Self::Bool(*value),
            Value::Number(number) => Self::Num(number.to_string()),
            Value::String(text) => Self::Str(text.clone()),
            Value::Array(values) => Self::Arr(values.iter().map(Self::of).collect()),
            Value::Object(fields) => {
                Self::Obj(fields.iter().map(|(key, value)| (key.clone(), Self::of(value))).collect())
            }
        }
    }
}

/// A text in quotes, as Lean writes it (`Lean.Json.renderString`): `"`, `\`, a new line and a return with a backslash,
/// another character below 32 as `\u00..`, all others as they are.
fn quoted(text: &str, out: &mut String) {
    out.push('"');
    for c in text.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            c if u32::from(c) < 0x20 => {
                let _ = write!(out, "\\u{:04x}", u32::from(c));
            }
            c => out.push(c),
        }
    }
    out.push('"');
}

/// `Lean.Json.compress`: on one line, without spaces, the keys of an object in their order.
fn compress(json: &Json, out: &mut String) {
    match json {
        Json::Null => out.push_str("null"),
        Json::Bool(value) => out.push_str(if *value { "true" } else { "false" }),
        Json::Num(number) => out.push_str(number),
        Json::Str(text) => quoted(text, out),
        Json::Arr(values) => {
            out.push('[');
            for (at, value) in values.iter().enumerate() {
                if at > 0 {
                    out.push(',');
                }
                compress(value, out);
            }
            out.push(']');
        }
        Json::Obj(fields) => {
            out.push('{');
            for (at, (key, value)) in fields.iter().enumerate() {
                if at > 0 {
                    out.push(',');
                }
                quoted(key, out);
                out.push(':');
                compress(value, out);
            }
            out.push('}');
        }
    }
}

/// A document of Lean's printer (`Std.Format`), with what a JSON value needs of it: no text has a new line in it, and
/// every group puts all its lines on lines of their own, or none.
enum Doc {
    Nil,
    Line,
    /// A text and its width in characters.
    Text(String, usize),
    Nest(usize, Rc<Doc>),
    Append(Rc<Doc>, Rc<Doc>),
    Group(Rc<Doc>),
}

fn text(text: impl Into<String>) -> Rc<Doc> {
    let text = text.into();
    let width = text.chars().count();
    Rc::new(Doc::Text(text, width))
}

fn append(one: Rc<Doc>, two: Rc<Doc>) -> Rc<Doc> {
    Rc::new(Doc::Append(one, two))
}

/// `Std.Format.joinSep` with `"," ++ Format.line`.
fn join(docs: Vec<Rc<Doc>>) -> Rc<Doc> {
    let mut docs = docs.into_iter();
    let Some(first) = docs.next() else {
        return Rc::new(Doc::Nil);
    };
    docs.fold(first, |done, doc| append(append(done, append(text(","), Rc::new(Doc::Line))), doc))
}

/// `Std.Format.bracket`.
fn bracket(open: &str, doc: Rc<Doc>, close: &str) -> Rc<Doc> {
    Rc::new(Doc::Group(Rc::new(Doc::Nest(open.chars().count(), append(append(text(open), doc), text(close))))))
}

fn quoted_text(key: &str) -> Rc<Doc> {
    let mut out = String::new();
    quoted(key, &mut out);
    text(out)
}

/// A key and its value in an object (`renderKV` of `Lean.Json.render`).
fn key_value(key: &str, value: &Json) -> Rc<Doc> {
    let head = append(append(quoted_text(key), text(":")), Rc::new(Doc::Line));
    Rc::new(Doc::Group(append(head, render(value))))
}

/// `Lean.Json.render`: an object's keys from the last to the first.
fn render(json: &Json) -> Rc<Doc> {
    match json {
        Json::Null => text("null"),
        Json::Bool(value) => text(if *value { "true" } else { "false" }),
        Json::Num(number) => text(number.clone()),
        Json::Str(value) => quoted_text(value),
        Json::Arr(values) => bracket("[", join(values.iter().map(render).collect()), "]"),
        Json::Obj(fields) => {
            bracket("{", join(fields.iter().rev().map(|(key, value)| key_value(key, value)).collect()), "}")
        }
    }
}

/// How wide a document is on one line.
fn flat(doc: &Rc<Doc>) -> usize {
    measure(std::iter::once((doc.clone(), true)), usize::MAX)
}

/// How wide these documents are, in their order, each on one line where its flag says so, up to the first line that
/// breaks, or until they are wider than `width` (`spaceUptoLine'` of `Std.Format`).
fn measure(mut docs: impl Iterator<Item = (Rc<Doc>, bool)>, width: usize) -> usize {
    // The parts of the document being measured, the next last.
    let mut stack: Vec<(Rc<Doc>, bool)> = Vec::new();
    let mut space = 0usize;
    while let Some((doc, flatten)) = stack.pop().or_else(|| docs.next()) {
        match &*doc {
            Doc::Nil => {}
            Doc::Line if flatten => space += 1,
            Doc::Line => return space,
            Doc::Text(_, width) => space = space.saturating_add(*width),
            Doc::Nest(_, inner) => stack.push((inner.clone(), flatten)),
            Doc::Append(one, two) => {
                stack.push((two.clone(), flatten));
                stack.push((one.clone(), flatten));
            }
            Doc::Group(inner) => stack.push((inner.clone(), true)),
        }
        if space > width {
            return space;
        }
    }
    space
}

/// A document to print, at its indentation.
struct Item {
    doc: Rc<Doc>,
    indent: usize,
}

/// A group of `Std.Format`'s printer: whether its lines are spaces (`None` outside of any group), and its documents, the
/// next last.
struct Group {
    flatten: Option<bool>,
    items: Vec<Item>,
}

/// `Std.Format.pretty` with the width `width`, from the column `column`, the lines indented by `indent`.
fn pretty(doc: &Rc<Doc>, width: usize, column: usize, indent: usize) -> String {
    print(vec![Item { doc: doc.clone(), indent }], width, column)
}

/// The text of `doc` at the column `column` and indented as far, where `after` follows it up to the next line: as one
/// of the keys of a setup that goes on lines of their own, or one of its entries of `importArts`.
fn pretty_in(doc: &Rc<Doc>, column: usize, after: &str) -> String {
    let items = vec![Item { doc: text(after), indent: column }, Item { doc: doc.clone(), indent: column }];
    let mut out = print(items, WIDTH, column);
    out.truncate(out.len() - after.len());
    out
}

/// The printer of `Std.Format` (`be`, `pushGroup`), for documents of [`Doc`]. `items` are the next last.
fn print(items: Vec<Item>, width: usize, column: usize) -> String {
    let mut out = String::new();
    let mut column = column;
    let mut groups = vec![Group { flatten: None, items }];
    while let Some(group) = groups.last_mut() {
        let Some(item) = group.items.pop() else {
            groups.pop();
            continue;
        };
        let flatten = group.flatten == Some(true);
        match &*item.doc {
            Doc::Nil => {}
            Doc::Text(text, width) => {
                out.push_str(text);
                column += width;
            }
            Doc::Line if flatten => {
                out.push(' ');
                column += 1;
            }
            Doc::Line => {
                out.push('\n');
                out.extend(std::iter::repeat_n(' ', item.indent));
                column = item.indent;
            }
            Doc::Nest(by, inner) => group.items.push(Item { doc: inner.clone(), indent: item.indent + by }),
            Doc::Append(one, two) => {
                group.items.push(Item { doc: two.clone(), indent: item.indent });
                group.items.push(Item { doc: one.clone(), indent: item.indent });
            }
            Doc::Group(inner) if flatten => group.items.push(Item { doc: inner.clone(), indent: item.indent }),
            Doc::Group(inner) => {
                // It is flat where it fits on one line with all that follows it up to the next line (`pushGroup`).
                let room = width.saturating_sub(column);
                let rest = groups.iter().rev().flat_map(|group| {
                    let flatten = group.flatten == Some(true);
                    group.items.iter().rev().map(move |item| (item.doc.clone(), flatten))
                });
                let fits = measure(std::iter::once((inner.clone(), true)).chain(rest), room) <= room;
                groups
                    .push(Group { flatten: Some(fits), items: vec![Item { doc: inner.clone(), indent: item.indent }] });
            }
        }
    }
    out
}

/// What a compile made for itself: files and directories at random names, and what it made in such a directory.
/// What it does with these is no input, as for Lake (`ModuleReads.classify`).
#[derive(Default)]
struct Scratch {
    /// Each by its path, device and inode: another file can get the inode of one that is gone.
    made: HashSet<(String, String, String)>,
    /// The directories, each with the names that the compile made there.
    dirs: HashMap<String, Vec<String>>,
}

/// `path` lexically normalized (`Lean.ReadRecord.normalizePath`): `.` and empty parts dropped, `..` with the part before
/// it; none for a `..` with no part before it.
fn normalize(path: &str) -> Option<String> {
    let mut out: Vec<&str> = Vec::new();
    for part in path.split('/') {
        match part {
            "" | "." => {}
            ".." => {
                out.pop()?;
            }
            part => out.push(part),
        }
    }
    let body = out.join("/");
    Some(if path.starts_with('/') { format!("/{body}") } else { body })
}

/// The directory of `path` and its name there.
fn split_path(path: &str) -> (String, String) {
    match path.rsplit_once('/') {
        Some(("", name)) => ("/".to_owned(), name.to_owned()),
        Some((dir, name)) => (dir.to_owned(), name.to_owned()),
        None => (String::new(), path.to_owned()),
    }
}

impl Scratch {
    /// What the rows of a read record say that the compile made for itself.
    fn of(rows: &[Vec<String>]) -> Self {
        let mut scratch = Self::default();
        let mut rows: Vec<&Vec<String>> = rows.iter().collect();
        // a directory comes before what is in it
        rows.sort_by_key(|row| row.first().map_or(0, |path| path.chars().count()));
        for row in rows {
            let [path, op, _, state, dev, ino, created, _] = row.as_slice() else {
                continue;
            };
            if created != "1" {
                continue;
            }
            let Some(path) = normalize(path) else {
                continue;
            };
            let (dir, name) = split_path(&path);
            if op != "mktemp" && !scratch.dirs.contains_key(&dir) {
                continue;
            }
            scratch.made.insert((path.clone(), dev.clone(), ino.clone()));
            if let Some(names) = scratch.dirs.get_mut(&dir) {
                names.push(name);
            }
            if state.starts_with("dir:") {
                scratch.dirs.insert(path, Vec::new());
            }
        }
        scratch
    }

    /// Whether this row of a read record is of something that the compile made for itself.
    fn has(&self, path: &str, op: &str, state: &str, dev: &str, ino: &str) -> bool {
        let Some(path) = normalize(path) else {
            return false;
        };
        let is_made = self.made.contains(&(path.clone(), dev.to_owned(), ino.to_owned()));
        let is_inside = self.dirs.contains_key(&split_path(&path).0);
        // the record does not say where it went
        if op == "rename" {
            return false;
        }
        if ["remove", "rmdir", "link"].contains(&op) {
            return is_inside || is_made;
        }
        if op == "readdir" && is_made {
            // a list of what others put there too is an input
            let listed: String = state.chars().skip(5).collect();
            let mut names: Vec<&str> = listed.split('/').filter(|name| !name.is_empty()).collect();
            names.sort_unstable();
            let mut made: Vec<&str> = self.dirs.get(&path).into_iter().flatten().map(String::as_str).collect();
            made.sort_unstable();
            return names == made;
        }
        is_made || is_inside && dev.is_empty()
    }
}

/// Whether `path`, however it is spelled, goes through a directory in which the kernel says what is there: it can be
/// something else for each process.
fn of_kernel(path: &str) -> bool {
    if !path.starts_with('/') {
        return false;
    }
    let mut there: Vec<&str> = Vec::new();
    for part in path.split('/') {
        match part {
            "" | "." => continue,
            ".." => {
                there.pop();
            }
            part => there.push(part),
        }
        if ["proc", "sys", "dev"].contains(there.first().unwrap_or(&"")) {
            return true;
        }
    }
    false
}

/// What a compile used beside its imports and its source.
pub(crate) struct Reads {
    asked: Vec<Asked>,
    /// See [`Compiled::touched`].
    touched: Vec<String>,
    /// What no question can stand for, each a sentence.
    pub(crate) missing: Vec<String>,
    /// See [`Compiled::wrote_unsaid`].
    wrote_unsaid: bool,
}

impl Reads {
    /// Of a compile that left no record that can be read.
    pub(crate) fn unknown(why: &str) -> Self {
        Self { asked: Vec::new(), touched: Vec::new(), missing: vec![why.to_owned()], wrote_unsaid: true }
    }
}

/// The first file that the compile was handed and found as another one than in `given`, the stamps that it was handed
/// ([`Setup::stamps`]). The plug-in looks at the files before `lean` starts, and `lean` writes down the state in which it loaded
/// each: where somebody wrote one in between, the compile read other bytes than those of the module that the engine knows. A file
/// that takes its place later does not reach the compile, which has the first one mapped. A write into the one that it has mapped
/// does, and the plug-in finds that before the engine writes the record ([`Entries::disturbed`]).
fn other_than_handed<'r>(record: &'r Record, given: &str) -> Option<&'r str> {
    let given: HashMap<&str, [&str; 3]> = given
        .lines()
        .filter_map(|line| {
            let mut parts = line.strip_prefix("lib\t").unwrap_or(line).split('\t');
            Some((parts.next()?, [parts.next()?, parts.next()?, parts.next()?]))
        })
        .collect();
    record.rows.iter().find_map(|row| {
        let [path, op, _, state, dev, ino, ..] = row.as_slice() else { return None };
        let was = given.get(path.as_str())?;
        let is_read = ["open", "mmap", "digest", "dlopen"].contains(&op.as_str());
        (is_read && [dev, ino, state].map(String::as_str) != *was).then_some(path.as_str())
    })
}

/// The record that `lean` writes of what it read: a row for each thing that it did with a path.
pub(crate) struct Record {
    rows: Vec<Vec<String>>,
    /// The directory in which it ran.
    cwd: String,
    scratch: Scratch,
}

/// What a name in the directory of a compile elsewhere stands for.
pub(crate) enum Stands {
    /// For what the compile was given, or wrote for whoever asked for it.
    ForItself,
    /// For this file here.
    For(PathBuf),
    /// For nothing that is here.
    ForNothing,
}

impl Record {
    /// The record at `file`, or why it can not be read.
    pub(crate) fn read(file: &Path) -> std::result::Result<Self, &'static str> {
        let text = std::fs::read_to_string(file).ok();
        let Some(record) = text.and_then(|text| serde_json::from_str::<Value>(&text).ok()) else {
            return Err("it left no list of the files that it read");
        };
        if record.get("version").and_then(Value::as_u64) != Some(READ_RECORD) {
            return Err("its list of read files has another version");
        }
        let rows = record.get("reads").and_then(|reads| serde_json::from_value::<Vec<Vec<String>>>(reads.clone()).ok());
        let Some(rows) = rows else { return Err("its list of read files is damaged") };
        let cwd = record.get("cwd").and_then(Value::as_str).unwrap_or_default().to_owned();
        let scratch = Scratch::of(&rows);
        Ok(Self { rows, cwd, scratch })
    }

    /// The record of a compile that ran elsewhere, with the paths of here. `stands` says it for a name below the directory in
    /// which it ran, `sysroot` is where its toolchain is, which is the one of here. What it read anywhere else nobody can ask
    /// about here, and each such path is a sentence of the second part.
    pub(crate) fn brought_here(
        self,
        project: &Project,
        sysroot: &str,
        stands: impl Fn(&str) -> Stands,
    ) -> (Self, Vec<String>) {
        let below = |dir: &str, path: &str| path.strip_prefix(dir)?.strip_prefix('/').map(str::to_owned);
        let (cwd, sysroot) = (normalize(&self.cwd).unwrap_or_default(), normalize(sysroot).unwrap_or_default());
        let (mut rows, mut missing) = (Vec::new(), Vec::new());
        for mut row in self.rows {
            let is_path = match row.as_slice() {
                [path, op, _, state, dev, ino, ..] => op != "getenv" && !self.scratch.has(path, op, state, dev, ino),
                // The reader of the rows says that it is damaged.
                _ => false,
            };
            if !is_path {
                if row.get(1).is_none_or(|op| op == "getenv") {
                    rows.push(row);
                }
                continue;
            }
            let Some(path) = normalize(&row[0]) else {
                missing.push(format!("on the build service it read {}", row[0]));
                continue;
            };
            let name = if path.starts_with('/') { below(&cwd, &path) } else { Some(path.clone()) };
            let here = match name.as_deref().map(&stands) {
                Some(Stands::ForItself) => continue,
                Some(Stands::For(file)) => Some(file),
                Some(Stands::ForNothing) => None,
                None => below(&sysroot, &path).map(|rest| project.sysroot.join(rest)),
            };
            match here {
                Some(file) => {
                    row[0] = file.display().to_string();
                    rows.push(row);
                }
                None => {
                    let path = name.unwrap_or(path);
                    missing.push(format!(
                        "it looked at {path} on the build service, and its library does not say that it needs it"
                    ));
                }
            }
        }
        (Self { rows, cwd: self.cwd, scratch: Scratch::default() }, missing)
    }
}

/// The bytes of a file that a compile read, from its start: how many, and their FNV-1a digest of 64 bits. `None` where the record
/// does not say it, as for a file that was only opened or mapped.
fn bytes_read(read: &str) -> Option<(usize, u64)> {
    let (count, digest) = read.split_once(':')?;
    Some((count.parse().ok()?, u64::from_str_radix(digest, 16).ok()?))
}

/// What the file at a path says now of a compile's read of its first bytes.
enum AsRead {
    /// It holds what the compile read, all of it, and this is its content as the engine names it.
    All(String),
    /// It begins with what the compile read, and more comes after that. Nobody knows when the rest came: before the compile
    /// read, which was a read of a part, or after it. So its time says it, as for a file that the compile only opened.
    Part,
    /// It begins with something else now, or it can't be read.
    Other,
}

/// What the file at this path says now of the bytes that the compile read of it.
///
/// The content comes from the same read that is compared. A compile names such a file only when it ended, so nobody looked at it
/// before, and somebody who has it mapped can change it in between and leave its time as it was. A map makes a file no longer:
/// that takes a write or a truncation, and either one moves its times.
fn content_as_read(path: &str, (count, digest): (usize, u64)) -> AsRead {
    let (mut is_as_read, mut is_longer) = (false, false);
    let mut of = |object: Object| match object {
        Object::File(path) => {
            let bytes = std::fs::read(path)?;
            is_as_read = bytes.get(..count).is_some_and(|bytes| fnv1a(bytes) == digest);
            is_longer = bytes.len() > count;
            Ok(sha256(&bytes))
        }
        list => list.digest(),
    };
    let Ok(content) = content(Path::new(path), &mut of) else { return AsRead::Other };
    match (is_as_read, is_longer) {
        (true, false) => AsRead::All(content),
        (true, true) => AsRead::Part,
        (false, _) => AsRead::Other,
    }
}

fn fnv1a(bytes: &[u8]) -> u64 {
    bytes.iter().fold(0xcbf2_9ce4_8422_2325, |hash, byte| (hash ^ u64::from(*byte)).wrapping_mul(0x100_0000_01b3))
}

/// What a read record says that the compile used, besides the files `handed`, its directory `stage` and its setup file.
fn reads_of(
    project: &Project,
    record: &Record,
    is_handed: impl Fn(&str) -> bool,
    stage: &Path,
    setup_file: &Path,
    began: &Began,
) -> Reads {
    let Record { rows, scratch, .. } = record;
    // What a program does is in no list. The toolchain's solver reads the file that it is given, and tactics give it one
    // that the compile made. Lake trusts every program of the toolchain.
    let solver = project.sysroot.join("bin").join("cadical").display().to_string();
    let (stage, setup_file) = (stage.display().to_string(), setup_file.display().to_string());
    let inside = format!("{stage}/");
    let mut used: Vec<Asked> = Vec::new();
    let mut seen: HashSet<(u8, String)> = HashSet::new();
    let mut missing = Vec::new();
    let mut touched: Vec<String> = Vec::new();
    let (mut knows_place, mut wrote_unsaid) = (false, false);
    for row in rows {
        let [path, op, phases, state, dev, ino, created, read] = row.as_slice() else {
            return Reads::unknown("its list of read files is damaged");
        };
        if op == "getenv" {
            // the compile's environment is fixed (`compileLeanModule`), and its identity holds each variable but these
            // three, which name the places of the toolchain and the project
            if state != "unset" && ["LEAN_PATH", "LD_LIBRARY_PATH", "PATH"].contains(&path.as_str()) {
                missing.push(format!("it read the variable {path}"));
            }
            continue;
        }
        if *path == setup_file || path.starts_with(&inside) || *path == stage {
            continue;
        }
        if scratch.has(path, op, state, dev, ino) {
            continue;
        }
        // What it made, took away or moved where no directory of its own holds it: compile-time code writes such a
        // file (`IO.FS.writeFile`, `createDir`, `removeFile`), and no output of the module stands for it. They are
        // there for the order alone: whoever asks about such a path reads from this compile, and the engine decides
        // that one again at its end (`Ran::touched`). A rename says only where it came from, and the record has no
        // row of a write by a program that the compile ran, so this is what Lean saw, not all that happened.
        if created == "1" || ["remove", "rmdir", "rename", "link", "chmod"].contains(&op.as_str()) {
            let name = project.name(Path::new(path)).display().to_string();
            if !Path::new(&name).is_absolute() && !touched.contains(&name) {
                touched.push(name);
            }
        }
        if (phases == "h" || path.ends_with(".so")) && is_handed(path) {
            continue;
        }
        if state == "varied" || read == "varied" {
            missing.push(format!("{path} changed while it compiled, or it asked who holds a lock on it"));
            // The engine looks which of the two it was, and says it where it changed.
            if of_kernel(path) {
                continue;
            }
        }
        if state.starts_with("other") || of_kernel(path) {
            missing.push(format!("no question stands for what it read from {path}"));
            continue;
        }
        let op = if op == "exec" && *path == solver { "open" } else { op.as_str() };
        let name = project.name(Path::new(path)).display().to_string();
        // An object that the loader mapped after the compile began, such as a library that a loaded one needs, is in the
        // record with its bytes (`dlopen`), and so is each place where the loader looked for it (`dlsearch`): nothing,
        // the names in a `glibc-hwcaps` directory, or what is there. A search that the record could not bind has no
        // device, and no question stands for it (Lake's `searchCheck`).
        let asked = match op {
            "open" | "digest" | "exists" | "mmap" | "dlopen" if state == "absent" => (0, name),
            "open" | "digest" | "exists" | "mmap" => (1, name),
            "dlopen" if !read.is_empty() => (1, name),
            "dlsearch" if dev.is_empty() && state == "absent" => (0, name),
            "dlsearch" if !dev.is_empty() && state.starts_with("list:") => (2, name),
            "dlsearch" if !dev.is_empty() && (!read.is_empty() || !state.starts_with("file:")) => (1, name),
            "readdir" => (2, name),
            _ => {
                missing.push(format!("no question stands for `{op}` of {path}"));
                // Most of these write: into a file that was there, to a place that no row names (a rename), or as a program,
                // which can write anywhere.
                wrote_unsaid = true;
                continue;
            }
        };
        // Where the record has the bytes that the compile read, they say whether the file is still that one. Where it holds more
        // now, its time says whether it held that already when the compile read, as for a file that it only opened.
        let as_read = bytes_read(read).filter(|_| asked.0 == 1).map(|read| content_as_read(path, read));
        if matches!(as_read, Some(AsRead::Other)) {
            missing.push(format!("{path} changed after the compile read it"));
        }
        let is_first = seen.insert(asked.clone());
        if let Some(AsRead::All(content)) = as_read {
            let name = asked.1;
            if seen.insert((4, name.clone())) {
                used.push(Asked::Got(Question::File(name), Answer::Found(content)));
            }
        } else if is_first {
            used.push(match asked {
                (0, name) => {
                    let nothing = opens::nothing_at(&project.root.join(&name));
                    Asked::Got(Question::File(name), nothing)
                }
                (1, name) => Asked::Alone(Question::File(name)),
                (_, name) => Asked::Alone(Question::Dir(name)),
            });
        }
        // The import header and the loader look where this program says. The module's own code can have a path from anywhere.
        let did = row[1].as_str();
        if phases == "h" {
            continue;
        }
        let name = project.name(Path::new(path)).display().to_string();
        // The record has each path whole. So nobody knows whether this one was given from the root, or whole, and then a
        // compile elsewhere reads here too.
        knows_place |= !Path::new(&name).is_absolute();
        let is_absent = state == "absent";
        // That it is there, its bytes and the names in a directory are in the other answer, and so is that nothing is at a
        // path; which error it was there is in none, whichever way the compile looked, the loader's `dlopen` among them.
        if !is_absent && !["open", "digest", "mmap"].contains(&did) {
            continue;
        }
        let answer = opens::answer(&project.root.join(&name));
        if is_absent && !began.is_missing_as_before(&name) {
            missing.push(format!("nobody can tell why {path} was missing while it compiled"));
        }
        if !is_absent && !began.opens_as_before(&name) {
            missing.push(format!("nobody can tell how {path} could be opened while it compiled"));
        }
        if seen.insert((3, name.clone())) {
            used.push(Asked::Got(Question::Own(opens::OPENS.to_owned(), name), answer));
        }
    }
    // Where one row has the bytes, the others of the same file ask nothing beside them.
    used.retain(|asked| !matches!(asked, Asked::Alone(Question::File(name)) if seen.contains(&(4, name.clone()))));
    if knows_place {
        used.push(Asked::Alone(Question::Place(ROOT.to_owned())));
    }
    Reads { asked: used, touched, missing, wrote_unsaid }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn obj(fields: &[(&str, Json)]) -> Json {
        Json::Obj(fields.iter().map(|(key, value)| ((*key).to_owned(), value.clone())).collect())
    }

    fn strs(texts: &[&str]) -> Json {
        Json::Arr(texts.iter().map(|text| Json::Str((*text).to_owned())).collect())
    }

    /// It would read an empty source, and write what that gives. A compiler that is not there shows which of the two came first.
    #[test]
    fn no_compile_begins_where_nobody_can_write_its_source() {
        let mut project = Project::of(Vec::new());
        let lib = Lib { package_dir: std::env::temp_dir(), ..Lib::default() };
        project.lean = "/none/lean".into();
        let runs = |project: &Project, many| {
            crate::refused_threads::refused(0, many, || run(project, &lib, &["-".to_owned()], b"-- one\n".to_vec())).0
        };
        let why = runs(&project, 1).err().expect("no thread writes the source").to_string();
        assert!(why.contains("the thread that writes the source"), "{why}");
        let why = runs(&project, 0).err().expect("no compiler is there").to_string();
        assert!(why.contains("/none/lean"), "{why}");
        project.lean = "/bin/cat".into();
        assert_eq!(runs(&project, 0).unwrap().stdout, "-- one\n");
    }

    #[test]
    fn compress_escapes_as_lean() {
        let mut out = String::new();
        compress(&obj(&[("b", Json::Str("a\"\\\n\r\t\u{1}é".to_owned())), ("a", Json::Num("1".to_owned()))]), &mut out);
        assert_eq!(out, "{\"a\":1,\"b\":\"a\\\"\\\\\\n\\r\\u0009\\u0001é\"}");
    }

    /// The setup that Lake wrote for `Garden.Box.All` in a build of the garden from nothing with r27, with a neutral path of
    /// exactly the length of the one at which it built: the length decides where Lean's printer breaks the lines.
    const BOX_ALL: &str = "{\"toolchainByName\": true,\n \"plugins\": [],\n \"package\": \"garden\",\n \"options\": {},\n \"name\": \"Garden.Box.All\",\n \"isModule\": true,\n \"importArtsComplete\": true,\n \"importArts\":\n {\"Garden.Box.A\":\n  {\"origin\": \"workspace\",\n   \"contrib\":\n   \"/home/someone/projects-012345/garden/.lake/build/lib/lean/Garden/Box/A.qcontrib\",\n   \"arts\":\n   [[\"/home/someone/projects-012345/garden/.lake/build/lib/lean/Garden/Box/A.olean\",\n     \"/home/someone/projects-012345/garden/.lake/build/lib/lean/Garden/Box/A.olean.server\",\n     \"/home/someone/projects-012345/garden/.lake/build/lib/lean/Garden/Box/A.olean.private\"],\n    [\"/home/someone/projects-012345/garden/.lake/build/lib/lean/Garden/Box/A.ir.sig\",\n     \"/home/someone/projects-012345/garden/.lake/build/lib/lean/Garden/Box/A.ir\"]]}},\n \"dynlibs\": []}";

    fn entry_json(base: &str, rows: Rows) -> Json {
        let arts = rows
            .parts()
            .iter()
            .map(|row| {
                strs(
                    &row.iter()
                        .map(|part| format!("{base}.{part}"))
                        .collect::<Vec<_>>()
                        .iter()
                        .map(String::as_str)
                        .collect::<Vec<_>>(),
                )
            })
            .collect();
        obj(&[
            ("arts", Json::Arr(arts)),
            ("contrib", Json::Str(format!("{base}.qcontrib"))),
            ("origin", Json::Str("workspace".to_owned())),
        ])
    }

    fn setup_of(name: &str, entries: &[(&str, &str, Rows)]) -> Setup {
        let mut entries: Vec<Arc<Entry>> = entries
            .iter()
            .map(|(name, base, rows)| {
                let json = entry_json(base, *rows);
                let doc = key_value(name, &json);
                let rows =
                    rows.parts().iter().map(|row| row.iter().map(|part| format!("{base}.{part}")).collect()).collect();
                Arc::new(Entry {
                    name: (*name).to_owned(),
                    rows,
                    flat: flat(&doc),
                    inner: pretty_in(&doc, 2, ","),
                    last: pretty_in(&doc, 2, "},"),
                    json,
                    stamps: Mutex::default(),
                    is_shared: AtomicBool::new(false),
                    looked_at: AtomicU64::new(0),
                    there: There::default(),
                })
            })
            .collect();
        entries.sort_unstable_by(|one, two| two.name.cmp(&one.name));
        Setup {
            name: name.to_owned(),
            package: Some("garden".to_owned()),
            is_module: true,
            options: Json::Obj(BTreeMap::new()),
            entries,
            libs: Vec::new(),
            shared: Arc::new(Entries::new(&[])),
        }
    }

    #[test]
    fn a_setup_has_the_bytes_of_lakes() {
        let base = "/home/someone/projects-012345/garden/.lake/build/lib/lean/Garden/Box/A";
        let setup = setup_of("Garden.Box.All", &[("Garden.Box.A", base, Rows::All)]);
        assert_eq!(pretty(&render(&setup.json()), WIDTH, 0, 0), BOX_ALL);
        assert_eq!(setup.text(), BOX_ALL);
    }

    #[test]
    fn the_copied_entries_are_the_whole_print() {
        // Paths of every length around the width, so that each kind of break comes up.
        for length in [1, 5, 20, 40, 55, 60, 62, 64, 66, 68, 70, 72, 74, 76, 78, 80, 90, 120] {
            for count in [0, 1, 2, 3, 7] {
                let entries: Vec<(String, String, Rows)> = (0..count)
                    .map(|at| {
                        let rows =
                            [Rows::Legacy, Rows::All, Rows::Public, Rows::Olean, Rows::OleanIr, Rows::IrOnly][at % 6];
                        (format!("M.N{at}"), format!("/{}", "d".repeat(length + at)), rows)
                    })
                    .collect();
                let named: Vec<(&str, &str, Rows)> =
                    entries.iter().map(|(name, base, rows)| (name.as_str(), base.as_str(), *rows)).collect();
                let setup = setup_of("M", &named);
                assert_eq!(setup.text(), pretty(&render(&setup.json()), WIDTH, 0, 0), "{length} {count}");
            }
        }
    }

    #[test]
    fn scratch_is_what_the_compile_made() {
        let row = |path: &str, op: &str, state: &str, dev: &str, created: &str| {
            [path, op, "", state, dev, "7", created, ""].map(str::to_owned).to_vec()
        };
        let rows = vec![row("/tmp/x", "mktemp", "dir:", "1", "1"), row("/tmp/x/a", "open", "file:1", "1", "1")];
        let scratch = Scratch::of(&rows);
        assert!(scratch.has("/tmp/x/a", "open", "file:1", "1", "7"));
        assert!(scratch.has("/tmp/x/b", "remove", "", "", ""));
        assert!(!scratch.has("/tmp/y", "open", "file:1", "1", "7"));
        assert!(!scratch.has("/tmp/x/a", "rename", "", "1", "7"));
    }

    /// `lean` writes down the state in which it loaded each handed file. Where that is not the stamp that it was handed, somebody
    /// wrote the file after the plug-in looked at it.
    #[test]
    fn a_handed_file_that_is_another_one_is_seen() {
        let given =
            "/p/B.olean\t1\t7\tfile:8:1.000000001:1.000000001\nlib\t/p/l.so\t1\t8\tfile:9:1.000000001:1.000000001\n";
        let row = |path: &str, op: &str, state: &str, ino: &str| {
            [path, op, "h", state, "1", ino, "0", ""].map(str::to_owned).to_vec()
        };
        let record = |rows| Record { rows, cwd: String::new(), scratch: Scratch::default() };
        let module = |state: &str| row("/p/B.olean", "mmap", state, "7");
        let library = |ino: &str| row("/p/l.so", "dlopen", "file:9:1.000000001:1.000000001", ino);
        // No handed file, and a look at one that loads nothing of it.
        let others = || {
            let state = "file:5:1.000000001:1.000000001";
            [row("/p/C.olean", "mmap", state, "3"), row("/p/B.olean", "stat", state, "7")]
        };
        let (same, changed) = ("file:8:1.000000001:1.000000001", "file:6:2.000000001:2.000000001");
        let found = |one, two| {
            let record = record(others().into_iter().chain([one, two]).collect());
            other_than_handed(&record, given).map(str::to_owned)
        };
        assert_eq!(found(module(same), library("8")), None);
        assert_eq!(found(module(changed), library("8")).as_deref(), Some("/p/B.olean"));
        assert_eq!(found(module(same), library("9")).as_deref(), Some("/p/l.so"));
    }

    /// A file is held as written by somebody else where it changed after the plug-in began and this run did not make it, or
    /// this run made it and it changed since. A name that the store gives a file of this run is no such change, before and
    /// after the plug-in hears of it.
    #[test]
    fn a_file_that_somebody_else_wrote_in_the_run_is_seen() {
        use std::os::unix::fs::MetadataExt;
        let dir = std::env::temp_dir().join(format!("leanplug-foreign-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let at = |name: &str| dir.join(name);
        let seen = |shared: &Entries, name: &str| {
            let meta = std::fs::metadata(at(name)).unwrap();
            shared.is_foreign(&look_of(&meta), meta.nlink())
        };
        let stamp = |name: &str| {
            let meta = std::fs::metadata(at(name)).unwrap();
            incremental::world::Stamp {
                file: (meta.dev(), meta.ino()),
                size: meta.len(),
                mode: meta.mode(),
                changed: (meta.ctime(), meta.ctime_nsec()),
                modified: (meta.mtime(), meta.mtime_nsec()),
            }
        };
        std::fs::write(at("A.olean"), "before").unwrap();
        incremental::clock::settle(&[at("A.olean")]);
        let shared = Entries::new(&[]);
        shared.begin_in(&at("leanplug"));
        std::fs::write(at("B.olean"), "made").unwrap();
        let meta = std::fs::metadata(at("B.olean")).unwrap();
        shared.made(look_of(&meta), meta.nlink());
        std::fs::write(at("C.olean"), "theirs").unwrap();
        let first = [seen(&shared, "A.olean"), seen(&shared, "B.olean"), seen(&shared, "C.olean")];
        // The store gives the file of this run another name, and the plug-in hears of that later.
        incremental::clock::settle(&[at("B.olean")]);
        let before = stamp("B.olean");
        std::fs::hard_link(at("B.olean"), at("stored")).unwrap();
        let after = stamp("B.olean");
        let linked = seen(&shared, "B.olean");
        shared.named(&[incremental::plugin::OwnName { path: at("stored"), before, after }]);
        let named = [seen(&shared, "B.olean"), seen(&shared, "stored")];
        // Then somebody writes into it, and puts its size and its time of a change of the bytes back.
        incremental::clock::settle(&[at("B.olean")]);
        let modified = std::fs::metadata(at("B.olean")).unwrap().modified().unwrap();
        std::fs::write(at("B.olean"), "mine").unwrap();
        std::fs::File::options().write(true).open(at("B.olean")).unwrap().set_modified(modified).unwrap();
        let written = seen(&shared, "B.olean");
        let is_began = shared.began.lock().unwrap().is_some();
        std::fs::remove_dir_all(&dir).unwrap();
        assert!(is_began);
        assert_eq!(first, [false, false, true]);
        assert_ne!(before.changed, after.changed);
        assert!(!linked);
        assert_eq!(named, [false, false]);
        assert!(written);
    }

    /// A write into a file that a compile was handed is found by the next look, also where the file has its old bytes and its old
    /// time again by then. Another file in its place is none, nor is a new name of it, and each write is found once.
    #[test]
    fn a_write_into_a_handed_file_is_found_later() {
        let dir = std::env::temp_dir().join(format!("leanplug-written-into-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        let shared = Entries::new(&[]);
        shared.begin_in(&dir);
        let files = ["into", "and-back", "replaced", "named", "left"].map(|name| dir.join(name));
        let old = std::time::SystemTime::UNIX_EPOCH + Duration::from_secs(1);
        let write = |file: &Path, bytes: &str| {
            std::fs::write(file, bytes).unwrap();
            std::fs::File::options().append(true).open(file).unwrap().set_modified(old).unwrap();
        };
        let written =
            || files.each_ref().map(|file| shared.saw(file.to_str().unwrap(), &std::fs::metadata(file).unwrap()));
        files.iter().for_each(|file| write(file, "one"));
        assert_eq!(written(), [false; 5]);
        assert_eq!(written(), [false; 5]);
        // The time of a change moves with the kernel's clock, which can stand for some milliseconds.
        std::thread::sleep(Duration::from_millis(50));
        write(&files[0], "two");
        write(&files[1], "two");
        write(&files[1], "one");
        write(&dir.join("new"), "two");
        std::fs::rename(dir.join("new"), &files[2]).unwrap();
        std::fs::hard_link(&files[3], dir.join("name")).unwrap();
        assert_eq!(written(), [true, true, false, false, false]);
        assert_eq!(written(), [false; 5], "each is found once");
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// A file that somebody else wrote is accepted by the module that accepted it alone, and only while it is as the look
    /// found it; once that module ended, by nobody.
    #[test]
    fn a_foreign_file_is_accepted_by_one_module_while_it_stays_as_it_was() {
        let dir = std::env::temp_dir().join(format!("leanplug-accept-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let file = dir.join("B.olean");
        let path = file.display().to_string();
        std::fs::write(&file, "theirs").unwrap();
        let shared = Entries::new(&[]);
        shared.accept(1, path.clone(), look_of(&std::fs::symlink_metadata(&file).unwrap()));
        let first = [shared.accepts(1, &path), shared.accepts(2, &path)];
        incremental::clock::settle(std::slice::from_ref(&file));
        let other = dir.join("B.olean.other");
        std::fs::write(&other, "theirs again").unwrap();
        std::fs::rename(&other, &file).unwrap();
        let written = shared.accepts(1, &path);
        shared.accept(1, path.clone(), look_of(&std::fs::symlink_metadata(&file).unwrap()));
        let again = shared.accepts(1, &path);
        shared.untried(1);
        let ended = shared.accepts(1, &path);
        std::fs::remove_dir_all(&dir).unwrap();
        assert_eq!(first, [true, false]);
        assert!(!written);
        assert!(again);
        assert!(!ended);
    }

    #[test]
    fn kernel_paths() {
        assert!(of_kernel("/proc/self/maps"));
        assert!(of_kernel("/a/../dev/null"));
        assert!(!of_kernel("/work/proc"));
        assert!(!of_kernel("proc/x"));
    }
}
