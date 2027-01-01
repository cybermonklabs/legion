//! The plug-in: a module of the project is a unit, which sees the contribution records of all modules below it, in the order in
//! which Lean loads them.
//!
//! What is known of a module before it compiles: its source, the question `inputs` (all else that its compile gets, but for its
//! imports), and the question `below` (what no key stands for, [`Below`]).
//!
//! A module with the `module` header does not load all of each module below it, and [`crate::rule`] does not know its rules. It
//! compiles whenever a record below it is another one, or another module is there. A record has the digest of each file of its
//! module, so that this covers all that such a module can see.
//!
//! Each step that makes native code is a unit too ([`crate::native`]). A module whose compile loads that code needs the step.

use crate::compile::{Compiled, THERE};
use crate::contrib;
use crate::graph::{Graph, side_by_side};
use crate::heads::{Below, Heads, record_of};
use crate::hold;
use crate::keys::{self, wrong};
use crate::lists::{self, RECORD};
use crate::native::{self, Input, Linked, Load, Step, there};
use crate::opens;
use crate::project::{Lib, Project, sha256};
use crate::rule::{self, Uses};
use incremental::ability::{Ability, Sign};
use incremental::drive::End;
use incremental::message::{
    Answer, Asked, Asks, Claim, Complete, Do, Ended, Full, Given, Group, Handed, Observer, Own, Question, Ran, Seen,
    Side, Two, Unit, Use, Used,
};
use incremental::plugin::{Coming, Event, Plugin, ReadInRun};
use incremental::store::Record;
use incremental::views;
use incremental::{Error, On as _, Result};
use serde_json::json;
use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};
use std::path::PathBuf;
use std::rc::Rc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::mpsc::{Receiver, RecvTimeoutError, Sender, channel};
use std::sync::{Arc, Mutex, MutexGuard, OnceLock, PoisonError};
use std::time::Instant;

/// Goes up with each change of what a key means, of what a module's compile gets, or of what is recorded of it. It is
/// public because the maker of the records is known before the project is loaded ([`incremental::engine::Ready`]).
pub const VERSION: &str = "6";

/// For how many modules files come here at once from where they compiled. Each file has a process of Lake's client.
const BRINGS: usize = 64;

/// How a module compiles: by the compiler, or in a test by taking the files that another build made ([`crate::taken`]).
pub trait Compiler: Send + Sync {
    /// Compiles this module, and puts its files in their places. All that it imports is there.
    fn compile(&self, project: &Project, graph: &Graph, node: usize) -> Result<Compiled>;

    /// Why it can not compile the modules of this library, where that is so.
    fn refuses(&self, lib: &Lib) -> Option<String> {
        lib.unsupported.clone()
    }

    /// Whether its compiles load the native code of the project, which then has to be made.
    fn loads(&self) -> bool {
        true
    }

    /// Makes native code where the modules compile, if that is elsewhere ([`Project::is_elsewhere`]).
    fn make(&self, _: &Project, _: &Graph, step: &Step) -> Result<Linked> {
        Err(Error::new(format!("{} has no place where it can run", step.name)))
    }

    /// Brings the files of this unit here that stayed where it was made, and says how many came, or why one did not.
    fn bring(&self, _: &Project, _: &Graph, _unit: &str) -> Result<std::result::Result<usize, String>> {
        Ok(Ok(0))
    }

    /// The units whose results no later build may use, since they give something else now.
    fn unlike(&self) -> Vec<String> {
        Vec::new()
    }

    /// Which of these results, each with the digests of the files that it left where the modules compile, have lost one there. Says the
    /// digests by which it knows that.
    fn lost(&self, _: &[Vec<String>]) -> Result<HashSet<String>> {
        Ok(HashSet::new())
    }

    /// Ends what runs beside this program for the compiles, once there are no more. Says what there is to say of them.
    fn end(&self) -> Option<String> {
        None
    }
}

/// The compiler of the project's toolchain.
pub struct Lean {
    /// Whether each compile also writes its full record, which is then one of its outputs ([`crate::check`]).
    pub is_full: bool,
}

impl Compiler for Lean {
    fn compile(&self, project: &Project, graph: &Graph, node: usize) -> Result<Compiled> {
        crate::compile::compile(project, graph, node, self.is_full)
    }
}

/// What a unit is.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
enum Work {
    /// The compile of a module, by its place in the graph.
    Module(usize),
    /// A step of native code, by its place in [`Shared::steps`].
    Step(usize),
}

/// What the threads that compile share with the one that answers.
struct Shared {
    project: Project,
    graph: Graph,
    /// The steps that make native code, and their places by name.
    steps: Vec<Step>,
    step_of: HashMap<String, usize>,
    /// What the compile of a module loads, where it loads something.
    loads: HashMap<usize, Arc<[Load]>>,
    /// See [`lists::led_by_meta`].
    is_led: Vec<bool>,
    steady: OnceLock<Vec<Steady>>,
    heads: Mutex<Heads>,
    compiler: Box<dyn Compiler>,
    /// The digests that recorders read in this run, as the engine shares them ([`Plugin::read_in_run`]). The recorder of a
    /// native step takes them, and reads such a file again only where its stamp moved: else each step reads the C compiler's
    /// programs, headers and libraries once more.
    read_in_run: Mutex<ReadInRun>,
}

/// Answers about a module that rest on nothing but the project as it was loaded, so they stay the same for this run.
#[derive(Default)]
struct Steady {
    /// The digest of [`Shared::asks`].
    asks: String,
    /// See [`Shared::inputs`].
    inputs: Option<String>,
}

/// What a unit that ended said: a compile its end, and a step also what the recorder saw of it. Last why the record of a module says
/// less than its keys do.
type Said = (Work, Vec<Event>, Option<&'static str>);

/// The plug-in for one project.
pub struct Lake {
    shared: Arc<Shared>,
    jobs: usize,
    work: Option<Sender<Work>>,
    /// What each unit that ended said, or nothing where the thread failed that made it.
    ran: Receiver<Option<Said>>,
    /// The requests that are open, each with how many of its units run.
    open: BTreeMap<u64, usize>,
    request_of: HashMap<Work, u64>,
    events: VecDeque<Event>,
    /// The shared lists that this process gave the engine. Each is given once in a run.
    given: HashSet<String>,
    ended: u64,
    /// How many compiles gave a record that says less than keys do, by the reason.
    counts: BTreeMap<&'static str, usize>,
    /// How many modules ended after a file of the toolchain was written.
    unrecorded: usize,
    /// The units that ended without a run since a compile or a step last started, each with the result that the engine keeps or
    /// put back, or none ([`Lake::knows`]).
    ended_known: Vec<(String, Option<Rc<Record>>)>,
    /// The units whose outputs came back since the engine last let them go ([`Plugin::let_go`]).
    came_back: HashSet<String>,
}

fn locked<T>(what: &Mutex<T>) -> MutexGuard<'_, T> {
    what.lock().unwrap_or_else(PoisonError::into_inner)
}

