//! The check of `leanplug run --check`: whether full answers say the same as the keys by which the engine decided.
//!
//! A key record says which keys a compile read, and not what it found there. With `--check` each compile also writes Lean's
//! full record (`.qtrace`): each question with the digest of its answer. Both are outputs of the module, so they are kept with
//! its result and come back with it. When the build is done, the program `answers` (`programs/answers.lean`) answers each
//! question again with Lake's own code, over the records that are there now:
//!
//! - a question of a module that has a result, with another answer now, is a **fault** that the keys hid. So is a question that
//!   the key record of the same compile does not hold, and a result that is of another compile than the module's own;
//! - a module that compiled although each answer of an earlier compile of the same source still holds is **needless**: the keys
//!   say more than they must. That is no fault;
//! - a module without a full record is **not checked**, and is named. So is one that was kept and whose full record does not
//!   say all, by its own word or that of a record below it, or since its library is compiled to native code: its answers hold,
//!   and are not all that it rests on. The engine decides these by every byte below them and not by keys (`Uses::All`), and
//!   Lake keeps none of them, where it knows. It looks only at modules that the compile loads, and this check at all below.
//!
//! What is wrong is found where it begins. A module above that one holds what the wrong result gave it, and that did not change.
//!
//! The answers are Lake's, so what they do not say is not found here. Where one module declares a name and another has it only as
//! compiled code, the answer is that of whichever comes first, and says nothing of the other. While the two are there, their
//! questions count as not known to hold. When one is gone, nothing tells any more that there were two. A module that compiled
//! to **something else** though each answer holds shows such a gap.

use crate::compile::{compile_identity, setup_of};
use crate::graph::{Edge, Graph};
use crate::heads::record_of;
use crate::plug::{BELOW, Lake};
use crate::project::Project;
use incremental::drive::End;
use incremental::engine::Engine;
use incremental::message::{Kept, Question, Why};
use incremental::store::Store;
use incremental::{Error, On, Result};
use serde::Deserialize;
use serde_json::{Value, json};
use std::collections::{BTreeMap, HashMap, HashSet};
use std::fmt;
use std::io::{BufRead as _, BufReader, Write as _};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

/// The outputs that are for this check alone: what the compile asked, with the answers and without. No module reads them.
const RECORDS: [&str; 2] = ["qtrace", "qkeys"];

/// How many faults of one module are shown.
const SHOWN: usize = 5;

type Outputs = BTreeMap<String, Kept>;

/// The outputs of the results with a full record that the store had before the build, by module.
pub struct Before(HashMap<String, Vec<Outputs>>);

impl Before {
    /// Those that the engine can use.
    pub fn of(store: &Store) -> Self {
        let full = |unit: &String| {
            let outputs = store.records(unit).iter().map(|record| &record.outputs);
            (unit.clone(), outputs.filter(|outputs| outputs.contains_key("qtrace")).cloned().collect())
        };
        Self(store.units().map(full).collect())
    }
}

/// The full record of a compile, and the key record of the same compile.
struct Full {
    trace: PathBuf,
    keys: Option<PathBuf>,
}

impl Full {
    /// Those among these outputs, as the store has them, or why it has none.
    fn of(store: &Store, outputs: &Outputs) -> std::result::Result<Self, String> {
        let file = |part: &str| match outputs.get(part) {
            Some(Kept::Path(_, content)) => store.file(content),
            _ => None,
        };
        if !outputs.contains_key("qtrace") {
            return Err("it has no full record, since no run with --check compiled it".to_owned());
        }
        let trace = file("qtrace").ok_or("the store does not have its full record any more")?;
        Ok(Self { trace, keys: file("qkeys") })
    }
}

/// A module that ran although an earlier result of it was there.
struct Again {
    /// Why it ran, in short.
    why: String,
    /// What it gave now, or nothing where it failed.
    outputs: Option<Outputs>,
    /// The earlier results, the newest first.
    earlier: Vec<(Outputs, Full)>,
}

