//! Compiles modules on a build service that speaks the Remote Execution API, as `lake build` does where `LAKE_REMOTE_EXEC` names
//! one.
//!
//! The request for a module is Lake's own (`Lake.Module.remoteRunRequestOf`): the same command, the same files at the same names
//! and the same outputs. So each of the two finds in the service's action cache what the other one had compiled. The
//! program `farside` (`programs/farside.lean`) sends it, through Lake's own client.
//!
//! The service keeps each file by its digest, so an import goes there by digest alone. Where the service does not have it, the
//! request goes once more, with the file itself.
//!
//! Where Lake leaves the files there (`LAKE_REMOTE_EXEC_LAZY=1`), only those come that this program reads, and the module's record says
//! what stayed there ([`compile::THERE`]). When the service has lost such a file, the module that made it compiles there once more.
//!
//! Native code is made there too, by the requests that Lake sends ([`there`]), and its files stay there.

use crate::compile::{self, Compiled, Ran, Reads, Ready, Record, Stands, There as Import, millis};
use crate::graph::Graph;
use crate::known::stayed_text;
use crate::native::{Linked, Step, there};
use crate::plug::Compiler;
use crate::project::{Lib, Project};
use incremental::message::Left;
use incremental::{Error, On as _, Result};
use serde::Deserialize;
use serde_json::{Value, json};
use std::collections::{BTreeSet, HashMap, HashSet};
use std::fmt::Write as _;
use std::io::{BufRead as _, BufReader, Write as _};
use std::os::unix::fs::MetadataExt as _;
use std::os::unix::process::CommandExt as _;
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, Command, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc::{Sender, channel};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};
use std::time::Instant;

/// The name of a compile's read record there (`Lake.serviceReadsName`).
const READS: &str = "reads.json";

/// The name there of the program that starts a compile (`Lake.RemoteExec.launcherRel`).
const LAUNCHER: &str = "tools/lake-launch";

/// The parts of a module that the compile of an importer can load.
const IMPORTED: [&str; 5] = ["olean", "olean.server", "olean.private", "ir.sig", "ir"];

/// Which files of a unit that stayed there come here.
#[derive(Clone, Copy)]
enum Brings {
    /// All of them: a build with `--files`, or without the laziness.
    All,
    /// Those that `lean` opens for an import ([`IMPORTED`]), as Lake brings them for `lake env` (`Lake.importArtExts`).
    Imported,
}

impl Brings {
    fn takes(self, part: &str) -> bool {
        matches!(self, Self::All) || IMPORTED.contains(&part)
    }
}

/// The parts that this program reads: what it used, and what an importer can use of it.
const READ: [&str; 3] = ["qcontrib", "qkeys", "reads"];

/// How many files one question for lost ones has (`Lake.heldBatchBound`), and how many such questions are out at once.
const HELD: usize = 256;
const ASKS: usize = 32;

/// Whether the environment names a build service, as Lake reads it.
pub fn is_named() -> bool {
    std::env::var_os("LAKE_REMOTE_EXEC").is_some_and(|url| !url.to_string_lossy().trim_ascii().is_empty())
}

/// What `farside` says of the service.
#[derive(Deserialize)]
struct There {
    /// Where the toolchain is there.
    sysroot: String,
    /// The environment of a compile, but for `LEAN_PATH`.
    env: Vec<(String, String)>,
    /// The image in which a compile runs.
    toolchain: String,
    /// Whether that name can never stand for another image.
    is_fixed: bool,
    /// The program that starts each compile, here.
    launcher: String,
    launcher_sha256: String,
    launcher_size: u64,
    /// The modules that need a machine with much memory.
    large: HashSet<String>,
    timeout_secs: u64,
    /// How many requests may be out at once.
    most_at_once: usize,
    /// Whether files stay there that this program does not read.
    lazy: bool,
    /// The runtime that a compile has there now.
    runtime: String,
    /// The requests for a compile of C code and for a link, without what one step has of its own. They name the tools and their flags.
    tools: Value,
}

/// An answer of `farside`.
#[derive(Default, Deserialize)]
#[serde(default)]
struct Said {
    error: Option<String>,
    /// The digests of the inputs that the service does not have.
    missing: Vec<String>,
    exit: i64,
    stdout: String,
    stderr: String,
    /// Whether the service had the result.
    cached: bool,
    /// Why the compiler there did not begin, where it is not the one that the request names.
    other: Option<String>,
    /// The digest of each output, by its name there.
    outputs: Vec<(String, String)>,
}

/// The requests that wait for their answer. None when `farside` ended.
type Waiting = Arc<Mutex<Option<HashMap<u64, Sender<Said>>>>>;

/// The program `farside`.
struct Far {
    child: Child,
    to: Option<ChildStdin>,
}

/// A build service.
pub struct Service {
    there: There,
    tools: String,
    far: Mutex<Far>,
    waiting: Waiting,
    asked: AtomicU64,
    /// The digests of what the service got or made in this run.
    has: Mutex<HashSet<String>>,
    /// Each unit that was made there once more for files that the service had lost, and why that did not bring them back.
    again: Mutex<HashMap<String, Arc<Again>>>,
    /// Those of them that gave something else than what their result has.
    unlike: Mutex<Vec<String>>,
    /// What an earlier run of this command found lost there. The service can still have results that name these files.
    lost: HashSet<String>,
    cached: AtomicU64,
    compiled: AtomicU64,
    /// The same of the steps that make native code.
    steps_cached: AtomicU64,
    steps_made: AtomicU64,
}