fn own(kind: &str, of: &str) -> Question {
    Question::Own(kind.to_owned(), of.to_owned())
}

impl Shared {
    /// The name of the list of what a module sees.
    fn list_of(&self, node: usize) -> String {
        lists::name_of(&self.graph.nodes[node])
    }

    fn seen(&self, node: usize) -> Vec<Seen> {
        lists::seen(&self.graph.nodes, node, &self.is_led, &self.project.toolchain_digest)
    }

    fn units(&self) -> Vec<Unit> {
        let nodes = &self.graph.nodes;
        let unit = |at: usize| {
            let node = Some(&nodes[at]).filter(|node| node.module.is_some())?;
            let needs = node.imports.iter().filter(|edge| nodes[edge.node].module.is_some());
            let mut needs: Vec<String> = needs.map(|edge| nodes[edge.node].name.clone()).collect();
            needs.extend(self.loads.get(&at).into_iter().flat_map(|loads| loads.iter()).map(|load| load.step.clone()));
            needs.sort_unstable();
            needs.dedup();
            let list = self.list_of(at);
            Some(Unit {
                unit: node.name.clone(),
                asker: None,
                standpoint: None,
                needs,
                after: Vec::new(),
                makes: false,
                needed_alone: false,
                beside: None,
                time_ms: None,
                carry_runs: 0,
                writes: Vec::new(),
                leaves: Vec::new(),
                sees: Some(vec![Seen::Asked(Question::View(list.clone()))]),
                views: BTreeMap::from([(list, self.seen(at))]),
            })
        };
        let mut units: Vec<Unit> = side_by_side(nodes.len(), unit).into_iter().flatten().collect();
        // The lists of the toolchain's modules belong to no unit alone.
        if let Some(first) = units.first_mut() {
            let of_toolchain = nodes.iter().enumerate().filter(|(_, node)| node.module.is_none());
            first.views.extend(of_toolchain.map(|(at, _)| (self.list_of(at), self.seen(at))));
        }
        units.extend(self.steps.iter().map(|step| Unit {
            unit: step.name.clone(),
            asker: None,
            standpoint: None,
            needs: step.needs.clone(),
            after: Vec::new(),
            makes: false,
            needed_alone: false,
            beside: None,
            time_ms: None,
            carry_runs: 0,
            writes: Vec::new(),
            leaves: Vec::new(),
            sees: None,
            views: BTreeMap::new(),
        }));
        units
    }

    fn node(&self, name: &str) -> Option<usize> {
        self.graph.node(name).filter(|node| self.graph.nodes[*node].module.is_some())
    }

    fn work(&self, name: &str) -> Option<Work> {
        self.node(name).map(Work::Module).or_else(|| self.step_of.get(name).copied().map(Work::Step))
    }

    /// The lock of what a unit writes ([`crate::lock`]).
    fn lock_of(&self, unit: &str) -> Option<PathBuf> {
        match self.work(unit)? {
            Work::Module(node) => {
                let module = &self.project.modules[self.graph.nodes[node].module?];
                Some(crate::lock::of_module(self.project.lib(module), &module.name))
            }
            Work::Step(step) => Some(crate::lock::of_native(&self.project, &self.steps[step].output)),
        }
    }

    /// What the plug-in hands a step's tool, or that this can not be told. Then it runs each time.
    fn native(&self, step: usize) -> Answer {
        native::identity(&self.project, &self.steps[step]).map_or(Answer::Unknown, Answer::Found)
    }

    /// Makes one file of native code, under the recorder. Gives what the engine reads of it, as for a run under `--watch`
    /// ([`incremental::plugin::watched`]), and its end. Where the output holds a path of the project as the step gave it to
    /// its tool, the step runs once more with whole paths, as Lake gives them ([`native::Paths`]).
    fn make(&self, step: usize) -> Vec<Event> {
        let step_of = &self.steps[step];
        let native = self.native(step);
        let mut paths = native::paths_of(&self.project, step_of);
        loop {
            let mut ran = not_done(&step_of.name);
            let linked = if self.project.is_elsewhere {
                self.compiler.make(&self.project, &self.graph, step_of)
            } else {
                let read_in_run = locked(&self.read_in_run).clone();
                native::run(&self.project, step_of, paths, &read_in_run)
            };
            let linked = match linked {
                Err(error) => {
                    ran.word = Some(error.to_string());
                    return vec![Event::Ran(ran)];
                }
                Ok(linked) => linked,
            };
            ran.took_ms = linked.took_ms;
            // What a step costs, for the profile: the tool under the recorder, and the reading of what the recorder saw.
            incremental::profile::note("native_runs", 1);
            incremental::profile::note("native_run_ms", linked.took_ms);
            if linked.failed.is_some() {
                ran.word = linked.failed;
                return vec![Event::Ran(ran)];
            }
            ran.ended = Ended::Done;
            ran.outputs = linked.outputs;
            ran.left = linked.left;
            ran.asked = linked.asked;
            ran.asked.push(Asked::Got(own("native", &step_of.name), native.clone()));
            let missing = |why: &[String]| Complete::No(format!("{}: {}", step_of.name, why.join("; ")).into());
            ran.complete = if linked.missing.is_empty() { Complete::Yes } else { missing(&linked.missing) };
            // Nobody saw it. One that ran here says so, is not kept, and the next run does it again.
            let Some(process) = linked.watched else {
                ran.observed_by = Some(Observer::PlugIn);
                return vec![Event::Ran(ran)];
            };
            let (root, scratch) = (&self.project.root, native::scratch(&self.project));
            let installed = native::installed(&self.project);
            let hides = native::paths_of(&self.project, step_of) == native::Paths::Whole;
            let mut record = native::record::Record::new(process, root, &scratch, &step_of.output, installed, hides);
            let mut events = VecDeque::new();
            let places: BTreeMap<String, String> = self.project.places.iter().cloned().collect();
            let reading = Instant::now();
            let end = incremental::plugin::watched(&mut record, &self.project.root, &places, &mut events, ran);
            incremental::profile::note("native_record_ms", u64::try_from(reading.elapsed().as_millis()).unwrap_or(0));
            if let Some(why) = &record.bound {
                eprintln!("leanplug: {}: its result holds in this checkout alone: {why}", step_of.name);
            }
            if paths == native::Paths::FromRoot {
                let names: Vec<String> = linked.given.iter().chain(&record.read).cloned().collect();
                match native::holds_a_path(&step_of.output, record.bytes.take(), &names) {
                    Ok(false) => {}
                    Ok(true) => {
                        paths = native::Paths::Whole;
                        continue;
                    }
                    Err(error) => {
                        let mut ran = not_done(&step_of.name);
                        ran.word = Some(error.to_string());
                        return vec![Event::Ran(ran)];
                    }
                }
            }
            events.push_back(cross_check(end, &step_of.name, linked.listed.as_deref(), &record.names));
            return events.into();
        }
    }

