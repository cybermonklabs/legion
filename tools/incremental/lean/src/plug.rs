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

use crate::compile::Compiled;
use crate::contrib;
use crate::door;
use crate::graph::{Graph, side_by_side};
use crate::heads::{Below, Heads, record_of};
use crate::hold;
use crate::keys::{self, wrong};
use crate::lists::{self, RECORD};
use crate::native::{self, Input, Load, Step};
use crate::opens;
use crate::project::{Lib, Project, sha256};
use crate::rule::{self, Uses};
use incremental::message::{
    Answer, Asked, Asks, Complete, Do, Ended, Full, Given, Group, Handed, Observer, Question, Ran, Seen, Side, Two,
    Unit, Used,
};
use incremental::plugin::{Event, Plugin};
use incremental::views;
use incremental::{Error, Result};
use serde_json::json;
use std::collections::{BTreeMap, HashMap, VecDeque};
use std::path::{Path, PathBuf};
use std::sync::mpsc::{Receiver, RecvTimeoutError, Sender, channel};
use std::sync::{Arc, Mutex, MutexGuard, OnceLock, PoisonError};
use std::time::Instant;

/// Goes up with each change of what a key means, of what a module's compile gets, or of what is recorded of it. It is
/// public because the maker of the records is known before the project is loaded ([`incremental::engine::Ready`]).
pub const VERSION: &str = "6";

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

/// Why no record of a step can be kept, where that is so, for each step of the project. The answer of a step does not
/// move within a run, so it is found once. It is held only where the tools of every step that it asked could be read: a
/// failure that comes of the machine says nothing of the tools, and would else make a step look keepable for the rest of
/// the run. The answer is held by the step, not by the library: the programs of a link come from the linker with that
/// step's own options, so what one step of a library found says nothing of another.
#[derive(Debug, Default)]
struct Unbound(Vec<Mutex<Option<Option<String>>>>);

impl Unbound {
    /// One for each step.
    fn of(steps: usize) -> Self {
        Self((0..steps).map(|_| Mutex::default()).collect())
    }

    /// The answer of this step, and whether it was told: the one that is held, or else what `find` says, which is held
    /// where it was told. Who asks while another finds it waits for that one: with the steps in the order of what they need,
    /// none waits for itself.
    fn answer(&self, step: usize, find: impl FnOnce() -> (Option<String>, bool)) -> (Option<String>, bool) {
        let mut held = locked(&self.0[step]);
        if let Some(why) = &*held {
            return (why.clone(), true);
        }
        let (why, told) = find();
        if told {
            *held = Some(why.clone());
        }
        (why, told)
    }
}

/// What the threads that compile share with the one that answers.
struct Shared {
    project: Project,
    graph: Graph,
    /// The steps that make native code, and their places by name.
    steps: Vec<Step>,
    step_of: HashMap<String, usize>,
    /// Why no record of a step can be kept, where that is so, for each step: found once in a run ([`Shared::unbound`]).
    unbound_of: Unbound,
    /// What the compile of a module loads, where it loads something.
    loads: HashMap<usize, Arc<[Load]>>,
    /// See [`lists::led_by_meta`].
    is_led: Vec<bool>,
    steady: OnceLock<Vec<Steady>>,
    heads: Mutex<Heads>,
    compiler: Box<dyn Compiler>,
    /// What this looked at itself while the project is a guess ([`Guess`]), and what it found.
    looked: Option<Mutex<Vec<Looked>>>,
}

/// A look of the plug-in at the disk that no comparison of the project covers.
enum Looked {
    /// Whether the source of a module is there that a library takes for its own.
    Has(String, bool),
    /// See [`opens::answer`].
    Opens(PathBuf, Answer),
}

/// What a run took for so that began with the project as an earlier run kept it ([`Project::kept`]).
pub struct Guess(Arc<Shared>);

impl Guess {
    /// Why the project that Lake loaded is another one, where the answer of `lakeside` or the graph says so. It looks at nothing
    /// but these, so it can be asked as soon as both are there, and `None` says nothing of the rest ([`Guess::is_wrong`]).
    pub fn is_another(&self, project: &Project, graph: &Graph) -> Option<String> {
        if self.0.project.said() != project.said() {
            return Some("Lake loads another project".to_owned());
        }
        if !self.0.graph.is_same(graph) {
            return Some("a source was written, or imports something else".to_owned());
        }
        None
    }

