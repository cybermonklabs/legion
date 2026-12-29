//! The plug-in: a module of the project is a unit, which sees the contribution records of all modules below it, in the order in
//! which Lean loads them.
//!
//! What is known of a module before it compiles: its source, the question `inputs` (all else that its compile gets, but for its
//! imports), and the question `below` (what no key stands for, [`Below`]).
//!
//! A module with the `module` header does not load all of each module below it, and [`crate::rule`] does not know its rules. It
//! compiles whenever a record below it is another one, or another module is there. A record has the digest of each file of its
//! module, so that this covers all that such a module can see.

use crate::compile::Compiled;
use crate::contrib;
use crate::graph::{Graph, side_by_side};
use crate::heads::{Below, Heads, record_of};
use crate::keys::{self, wrong};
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
use std::path::Path;
use std::sync::mpsc::{Receiver, RecvTimeoutError, Sender, channel};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};
use std::time::Instant;

/// Goes up with each change of what a key means, of what a module's compile gets, or of what is recorded of it.
const VERSION: &str = "1";

/// The output that says what a module gives to others.
const RECORD: &str = "qcontrib";

/// How a module compiles: by the compiler, or in a test by taking the files that another build made ([`crate::taken`]).
pub trait Compiler: Send + Sync {
    /// Compiles this module, and puts its files in their places. All that it imports is there.
    fn compile(&self, project: &Project, graph: &Graph, node: usize) -> Result<Compiled>;

    /// Why it can not compile the modules of this library, where that is so.
    fn refuses(&self, lib: &Lib) -> Option<String> {
        lib.unsupported.clone()
    }
}

/// The compiler of the project's toolchain.
pub struct Lean;

impl Compiler for Lean {
    fn compile(&self, project: &Project, graph: &Graph, node: usize) -> Result<Compiled> {
        crate::compile::compile(project, graph, node, &[])
    }
}

/// What the threads that compile share with the one that answers.
struct Shared {
    project: Project,
    graph: Graph,
    heads: Mutex<Heads>,
    compiler: Box<dyn Compiler>,
}

/// The plug-in for one project.
pub struct Lake {
    shared: Arc<Shared>,
    jobs: usize,
    work: Option<Sender<usize>>,
    ran: Receiver<(usize, Ran, Option<&'static str>)>,
    /// The requests that are open, each with how many of its units run.
    open: BTreeMap<u64, usize>,
    of_node: HashMap<usize, u64>,
    events: VecDeque<Event>,
    ended: u64,
    /// How many compiles gave a record that says less than keys do, by the reason.
    counts: BTreeMap<&'static str, usize>,
}

fn locked<T>(what: &Mutex<T>) -> MutexGuard<'_, T> {
    what.lock().unwrap_or_else(PoisonError::into_inner)
}

/// The name of the list of what a module sees.
fn list_of(graph: &Graph, node: usize) -> String {
    let node = &graph.nodes[node];
    if node.module.is_some() { node.name.clone() } else { format!("toolchain {}", node.name) }
}

fn own(kind: &str, of: &str) -> Question {
    Question::Own(kind.to_owned(), of.to_owned())
}

impl Shared {
    /// What a module sees, in order: for each import what that one sees, and then itself.
    fn seen(&self, node: usize) -> Vec<Seen> {
        let mut seen = Vec::with_capacity(self.graph.nodes[node].imports.len() * 2);
        for edge in &self.graph.nodes[node].imports {
            let other = &self.graph.nodes[edge.node];
            if !other.imports.is_empty() {
                seen.push(Seen::Asked(Question::View(list_of(&self.graph, edge.node))));
            }
            seen.push(match other.module {
                Some(_) => Seen::Asked(Question::Output(other.name.clone(), RECORD.to_owned())),
                // The digest of the whole toolchain is in what each compile gets, so no two of them are ever compared.
                None => Seen::Got(own("toolchain", &other.name), Answer::Found(self.project.toolchain_digest.clone())),
            });
        }
        seen
    }