/// A module after the build.
struct Module {
    name: String,
    /// Whether it compiled in this run.
    is_new: bool,
    /// The full record of its result, or why there is none. `None` for a module without a result.
    full: Option<std::result::Result<Full, String>>,
    again: Option<Again>,
}

/// The modules that a build came to, with their records in the store.
pub struct Modules(Vec<Module>);

/// Why a module ran, where full answers can tell whether it had to: what its source is, and which files it read, is in no
/// question of a full record.
fn by_keys(why: &Why) -> Option<String> {
    match why {
        Why::Used { key: Some(_), .. } => Some("an import gives something else under a key that it used".to_owned()),
        Why::Used { key: None, .. } => Some("an import changed, and it counts as using all of its imports".to_owned()),
        Why::Changed { question: Question::Own(kind, _), .. } if kind.starts_with(BELOW) => {
            Some("what no key says of the modules below it changed".to_owned())
        }
        Why::Changed { .. } | Why::NoRecord => None,
        Why::Excluded(why) => Some(format!("its record was not used: {why}")),
        Why::OutputLost(_) => Some("an output of it was gone".to_owned()),
    }
}

impl Modules {
    /// What became of each unit. Before the engine goes, since only it knows which results it used.
    pub fn of(engine: &Engine, ends: &BTreeMap<String, End>, before: &Before) -> Self {
        let store = engine.store();
        let module = |(name, end): (&String, &End)| {
            let outputs = engine.outputs(name).filter(|_| end.is_good()).cloned();
            let again = match end {
                End::Ran(why, _) | End::Failed(why, _) => by_keys(why).map(|why| {
                    let earlier = before.0.get(name).into_iter().flatten();
                    let earlier = earlier.filter_map(|then| Some((then.clone(), Full::of(store, then).ok()?)));
                    Again { why, outputs: outputs.clone(), earlier: earlier.collect() }
                }),
                _ => None,
            };
            let full = match (end.is_good(), &outputs) {
                (false, _) => None,
                (true, Some(outputs)) => Some(Full::of(store, outputs)),
                (true, None) => Some(Err("the engine does not say what it has of it".to_owned())),
            };
            Module { name: name.clone(), is_new: matches!(end, End::Ran(..)), full, again }
        };
        Self(ends.iter().map(module).collect())
    }

    /// Answers the questions of their full records again, `jobs` modules at a time.
    pub fn check(&self, lake: &Lake, program: &Path, cache: &Path, jobs: usize) -> Result<Report> {
        let (project, graph) = (lake.project(), lake.graph());
        let mut report = Report::default();
        let mut open = Vec::new();
        // A step of native code is a unit too, and asks nothing of a record.
        for module in self.0.iter().filter(|module| graph.node(&module.name).is_some()) {
            if let Some(Err(why)) = &module.full {
                report.unchecked.push((module.name.clone(), why.clone()));
            }
            // Of one without a full record it still matters what those above it can meet there.
            if module.full.is_some() || module.again.as_ref().is_some_and(|again| !again.earlier.is_empty()) {
                open.push(module);
            }
        }
        let node_of = |module: &Module| {
            graph.node(&module.name).ok_or_else(|| Error::new(format!("there is no {}", module.name)))
        };
        let replies = Program::start(program, project, cache, jobs)?.ask(project, graph, &open)?;
        let mut doubts = HashMap::new();
        for (module, reply) in &replies {
            doubts.insert(node_of(module)?, reply.doubts());
        }
        // What the modules of such a toolchain give to others is in no record.
        let is_changed = project.toolchain_files.has_changed_module();
        for (module, mut reply) in replies {
            let node = node_of(module)?;
            let at = &graph.nodes[node];
            let is_native = at.module.is_some_and(|at| project.lib(&project.modules[at]).native.should_precompile);
            let why = if is_changed {
                Some("a module of the toolchain is not the one that the manifest lists".to_owned())
            } else if is_native {
                Some(
                    "its library is compiled to native code, and no question says what its imports give to that"
                        .to_owned(),
                )
            } else {
                // The modules of a toolchain that did not change are always the same.
                let mine = |edge: &Edge| graph.nodes[edge.node].module.is_some().then_some(edge.node);
                let imports = |node: usize| graph.nodes[node].imports.iter().filter_map(mine).collect();
                doubt_below(node, imports, |below| match doubts.get(&below) {
                    Some(doubts) => doubts[usize::from(at.is_strict)].clone(),
                    None => Some(format!("nothing is known of {}", graph.nodes[below].name)),
                })
            };
            for found in reply.records.iter_mut().filter(|found| found.partly.is_none()) {
                found.partly.clone_from(&why);
            }
            report.add(module, reply, &compile_identity(project, graph, node, true)?);
        }
        report.sort();
        Ok(report)
    }
}