    /// Why it does not hold for the project as Lake loaded it now, with the graph of [`Graph::find`] after that. `None` where it
    /// holds: then each answer that the plug-in gave until now is the one that it gives with that project.
    ///
    /// What rests on the project (the units, what each asks, `inputs`, whether it may be kept) is covered by the answer of
    /// `lakeside` and by the graph, which has the text of each source. `toolchain` rests on the files of the toolchain as this
    /// process saw them on the disk, and `native` on what the C compiler and the linker are, which is found once more after
    /// the load ([`native::loaded`]). The engine looks at the records below a module itself, since they are outputs of the
    /// units that it kept.
    pub fn is_wrong(&self, project: &Project, graph: &Graph) -> Option<String> {
        if let Some(why) = self.is_another(project, graph) {
            return Some(why);
        }
        let changed = |path: &Path| format!("{} was written", path.display());
        if let Some(path) = self.0.project.toolchain_files.found_another() {
            return Some(changed(path));
        }
        if native::was_another(project) {
            return Some("the C compiler or the linker is another one".to_owned());
        }
        let looked = self.0.looked.as_ref().map(locked)?;
        looked.iter().find_map(|looked| match looked {
            Looked::Has(module, has) => {
                (project.has(module) != *has).then(|| format!("the source of {module} came or went"))
            }
            Looked::Opens(path, then) => (opens::answer(path) != *then).then(|| changed(path)),
        })
    }
}

/// Answers about a module that rest on nothing but the project as it was loaded, so they stay the same for this run.
#[derive(Default)]
struct Steady {
    /// The digest of [`Shared::asks`].
    asks: String,
    /// See [`Shared::inputs`].
    inputs: Option<String>,
}

/// Whether there is nothing more to ask ([`Lake::ask_first`]).
pub type First = Box<dyn FnMut() -> Result<bool>>;