/// A unit whose files the service had lost, once it was made again: why it did not bring them back.
type Again = Mutex<Option<std::result::Result<(), String>>>;

/// A service that was asked for its runtime.
pub struct Opening {
    child: Child,
}

/// Why a request failed for which the service lacks files of these names again, though they were made there in this build.
fn lost_again(error: &str, names: &BTreeSet<&str>) -> String {
    let names: Vec<&str> = names.iter().copied().collect();
    let what = if names.is_empty() { String::new() } else { format!("lost {} once more: ", names.join(", ")) };
    format!("{what}{}", error.trim())
}

/// The SHA-256 of a digest as the service names it (`SHA-256/size`), which is what the store names a file by.
fn sha256_of(digest: &str) -> &str {
    digest.split_once('/').map_or(digest, |(sha256, _)| sha256)
}

fn locked<T>(what: &Mutex<T>) -> MutexGuard<'_, T> {
    what.lock().unwrap_or_else(PoisonError::into_inner)
}

impl Service {
    /// Starts the program `farside` in the project's directory. It asks the service at once.
    pub fn open(program: &Path, root: &Path) -> Result<Opening> {
        let mut command = Command::new(program);
        command.current_dir(root).stdin(Stdio::piped()).stdout(Stdio::piped());
        // A signal from the terminal ends this program, and `farside` ends its client and then itself when its input ends.
        command.process_group(0);
        Ok(Opening { child: command.spawn().on(program.display())? })
    }

    /// The runtime of a compile there.
    pub fn runtime(&self) -> &str {
        &self.there.runtime
    }

    /// How many modules compile at once where nobody says it.
    pub fn jobs(&self) -> usize {
        self.there.most_at_once
    }

    /// The SHA-256 of the program that starts each compile there.
    pub fn launcher_sha256(&self) -> &str {
        &self.there.launcher_sha256
    }

    /// What the request for each step that makes native code holds.
    pub fn tools(&self) -> &str {
        &self.tools
    }

    /// Sends a request and waits for its answer. `head` is its line, and `behind` what stands behind it.
    fn ask(&self, mut head: Value, behind: &[&str]) -> Result<Said> {
        let gone = || Error::new("farside ended before it answered");
        let id = self.asked.fetch_add(1, Ordering::Relaxed);
        head["id"] = json!(id);
        let (say, said) = channel();
        locked(&self.waiting).as_mut().ok_or_else(gone)?.insert(id, say);
        {
            let mut far = locked(&self.far);
            let to = far.to.as_mut().ok_or_else(gone)?;
            to.write_all(format!("{head}\n").as_bytes()).map_err(|_| gone())?;
            behind.iter().try_for_each(|text| to.write_all(text.as_bytes())).map_err(|_| gone())?;
        }
        said.recv().map_err(|_| gone())
    }

    /// Whether files stay there that this program does not read.
    pub fn is_lazy(&self) -> bool {
        self.there.lazy
    }

    /// The digest of a file here as the service names it: its SHA-256 and its size.
    fn digest(project: &Project, file: &Path) -> Result<String> {
        let digest = project.digests.of(file).on(file.display())?;
        Ok(format!("{digest}/{}", file.metadata().on(file.display())?.len()))
    }

    /// The digest of each file of a module that others import, from the result that the build knows of it ([`crate::known`]).
    fn digests(&self, project: &Project, import: &Import) -> Result<Vec<String>> {
        import.digests(&project.known)
    }

    /// The command of a compile there, from the program that starts it on, and all its outputs, in their order.
    fn command(&self, ready: &Ready, out: &Names) -> (Vec<String>, Vec<String>) {
        let (project, me) = (ready.project, &ready.graph.nodes[ready.node]);
        let own = format!("lib/{}", ready.lib.package_there);
        let mut path = own.clone();
        ready.packages_there().into_iter().filter(|other| *other != own).for_each(|other| {
            path.push(':');
            path.push_str(other);
        });
        let mut argv = vec![LAUNCHER.to_owned(), format!("LEAN_PATH={path}")];
        argv.extend(self.there.env.iter().map(|(name, value)| format!("{name}={value}")));
        argv.extend(["--require-compiler".to_owned(), project.compiler_digest.clone()]);
        argv.extend(["--messages".to_owned(), out.lib("messages"), out.lib("digests.json")]);
        argv.extend(["--hashes".to_owned(), out.lib("hashes"), "--".to_owned()]);
        argv.extend([format!("{}/bin/lean", self.there.sysroot), format!("--require-runtime={}", self.there.runtime)]);
        argv.extend(ready.lib.lean_args.iter().cloned());
        argv.push(ready.module.source_name.clone());
        argv.extend(["-o".to_owned(), out.lib("olean"), "-i".to_owned(), out.lib("ilean")]);
        if !ready.is_postponed() {
            argv.extend(["-c".to_owned(), out.c()]);
        }
        argv.extend(["--setup".to_owned(), out.setup(), "--json".to_owned()]);
        argv.extend([format!("--reads={READS}"), "--reads-handed".to_owned()]);
        argv.push(format!("--qtrace-identity={}", ready.identity));
        argv.extend(["qcontrib", "qkeys", "qtimes"].map(|part| format!("--{part}={}", out.lib(part))));
        let mut outputs: Vec<String> =
            out.parts(me.is_module, ready.is_postponed()).into_iter().map(|of| of.1).collect();
        outputs.extend(out.of_the_launcher());
        outputs.sort_unstable();
        (argv, outputs)
    }