/// The first doubt about a module below this one. The compile does not load each of them, but one that it loads can hold code of
/// one that it does not.
fn doubt_below(
    node: usize,
    imports: impl Fn(usize) -> Vec<usize>,
    doubt: impl Fn(usize) -> Option<String>,
) -> Option<String> {
    let (mut open, mut met) = (imports(node), HashSet::new());
    while let Some(below) = open.pop() {
        if met.insert(below) {
            if let Some(why) = doubt(below) {
                return Some(why);
            }
            open.extend(imports(below));
        }
    }
    None
}

/// What `answers` says of one full record.
#[derive(Debug, Default, Deserialize)]
struct Found {
    /// The identity of its compile.
    identity: String,
    asked: usize,
    /// The questions with another answer now.
    other: Vec<Two>,
    /// Those that the key record does not hold.
    unlisted: Vec<String>,
    /// Those of which nobody can say whether the answer is the same.
    unanswered: Vec<Two>,
    has_keys: bool,
    /// Why its questions are not all that its compile read, if they are not.
    partly: Option<String>,
}

impl Found {
    /// Whether each answer is what it was, and they are all that the compile rests on.
    fn holds(&self) -> bool {
        self.other.is_empty() && self.unanswered.is_empty() && self.partly.is_none()
    }
}

/// A question, with the answer in the record and the one of now.
#[derive(Debug, Deserialize)]
struct Two {
    question: String,
    then: String,
    now: String,
}

impl fmt::Display for Two {
    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result {
        write!(f, "{} was {}, and is {}", self.question, self.then, self.now)
    }
}

/// What `answers` says of one module.
#[derive(Debug, Deserialize)]
struct Reply {
    module: String,
    error: Option<String>,
    /// Why a compile above it can meet there what no record says: one that may not ask for a strict record, and one that may.
    #[serde(default)]
    doubts: [Option<String>; 2],
    #[serde(default)]
    records: Vec<Found>,
}

impl Reply {
    fn doubts(&self) -> [Option<String>; 2] {
        match &self.error {
            Some(_) => [0, 1].map(|_| Some(format!("nobody could look at {}", self.module))),
            None => self.doubts.clone(),
        }
    }
}

/// The program `answers`, and a directory for the setups that it reads, which goes with it.
struct Program {
    child: std::process::Child,
    dir: PathBuf,
    /// How many modules it gets before it answered the first of them.
    window: usize,
}

impl Drop for Program {
    fn drop(&mut self) {
        self.child.stdin = None;
        let _ = self.child.wait();
        let _ = std::fs::remove_dir_all(&self.dir);
    }
}

impl Program {
    fn start(program: &Path, project: &Project, cache: &Path, jobs: usize) -> Result<Self> {
        let dir = cache.join(format!("check-{}", std::process::id()));
        std::fs::create_dir_all(&dir).on(dir.display())?;
        let mut command = Command::new(program);
        command.arg(&project.sysroot).arg(jobs.to_string()).stdin(Stdio::piped()).stdout(Stdio::piped());
        let child = command.spawn().on(program.display()).inspect_err(|_| {
            let _ = std::fs::remove_dir_all(&dir);
        })?;
        Ok(Self { child, dir, window: 2 * jobs.max(1) })
    }