    fn units(&self) -> Vec<Unit> {
        let nodes = &self.graph.nodes;
        let mut units: Vec<Unit> = Vec::with_capacity(nodes.len());
        for (at, node) in nodes.iter().enumerate().filter(|(_, node)| node.module.is_some()) {
            let needs = node.imports.iter().filter(|edge| nodes[edge.node].module.is_some());
            let mut needs: Vec<String> = needs.map(|edge| nodes[edge.node].name.clone()).collect();
            needs.sort_unstable();
            needs.dedup();
            let list = list_of(&self.graph, at);
            units.push(Unit {
                unit: node.name.clone(),
                asker: None,
                standpoint: None,
                needs,
                makes: false,
                beside: None,
                time_ms: None,
                sees: Some(vec![Seen::Asked(Question::View(list.clone()))]),
                views: BTreeMap::from([(list, self.seen(at))]),
            });
        }
        // The lists of the toolchain's modules belong to no unit alone.
        if let Some(first) = units.first_mut() {
            let of_toolchain = nodes.iter().enumerate().filter(|(_, node)| node.module.is_none());
            first.views.extend(of_toolchain.map(|(at, _)| (list_of(&self.graph, at), self.seen(at))));
        }
        units
    }

    fn node(&self, name: &str) -> Option<usize> {
        self.graph.node(name).filter(|node| self.graph.nodes[*node].module.is_some())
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
    fn inputs(&self, node: usize) -> Option<String> {
        let node = &self.graph.nodes[node];
        let module = &self.project.modules[node.module?];
        let lib = self.project.lib(module);
        let flags = if node.is_module { &lib.identity_flags_module } else { &lib.identity_flags };
        // The source is here too: the imports were read from this one.
        let of = json!([
            node.name,
            node.is_module,
            node.sha256,
            module.source_name,
            lib.package_id,
            lib.identity,
            flags,
            self.project.lean_path
        ]);
        Some(sha256(of.to_string().as_bytes()))
    }

    fn asks(&self, node: usize) -> Asks {
        let node = &self.graph.nodes[node];
        let mut asks = vec![own("inputs", &node.name), own("below", &node.name)];
        if let Some(module) = node.module {
            let module = &self.project.modules[module];
            let file = |path: &Path| Question::File(self.project.name(path).to_string_lossy().into_owned());
            asks.push(file(&module.source));
            asks.extend(self.project.lib(module).needs.iter().map(|need| file(Path::new(need))));
        }
        Asks { asks, complete: Complete::No("what a compile reads is known only when it ended".to_owned()) }
    }

    /// The answer about what is below a module.
    fn below_text(&self, below: &Below) -> Answer {
        let lean = if below.has_lean { "a module of Lean" } else { "no module of Lean" };
        let doubt = if below.is_doubtful { ", and a record that does not say all" } else { "" };
        let mut text = format!("{lean}{doubt}");
        if !below.clash.is_empty() {
            text.push_str(", and modules that declare one name:");
        }
        for (node, record) in &below.clash {
            text.push_str(&format!(" {} with the record {record}", self.graph.nodes[*node].name));
        }
        Answer::Found(text)
    }

    fn below(&self, nodes: &[usize]) -> Result<Vec<Below>> {
        locked(&self.heads).below(&self.project, &self.graph, nodes)
    }

    /// Compiles a module and says what it used. The last says why its record holds less than its keys say.
    fn run(&self, node: usize) -> (Ran, Option<&'static str>) {
        let name = &self.graph.nodes[node].name;
        let begun = Instant::now();
        let mut ran = Ran {
            unit: name.clone(),
            ended: Ended::Failed,
            word: None,
            outputs: BTreeMap::new(),
            asked: Vec::new(),
            parts: Vec::new(),
            used: None,
            shared: Vec::new(),
            complete: Complete::Unsaid,
            observed_by: None,
            took_ms: 0,
            said_at: None,
        };
        if let Some(why) = self.refused(node) {
            ran.word = Some(why);
            return (ran, None);
        }
        let made = self.below(&[node]).and_then(|below| {
            let compiled = self.compiler.compile(&self.project, &self.graph, node)?;
            Ok((below, compiled))
        });
        ran.took_ms = u64::try_from(begun.elapsed().as_millis()).unwrap_or(u64::MAX);
        let (below, compiled) = match made {
            Ok((below, compiled)) => (below, compiled),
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
        ran.asked.push(Asked::Got(own("inputs", name), self.inputs(node).map_or(Answer::Unknown, Answer::Found)));
        ran.asked.push(Asked::Got(own("below", name), self.below_text(&below[0])));
        ran.complete = if missing.is_empty() { Complete::Yes } else { Complete::No(missing.join("; ")) };
        ran.observed_by = Some(Observer::PlugIn);
        (ran, less)
    }

    /// Which keys a compile used, from its key record, and what may be missing there.
    fn used(&self, node: usize, below: &Below, keys: Option<&[u8]>, missing: &mut Vec<String>) -> Result<Uses> {
        let keys = keys.ok_or_else(|| Error::new("the compile left no key record"))?;
        let keys = keys::read(keys)?;
        let mut all = None;
        for (flag, detail) in &keys.flags {
            if *flag == wrong::SEALED && !self.reads_past(node)? {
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
        if below.is_doubtful || locked(&self.heads).opens_a_sealed_one(&self.graph, node) {
            all = Some("a record below it does not say all");
        }
        if self.graph.nodes[node].is_module {
            all = Some("it has the module header");
        }
        if let Some(why) = all {
            return Ok(Uses::All(why));
        }
        let mut uses = rule::used(&keys)?;
        if let Uses::Keys(used) = &mut uses {
            self.unvouched(node, &rule::searched(&keys)?, used, missing)?;
        }
        Ok(uses)
    }

    /// Whether the compile that wrote this module's record read what no record says.
    fn reads_past(&self, node: usize) -> Result<bool> {
        let file = record_of(&self.project, &self.graph, node);
        let bytes = std::fs::read(&file).map_err(|error| Error::new(format!("{}: {error}", file.display())))?;
        let head = contrib::head(&bytes)?;
        Ok(head.flags & contrib::flag::SEALED_READ == 0 || head.reads_past(self.graph.nodes[node].is_strict)?)
    }

    /// Looks whether the compile used something for which nothing vouches. A later change of that shows in no digest.
    fn unvouched(&self, node: usize, searched: &[u64], used: &mut Used, missing: &mut Vec<String>) -> Result<()> {
        let nodes = locked(&self.heads).unvouched(&self.graph, node, searched);
        if nodes.is_empty() {
            return Ok(());
        }
        let keys = views::Keys::new(std::mem::take(&mut used.keys));
        for one in nodes {
            let file = record_of(&self.project, &self.graph, one);
            let bytes = std::fs::read(&file).map_err(|error| Error::new(format!("{}: {error}", file.display())))?;
            if keys.first_of(&rule::unvouched(&bytes)?).is_some() {
                let name = &self.graph.nodes[one].name;
                missing.push(format!("it used something of {name} for which nothing vouches"));
            }
        }
        used.keys = keys.into_groups();
        Ok(())
    }

    /// Under which keys two answers about one module give something else.
    fn differs(&self, two: &Two) -> Option<Vec<Group>> {
        let file = |side: &Side| match (&side.answer, &two.question) {
            (Answer::Absent, _) => Some(None),
            (Answer::Found(_), Question::Output(_, name)) if name == RECORD => {
                std::fs::read(side.file.as_ref()?).ok().map(Some)
            }
            // It is a file of this toolchain only where it has this digest.
            (Answer::Found(digest), Question::Own(kind, name))
                if kind == "toolchain" && *digest == self.project.toolchain_digest =>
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
    pub fn new(project: Project, graph: Graph, compiler: Box<dyn Compiler>, jobs: usize) -> Self {
        let heads = Mutex::new(Heads::new(&graph));
        let shared = Arc::new(Shared { project, graph, heads, compiler });
        let ((work, next), (say, ran)) = (channel::<usize>(), channel());
        let next = Arc::new(Mutex::new(next));
        for _ in 0..jobs.max(1) {
            let (shared, next, say) = (shared.clone(), next.clone(), say.clone());
            std::thread::spawn(move || {
                loop {
                    let node = locked(&next).recv();
                    let Ok(node) = node else { break };
                    let (ran, less) = shared.run(node);
                    if say.send((node, ran, less)).is_err() {
                        break;
                    }
                }
            });
        }
        Self {
            shared,
            jobs: jobs.max(1),
            work: Some(work),
            ran,
            open: BTreeMap::new(),
            of_node: HashMap::new(),
            events: VecDeque::new(),
            ended: 0,
            counts: BTreeMap::new(),
        }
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

    /// The modules that the project's own targets name.
    pub fn targets(&self) -> &[String] {
        &self.shared.project.targets
    }

    fn known(&self, question: &Question) -> Given {
        let shared = &self.shared;
        let answer = |text: Option<String>| Given::Answer(text.map_or(Answer::Unknown, Answer::Found));
        match question {
            Question::Units(None) => {
                let units = serde_json::to_value(shared.units()).expect("units are JSON");
                // Nobody compares it.
                full(Some(Answer::Found("the units".to_owned())), Some(units))
            }
            Question::Units(Some(_)) => full(None, Some(json!([]))),
            Question::Asks(name) => {
                let asks = shared.node(name).map(|node| shared.asks(node)).unwrap_or_default();
                full(None, Some(serde_json::to_value(asks).expect("questions are JSON")))
            }
            Question::MayKeep(name) => {
                answer(shared.node(name).filter(|node| shared.refused(*node).is_none()).map(|_| "yes".to_owned()))
            }
            Question::Own(kind, name) if kind == "inputs" => {
                answer(shared.node(name).and_then(|node| shared.inputs(node)))
            }
            _ => Given::Answer(Answer::Unknown),
        }
    }
}

fn full(answer: Option<Answer>, value: Option<serde_json::Value>) -> Given {
    let (text, file) = (None, None);
    Given::Full(Full { answer, text, value, file, by_asker: false, rests_on: Vec::new(), complete: Complete::Unsaid })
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

    fn places(&self) -> BTreeMap<String, String> {
        self.shared.project.places.iter().cloned().collect()
    }

    fn ended(&self) -> u64 {
        self.ended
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
            Given::Full(Full {
                answer: Some(self.shared.below_text(below)),
                text: None,
                value: None,
                file: None,
                by_asker: false,
                rests_on: vec![Question::View(list_of(&self.shared.graph, node))],
                complete: Complete::Yes,
            })
        });
        Ok(answers.collect())
    }

    fn differs(&mut self, two: Vec<Two>) -> Result<Vec<Option<Vec<Group>>>> {
        Ok(side_by_side(two.len(), |at| self.shared.differs(&two[at])))
    }

    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
        for unit in &units {
            let node = self.shared.node(&unit.unit);
            let node = node.ok_or_else(|| Error::new(format!("the project has no module {}", unit.unit)))?;
            self.of_node.insert(node, id);
            let work = self.work.as_ref().expect("it is there until the plug-in ends");
            work.send(node).map_err(|_| Error::new("no thread compiles any more"))?;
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
        let (node, ran, less) = match said {
            Ok(said) => said,
            Err(RecvTimeoutError::Timeout) => return Ok(None),
            Err(RecvTimeoutError::Disconnected) => {
                return Err(Error::new("a thread that compiled is gone"));
            }
        };
        self.ended += 1;
        if let Some(why) = less {
            *self.counts.entry(why).or_default() += 1;
        }
        let id = self.of_node.remove(&node).ok_or_else(|| Error::new("a module ended that nobody asked for"))?;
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
