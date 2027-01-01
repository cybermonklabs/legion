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
//! Native code is compiled and linked here, and a compile that loads it gets the file.

use crate::compile::{Compiled, Ran, Reads, Ready, Record, Stands};
use crate::graph::Graph;
use crate::native::Load;
use crate::plug::Compiler;
use crate::project::{Lib, Project};
use incremental::{Error, On as _, Result};
use serde::Deserialize;
use serde_json::{Value, json};
use std::collections::{HashMap, HashSet};
use std::fmt::Write as _;
use std::io::{BufRead as _, BufReader, Write as _};
use std::os::unix::fs::MetadataExt as _;
use std::os::unix::process::CommandExt as _;
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, Command, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc::{Sender, channel};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};

/// The name of a compile's read record there (`Lake.serviceReadsName`).
const READS: &str = "reads.json";

/// The name there of the program that starts a compile (`Lake.RemoteExec.launcherRel`).
const LAUNCHER: &str = "tools/lake-launch";

/// The parts of a module that the compile of an importer can load.
const IMPORTED: [&str; 5] = ["olean", "olean.server", "olean.private", "ir.sig", "ir"];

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
    /// The runtime that a compile has there now.
    runtime: String,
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
    far: Mutex<Far>,
    waiting: Waiting,
    asked: AtomicU64,
    /// The digest of each file that the service made in this run, which then need not be read for it.
    made: Mutex<HashMap<PathBuf, String>>,
    /// The digests of what the service got or made in this run.
    has: Mutex<HashSet<String>>,
    cached: AtomicU64,
    compiled: AtomicU64,
}

/// A service that was asked for its runtime.
pub struct Opening {
    child: Child,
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

    /// The digest of a file as the service names it: its SHA-256 and its size.
    fn digest(&self, project: &Project, file: &Path) -> Result<String> {
        if let Some(digest) = locked(&self.made).get(file) {
            return Ok(digest.clone());
        }
        let digest = project.digests.of(file).on(file.display())?;
        Ok(format!("{digest}/{}", file.metadata().on(file.display())?.len()))
    }

    /// The name there of a library that a compile loads (`Lake.remoteModulePluginPath`, `Lake.remoteLibraryPath`).
    fn name_of(project: &Project, load: &Load) -> String {
        let file = load.file.file_name().unwrap_or_default().to_string_lossy();
        match project.libs.iter().find(|lib| lib.native.shared_file == load.file) {
            Some(lib) => format!("native/{}/library/lib{}.so", lib.package_there, lib.native.lib_name),
            None => {
                let lib = project.libs.iter().find(|lib| load.file.parent() == Some(&lib.lib_dir));
                format!("native/{}/module/{file}", lib.map_or("", |lib| &lib.package_there))
            }
        }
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

    /// Runs one compile, and puts its files where they go first. `is_new` asks for a run where the service has a result.
    fn run(&self, ready: &Ready, out: &Names, is_new: bool) -> Result<std::result::Result<Said, String>> {
        let project = ready.project;
        let source = out.source();
        let (argv, outputs) = self.command(ready, out);
        let name_of = |load: &Load| Self::name_of(project, load);
        let setup = ready.setup_there(name_of);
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
                let digest = self.digest(project, file)?;
                inputs.push(json!({"rel": name, "path": file, "expectedDigest": digest}));
            }
        }
        for load in ready.loads() {
            let digest = self.digest(project, &load.file)?;
            let file = json!({"rel": name_of(load), "path": load.file, "executable": false, "expectedDigest": digest});
            inputs.push(file);
        }
        let parts = out.parts(ready.graph.nodes[ready.node].is_module, ready.is_postponed());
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
        let mut listed = ready.inputs_there(|file| self.digest(project, file))?;
        let mut is_by_file = false;
        loop {
            let mut head = head.clone();
            head["listed"] = json!(listed.len());
            let said = self.ask(head, &[text, &setup, &listed])?;
            match &said.error {
                // Each file of which nobody knows that the service has it goes there itself. Those that other compiles sent
                // meanwhile are known.
                Some(_) if !said.missing.is_empty() && !is_by_file => {
                    is_by_file = true;
                    listed = self.by_file(ready)?;
                }
                Some(error) => return Ok(Err(error.trim().to_owned())),
                None => {
                    if is_by_file {
                        let digests = ready.files_there().map(|(_, file)| self.digest(project, file));
                        let digests: Vec<String> = digests.collect::<Result<_>>()?;
                        locked(&self.has).extend(digests);
                    }
                    return Ok(Ok(said));
                }
            }
        }
    }

    /// The lines of all files of the modules below this one, with the file itself where the service may not have it.
    fn by_file(&self, ready: &Ready) -> Result<String> {
        let mut text = String::new();
        for (name, file) in ready.files_there() {
            let digest = self.digest(ready.project, file)?;
            let has_it = locked(&self.has).contains(&digest);
            let path = if has_it { String::new() } else { format!("\t{}", file.display()) };
            let _ = writeln!(text, "{name}\t{digest}{path}");
        }
        Ok(text)
    }
}

impl Opening {
    /// Waits for what the service says.
    pub fn answered(mut self) -> Result<Service> {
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
            there,
            far: Mutex::new(Far { to: self.child.stdin.take(), child: self.child }),
            waiting,
            asked: AtomicU64::new(0),
            made: Mutex::default(),
            has: Mutex::default(),
            cached: AtomicU64::new(0),
            compiled: AtomicU64::new(0),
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

    /// Each output that is fetched: the part, and its name.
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
        let ready = match Ready::of(project, graph, node)? {
            Ok(ready) => ready,
            Err(why) => return Ok(why),
        };
        let out = Names::of(&ready);
        let mut is_new = false;
        loop {
            let began = ready.begins()?;
            let said = match self.run(&ready, &out, is_new)? {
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
                let image = &self.there.toolchain;
                used.missing.push(format!("the image {image} of the build service can be another one tomorrow"));
            }
            // The service gives a result that it has for the same inputs. What the compile read beside them can be another thing now.
            if said.cached && !used.missing.is_empty() && !is_new {
                is_new = true;
                continue;
            }
            let count = if said.cached { &self.cached } else { &self.compiled };
            count.fetch_add(1, Ordering::Relaxed);
            let parts = out.parts(graph.nodes[node].is_module, ready.is_postponed());
            let digests: HashMap<&String, &String> = said.outputs.iter().map(|(name, digest)| (name, digest)).collect();
            let parts = parts.iter().filter(|(part, _)| IMPORTED.contains(part));
            let of = |(part, name): &(&str, String)| Some((ready.place(part), (*digests.get(name)?).clone()));
            let made: Vec<(PathBuf, String)> = parts.filter_map(of).collect();
            let compiled = ready.take(&ran, used, false)?;
            if compiled.failed.is_none() {
                locked(&self.has).extend(made.iter().map(|(_, digest)| digest.clone()));
                locked(&self.made).extend(made);
            }
            return Ok(compiled);
        }
    }

    fn end(&self) -> Option<String> {
        let mut far = locked(&self.far);
        far.to = None;
        let _ = far.child.wait();
        let of = |count: &AtomicU64| count.load(Ordering::Relaxed);
        let (compiled, cached) = (of(&self.compiled), of(&self.cached));
        (compiled + cached > 0)
            .then(|| format!("the build service compiled {compiled} modules, and had the results of {cached} more"))
    }
}

impl Service {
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
            let is_given = || ready.files_there().any(|(given, _)| given == name);
            let is_loaded = || ready.loads().iter().any(|load| Self::name_of(ready.project, load) == name);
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