    /// Why this module can not be compiled here, where that is so.
    fn refused(&self, node: usize) -> Option<String> {
        let node = &self.graph.nodes[node];
        let module = &self.project.modules[node.module?];
        node.problem
            .clone()
            .or_else(|| self.compiler.refuses(self.project.lib(module)))
            .or_else(|| module.clash.clone())
    }

    /// All that the compile of a module gets beside its imports, as one digest.
    fn inputs(&self, node_at: usize) -> Option<String> {
        let node = &self.graph.nodes[node_at];
        let module = &self.project.modules[node.module?];
        let lib = self.project.lib(module);
        let flags = if node.is_module { &lib.identity_flags_module } else { &lib.identity_flags };
        // The source is here too: the imports were read from this one. The path along which Lean searches for modules is not: a
        // compile gets the file of each import, and the record of one that searched all the same is not complete.
        let mut of = vec![json!([
            node.name,
            node.is_module,
            node.sha256,
            module.source_name,
            lib.package_id,
            lib.identity,
            flags
        ])];
        // The code that it loads, in order, or why nobody knows. Its record has only the bytes of what it did load.
        if self.compiler.loads() {
            let loads = native::plan(&self.project, &self.graph, node_at);
            let names =
                |loads: Arc<[Load]>| loads.iter().map(|load| json!([load.step, load.plugin])).collect::<Vec<_>>();
            match loads.map(names) {
                Ok(loads) if loads.is_empty() => {}
                Ok(loads) => of.push(json!({ "loads": loads })),
                Err(why) => of.push(json!({ "loads": why })),
            }
        }
        // Then what its imports give to its C code counts, and no key says that.
        if self.is_precompiled(node_at) {
            of.push(json!("precompiled"));
        }
        let of = if of.len() == 1 { of.remove(0) } else { json!(of) };
        Some(sha256(of.to_string().as_bytes()))
    }

    fn steady(&self, node: usize) -> &Steady {
        let of = |node: usize| match self.graph.nodes[node].module {
            Some(_) => Steady { asks: digest_of(&self.asks(node)), inputs: self.inputs(node) },
            None => Steady::default(),
        };
        &self.steady.get_or_init(|| side_by_side(self.graph.nodes.len(), of))[node]
    }

    /// Whether the toolchain is the one that its manifest lists. Which one that is stands in the inputs of each module.
    fn toolchain(&self) -> Answer {
        let changes = self.project.toolchain_files.changes();
        Answer::Found(changes.map_or("as its manifest says".to_owned(), |changes| sha256(changes.as_bytes())))
    }

    fn asks(&self, node: usize) -> Asks {
        let at = node;
        let node = &self.graph.nodes[node];
        let mut asks = vec![own("toolchain", ""), own("inputs", &node.name), own("below", &node.name)];
        if let Some(module) = node.module {
            let source = self.project.name(&self.project.modules[module].source);
            asks.push(Question::File(source.to_string_lossy().into_owned()));
            // Native code that the compile runs can read what its library, or the library of that code, needs, and no
            // record says so (`needs` of Lake)
            if let Some(loads) = self.loads.get(&at) {
                let libs = loads.iter().filter_map(|load| Some(self.steps[*self.step_of.get(&load.step)?].lib));
                let mut libs: Vec<usize> = std::iter::once(self.project.modules[module].lib).chain(libs).collect();
                libs.sort_unstable();
                libs.dedup();
                for (path, is_dir) in libs.into_iter().flat_map(|lib| &self.project.libs[lib].needs) {
                    let name = self.project.name(path).to_string_lossy().into_owned();
                    asks.push(if *is_dir { Question::Tree(name) } else { Question::File(name) });
                }
            }
        }
        Asks { asks, complete: Complete::No("what a compile reads is known only when it ended".into()) }
    }

    /// The answer about what is below a module.
    fn below_text(below: &Below) -> Answer {
        let lean = if below.has_lean { "a module of Lean" } else { "no module of Lean" };
        let doubt = if below.is_doubtful { ", and a record that does not say all" } else { "" };
        let clash = below
            .clash
            .as_ref()
            .map_or(String::new(), |all| format!(", and a name that can not be of all these: {all}"));
        Answer::Found(format!("{lean}{doubt}{clash}"))
    }

    fn below(&self, nodes: &[usize]) -> Result<Vec<Below>> {
        locked(&self.heads).below(&self.project, &self.graph, nodes)
    }

    /// Compiles a module and says what it used. The last says why its record holds less than its keys say.
    fn run(&self, node: usize) -> (Ran, Option<&'static str>) {
        let name = &self.graph.nodes[node].name;
        let begun = Instant::now();
        let mut ran = not_done(name);
        if let Some(why) = self.refused(node) {
            ran.word = Some(why);
            return (ran, None);
        }
        let made = self.below(&[node]).and_then(|below| {
            let loads = self.loads.get(&node).into_iter().flat_map(|loads| loads.iter());
            let digests = &self.project.digests;
            let load = |load: &Load| match self.project.is_elsewhere {
                true => Input::of(digests, &load.step, THERE, there::there_file(&load.file)),
                false => Input::of(digests, &load.step, "so", &load.file),
            };
            let loads = loads.map(load).collect::<Result<Vec<_>>>()?;
            let compiled = self.compiler.compile(&self.project, &self.graph, node)?;
            Ok((below, compiled, loads))
        });
        ran.took_ms = u64::try_from(begun.elapsed().as_millis()).unwrap_or(u64::MAX);
        let (below, compiled, loads) = match made {
            Ok(made) => made,
            Err(error) => {
                ran.word = Some(error.to_string());
                return (ran, None);
            }
        };
        if let Some(why) = compiled.again {
            ran.ended = Ended::Again;
            ran.word = Some(why);
            return (ran, None);
        }
        if let Some(why) = compiled.failed {
            ran.word = Some(why);
            return (ran, None);
        }
        let mut missing = compiled.missing;
        let mut less = None;
        ran.used = match self.used(node, &below[0], compiled.keys.as_deref(), &mut missing) {
            Ok(Uses::Keys(used)) => Some(used),
            Ok(Uses::All(why)) => {
                less = Some(why);
                None
            }
            Err(error) => {
                missing.push(format!("what it asked of its imports can not be read: {error}"));
                None
            }
        };
        if !missing.is_empty() {
            less = Some("its record is not complete");
        }
        ran.ended = Ended::Done;
        ran.outputs = compiled.outputs;
        ran.left = compiled.left;
        ran.asked = compiled.asked;
        let at_root = |path| incremental::place::Below { place: String::new(), path };
        ran.touched = compiled.touched.into_iter().map(at_root).collect();
        // Nobody knows where: this stands for each place.
        ran.own = compiled.wrote_unsaid.then(|| Box::new(Own { changed: vec!["/".to_owned()], ..Own::default() }));
        ran.asked.extend(loads.into_iter().map(Input::asked));
        ran.asked.push(Asked::Got(own("toolchain", ""), self.toolchain()));
        ran.asked.push(Asked::Got(own("inputs", name), self.inputs(node).map_or(Answer::Unknown, Answer::Found)));
        ran.asked.push(Asked::Got(own("below", name), Self::below_text(&below[0])));
        ran.complete = if missing.is_empty() { Complete::Yes } else { Complete::No(missing.join("; ").into()) };
        ran.observed_by = Some(Observer::PlugIn);
        (ran, less)
    }