    /// Runs one compile, and puts the files of these parts where they go first. `is_new` asks for a run where the service has a result.
    fn run(
        &self,
        ready: &Ready,
        out: &Names,
        parts: &[(&str, String)],
        is_new: bool,
    ) -> Result<std::result::Result<Said, String>> {
        let project = ready.project;
        let source = out.source();
        let (argv, outputs) = self.command(ready, out);
        let setup = ready.setup_there(|load| there::library(&project.libs, &load.file));
        let Ok(text) = std::str::from_utf8(&ready.source) else { return Ok(Err("its source is no UTF-8".to_owned())) };
        let can_run = ready.module.source.metadata().is_ok_and(|there| there.mode() & 0o100 != 0);
        let as_written = ready.module.source_name.trim_start_matches("./");
        // Each file that its library needs lies there as it lies below its package.
        let mut inputs = vec![json!({
            "rel": LAUNCHER, "path": self.there.launcher, "executable": true,
            "expectedDigest": format!("{}/{}", self.there.launcher_sha256, self.there.launcher_size),
        })];
        for (file, _) in &ready.lib.needs {
            let name = file.strip_prefix(&ready.lib.package_dir).unwrap_or(file).display().to_string();
            if name != as_written && name != source {
                let digest = Self::digest(project, file)?;
                inputs.push(json!({"rel": name, "path": file, "expectedDigest": digest}));
            }
        }
        let mut libraries = Vec::new();
        for load in ready.loads() {
            let digest = there::known(project, &load.step, &load.file)?;
            inputs.push(json!({"rel": there::library(&project.libs, &load.file), "digest": digest}));
            libraries.push((digest, load.step.as_str()));
        }
        let (names, files): (Vec<&String>, Vec<PathBuf>) =
            parts.iter().map(|(part, name)| (name, ready.staged(part))).unzip();
        let put: Vec<(&String, PathBuf)> = names.iter().copied().zip(files).collect();
        let is_large = self.there.large.contains(&ready.module.name);
        let head = json!({
            "run": {
                "argv": argv,
                "env": {},
                "inputs": inputs,
                "inputAliases": if as_written == source { json!([]) } else { json!([[as_written, source]]) },
                "inputDirs": [],
                "outputs": outputs,
                "discardOutputs": out.of_the_launcher(),
                "fetchOutputs": names,
                "platform": {
                    "OSFamily": "Linux", "arch": "x86_64", "memory": if is_large { "large" } else { "std" }, "os": "linux",
                    "toolchain": self.there.toolchain,
                },
                "timeoutSecs": self.there.timeout_secs,
                "mnemonic": "LeanModule",
                "target": ready.module.name,
                "skipCacheLookup": is_new || !self.there.is_fixed,
            },
            "texts": [[source, [text.len(), can_run]], [out.setup(), [setup.len(), false]]],
            "put": put,
        });
        let mut listed = ready.inputs_there(|import| self.digests(project, import))?;
        let (mut is_by_file, mut lost) = (false, HashSet::new());
        // The modules whose files nothing brings back, and why. The request goes on without them for the names of what else is
        // lost, and nobody takes what it gives.
        let (mut without, mut why_not) = (HashSet::new(), None);
        // The digests of what it is given are taken, and the client has not begun to send anything.
        crate::hold::at("the service is asked");
        loop {
            let mut head = head.clone();
            if why_not.is_some() {
                head["put"] = json!([]);
                head["run"]["fetchOutputs"] = json!([]);
            }
            head["listed"] = json!(listed.len());
            let said = self.ask(head, &[text, &setup, &listed])?;
            let Some(error) = &said.error else {
                if let Some(why) = why_not {
                    return Ok(Err(why));
                }
                if is_by_file {
                    for (_, import) in ready.modules_there() {
                        let digests = self.digests(project, import)?;
                        locked(&self.has).extend(digests);
                    }
                }
                return Ok(Ok(said));
            };
            // It names the first one that it did not find, and can name another one the next time.
            if said.missing.is_empty() || !said.missing.iter().all(|digest| lost.insert(digest.clone())) {
                let mut names = BTreeSet::new();
                for (_, import) in ready.modules_there() {
                    let of = import.files.iter().zip(self.digests(project, import)?);
                    names.extend(
                        of.filter(|(_, digest)| said.missing.contains(digest)).map(|((name, _), _)| name.as_str()),
                    );
                }
                names.extend(
                    libraries.iter().filter(|(digest, _)| said.missing.contains(digest)).map(|(_, step)| *step),
                );
                return Ok(Err(why_not.unwrap_or_else(|| lost_again(error, &names))));
            }
            locked(&self.has).retain(|digest| !said.missing.contains(digest));
            is_by_file = true;
            let away;
            (listed, away) = self.by_file(ready, &without, &lost)?;
            // The files that go by their paths are named, with their digests, and none is read yet.
            crate::hold::at("files are listed");
            let mut of: BTreeSet<&str> = said.missing.iter().filter_map(|digest| away.get(digest).copied()).collect();
            of.extend(libraries.iter().filter(|(digest, _)| said.missing.contains(digest)).map(|(_, step)| step));
            for name in of {
                if let Err(why) = self.make_again(project, ready.graph, name)? {
                    without.insert(name);
                    why_not.get_or_insert(why);
                }
            }
            if why_not.is_some() {
                (listed, _) = self.by_file(ready, &without, &lost)?;
            }
        }
    }