    /// Asks about these modules, and gives each with the reply. A setup names every module below its own, so only those of
    /// the modules that are open are there at one time.
    fn ask<'m>(
        &mut self,
        project: &Project,
        graph: &Graph,
        modules: &[&'m Module],
    ) -> Result<Vec<(&'m Module, Reply)>> {
        let gone =
            |what: &dyn fmt::Display| Error::new(format!("the program that answers the full records ended: {what}"));
        let mut to = self.child.stdin.take().expect("it is a pipe");
        let mut from = BufReader::new(self.child.stdout.take().expect("it is a pipe"));
        let setup = |name: &str| self.dir.join(format!("{name}.setup.json"));
        let (mut next, mut done) = (modules.iter(), Vec::new());
        let mut open: HashMap<&str, &'m Module> = HashMap::new();
        loop {
            while open.len() < self.window {
                let Some(module) = next.next() else { break };
                let file = setup(&module.name);
                let line = request(project, graph, module, &file)?;
                writeln!(to, "{line}").and_then(|()| to.flush()).map_err(|error| gone(&error))?;
                open.insert(&module.name, module);
            }
            if open.is_empty() {
                break;
            }
            let mut line = String::new();
            if from.read_line(&mut line).map_err(|error| gone(&error))? == 0 {
                return Err(gone(&"it says nothing of a module"));
            }
            let reply: Reply = serde_json::from_str(&line).map_err(|error| gone(&format!("{error} in {line}")))?;
            let module = open.remove(reply.module.as_str()).ok_or_else(|| gone(&"it answered what nobody asked"))?;
            let _ = std::fs::remove_file(setup(&module.name));
            done.push((module, reply));
        }
        drop(to);
        let status = self.child.wait().map_err(|error| gone(&error))?;
        if status.success() { Ok(done) } else { Err(gone(&status)) }
    }
}

/// The line that asks about a module, whose setup it writes. The first record is the one of its result, if it has one.
fn request(project: &Project, graph: &Graph, module: &Module, setup: &Path) -> Result<Value> {
    let node = graph.node(&module.name).ok_or_else(|| Error::new(format!("there is no {}", module.name)))?;
    let text = setup_of(project, graph, node).map_err(Error::new)?;
    std::fs::write(setup, text).on(setup.display())?;
    let here = &graph.nodes[node];
    let imports = here.imports.iter().map(|edge| {
        json!({
            "module": graph.nodes[edge.node].name, "importAll": edge.all, "isExported": edge.public, "isMeta": edge.meta,
        })
    });
    let record = module.full.as_ref().map(|_| record_of(project, graph, node));
    let own = module.full.iter().filter_map(|full| full.as_ref().ok());
    let earlier = module.again.iter().flat_map(|again| again.earlier.iter().map(|(_, full)| full));
    let records = own.chain(earlier).map(|full| json!({"trace": full.trace, "keys": full.keys}));
    Ok(json!({
        "module": module.name, "isModule": here.is_module, "isStrict": here.is_strict,
        "imports": imports.collect::<Vec<_>>(), "setup": setup, "record": record, "records": records.collect::<Vec<_>>(),
    }))
}

/// What the check found.
#[derive(Debug, Default)]
pub struct Report {
    /// How many modules were kept or put back and checked.
    kept: usize,
    /// How many were compiled and checked: their full record is one of now.
    new: usize,
    /// How many questions of these were answered.
    questions: usize,
    /// Each module with a fault, and what each says.
    faults: Vec<(String, Vec<String>)>,
    /// Each module that was not checked, and why.
    unchecked: Vec<(String, String)>,
    /// Each module with questions of which nobody can say whether the answer is the same.
    unanswered: Vec<(String, Vec<String>)>,
    /// Each module that was kept or put back and whose answers are not all that it rests on, and why.
    partly: Vec<(String, String)>,
    /// Each module that compiled though all answers of an earlier compile hold, and by which reason of the engine.
    needless: Vec<(String, String)>,
    /// The same, where the compile gave something else than the earlier one.
    unlike: Vec<(String, String)>,
}