    /// Which keys a compile used, from its key record, and what may be missing there.
    fn used(&self, node: usize, below: &Below, keys: Option<&[u8]>, missing: &mut Vec<String>) -> Result<Uses> {
        let keys = keys.ok_or_else(|| Error::new("the compile left no key record"))?;
        let keys = keys::read(keys)?;
        let mut all = None;
        let is_known = !self.project.toolchain_files.has_changed_module();
        for (flag, detail) in &keys.flags {
            if *flag == wrong::SEALED && is_known && !self.reads_past(node)? {
                continue;
            }
            // With these it read of its imports what no key says. All that it can have read is in the records below it.
            let (is_of_imports, what) = match *flag {
                wrong::HEARTBEATS => (true, "it ran out of heartbeats"),
                wrong::SERVER_IMPORTS => (true, "it loaded its imports as an editor does"),
                wrong::SEALED => (true, "it read past the records"),
                wrong::TREE => (true, "it searched an index in a way that is not recorded"),
                wrong::IO => (true, "it read something that no key stands for"),
                wrong::RECORDER_HEAP => (false, "there was no memory for the recording"),
                wrong::LOADED_BEFORE => (false, "an import was loaded before it began"),
                wrong::RUNTIME => (false, "nobody knows which program compiled"),
                _ => (false, "its record says something that this version does not know"),
            };
            if is_of_imports {
                all = Some(what);
            } else {
                missing.push(format!("{what}: {detail}"));
            }
        }
        if !keys.is_search_free {
            missing.push("it could load an import by a search in directories".to_owned());
        }
        if !is_known {
            all = Some("a module of the toolchain is not the one that the manifest lists");
        } else if below.is_doubtful || locked(&self.heads).opens_a_sealed_one(&self.graph, node) {
            all = Some("a record below it does not say all");
        }
        if self.graph.nodes[node].is_module {
            all = Some("it has the module header");
        }
        // As with Lake: what its imports give to the C code of such a module is in no key.
        if self.is_precompiled(node) {
            all = Some("its library is compiled to native code");
        }
        if let Some(why) = all {
            return Ok(Uses::All(why));
        }
        let mut uses = rule::used(&keys)?;
        // The record of a module has the digest of each file that an importer loads, so another thing there is another record.
        if let Uses::Keys(used) = &mut uses
            && self.uses_unvouched(node, &rule::searched(&keys)?, used)?
        {
            return Ok(Uses::All("it used something for which nothing vouches"));
        }
        Ok(uses)
    }

    fn is_precompiled(&self, node: usize) -> bool {
        self.graph.nodes[node]
            .module
            .is_some_and(|module| self.project.lib(&self.project.modules[module]).native.should_precompile)
    }

    /// Whether the compile that wrote this module's record read what no record says.
    fn reads_past(&self, node: usize) -> Result<bool> {
        let file = record_of(&self.project, &self.graph, node);
        let bytes = std::fs::read(&file).map_err(|error| Error::new(format!("{}: {error}", file.display())))?;
        let head = contrib::head(&bytes)?;
        Ok(head.flags & contrib::flag::SEALED_READ == 0 || head.reads_past(self.graph.nodes[node].is_strict)?)
    }

    /// Whether the compile used something for which nothing vouches. A later change of that shows in no key.
    fn uses_unvouched(&self, node: usize, searched: &[u64], used: &mut Used) -> Result<bool> {
        let nodes = locked(&self.heads).unvouched(&self.graph, node, searched);
        if nodes.is_empty() {
            return Ok(false);
        }
        let keys = views::Keys::new(std::mem::take(&mut used.keys));
        let mut is_used = false;
        for one in nodes {
            let file = record_of(&self.project, &self.graph, one);
            let bytes = std::fs::read(&file).map_err(|error| Error::new(format!("{}: {error}", file.display())))?;
            is_used = is_used || keys.first_of(&rule::unvouched(&bytes)?).is_some();
        }
        used.keys = keys.into_groups();
        Ok(is_used)
    }

    /// Under which keys two answers about one module give something else.
    fn differs(&self, two: &Two) -> Option<Vec<Group>> {
        if let Question::Own(kind, module) = &two.question
            && kind == lists::LINE
        {
            let is_meta = |side: &Side| match &side.answer {
                Answer::Found(line) if line == lists::META => Some(true),
                Answer::Found(_) | Answer::Absent => Some(false),
                _ => None,
            };
            return rule::line_differs(module, is_meta(&two.then)?, is_meta(&two.now)?).ok();
        }
        let file = |side: &Side| match (&side.answer, &two.question) {
            (Answer::Absent, _) => Some(None),
            (Answer::Found(_), Question::Output(_, name)) if name == RECORD => {
                std::fs::read(side.file.as_ref()?).ok().map(Some)
            }
            // It is a file of this toolchain only where it has this digest.
            (Answer::Found(digest), Question::Own(kind, name))
                if kind == lists::TOOLCHAIN && *digest == self.project.toolchain_digest =>
            {
                let node = self.graph.nodes.iter().position(|node| node.module.is_none() && node.name == *name)?;
                std::fs::read(record_of(&self.project, &self.graph, node)).ok().map(Some)
            }
            _ => None,
        };
        let (then, now) = (file(&two.then)?, file(&two.now)?);
        rule::differs(then.as_deref(), now.as_deref()).ok()
    }
}