    /// The lines of all files of the modules below this one but for these, with the store's object of the file where nobody knows in
    /// this run that the service has it ([`crate::known::Known::file`]). Gives the digest of each such file that the store does not
    /// have too, with the module that made it. The service said that it lacks those in `lost`, so their bytes go, and one that is
    /// damaged in the store is as good as none.
    fn by_file<'r>(
        &self,
        ready: &'r Ready,
        without: &HashSet<&str>,
        lost: &HashSet<String>,
    ) -> Result<(String, HashMap<String, &'r str>)> {
        let (mut text, mut away) = (String::new(), HashMap::new());
        for (module, import) in ready.modules_there().filter(|(module, _)| !without.contains(module)) {
            for ((name, _), digest) in import.files.iter().zip(self.digests(ready.project, import)?) {
                let _ = write!(text, "{name}\t{digest}");
                if !locked(&self.has).contains(&digest) {
                    // The store's object goes, with the same bytes: what lies at the file's place is another build's too.
                    match ready.project.known.file(&digest, lost.contains(&digest)) {
                        Some(object) => _ = write!(text, "\t{}", object.display()),
                        None => _ = away.insert(digest, module),
                    }
                }
                text.push('\n');
            }
        }
        Ok((text, away))
    }

    /// Whether the file with this digest lies here.
    fn is_here(project: &Project, file: &Path, digest: &str) -> bool {
        Self::digest(project, file).is_ok_and(|here| here == digest)
    }

    /// Runs a step that makes native code. `is_new` asks for a run where the service has a result.
    fn step(
        &self,
        project: &Project,
        graph: &Graph,
        step: &Step,
        given: &[there::Given],
        is_new: bool,
    ) -> Result<std::result::Result<Said, String>> {
        // See [`Service::run`].
        let (mut lost, mut without, mut why_not) = (HashSet::new(), HashSet::new(), None);
        loop {
            let is_in = |of: &there::Given| !without.contains(&of.digest);
            let request = there::request(project, step, given, is_in, is_new || !self.there.is_fixed)?;
            let said = self.ask(json!({ "native": request }), &[])?;
            let Some(error) = &said.error else { return Ok(why_not.map_or(Ok(said), Err)) };
            if said.missing.is_empty() || !said.missing.iter().all(|digest| lost.insert(digest.clone())) {
                let names = given.iter().filter(|of| said.missing.contains(&of.digest)).map(|of| of.need.as_str());
                return Ok(Err(why_not.unwrap_or_else(|| lost_again(error, &names.collect()))));
            }
            for of in given.iter().filter(|of| said.missing.contains(&of.digest)) {
                if let Err(why) = self.make_again(project, graph, &of.need)? {
                    without.insert(of.digest.clone());
                    why_not.get_or_insert(why);
                }
            }
        }
    }

    /// Makes a unit there once more, past the results that the service keeps, since it lost files of it: once in a run,
    /// whoever needs them. Says why they are not there again.
    fn make_again(&self, project: &Project, graph: &Graph, name: &str) -> Result<std::result::Result<(), String>> {
        let again = locked(&self.again).entry(name.to_owned()).or_default().clone();
        // The first one makes it, and the others wait for that. Nothing is below itself.
        let mut again = locked(&again);
        if again.is_none() {
            *again = Some(match project.steps_there.get(name) {
                Some(step) => self.steps_again(project, graph, step)?,
                None => {
                    let node = graph.node(name).ok_or_else(|| Error::new(format!("there is no module {name}")))?;
                    self.compiles_again(project, graph, node)?
                }
            });
        }
        Ok(again.clone().expect("it is there"))
    }

    fn steps_again(&self, project: &Project, graph: &Graph, step: &Step) -> Result<std::result::Result<(), String>> {
        let lost = |why: String| Ok(Err(format!("the build service lost the file of {}, and {why}", step.name)));
        let said = match self.step(project, graph, step, &there::given(project, step)?, true)? {
            Ok(said) => said,
            Err(why) => return lost(format!("did not make it again: {why}")),
        };
        let then = there::known(project, &step.name, &step.output)?;
        match said.outputs.first().filter(|_| said.exit == 0) {
            Some((_, now)) if *now == then => {
                locked(&self.has).insert(then);
                Ok(Ok(()))
            }
            now => {
                locked(&self.unlike).push(step.name.clone());
                lost(match now {
                    Some(_) => "the step gives another one now; the next build takes that one".to_owned(),
                    None => format!("the step fails now: {}{}", said.stdout, said.stderr),
                })
            }
        }
    }

    fn compiles_again(&self, project: &Project, graph: &Graph, node: usize) -> Result<std::result::Result<(), String>> {
        let name = &graph.nodes[node].name;
        let lost = |why: String| Ok(Err(format!("the build service lost files of {name}, and {why}")));
        let ready = match Ready::of(project, graph, node)? {
            Ok(ready) => ready,
            Err(why) => return lost(why.failed.unwrap_or_default()),
        };
        let out = Names::of(&ready);
        let said = match self.run(&ready, &out, &[], true)? {
            Ok(said) => said,
            Err(why) => return lost(format!("did not compile it again: {why}")),
        };
        if let Some(why) = said.other {
            return lost(format!("did not compile it again: {why}"));
        }
        let unlike = || locked(&self.unlike).push(name.clone());
        if let Some(failed) = ready.failed(&Ran { stdout: said.stdout, stderr: said.stderr, code: said.exit }) {
            unlike();
            return lost(format!("its compile fails now: {}", failed.failed.unwrap_or_default()));
        }
        // All that its result says of them, since importers have that in their requests.
        let now: HashMap<&String, &String> = said.outputs.iter().map(|(name, digest)| (name, digest)).collect();
        let parts = out.parts(graph.nodes[node].is_module, ready.is_postponed());
        let names = parts.iter().map(|(part, name)| (ready.place(part), name));
        let is_same = |(file, digest): &(PathBuf, String)| {
            let name = names.clone().find(|(of, _)| of == file).map(|(_, name)| name);
            name.and_then(|name| now.get(name)).is_some_and(|now| *now == digest)
        };
        let away = compile::stayed(project, ready.module, |_| true)?;
        if let Some((file, _)) = away.iter().find(|away| !is_same(away)) {
            unlike();
            let file = project.name(file).display().to_string();
            return lost(format!("its compile gives another {file} now; the next build takes that one"));
        }
        locked(&self.has).extend(away.into_iter().map(|(_, digest)| digest));
        Ok(Ok(()))
    }
}