/// The plug-in for one project.
pub struct Lake {
    shared: Arc<Shared>,
    /// See [`Lake::ask_first`].
    first: Option<First>,
    jobs: usize,
    work: Option<Sender<Work>>,
    ran: Receiver<(Work, Ran, Option<&'static str>)>,
    /// The requests that are open, each with how many of its units run.
    open: BTreeMap<u64, usize>,
    request_of: HashMap<Work, u64>,
    events: VecDeque<Event>,
    ended: u64,
    /// How many compiles gave a record that says less than keys do, by the reason.
    counts: BTreeMap<&'static str, usize>,
    /// How many modules ended after a file of the toolchain was written.
    unrecorded: usize,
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
        let mut units: Vec<Unit> = Vec::with_capacity(nodes.len());
        for (at, node) in nodes.iter().enumerate().filter(|(_, node)| node.module.is_some()) {
            let needs = node.imports.iter().filter(|edge| nodes[edge.node].module.is_some());
            let mut needs: Vec<String> = needs.map(|edge| nodes[edge.node].name.clone()).collect();
            needs.extend(self.loads.get(&at).into_iter().flat_map(|loads| loads.iter()).map(|load| load.step.clone()));
            needs.sort_unstable();
            needs.dedup();
            let list = self.list_of(at);
            units.push(Unit {
                unit: node.name.clone(),
                asker: None,
                standpoint: None,
                needs,
                makes: false,
                needed_alone: false,
                beside: None,
                time_ms: None,
                carry_runs: 0,
                writes: Vec::new(),
                sees: Some(vec![Seen::Asked(Question::View(list.clone()))]),
                views: BTreeMap::from([(list, self.seen(at))]),
            });
        }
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
            makes: false,
            needed_alone: false,
            beside: None,
            time_ms: None,
            carry_runs: 0,
            writes: Vec::new(),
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

    /// What a step does, without what it reads of other units, or that this can not be told. Then it runs each time.
    fn native(&self, step: usize) -> Answer {
        native::identity(&self.project, &self.steps[step]).map_or(Answer::Unknown, Answer::Found)
    }

    /// Makes one file of native code.
    fn make(&self, step: usize) -> Ran {
        let step_of = &self.steps[step];
        // Before it runs: what the C compiler is can change meanwhile.
        let native = self.native(step);
        let mut ran = not_done(&step_of.name);
        match native::run(&self.project, step_of) {
            Err(error) => ran.word = Some(error.to_string()),
            Ok(linked) => {
                ran.took_ms = linked.took_ms;
                ran.word = linked.failed;
                if ran.word.is_none() {
                    ran.ended = Ended::Done;
                    ran.outputs = linked.outputs;
                    ran.asked = linked.asked;
                    ran.asked.push(Asked::Got(own("native", &step_of.name), native));
                    let mut missing = linked.missing;
                    missing.extend(native::unbound(&self.project, step_of));
                    ran.complete = if missing.is_empty() { Complete::Yes } else { Complete::No(missing.join("; ")) };
                    ran.observed_by = Some(Observer::PlugIn);
                }
            }
        }
        ran
    }

    /// Why no record of this step, or of a step that made one of its inputs, can hold all that made its output, where that
    /// is so ([`native::unbound`]). Found once for each step in a run: every compile that loads the native code of a
    /// library asks it of the same steps, and within a run only the files of the tools can move the answer, which
    /// [`native::replaced`] sees for all that ended.
    fn unbound(&self, step: usize) -> Option<String> {
        self.unbound_told(step).0
    }

    /// What [`Shared::unbound`] says, and whether every step that it asked could tell. Only an answer that was told is
    /// held for the run: a step whose tools could not be read this time asks anew the next time.
    fn unbound_told(&self, step: usize) -> (Option<String>, bool) {
        self.unbound_of.answer(step, || {
            let of = &self.steps[step];
            let mut told = match native::told(&self.project, of) {
                Ok(None) => true,
                Ok(why) => return (why, true),
                Err(_) => false,
            };
            for need in of.needs.iter().filter_map(|need| self.step_of.get(need)).filter(|need| **need != step) {
                let (why, need_told) = self.unbound_told(*need);
                told &= need_told;
                if why.is_some() {
                    return (why, told);
                }
            }
            (None, told)
        })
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
        Asks { asks, complete: Complete::No("what a compile reads is known only when it ended".to_owned()) }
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
            let loads =
                loads.map(|load| Input::of(digests, &load.step, "so", &load.file)).collect::<Result<Vec<_>>>()?;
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
        if let Some(why) = compiled.failed {
            ran.word = Some(why);
            return (ran, None);
        }
        let mut missing = compiled.missing;
        for load in self.loads.get(&node).into_iter().flat_map(|loads| loads.iter()) {
            if let Some(why) = self.step_of.get(&load.step).and_then(|step| self.unbound(*step)) {
                missing.push(format!("it loads the native code of {}, and {why}", load.step));
            }
        }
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
        ran.asked = compiled.asked;
        let at_root = |path| incremental::place::Below { place: String::new(), path };
        ran.touched = compiled.touched.into_iter().map(at_root).collect();
        ran.asked.extend(loads.into_iter().map(Input::asked));
        ran.asked.push(Asked::Got(own("toolchain", ""), self.toolchain()));
        ran.asked.push(Asked::Got(own("inputs", name), self.inputs(node).map_or(Answer::Unknown, Answer::Found)));
        ran.asked.push(Asked::Got(own("below", name), Self::below_text(&below[0])));
        ran.complete = if missing.is_empty() { Complete::Yes } else { Complete::No(missing.join("; ")) };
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
    pub fn new(project: Project, graph: Graph, compiler: Box<dyn Compiler>, jobs: usize) -> Result<Self> {
        let (is_led, heads) = (lists::led_by_meta(&graph.nodes), Mutex::new(Heads::new(&graph)));
        let (mut steps, mut loads) = (Vec::new(), HashMap::new());
        if compiler.loads() {
            steps = native::steps(&project, &graph)?;
            let of = |node: usize| Some((node, native::loads(&project, &graph, node))).filter(|(_, of)| !of.is_empty());
            loads.extend((0..graph.nodes.len()).filter(|node| graph.nodes[*node].module.is_some()).filter_map(of));
        }
        let step_of = steps.iter().map(|step| step.name.clone()).zip(0..).collect();
        let unbound_of = Unbound::of(steps.len());
        let looked = project.is_kept().then(Mutex::default);
        let shared = Arc::new(Shared {
            project,
            graph,
            steps,
            step_of,
            unbound_of,
            loads,
            is_led,
            steady: OnceLock::new(),
            heads,
            compiler,
            looked,
        });
        let ((work, next), (say, ran)) = (channel::<Work>(), channel());
        let next = Arc::new(Mutex::new(next));
        for _ in 0..jobs.max(1) {
            let (shared, next, say) = (shared.clone(), next.clone(), say.clone());
            std::thread::spawn(move || {
                loop {
                    let work = locked(&next).recv();
                    let Ok(work) = work else { break };
                    let (ran, less) = match work {
                        Work::Module(node) => shared.run(node),
                        Work::Step(step) => (shared.make(step), None),
                    };
                    if say.send((work, ran, less)).is_err() {
                        break;
                    }
                }
            });
        }
        Ok(Self {
            shared,
            first: None,
            jobs: jobs.max(1),
            work: Some(work),
            ran,
            open: BTreeMap::new(),
            request_of: HashMap::new(),
            events: VecDeque::new(),
            ended: 0,
            counts: BTreeMap::new(),
            unrecorded: 0,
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

    /// Whether the project has this unit: a module, or a step that makes native code for one.
    pub fn has(&self, unit: &str) -> bool {
        if self.shared.step_of.contains_key(unit) || self.shared.project.module(unit).is_some() {
            return true;
        }
        let has = self.shared.project.has(unit);
        self.looked(|| Looked::Has(unit.to_owned(), has));
        has
    }

    /// What this takes for so, where its project is one that an earlier run kept.
    pub fn guess(&self) -> Guess {
        Guess(self.shared.clone())
    }

    /// Asks this before each answer to the engine, until it gives `true`. Where it gives an error, that is the answer, and the
    /// run ends with it. So a run that began with a guess does not decide all with a project that is known to be another one.
    pub fn ask_first(&mut self, first: First) {
        self.first = Some(first);
    }

    fn looked(&self, what: impl FnOnce() -> Looked) {
        if let Some(looked) = &self.shared.looked {
            locked(looked).push(what());
        }
    }

    /// See [`Project::wait_for_lakeside`].
    pub fn wait_for_lakeside(&self) {
        self.shared.project.wait_for_lakeside();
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
            Question::Own(kind, _) if kind == "toolchain" => Given::Answer(shared.toolchain()),
            Question::Own(kind, name) if kind == "inputs" => {
                answer(shared.node(name).and_then(|node| shared.steady(node).inputs.clone()))
            }
            Question::Own(kind, path) if kind == opens::OPENS => {
                let at = shared.project.root.join(path);
                let answer = opens::answer(&at);
                self.looked(|| Looked::Opens(at, answer.clone()));
                resting(answer, opens::rests_on(path))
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
        asked: Vec::new(),
        parts: Vec::new(),
        used: None,
        touched: Vec::new(),
        sets: Vec::new(),
        shared: Vec::new(),
        complete: Complete::Unsaid,
        observed_by: None,
        took_ms: 0,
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

    fn takes(&self) -> usize {
        self.jobs
    }

    /// Nobody but a build writes these outputs, and `lake build` in a new directory would make them.
    fn replaces_unread(&self) -> bool {
        true
    }

    fn places(&self) -> BTreeMap<String, String> {
        self.shared.project.places.iter().cloned().collect()
    }

    fn ended(&self) -> u64 {
        self.ended
    }

    fn vouch(&mut self, ended: &[&str]) -> Option<String> {
        // A step that ended after its C compiler or linker changed may have run another one than its identity says, which was
        // found before that. It is found once more for all that ended, and only where a step did.
        if ended.iter().any(|unit| self.shared.step_of.contains_key(*unit))
            && let Some(why) = native::replaced(&self.shared.project)
        {
            return Some(why);
        }
        let file = self.shared.project.toolchain_files.written()?.display();
        self.unrecorded += ended.iter().filter(|unit| self.shared.node(unit).is_some()).count();
        Some(format!("{file} of the toolchain was written while that build ran, so another Lean may have made it"))
    }

    fn outputs_come_back(&mut self, unit: &str) -> Result<()> {
        door::pass()?;
        // `lake build` writes the setup file of a module with each compile, and an output that comes out of the store
        // brings none, so the file of the source that made those outputs is written here, before they are in their
        // places: a run that is killed after this leaves no outputs of a module without their setup file.
        let Some(node) = self.shared.node(unit) else { return Ok(()) };
        locked(&self.shared.heads).made_anew(node);
        if let Err(why) = crate::compile::write_setup(&self.shared.project, &self.shared.graph, node) {
            door::tell(format_args!("leanplug: {unit} has no setup file: {why}"))?;
        }
        Ok(())
    }

    fn answer(&mut self, _: Option<&str>, questions: Vec<Question>, _: Vec<Handed>) -> Result<Vec<Given>> {
        if let Some(first) = &mut self.first
            && first()?
        {
            self.first = None;
        }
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
        door::pass()?;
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
        let (work, ran, less) = match said {
            Ok(said) => said,
            Err(RecvTimeoutError::Timeout) => return Ok(None),
            Err(RecvTimeoutError::Disconnected) => {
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
        if *left == 0 {
            self.open.remove(&id);
            self.events.push_back(Event::Done(id));
        }
        Ok(Some(Event::Ran(ran)))
    }

    fn restart(&mut self) -> Result<()> {
        Err(Error::new("a compile has no time limit, so it can not be ended"))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Barrier;
    use std::sync::atomic::{AtomicUsize, Ordering};
    use std::time::Duration;

    /// The records name it, so another one would compile the whole project once.
    #[test]
    fn what_a_module_asks_has_the_digest_that_the_engine_gives_the_json_value() {
        let doubt = Complete::No("a \"doubt\" about \u{e9}\n".to_owned());
        let asks =
            vec![own("inputs", "A.\u{ab}b c\u{bb}"), own("toolchain", ""), Question::File("A/b \\ c.lean".to_owned())];
        for complete in [doubt, Complete::Unsaid, Complete::Yes] {
            let asks = Asks { asks: asks.clone(), complete };
            assert_eq!(digest_of(&asks), sha256(serde_json::to_value(&asks).unwrap().to_string().as_bytes()));
        }
    }

    /// A step whose tools could not be read holds nothing: the next compile that asks gets the answer that was told, not
    /// the silence of the failure. The answer that was told stays.
    #[test]
    fn an_answer_that_was_not_told_is_not_held() {
        let (held, script) = (Unbound::of(1), Some("it runs a script".to_owned()));
        assert_eq!(held.answer(0, || (None, false)), (None, false));
        assert_eq!(held.answer(0, || (script.clone(), true)), (script.clone(), true), "a failure was held as 'none'");
        assert_eq!(held.answer(0, || (None, true)), (script, true), "it was asked again");
    }

    /// The answer of one step says nothing of another, even of the same library: a link runs other programs than a
    /// compile of an object does.
    #[test]
    fn each_step_holds_its_own_answer() {
        let (held, script) = (Unbound::of(2), Some("it runs a script".to_owned()));
        assert_eq!(held.answer(0, || (None, true)), (None, true));
        assert_eq!(held.answer(1, || (script.clone(), true)), (script, true));
        assert_eq!(held.answer(0, || unreachable!("it is held")), (None, true));
    }

    /// Compiles that ask one step at the same time get one answer, which one of them finds while the others wait.
    #[test]
    fn a_step_that_many_ask_at_once_is_asked_once() {
        let (held, asked, together) = (Unbound::of(1), AtomicUsize::new(0), Barrier::new(8));
        std::thread::scope(|scope| {
            for _ in 0..8 {
                scope.spawn(|| {
                    together.wait();
                    held.answer(0, || {
                        asked.fetch_add(1, Ordering::Relaxed);
                        std::thread::sleep(Duration::from_millis(100));
                        (None, true)
                    })
                });
            }
        });
        assert_eq!(asked.into_inner(), 1, "each of them did the work");
    }
}