impl Lake {
    /// The plug-in for this project, which compiles so many modules at once.
    pub fn new(mut project: Project, graph: Graph, compiler: Box<dyn Compiler>, jobs: usize) -> Result<Self> {
        let (is_led, heads) = (lists::led_by_meta(&graph.nodes), Mutex::new(Heads::new(&graph)));
        crate::lock::raise_open_files();
        // Before the engine looks at any file: what changed after this was written by this run or by somebody else.
        crate::compile::Entries::of(&graph).begin(&project);
        let (mut steps, mut loads) = (Vec::new(), HashMap::new());
        if compiler.loads() {
            steps = native::steps(&project, &graph)?;
            let of = |node: usize| Some((node, native::loads(&project, &graph, node))).filter(|(_, of)| !of.is_empty());
            loads.extend((0..graph.nodes.len()).filter(|node| graph.nodes[*node].module.is_some()).filter_map(of));
        }
        let step_of = steps.iter().map(|step| step.name.clone()).zip(0..).collect();
        if project.is_elsewhere {
            project.steps_there = steps.iter().map(|step: &Step| (step.name.clone(), step.clone())).collect();
        }
        let shared = Arc::new(Shared {
            project,
            graph,
            steps,
            step_of,
            loads,
            is_led,
            steady: OnceLock::new(),
            heads,
            compiler,
            read_in_run: Mutex::default(),
        });
        let ((work, next), (say, ran)) = (channel::<Work>(), channel());
        let next = Arc::new(Mutex::new(next));
        for have in 0..jobs.max(1) {
            let (shared, next, say) = (shared.clone(), next.clone(), say.clone());
            let works = move || {
                loop {
                    let work = locked(&next).recv();
                    let Ok(work) = work else { break };
                    let done = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| match work {
                        Work::Module(node) => {
                            let (ran, less) = shared.run(node);
                            (work, vec![Event::Ran(ran)], less)
                        }
                        Work::Step(step) => (work, shared.make(step), None),
                    }));
                    // Nobody else says that this one failed, and the build would wait for it for good.
                    if say.send(done.ok()).is_err() {
                        break;
                    }
                }
            };
            match std::thread::Builder::new().spawn(works) {
                Err(error) if have == 0 => return Err(error).on("a thread that compiles"),
                // The system gives no more. Those that are there do all.
                Err(_) => break,
                Ok(_) => {}
            }
        }
        Ok(Self {
            shared,
            jobs: jobs.max(1),
            work: Some(work),
            ran,
            open: BTreeMap::new(),
            request_of: HashMap::new(),
            events: VecDeque::new(),
            given: HashSet::new(),
            ended: 0,
            counts: BTreeMap::new(),
            unrecorded: 0,
            ended_known: Vec::new(),
            came_back: HashSet::new(),
        })
    }

    /// How many modules have a record that says less than their keys do, by the reason.
    pub fn counts(&self) -> &BTreeMap<&'static str, usize> {
        &self.counts
    }

    /// The modules whose records do not say all that their compile read, as far as this run looked at them.
    pub fn doubtful(&self) -> Vec<String> {
        let heads = locked(&self.shared.heads);
        heads.doubtful().map(|node| self.shared.graph.nodes[node].name.clone()).collect()
    }

    /// What there is to say of the toolchain's files at the end of a build in which so many modules compiled because it is
    /// another toolchain.
    pub fn of_toolchain(&self, compiled: usize) -> Vec<String> {
        let files = &self.shared.project.toolchain_files;
        let mut lines = Vec::new();
        let mut changed = files.changed();
        if let Some(first) = changed.next().filter(|_| compiled > 0) {
            let more = if changed.len() > 0 { format!(" and {} more", changed.len()) } else { String::new() };
            lines.push(format!(
                "{}{more}: not as the toolchain's manifest says, so this is another toolchain, and {compiled} modules \
                 compiled for it",
                first.display()
            ));
        }
        if let Some(file) = files.written() {
            lines.push(format!(
                "{} of the toolchain was written while this build ran: the next one compiles the {} modules again that ended \
                 after the last look before that",
                file.display(),
                self.unrecorded
            ));
        }
        lines
    }

    /// Whether the project has this unit: a module, or a step that makes native code for one, in this run or in another.
    pub fn has(&self, unit: &str) -> bool {
        let project = &self.shared.project;
        self.shared.step_of.contains_key(unit) || project.has(unit) || native::may_be_needed(project, unit)
    }

    /// See [`Project::wait_for_lakeside`].
    pub fn wait_for_lakeside(&self) {
        self.shared.project.wait_for_lakeside();
    }

    /// Ends what compiled the modules ([`Compiler::end`]).
    pub fn end_compiler(&self) -> Option<String> {
        self.shared.compiler.end()
    }

    /// The files at the places of this unit that are not its outputs: those that its result left on a build service, and what a step
    /// has from a build of the other kind.
    fn brought(&self, unit: &str) -> Vec<PathBuf> {
        let project = &self.shared.project;
        match self.shared.work(unit) {
            Some(Work::Module(node)) => {
                let module = self.shared.graph.nodes[node].module.map(|module| &project.modules[module]);
                let away = module.map(|module| crate::compile::away(project.lib(module), module));
                away.unwrap_or_default().into_iter().map(|(file, _)| file).collect()
            }
            Some(Work::Step(step)) if project.is_elsewhere => vec![self.shared.steps[step].output.clone()],
            Some(Work::Step(step)) => vec![there::there_file(&self.shared.steps[step].output)],
            None => Vec::new(),
        }
    }

    /// The files of these outputs of a unit.
    fn files_of(&self, unit: &str, outputs: &[&str]) -> Vec<PathBuf> {
        let project = &self.shared.project;
        match self.shared.work(unit) {
            Some(Work::Module(node)) => match self.shared.graph.nodes[node].module.map(|at| &project.modules[at]) {
                Some(module) => {
                    let lib = project.lib(module);
                    outputs.iter().map(|part| crate::compile::part_file(lib, module, part)).collect()
                }
                None => Vec::new(),
            },
            Some(Work::Step(step)) => {
                let step = &self.shared.steps[step];
                let part = step.made.names().0;
                let of = |name: &&str| match *name {
                    THERE => Some(there::there_file(&step.output)),
                    name if name == part => Some(step.output.clone()),
                    _ => None,
                };
                outputs.iter().filter_map(of).collect()
            }
            None => Vec::new(),
        }
    }

    /// Takes away what lies at the places of a unit and is no output of the result that comes back ([`Plugin::outputs_come_back`]).
    fn clear_for(&self, unit: &str, outputs: &[&str]) -> Result<()> {
        let project = &self.shared.project;
        match self.shared.work(unit) {
            Some(Work::Module(node)) => match self.shared.graph.nodes[node].module.map(|at| &project.modules[at]) {
                Some(module) => crate::compile::clear_for(project.lib(module), module, outputs),
                None => Ok(()),
            },
            Some(Work::Step(step)) => {
                let step = &self.shared.steps[step];
                let gone = |file: &std::path::Path| match std::fs::remove_file(file) {
                    Err(error) if error.kind() != std::io::ErrorKind::NotFound => {
                        Err(Error::new(format!("{}: {error}", file.display())))
                    }
                    _ => Ok(()),
                };
                if !outputs.contains(&THERE) {
                    gone(&there::there_file(&step.output))?;
                }
                if !outputs.contains(&step.made.names().0) {
                    gone(&step.output)?;
                }
                Ok(())
            }
            None => Ok(()),
        }
    }

    /// What the build knows of each unit that ended without a run since the last call ([`crate::known`]). The lines that the
    /// importers of a module were given of it go ([`crate::compile::Entries::forget`]): they can be of another result.
    fn knows(&mut self) {
        if self.ended_known.is_empty() {
            return;
        }
        let entries = crate::compile::Entries::of(&self.shared.graph);
        for (unit, record) in std::mem::take(&mut self.ended_known) {
            if let Some(note) = self.there_file(&unit) {
                self.shared.project.known.result(&note, record.as_deref());
            }
            if let Some(node) = self.shared.node(&unit) {
                entries.forget(node);
            }
        }
    }

    /// The file that says what this unit left on a build service ([`THERE`]).
    pub fn there_file(&self, unit: &str) -> Option<PathBuf> {
        let project = &self.shared.project;
        match self.shared.work(unit)? {
            Work::Module(node) => {
                let module = &project.modules[self.shared.graph.nodes[node].module?];
                Some(crate::compile::there_file(project.lib(module), module))
            }
            Work::Step(step) => Some(there::there_file(&self.shared.steps[step].output)),
        }
    }

    /// Brings the files of these units here that stayed where they compiled ([`Compiler::bring`]). Says how many came, and why one
    /// did not.
    pub fn bring(&self, units: &[&str]) -> (usize, Vec<String>) {
        let (next, came, failed) = (AtomicUsize::new(0), AtomicUsize::new(0), Mutex::new(Vec::new()));
        let shared = &*self.shared;
        let brings = || {
            while let Some(unit) = units.get(next.fetch_add(1, Ordering::Relaxed)) {
                match shared.compiler.bring(&shared.project, &shared.graph, unit) {
                    Ok(Ok(count)) => drop(came.fetch_add(count, Ordering::Relaxed)),
                    Ok(Err(why)) => locked(&failed).push(why),
                    Err(error) => locked(&failed).push(error.to_string()),
                }
            }
        };
        std::thread::scope(|scope| {
            for _ in 1..BRINGS.min(self.jobs).min(units.len()) {
                // The system gives no more threads: those that are there do all.
                if std::thread::Builder::new().spawn_scoped(scope, brings).is_err() {
                    break;
                }
            }
            brings();
        });
        let mut failed = failed.into_inner().unwrap_or_else(PoisonError::into_inner);
        failed.sort();
        (came.into_inner(), failed)
    }

    /// The units whose results no later build may use ([`Compiler::unlike`]).
    pub fn unlike(&self) -> Vec<String> {
        self.shared.compiler.unlike()
    }

    /// Which of these results have lost a file where the modules compile ([`Compiler::lost`]).
    pub fn lost(&self, results: &[Vec<String>]) -> Result<HashSet<String>> {
        self.shared.compiler.lost(results)
    }

    /// The modules that the project's own targets name.
    pub fn targets(&self) -> &[String] {
        &self.shared.project.targets
    }

    /// The project.
    pub fn project(&self) -> &Project {
        &self.shared.project
    }

    /// Its modules.
    pub fn graph(&self) -> &Graph {
        &self.shared.graph
    }

    fn asks_of(&self, unit: &str) -> Asks {
        match self.shared.work(unit) {
            Some(Work::Module(node)) => self.shared.asks(node),
            Some(Work::Step(step)) => {
                Asks { asks: vec![own("native", &self.shared.steps[step].name)], complete: Complete::Unsaid }
            }
            None => Asks::default(),
        }
    }

    fn known(&self, question: &Question) -> Given {
        let shared = &self.shared;
        let answer = |text: Option<String>| Given::Answer(text.map_or(Answer::Unknown, Answer::Found));
        match question {
            // Nobody compares it. The units themselves come by [`Plugin::units`].
            Question::Units(_) => answer(Some("the units".to_owned())),
            // What it asks comes by [`Plugin::asks`].
            Question::Asks(name) => answer(Some(match shared.node(name) {
                Some(node) => shared.steady(node).asks.clone(),
                None => digest_of(&self.asks_of(name)),
            })),
            Question::MayKeep(name) => {
                let is_refused = |work: &Work| matches!(work, Work::Module(node) if shared.refused(*node).is_some());
                answer(shared.work(name).filter(|work| !is_refused(work)).map(|_| "yes".to_owned()))
            }
            Question::Own(kind, name) if kind == "native" => {
                Given::Answer(shared.step_of.get(name).map_or(Answer::Unknown, |step| shared.native(*step)))
            }
            Question::Own(kind, name) if kind == "code" => {
                let module = shared.node(name).and_then(|node| shared.graph.nodes[node].module);
                match module.and_then(|module| there::code(&shared.project, module).ok()) {
                    Some((digest, rests_on, _)) => resting(Answer::Found(digest), vec![rests_on]),
                    None => Given::Answer(Answer::Unknown),
                }
            }
            Question::Own(kind, _) if kind == "toolchain" => Given::Answer(shared.toolchain()),
            Question::Own(kind, name) if kind == "inputs" => {
                answer(shared.node(name).and_then(|node| shared.steady(node).inputs.clone()))
            }
            Question::Own(kind, path) if kind == opens::OPENS => {
                resting(opens::answer(&shared.project.root.join(path)), opens::rests_on(path))
            }
            _ => Given::Answer(Answer::Unknown),
        }
    }
}