impl Opening {
    /// Waits for what the service says. `lost` has the digests of files that it is known to have lost.
    pub fn answered(mut self, lost: HashSet<String>) -> Result<Service> {
        #[derive(Deserialize)]
        struct First {
            service: Option<There>,
            error: Option<String>,
        }
        let gone = || Error::new("farside ended before it said what the build service is");
        let mut from = BufReader::with_capacity(1 << 20, self.child.stdout.take().expect("it is a pipe"));
        let mut line = String::new();
        from.read_line(&mut line).map_err(|_| gone())?;
        let first: First = serde_json::from_str(&line).map_err(|_| gone())?;
        let there = first.service.ok_or_else(|| first.error.map_or_else(gone, Error::new))?;
        let waiting: Waiting = Arc::new(Mutex::new(Some(HashMap::new())));
        let waits = waiting.clone();
        let reads = move || {
            let mut line = String::new();
            while from.read_line(&mut line).is_ok_and(|size| size > 0) {
                #[derive(Deserialize)]
                struct Reply {
                    id: u64,
                    #[serde(flatten)]
                    said: Said,
                }
                let Ok(Reply { id, said }) = serde_json::from_str(&line) else { break };
                let say = locked(&waits).as_mut().and_then(|waits| waits.remove(&id));
                // Nobody waits for it where its thread ended.
                say.and_then(|say| say.send(said).ok());
                line.clear();
            }
            // Who waits learns that no answer comes.
            locked(&waits).take();
        };
        std::thread::Builder::new().spawn(reads).on("the thread that reads what farside says")?;
        Ok(Service {
            tools: there.tools.to_string(),
            there,
            far: Mutex::new(Far { to: self.child.stdin.take(), child: self.child }),
            waiting,
            asked: AtomicU64::new(0),
            has: Mutex::default(),
            again: Mutex::default(),
            unlike: Mutex::default(),
            lost,
            cached: AtomicU64::new(0),
            compiled: AtomicU64::new(0),
            steps_cached: AtomicU64::new(0),
            steps_made: AtomicU64::new(0),
        })
    }
}

/// The names of a module's files there (`Lake.remoteLibPath`, `Lake.remoteIrPath`).
struct Names {
    /// The name below each directory, without an ending.
    path: String,
    package: String,
}

impl Names {
    fn of(ready: &Ready) -> Self {
        Self { path: ready.module.path.clone(), package: ready.lib.package_there.clone() }
    }

    fn lib(&self, part: &str) -> String {
        format!("lib/{}/{}.{part}", self.package, self.path)
    }

    fn c(&self) -> String {
        format!("ir/{}/{}.c", self.package, self.path)
    }

    fn source(&self) -> String {
        format!("src/{}.lean", self.path)
    }

    fn setup(&self) -> String {
        format!("setup/{}.json", self.path)
    }

    /// What the program that starts the compile writes. Nothing here reads it.
    fn of_the_launcher(&self) -> [String; 3] {
        ["messages", "digests.json", "hashes"].map(|part| self.lib(part))
    }