impl Report {
    /// Whether some answer is another one than a result rests on.
    pub fn has_faults(&self) -> bool {
        !self.faults.is_empty()
    }

    /// Whether each module with a result was checked, by all that it rests on.
    pub fn is_whole(&self) -> bool {
        self.unchecked.is_empty() && self.unanswered.is_empty() && self.partly.is_empty()
    }

    /// Adds what was found of a module, whose compile today has this identity.
    fn add(&mut self, module: &Module, reply: Reply, identity: &str) {
        let name = &module.name;
        let asked = usize::from(matches!(module.full, Some(Ok(_))))
            + module.again.as_ref().map_or(0, |again| again.earlier.len());
        let short = (reply.records.len() != asked)
            .then(|| format!("{} of its {asked} records were answered", reply.records.len()));
        if let Some(why) = reply.error.or(short) {
            // One without a record of its own is here for the earlier ones alone, and named already where it has a result.
            if matches!(module.full, Some(Ok(_))) {
                self.unchecked.push((name.clone(), why));
            }
            return;
        }
        let mut records = reply.records.into_iter();
        if matches!(module.full, Some(Ok(_)))
            && let Some(own) = records.next()
        {
            *(if module.is_new { &mut self.new } else { &mut self.kept }) += 1;
            self.questions += own.asked;
            let mut faults = Vec::new();
            if own.identity != identity {
                faults
                    .push(format!("its result is of the compile {}, and its compile now is {identity}", own.identity));
            }
            faults.extend(own.other.iter().map(Two::to_string));
            if !own.has_keys {
                faults.push("its full record has no key record beside it".to_owned());
            }
            faults.extend(own.unlisted.iter().map(|question| format!("its key record does not hold {question}")));
            if !faults.is_empty() {
                self.faults.push((name.clone(), faults));
            }
            if !own.unanswered.is_empty() {
                self.unanswered.push((name.clone(), own.unanswered.iter().map(Two::to_string).collect()));
            }
            // What compiled in this run rests on what is there now, whatever its record says.
            if let Some(why) = own.partly.filter(|_| !module.is_new) {
                self.partly.push((name.clone(), why));
            }
        }
        let Some(again) = &module.again else { return };
        let mut earlier = again.earlier.iter().zip(records);
        let held = earlier.find(|(_, found)| found.identity == identity && found.holds());
        if let Some(((then, _), _)) = held {
            let is_same = again.outputs.as_ref().is_some_and(|now| made(now) == made(then));
            let list = if is_same { &mut self.needless } else { &mut self.unlike };
            list.push((name.clone(), again.why.clone()));
        }
    }

    fn sort(&mut self) {
        self.faults.sort();
        self.unanswered.sort();
        for list in [&mut self.unchecked, &mut self.partly, &mut self.needless, &mut self.unlike] {
            list.sort();
        }
    }
}

/// What a compile made for others.
fn made(outputs: &Outputs) -> BTreeMap<&str, &Kept> {
    outputs.iter().map(|(part, kept)| (part.as_str(), kept)).filter(|(part, _)| !RECORDS.contains(part)).collect()
}

fn some_of(all: &[String]) -> String {
    let more = all.len().saturating_sub(SHOWN);
    let shown = all.iter().take(SHOWN).cloned().collect::<Vec<_>>().join("; ");
    if more == 0 { shown } else { format!("{shown}; and {more} more") }
}