/// An answer that rests on these questions and on nothing else. The engine keeps it for as long as theirs stay the same.
fn resting(answer: Answer, rests_on: Vec<Question>) -> Given {
    Given::Full(Full {
        answer: Some(answer),
        text: None,
        value: None,
        file: None,
        by_asker: false,
        rests_on,
        complete: Complete::Yes,
    })
}

/// What a unit is until it did its work.
fn not_done(unit: &str) -> Ran {
    Ran {
        unit: unit.to_owned(),
        ended: Ended::Failed,
        word: None,
        outputs: BTreeMap::new(),
        left: BTreeMap::new(),
        asked: Vec::new(),
        parts: Vec::new(),
        used: None,
        touched: Vec::new(),
        only_made: Vec::new(),
        own: None,
        sets: Vec::new(),
        shared: Vec::new(),
        replaced: Vec::new(),
        added: Vec::new(),
        complete: Complete::Unsaid,
        observed_by: None,
        took_ms: 0,
        read: Vec::new(),
        copies: Box::default(),
        said_at: None,
    }
}

/// The answer that the engine gives itself where such a value comes as JSON. It stands in the records.
fn digest_of(asks: &Asks) -> String {
    sha256(serde_json::to_string(asks).expect("questions are JSON").as_bytes())
}