    /// Each output that counts: the part, and its name.
    fn parts(&self, is_module: bool, is_postponed: bool) -> Vec<(&'static str, String)> {
        let mut parts = vec!["olean", "ilean", "qcontrib", "qkeys", "qtimes"];
        if is_module {
            parts.extend(["olean.server", "olean.private"]);
            if !is_postponed {
                parts.extend(["ir.sig", "ir"]);
            }
        }
        let mut parts: Vec<(&str, String)> = parts.into_iter().map(|part| (part, self.lib(part))).collect();
        if !is_postponed {
            parts.push(("c", self.c()));
        }
        parts.push(("reads", READS.to_owned()));
        parts
    }
}

impl Compiler for Service {
    fn refuses(&self, lib: &Lib) -> Option<String> {
        let outside = |(file, is_dir): &(PathBuf, bool)| {
            let file = file.display();
            if *is_dir {
                Some(format!("its library needs the directory {file}, and only files go to the build service"))
            } else if !Path::new(&file.to_string()).starts_with(&lib.package_dir) {
                Some(format!(
                    "its library needs {file}, which is outside of its package, and so has no name on the build service"
                ))
            } else {
                None
            }
        };
        lib.unsupported.clone().or_else(|| lib.needs.iter().find_map(outside))
    }

    fn compile(&self, project: &Project, graph: &Graph, node: usize) -> Result<Compiled> {
        // The engine started it, and nothing of its imports is looked at yet.
        crate::hold::at("a compile is started");
        let mut ready = match Ready::of(project, graph, node)? {
            Ok(ready) => ready,
            Err(why) => return Ok(why),
        };
        let out = Names::of(&ready);
        let parts = out.parts(graph.nodes[node].is_module, ready.is_postponed());
        let comes = |part: &str| !self.there.lazy || READ.contains(&part);
        // How long the parts of a compile took is another text each time, and no build reads it.
        let kept = parts.iter().filter(|(part, _)| *part != "qtimes").cloned();
        let (come, stay): (Vec<_>, Vec<_>) = kept.partition(|(part, _)| comes(part));
        let mut is_new = false;
        loop {
            let began = ready.begins()?;
            let said = match self.run(&ready, &out, &come, is_new)? {
                Ok(said) => said,
                Err(why) => return Ok(ready.fails(format!("the build service did not compile it: {why}"))),
            };
            if let Some(why) = said.other {
                return Ok(ready.fails(format!("the build service did not compile it: {why}")));
            }
            let ran = Ran { stdout: said.stdout, stderr: said.stderr, code: said.exit };
            if let Some(failed) = ready.failed(&ran) {
                return Ok(failed);
            }
            let mut used = match Record::read(&ready.staged("reads")) {
                Ok(record) => {
                    let (record, elsewhere) =
                        record.brought_here(project, &self.there.sysroot, |name| self.stands(&ready, &out, name));
                    let mut used = ready.reads(&record, |_| false, &began);
                    used.missing.extend(elsewhere);
                    used
                }
                Err(why) => Reads::unknown(why),
            };
            if !self.there.is_fixed {
                used.missing.push(self.may_change());
            }
            // The service gives a result that it has for the same inputs. What the compile read beside them can be another thing now, and
            // its files can be lost.
            if said.cached && !is_new && (!used.missing.is_empty() || self.names_lost(&said.outputs)) {
                is_new = true;
                continue;
            }
            // `lean` read each part that an importer loads back right after it wrote it there, and put its SHA-256 into its
            // contribution record, which came here. The service names what it took of each file after `lean` ended, also of one
            // that stays there: other bytes were written into it between the two. So the service runs the compile once more, past
            // the results that it has, and the module fails where that differs too.
            let digests: HashMap<&String, &String> = said.outputs.iter().map(|(name, digest)| (name, digest)).collect();
            let named = |part: &str| {
                let (_, name) = parts.iter().find(|(one, _)| *one == part)?;
                Some(sha256_of(digests.get(name)?).to_owned())
            };
            let record = std::fs::read(ready.staged("qcontrib")).ok();
            if let Some((part, recorded, now)) =
                record.as_deref().and_then(|record| crate::contrib::not_as_recorded(record, named))
            {
                if !is_new {
                    is_new = true;
                    continue;
                }
                return Ok(ready.fails(ready.not_as_written(&part, &recorded, &now, true)));
            }
            let count = if said.cached { &self.cached } else { &self.compiled };
            count.fetch_add(1, Ordering::Relaxed);
            let imported = parts.iter().filter(|(part, _)| IMPORTED.contains(part));
            let made: Vec<String> = imported.filter_map(|(_, name)| Some((*digests.get(name)?).clone())).collect();
            let stayed: Vec<(&'static str, String)> =
                stay.iter().filter_map(|(part, name)| Some((*part, (*digests.get(name)?).clone()))).collect();
            ready.leaves(stayed.clone());
            let module = ready.module;
            // What the run left at each file that came from there is the digest that the service's answer names for it, not
            // what lies in the directory of the compile later: the client held the file against that digest as it put it there,
            // and somebody can write into it after that. A file that stayed there has none here. The log of the compile is the
            // one file of it that this program writes itself, from what the service said, so it is read as it goes to its place
            // ([`Ready::take`]).
            let known = come
                .iter()
                .filter_map(|(part, name)| Some((*part, Left::Digest(sha256_of(digests.get(name)?).to_owned()))));
            let compiled = ready.take(&ran, used, false, known.collect())?;
            if compiled.failed.is_none() {
                locked(&self.has).extend(made);
                // What the service said of each file is what the compiles that import it are handed ([`crate::known`]).
                let came =
                    come.iter().filter_map(|(part, name)| Some(((*part).to_owned(), (*digests.get(name)?).clone())));
                let there = stayed.iter().map(|(part, digest)| (*part, digest.as_str()));
                project.known.made(&module.name, came, (!stayed.is_empty()).then(|| stayed_text(there)));
            }
            return Ok(compiled);
        }
    }

    fn end(&self) -> Option<String> {
        let mut far = locked(&self.far);
        far.to = None;
        let _ = far.child.wait();
        let of = |count: &AtomicU64| count.load(Ordering::Relaxed);
        let (compiled, cached, again) = (of(&self.compiled), of(&self.cached), locked(&self.again).len());
        let (made, had) = (of(&self.steps_made), of(&self.steps_cached));
        let mut text = format!("the build service compiled {compiled} modules, and had the results of {cached} more");
        if made + had > 0 {
            let _ = write!(text, "; it made {made} files of native code, and had {had} more");
        }
        if again > 0 {
            let _ = write!(text, "; it had lost files of {again} of them, which it made again");
        }
        (compiled + cached + made + had + again as u64 > 0).then_some(text)
    }

    fn make(&self, project: &Project, graph: &Graph, step: &Step) -> Result<Linked> {
        let start = Instant::now();
        let failed = |why: String| Linked { failed: Some(why), took_ms: millis(start), ..Linked::default() };
        if let Some(why) = &project.libs[step.lib].native.unsupported {
            return Ok(failed(why.clone()));
        }
        let given = there::given(project, step)?;
        let mut said = self.step(project, graph, step, &given, false)?;
        if said.as_ref().is_ok_and(|said| said.cached && self.names_lost(&said.outputs)) {
            said = self.step(project, graph, step, &given, true)?;
        }
        let said = match said {
            Ok(said) => said,
            Err(why) => return Ok(failed(format!("the build service did not make it: {why}"))),
        };
        let Some((_, digest)) = said.outputs.first().filter(|_| said.exit == 0) else {
            let text = format!("{}{}", said.stdout, said.stderr);
            return Ok(failed(format!("its tool ended with exit status {} on the build service: {text}", said.exit)));
        };
        let count = if said.cached { &self.steps_cached } else { &self.steps_made };
        count.fetch_add(1, Ordering::Relaxed);
        locked(&self.has).insert(digest.clone());
        let mut taken = there::takes(project, step, digest)?;
        let part = step.made.names().0;
        project.known.made(&step.name, [], Some(stayed_text([(part, digest.as_str())])));
        if !self.there.is_fixed {
            taken.missing.push(self.may_change());
        }
        let asked = given.into_iter().map(|of| of.asked).collect();
        Ok(Linked { asked, took_ms: millis(start), ..taken })
    }

    fn bring(&self, project: &Project, graph: &Graph, unit: &str) -> Result<std::result::Result<usize, String>> {
        self.bring_of(project, graph, unit, Brings::All)
    }

    fn unlike(&self) -> Vec<String> {
        locked(&self.unlike).clone()
    }

    fn lost(&self, results: &[Vec<String>]) -> Result<HashSet<String>> {
        self.lost_of(results)
    }
}

impl Service {
    /// Brings the files of this module that `lean` opens where another source imports it, as Lake does for `lake env`
    /// (`Lake.fetchEnvImportFiles`): those of [`IMPORTED`] that stayed there. The others stay there until a build needs them.
    /// Says how many came, or why one did not.
    pub(crate) fn bring_imported(
        &self,
        project: &Project,
        graph: &Graph,
        unit: &str,
    ) -> Result<std::result::Result<usize, String>> {
        self.bring_of(project, graph, unit, Brings::Imported)
    }