/// A line for each module of which there is something to say, and a line with the counts at the end.
impl fmt::Display for Report {
    fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result {
        for (module, faults) in &self.faults {
            writeln!(f, "fault     {module}: {}", some_of(faults))?;
        }
        for (module, why) in &self.unchecked {
            writeln!(f, "unchecked {module}: {why}")?;
        }
        for (module, questions) in &self.unanswered {
            writeln!(f, "unknown   {module}: nobody can say whether these hold: {}", some_of(questions))?;
        }
        for (module, why) in &self.partly {
            writeln!(f, "partly    {module}: its answers are not all that it rests on: {why}")?;
        }
        for (module, why) in &self.unlike {
            writeln!(
                f,
                "unlike    {module}: each full answer holds, and it compiled to something else; it ran since {why}"
            )?;
        }
        for (module, why) in &self.needless {
            writeln!(f, "needless  {module}: each full answer holds; it ran since {why}")?;
        }
        let faults: usize = self.faults.iter().map(|(_, all)| all.len()).sum();
        let unknown: usize = self.unanswered.iter().map(|(_, all)| all.len()).sum();
        write!(
            f,
            "check: {} modules checked ({} kept or put back, {} compiled), {} questions answered, {unknown} of them not \
             known to hold, {faults} faults in {} modules, {} modules not checked, {} checked in part, {} compiled needlessly",
            self.kept + self.new,
            self.kept,
            self.new,
            self.questions,
            self.faults.len(),
            self.unchecked.len(),
            self.partly.len(),
            self.needless.len(),
        )?;
        let mut reasons: BTreeMap<&str, usize> = BTreeMap::new();
        for (_, why) in &self.needless {
            *reasons.entry(why).or_default() += 1;
        }
        let reasons: Vec<String> = reasons.iter().map(|(why, count)| format!("{count} since {why}")).collect();
        if !reasons.is_empty() {
            write!(f, " ({})", reasons.join("; "))?;
        }
        if !self.unlike.is_empty() {
            write!(f, ", {} compiled to something else though all answers hold", self.unlike.len())?;
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use incremental::place::Below;

    const MINE: &str = "the compile of now";

    fn outputs(olean: &str, trace: &str) -> Outputs {
        let kept = |part: &str, content: &str| {
            (part.to_owned(), Kept::Path(Below { place: "lib".to_owned(), path: part.to_owned() }, content.to_owned()))
        };
        BTreeMap::from([kept("olean", olean), kept("qtrace", trace)])
    }

    fn full() -> Full {
        Full { trace: PathBuf::from("M.qtrace"), keys: None }
    }

    fn kept() -> Module {
        Module { name: "M".to_owned(), is_new: false, full: Some(Ok(full())), again: None }
    }

    /// A module that ran again and gave `now`, where an earlier compile gave `a`.
    fn ran(now: Option<&str>) -> Module {
        let again = Again {
            why: "of a key".to_owned(),
            outputs: now.map(|now| outputs(now, "new")),
            earlier: vec![(outputs("a", "old"), full())],
        };
        let full = now.map(|_| Ok(full()));
        Module { name: "M".to_owned(), is_new: true, full, again: Some(again) }
    }

    fn holds() -> Found {
        Found { identity: MINE.to_owned(), asked: 7, has_keys: true, ..Found::default() }
    }

    fn two(then: &str, now: &str) -> Vec<Two> {
        vec![Two { question: "const a".to_owned(), then: then.to_owned(), now: now.to_owned() }]
    }

    fn found(module: &Module, records: Vec<Found>) -> Report {
        let mut report = Report::default();
        report.add(module, Reply { module: "M".to_owned(), error: None, doubts: [None, None], records }, MINE);
        report
    }

    #[test]
    fn a_result_whose_answers_all_hold_is_fine() {
        let report = found(&kept(), vec![holds()]);
        assert!(!report.has_faults() && report.is_whole());
        assert_eq!((report.kept, report.new, report.questions), (1, 0, 7));
    }

    #[test]
    fn each_way_in_which_a_result_is_wrong_is_a_fault() {
        let each = [
            (Found { other: two("1", "2"), ..holds() }, "const a was 1, and is 2"),
            (Found { unlisted: vec!["const b".to_owned()], ..holds() }, "does not hold const b"),
            (Found { identity: "another".to_owned(), ..holds() }, "is of the compile another"),
            (Found { has_keys: false, ..holds() }, "no key record"),
        ];
        for (record, says) in each {
            let report = found(&kept(), vec![record]);
            assert!(report.has_faults() && report.to_string().contains(says), "{report}");
        }
    }

    #[test]
    fn what_nobody_can_compare_is_neither_a_fault_nor_fine() {
        let report = found(&kept(), vec![Found { unanswered: two("?", "?"), ..holds() }]);
        assert!(!report.has_faults() && !report.is_whole());
        let mut report = Report::default();
        let error = Some("it has no setup".to_owned());
        let reply = Reply { module: "M".to_owned(), error, doubts: [None, None], records: Vec::new() };
        assert!(reply.doubts().iter().all(Option::is_some), "nor does anybody know what is above it");
        report.add(&kept(), reply, MINE);
        assert!(!report.has_faults() && !report.is_whole() && report.kept == 0);
        assert!(report.to_string().contains("unchecked M: it has no setup"));
        let report = found(&kept(), Vec::new());
        assert!(!report.is_whole() && report.to_string().contains("unchecked M: 0 of its 1 records were answered"));
    }

    #[test]
    fn a_kept_module_whose_record_does_not_say_all_is_not_wholly_checked() {
        let partly = || Found { partly: Some("heartbeats".to_owned()), ..holds() };
        let report = found(&kept(), vec![partly()]);
        assert!(!report.has_faults() && !report.is_whole() && report.kept == 1);
        assert!(report.to_string().contains("partly    M: its answers are not all that it rests on: heartbeats"));
        let new = Module { is_new: true, ..kept() };
        assert!(found(&new, vec![partly()]).is_whole(), "it compiled just now");
    }

    #[test]
    fn a_doubt_reaches_each_module_above_whatever_lies_between() {
        // 0 imports 1, which imports 2; 3 imports 1 and 4
        let imports = |node: usize| [vec![1], vec![2], vec![], vec![1, 4], vec![]][node].clone();
        let of =
            |doubtful: usize| move |node: usize| (node == doubtful).then(|| format!("{node} read past the records"));
        for above in [0, 1, 3] {
            assert_eq!(doubt_below(above, imports, of(2)).as_deref(), Some("2 read past the records"));
        }
        assert_eq!(doubt_below(2, imports, of(2)), None, "its own record says that of itself");
        assert_eq!((doubt_below(0, imports, of(4)), doubt_below(3, imports, of(4)).is_some()), (None, true));
    }

    #[test]
    fn a_compile_is_needless_only_where_an_earlier_one_of_the_same_still_holds() {
        let count = |module: &Module, earlier: Found| {
            let own = module.full.is_some().then(holds);
            let report = found(module, own.into_iter().chain([earlier]).collect());
            assert!(!report.has_faults());
            (report.needless.len(), report.unlike.len())
        };
        assert_eq!(count(&ran(Some("a")), holds()), (1, 0));
        assert_eq!(count(&ran(Some("a")), Found { other: two("1", "2"), ..holds() }), (0, 0));
        assert_eq!(count(&ran(Some("a")), Found { unanswered: two("?", "?"), ..holds() }), (0, 0));
        assert_eq!(count(&ran(Some("a")), Found { identity: "another".to_owned(), ..holds() }), (0, 0));
        assert_eq!(count(&ran(Some("a")), Found { partly: Some("heartbeats".to_owned()), ..holds() }), (0, 0));
        assert_eq!(count(&ran(Some("b")), holds()), (0, 1), "it gave something else");
        assert_eq!(count(&ran(None), holds()), (0, 1), "it failed");
    }

    #[test]
    fn a_module_that_ran_for_what_no_full_record_has_is_not_looked_at() {
        let changed = |kind: &str| Why::Changed {
            question: Question::Own(kind.to_owned(), "M".to_owned()),
            then: incremental::message::Answer::Absent,
            now: incremental::message::Answer::Absent,
            then_text: None,
            now_text: None,
        };
        assert_eq!((by_keys(&changed("inputs")), by_keys(&Why::NoRecord)), (None, None));
        assert!(by_keys(&changed("below")).is_some());
    }
}