impl Plugin for Lake {
    fn name(&self) -> &str {
        "lean"
    }

    fn version(&self) -> &str {
        VERSION
    }

    fn abilities(&self) -> Vec<Ability> {
        let opened = Sign {
            asked: format!("{{\"own\":[\"{}\",", opens::OPENS),
            answered: opens::CAN_READ.to_owned(),
            ..Sign::default()
        };
        vec![Ability {
            name: "compares-the-bytes-read".to_owned(),
            lacks:
                "an earlier version could miss that somebody changed a file after the own code of a module had read it"
                    .to_owned(),
            concerns: vec![opened],
            observed_by: None,
        }]
    }

    fn takes(&self) -> usize {
        self.jobs
    }

    /// Nobody but a build writes these outputs, and `lake build` in a new directory would make them.
    fn replaces_unread(&self) -> bool {
        true
    }

    /// The native steps take what earlier ones read. Without them there is nothing to take it.
    fn asks_read_in_run(&self) -> bool {
        !self.shared.steps.is_empty() && !self.shared.project.is_elsewhere
    }

    fn read_in_run(&mut self, read: ReadInRun) {
        *locked(&self.shared.read_in_run) = read;
    }

    fn places(&self) -> BTreeMap<String, String> {
        self.shared.project.places.iter().cloned().collect()
    }

    fn ended(&self) -> u64 {
        self.ended
    }

    fn vouch(&mut self, ended: &[&str]) -> Option<String> {
        // A step's record holds the files of its tools as the recorder saw them read, so a tool that changed afterwards
        // changes an answer of the record: only a compile of Lean has to be held against the toolchain.
        let file = self.shared.project.toolchain_files.written()?.display();
        self.unrecorded += ended.iter().filter(|unit| self.shared.node(unit).is_some()).count();
        Some(format!("{file} of the toolchain was written while that build ran, so another Lean may have made it"))
    }

    fn outputs_come_back(&mut self, coming: &[Coming<'_>]) -> Result<()> {
        {
            let mut heads = locked(&self.shared.heads);
            coming.iter().filter_map(|one| self.shared.node(one.unit)).for_each(|node| heads.made_anew(node));
        }
        for one in coming {
            // What somebody brought here of the result that goes ([`Compiler::bring`]) is no file of the one that comes, unless
            // that one has a file there too: the engine puts it back only where it is not as the result has it.
            let named = self.files_of(one.unit, &one.outputs);
            let brought = self.brought(one.unit).into_iter().filter(|file| !named.contains(file));
            brought.for_each(|file| drop(std::fs::remove_file(file)));
            // First clear, then put: what is no output of the result that comes goes before the first of them comes, the note
            // first, so that a run that is killed in between leaves no file beside another result's note.
            self.clear_for(one.unit, &one.outputs)?;
            self.came_back.insert(one.unit.to_owned());
        }
        Ok(())
    }

    fn claim(&mut self, units: &[&str], what: Use) -> Result<Vec<Claim>> {
        // Who keeps a result writes nothing, and takes no lock.
        if what == Use::Keep {
            return Ok(vec![Claim::Mine; units.len()]);
        }
        let (shared, entries) = (&self.shared, crate::compile::Entries::of(&self.shared.graph));
        let claim = |unit: &&str| -> Result<Claim> {
            let Some(lock) = shared.lock_of(unit) else { return Ok(Claim::Mine) };
            if !shared.project.locks.try_take(&lock)? {
                return Ok(Claim::Busy);
            }
            // Another build wrote there in this run, maybe after the engine looked.
            let is_foreign =
                shared.node(unit).is_some_and(|node| entries.has_foreign(&shared.project, &shared.graph, node));
            Ok(if is_foreign { Claim::Again } else { Claim::Mine })
        };
        units.iter().map(claim).collect()
    }

    fn let_go(&mut self, units: &[&str]) -> Result<()> {
        let (project, graph) = (&self.shared.project, &self.shared.graph);
        let back: Vec<usize> = units
            .iter()
            .filter(|unit| self.came_back.remove(**unit))
            .filter_map(|unit| self.shared.node(unit))
            .collect();
        if !back.is_empty() {
            // What came back is in its place, and nothing holds it as this run's own yet.
            crate::hold::at("a result came back");
        }
        // What the engine put back holds as it is now for the compiles here that import it, before another build may write it
        // ([`crate::compile::Entries::put_back`]).
        let entries = crate::compile::Entries::of(graph);
        back.into_iter().for_each(|node| entries.put_back(project, graph, node));
        for lock in units.iter().filter_map(|unit| self.shared.lock_of(unit)) {
            project.locks.free(&lock);
        }
        Ok(())
    }

    fn named(&mut self, names: Vec<incremental::plugin::OwnName>) -> Result<()> {
        crate::compile::Entries::of(&self.shared.graph).named(&names);
        Ok(())
    }

    fn ended_without_run(&mut self, units: Vec<incremental::plugin::WithoutRun>) -> Result<()> {
        // What the compiles and steps on the build service are handed of these units: the result that the engine holds
        // ([`crate::known`]), never what lies at the places of its files. It is read when the next one starts, so a build with
        // nothing to do does nothing for it.
        if self.shared.project.is_elsewhere {
            let is_placed = |end: &End| matches!(end, End::Kept(_) | End::Restored(_));
            let known = units.into_iter().map(|unit| (unit.unit, unit.record.filter(|_| is_placed(&unit.end))));
            self.ended_known.extend(known);
        }
        Ok(())
    }

    fn answer(&mut self, _: Option<&str>, questions: Vec<Question>, _: Vec<Handed>) -> Result<Vec<Given>> {
        // What is below many modules is found for all of them at once.
        let is_below = |question: &Question| matches!(question, Question::Own(kind, _) if kind == "below");
        let node = |question: &Question| match question {
            Question::Own(_, name) if is_below(question) => self.shared.node(name),
            _ => None,
        };
        let nodes: Vec<usize> = questions.iter().filter_map(node).collect();
        let below = if nodes.is_empty() { Vec::new() } else { self.shared.below(&nodes)? };
        let mut below = below.iter();
        let answers = questions.iter().map(|question| {
            let Some(node) = node(question) else {
                return self.known(question);
            };
            let below = below.next().expect("there is one for each");
            resting(Shared::below_text(below), vec![Question::View(self.shared.list_of(node))])
        });
        Ok(answers.collect())
    }

    fn units(&mut self, of: Option<&str>) -> Option<Vec<Unit>> {
        Some(if of.is_none() { self.shared.units() } else { Vec::new() })
    }

    fn asks(&mut self, unit: &str) -> Option<Asks> {
        Some(self.asks_of(unit))
    }

    fn differs(&mut self, two: Vec<Two>) -> Result<Vec<Option<Vec<Group>>>> {
        Ok(side_by_side(two.len(), |at| self.shared.differs(&two[at])))
    }

    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
        self.knows();
        for unit in &units {
            let work = self.shared.work(&unit.unit);
            let work = work.ok_or_else(|| Error::new(format!("the project has no module {}", unit.unit)))?;
            self.request_of.insert(work, id);
            let next = self.work.as_ref().expect("it is there until the plug-in ends");
            next.send(work).map_err(|_| Error::new("no thread compiles any more"))?;
        }
        if units.is_empty() {
            self.events.push_back(Event::Done(id));
        } else {
            self.open.insert(id, units.len());
        }
        Ok(())
    }