    /// [`Compiler::bring`] of these files of the unit.
    fn bring_of(
        &self,
        project: &Project,
        graph: &Graph,
        unit: &str,
        brings: Brings,
    ) -> Result<std::result::Result<usize, String>> {
        let step = project.steps_there.get(unit);
        let module = graph.node(unit).and_then(|node| Some(&project.modules[graph.nodes[node].module?]));
        // No other build writes there while the files come to their places ([`crate::lock`]).
        let lock = match (step, module) {
            (Some(step), _) => Some(crate::lock::of_native(project, &step.output)),
            (None, Some(module)) => Some(crate::lock::of_module(project.lib(module), &module.name)),
            (None, None) => None,
        };
        if let Some(lock) = &lock {
            project.locks.wait(lock)?;
        }
        let brought = self.bring_held(project, graph, unit, step, module, brings);
        if let Some(lock) = &lock {
            project.locks.free(lock);
        }
        brought
    }

    /// [`Service::bring_of`], under the unit's lock.
    fn bring_held(
        &self,
        project: &Project,
        graph: &Graph,
        unit: &str,
        step: Option<&crate::native::Step>,
        module: Option<&crate::project::Module>,
        brings: Brings,
    ) -> Result<std::result::Result<usize, String>> {
        let away = match (step, module) {
            (Some(step), _) => vec![(step.output.clone(), there::known(project, &step.name, &step.output)?)],
            (None, Some(module)) => compile::stayed(project, module, |part| brings.takes(part))?,
            (None, None) => Vec::new(),
        };
        let mut is_last = false;
        loop {
            let files: Vec<&(PathBuf, String)> =
                away.iter().filter(|(file, digest)| !Self::is_here(project, file, digest)).collect();
            let Some((first, _)) = files.first() else { return Ok(Ok(0)) };
            let can_run = |file: &Path| file.extension().is_some_and(|ending| ending == "so");
            let files_there: Vec<_> = files.iter().map(|(file, digest)| (digest, (file, can_run(file)))).collect();
            // What the files are is taken, and nothing is brought yet.
            crate::hold::at("files are brought");
            let said = self.ask(json!({ "bring": files_there }), &[])?;
            let Some(error) = said.error else { return Ok(Ok(files.len())) };
            if said.missing.is_empty() || is_last {
                let first = project.name(first).display().to_string();
                return Ok(Err(format!("{first} did not come from the build service: {}", error.trim())));
            }
            if let Err(why) = self.make_again(project, graph, unit)? {
                return Ok(Err(why));
            }
            is_last = true;
        }
    }

    /// [`Compiler::lost`].
    fn lost_of(&self, results: &[Vec<String>]) -> Result<HashSet<String>> {
        let mut lost = HashSet::new();
        let (mut open, mut size): (Vec<Vec<&Vec<String>>>, usize) = (Vec::new(), HELD);
        for files in results {
            if size + files.len() > HELD {
                open.push(Vec::new());
                size = 0;
            }
            open.last_mut().expect("there is one").push(files);
            size += files.len();
        }
        while !open.is_empty() {
            let ask = |of: &Vec<&Vec<String>>| {
                let files: BTreeSet<&String> = of.iter().copied().flatten().collect();
                self.ask(json!({ "holds": files }), &[])
            };
            let later = open.split_off(open.len().min(ASKS).min(self.there.most_at_once.max(1)));
            let said: Vec<Result<Said>> = std::thread::scope(|scope| {
                let asked: Vec<_> = open.iter().map(|of| scope.spawn(|| ask(of))).collect();
                asked
                    .into_iter()
                    .map(|one| one.join().unwrap_or_else(|_| Err(Error::new("a question ended"))))
                    .collect()
            });
            let mut next = later;
            for (of, said) in open.into_iter().zip(said) {
                let said = said?;
                let Some(error) = said.error else { continue };
                let all = of.len();
                let has_all = |files: &&Vec<String>| !files.iter().any(|digest| said.missing.contains(digest));
                let rest: Vec<&Vec<String>> = of.into_iter().filter(has_all).collect();
                if rest.len() == all {
                    return Err(Error::new(error.trim()));
                }
                lost.extend(said.missing);
                // It can have named one of many. Each half needs an answer of its own.
                let (one, two) = rest.split_at(rest.len() / 2);
                next.extend([one, two].into_iter().filter(|half| !half.is_empty()).map(<[_]>::to_vec));
            }
            open = next;
        }
        Ok(lost)
    }
}

impl Service {
    /// Why nothing that it gives can be kept, where its image has a name that another one can get.
    fn may_change(&self) -> String {
        format!("the image {} of the build service can be another one tomorrow", self.there.toolchain)
    }

    /// Whether one of these outputs is known to be lost there.
    fn names_lost(&self, outputs: &[(String, String)]) -> bool {
        outputs.iter().any(|(_, digest)| self.lost.contains(digest))
    }

    /// What a name in the directory of a compile there stands for.
    fn stands(&self, ready: &Ready, out: &Names, name: &str) -> Stands {
        let (lib, module) = (ready.lib, ready.module);
        let as_written = module.source_name.trim_start_matches("./");
        if [as_written, READS, LAUNCHER].contains(&name) || name == out.source() || name == out.setup() {
            return Stands::ForItself;
        }
        // What it is given lies in these, and so does what it writes: each file that an import has, and its own.
        if ["lib/", "ir/", "native/"].iter().any(|dir| name.starts_with(dir)) {
            let is_own = name.starts_with(&format!("lib/{}/{}.", out.package, out.path)) || name.starts_with(&out.c());
            let is_given = || ready.modules_there().any(|(_, of)| of.files.iter().any(|(given, _)| given == name));
            let is_loaded = || ready.loads().iter().any(|load| there::library(&ready.project.libs, &load.file) == name);
            if is_own || is_given() || is_loaded() {
                return Stands::ForItself;
            }
        }
        let needs = lib.needs.iter().map(|(file, _)| file);
        match needs
            .into_iter()
            .find(|file| file.strip_prefix(&lib.package_dir).is_ok_and(|rest| rest == Path::new(name)))
        {
            Some(file) => Stands::For(file.clone()),
            None => Stands::ForNothing,
        }
    }
}