    fn event(&mut self, until: Option<Instant>) -> Result<Option<Event>> {
        if let Some(event) = self.events.pop_front() {
            return Ok(Some(event));
        }
        let said = match until {
            None => self.ran.recv().map_err(|_| RecvTimeoutError::Disconnected),
            Some(until) => self.ran.recv_timeout(until.saturating_duration_since(Instant::now())),
        };
        let (work, said, less) = match said {
            Ok(Some(said)) => said,
            Err(RecvTimeoutError::Timeout) => return Ok(None),
            Ok(None) | Err(RecvTimeoutError::Disconnected) => {
                return Err(Error::new("a thread that compiled is gone"));
            }
        };
        hold::at("ran");
        self.ended += 1;
        if let Work::Module(node) = work {
            locked(&self.shared.heads).made_anew(node);
        }
        if let Some(why) = less {
            *self.counts.entry(why).or_default() += 1;
        }
        let id = self.request_of.remove(&work).ok_or_else(|| Error::new("a module ended that nobody asked for"))?;
        let left = self.open.get_mut(&id).ok_or_else(|| Error::new("a module of no request ended"))?;
        *left -= 1;
        // What the recorder saw of a step comes before its end, which names the lists that it shares.
        self.events.extend(once(&mut self.given, said));
        if *left == 0 {
            self.open.remove(&id);
            self.events.push_back(Event::Done(id));
        }
        Ok(self.events.pop_front())
    }

    fn restart(&mut self) -> Result<()> {
        Err(Error::new("a compile has no time limit, so it can not be ended"))
    }
}

/// These events without each shared list that this process gave the engine before: the engine has it for the run, and a
/// second list of one name is a fault. Steps that read the same outside the project share one list by its content.
fn once(given: &mut HashSet<String>, events: Vec<Event>) -> Vec<Event> {
    let is_new = |event: &Event| !matches!(event, Event::Shared(name, _) if !given.insert(name.clone()));
    events.into_iter().filter(is_new).collect()
}

/// The end of a step, held against the list of what its tool read (`-MD`, `--dependency-file`). A file that the list names
/// and the record does not is a fault of the recorder's or of the plug-in's: the step is not kept, and the run says so on
/// its error output, where a test finds it.
fn cross_check(end: Event, step: &str, listed: Option<&[String]>, names: &HashSet<String>) -> Event {
    let Event::Watched(mut ran, own, moved) = end else { return end };
    let unseen: Vec<&String> = listed.unwrap_or_default().iter().filter(|name| !names.contains(*name)).collect();
    if let Some(first) = unseen.first() {
        for name in &unseen {
            eprintln!("leanplug: {step}: its tool listed {name} as read, and the recorder did not see it read");
        }
        ran.complete = Complete::No(format!("{step}: its tool read {first}, which the recorder did not see").into());
    }
    Event::Watched(ran, own, moved)
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Fails at a module as only a fault of the plug-in does.
    struct Fails;

    impl Compiler for Fails {
        fn compile(&self, _: &Project, _: &Graph, _: usize) -> Result<Compiled> {
            Err(Error::new("nobody asks for it"))
        }

        fn refuses(&self, _: &Lib) -> Option<String> {
            panic!("planted")
        }

        fn loads(&self) -> bool {
            false
        }
    }

    fn lake(jobs: usize) -> Result<Lake> {
        let module = crate::project::Module { name: "A".into(), ..Default::default() };
        let mut project = Project::of(vec![module]);
        project.libs.push(Lib::default());
        let node = crate::graph::Node { name: "A".to_owned(), module: Some(0), ..Default::default() };
        Lake::new(project, Graph::of(vec![node]), Box::new(Fails), jobs)
    }

    /// The others wait for more work, and a build that waits for the one that failed would never end.
    #[test]
    fn a_build_ends_where_a_thread_that_compiles_fails() {
        for refused in [0, 1, 3] {
            let (lake, was) = crate::refused_threads::refused(4 - refused, refused, || lake(4));
            assert_eq!(was, refused.min(1), "after the first that is refused it asks for no other one");
            let mut lake = lake.unwrap();
            let why = incremental::message::Why::NoRecord;
            let one = Do { unit: "A".to_owned(), why, outputs: BTreeMap::new(), take_over: None, found: None };
            lake.start(1, vec![one]).unwrap();
            let by = Instant::now() + std::time::Duration::from_secs(20);
            let why = lake.event(Some(by)).expect_err("it says that a thread is gone").to_string();
            assert_eq!(why, "a thread that compiled is gone");
        }
        let (none, was) = crate::refused_threads::refused(0, 1, || lake(4));
        let why = none.err().expect("without a thread nothing compiles").to_string();
        assert!(was == 1 && why.contains("a thread that compiles"), "{why}");
    }

    /// The records name it, so another one would compile the whole project once.
    #[test]
    fn what_a_module_asks_has_the_digest_that_the_engine_gives_the_json_value() {
        let doubt = Complete::No("a \"doubt\" about \u{e9}\n".into());
        let asks =
            vec![own("inputs", "A.\u{ab}b c\u{bb}"), own("toolchain", ""), Question::File("A/b \\ c.lean".to_owned())];
        for complete in [doubt, Complete::Unsaid, Complete::Yes] {
            let asks = Asks { asks: asks.clone(), complete };
            assert_eq!(digest_of(&asks), sha256(serde_json::to_value(&asks).unwrap().to_string().as_bytes()));
        }
    }

    /// A list that the engine has from this process is given once: a step that shares it later only names it.
    #[test]
    fn a_shared_list_is_given_once() {
        let mut given = std::collections::HashSet::new();
        let list = |name: &str| Event::Shared(name.to_owned(), Vec::new());
        let events = vec![list("native a"), list("native b"), Event::Done(1)];
        assert_eq!(once(&mut given, events.clone()), events);
        assert_eq!(once(&mut given, vec![list("native a"), list("native c")]), vec![list("native c")]);
    }
}
