//! A run that says what `lake build` says (`leanplug run --as-lake`), for people and programs that read Lake's output. The
//! program `lake` beside this one starts it (`src/bin/lake.rs`).
//!
//! - A module that compiles has its line as soon as its compile ends, with its messages. One that is kept or comes back from the
//!   store has a line only where its compile said something, as Lake replays it.
//! - The last line is Lake's too, and so are the texts of a failure and the exit status.
//! - What only this program has to say goes into a file ([`NOTES`]).
//! - Where Lake would do something that this program does not, or something else than a compile failed, the run gives the build to Lake
//!   ([`GIVES_TO_LAKE`]). So nobody reads an error here that Lake would not give.

use crate::compile::Compiled;
use crate::graph::{Graph, Stops};
use crate::native::{Linked, Step};
use crate::plug::Compiler;
use crate::project::{Lib, Project};
use incremental::drive::End;
use incremental::{Error, On as _, Result};
use serde_json::Value;
use std::collections::{BTreeMap, HashSet};
use std::fmt::Write as _;
use std::io::{IsTerminal as _, Write as _};
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};

/// The exit status with which a run gives the build to Lake. Neither Lake nor this program ends with it otherwise.
pub const GIVES_TO_LAKE: u8 = 86;

/// The file in the project's `.lake` that says of the last run what became of each module and why.
pub const NOTES: &str = "leanplug-last-build.txt";

/// The level of an entry of a log (`Lake.LogLevel`).
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum Level {
    /// What only `--verbose` and a failure show.
    Trace,
    /// A message.
    Info,
    /// A warning.
    Warning,
    /// An error.
    Error,
}

impl Level {
    /// The level with this name, as Lake reads it in an option or a log.
    pub fn of(name: &str) -> Option<Self> {
        match name {
            "trace" => Some(Self::Trace),
            "info" | "information" => Some(Self::Info),
            "warn" | "warning" => Some(Self::Warning),
            "error" => Some(Self::Error),
            _ => None,
        }
    }

    fn name(self) -> &'static str {
        ["trace", "info", "warning", "error"][self as usize]
    }

    fn icon(self) -> char {
        ['ℹ', 'ℹ', '⚠', '✖'][self as usize]
    }

    fn color(self) -> &'static str {
        ["34", "34", "33", "31"][self as usize]
    }
}

/// How the run speaks: the options of `lake build` that change what it prints.
#[derive(Clone, Copy, Debug)]
pub struct Options {
    /// Prints failures and warnings alone (`--quiet`).
    pub is_quiet: bool,
    /// Prints a line for each module (`--verbose`).
    pub is_verbose: bool,
    /// From which level on a message fails the build (`--wfail`, `--iofail`, `--fail-level`).
    pub fails_from: Level,
    /// Whether colors are used. Where nobody says it, on a terminal alone.
    pub has_colors: Option<bool>,
}

impl Default for Options {
    fn default() -> Self {
        Self { is_quiet: false, is_verbose: false, fails_from: Level::Error, has_colors: None }
    }
}

impl Options {
    /// From which level on a message is printed (`Verbosity.minLogLv`).
    fn shows_from(&self) -> Level {
        match (self.is_quiet, self.is_verbose) {
            (true, _) => Level::Warning,
            (_, true) => Level::Trace,
            _ => Level::Info,
        }
    }
}

type Log = Vec<(Level, String)>;

/// What Lake did with a job, as its line says it (`Lake.JobAction.verb`).
#[derive(Clone, Copy, PartialEq, Eq)]
enum Action {
    Built,
    Replayed,
    Ran,
}

/// A module that no compile can begin with, or that a library takes for its own and that has no file.
pub struct Problem {
    unit: String,
    /// The unit that says whether the build wanted it: the module itself, or the one that imports it.
    of: String,
    action: Action,
    log: Log,
}

/// What Lake says of the modules of this graph that it can not compile, and of those that import them, in its order: each after those
/// that it imports. A module that has another reason is not among them.
pub fn problems(project: &Project, graph: &Graph) -> Vec<Problem> {
    let (mut problems, mut is_bad, mut is_lost) = (Vec::new(), vec![false; graph.nodes.len()], HashSet::new());
    let error = |text: String| (Level::Error, text);
    for at in &graph.order {
        let node = &graph.nodes[*at];
        let Some(module) = node.module.map(|module| &project.modules[module]) else { continue };
        let name = module.source.strip_prefix(&project.lib(module).package_dir).unwrap_or(&module.source).display();
        let bad_import = |import: &str| error(format!("{name}: bad import '{import}'"));
        let (mut action, mut log) = (Action::Ran, Log::new());
        match &node.stops {
            Some(Stops::Header(why)) => {
                let before = format!("{} can't be read: ", module.source.display());
                log.push(error(why.strip_prefix(&before).unwrap_or(why).to_owned()));
            }
            Some(Stops::Lost(imports)) => {
                for import in imports {
                    if is_lost.insert(import.clone()) {
                        let claim = project.claims.iter().find(|claim| claim.has(import));
                        let dir = claim.map_or_else(|| project.root.clone(), |claim| project.root.join(&claim.dir));
                        let file = dir.join(import.replace('.', "/") + ".lean");
                        let why = format!("no such file or directory (error code: 2)\n  file: {}", file.display());
                        let (unit, of) = (import.clone(), node.name.clone());
                        problems.push(Problem { unit, of, action, log: vec![error(why)] });
                    }
                    log.push(bad_import(import));
                }
            }
            Some(Stops::Circle(names)) if names.len() == 2 => log.push(error(format!("{name}: module imports itself"))),
            Some(Stops::Circle(names)) => {
                log.push(error(format!("build cycle detected:\n  {}", names.join("\n  "))));
            }
            Some(Stops::Nobody(import)) => {
                action = Action::Built;
                log.push(error(format!("{}:1:0: {}", module.source_name, not_found(project, import))));
            }
            None if node.problem.is_some() => {}
            None => {
                let mut said = HashSet::new();
                let bad = node.imports.iter().filter(|edge| is_bad[edge.node] && said.insert(edge.node));
                log.extend(bad.map(|edge| bad_import(&graph.nodes[edge.node].name)));
            }
        }
        if !log.is_empty() {
            // An import that does not compile is none that is bad: nothing is said of who imports it.
            is_bad[*at] = action == Action::Ran;
            problems.push(Problem { unit: node.name.clone(), of: node.name.clone(), action, log });
        }
    }
    problems
}

/// What `lean` says of an import that is nowhere (`Lean.SearchPath.findWithExt`, `Lean.findOLean`).
fn not_found(project: &Project, import: &str) -> String {
    let own = project.sysroot.join("lib/lean");
    let dirs: Vec<PathBuf> = std::env::split_paths(&project.lean_path).chain([own]).collect();
    let first = import.split('.').next().unwrap_or(import);
    if let Some(dir) = dirs.iter().find(|dir| dir.join(first).is_dir() || dir.join(format!("{first}.olean")).exists()) {
        let file = dir.join(import.replace('.', "/") + ".olean");
        return format!("object file '{}' of module {import} does not exist", file.display());
    }
    let dirs: Vec<String> = dirs.iter().map(|dir| dir.display().to_string()).collect();
    format!(
        "unknown module prefix '{first}'\n\nNo directory '{first}' or file '{first}.olean' in the search path entries:\n{}",
        dirs.join("\n")
    )
}

struct Said {
    /// How many jobs ended, and how many there are at least.
    ended: usize,
    jobs: usize,
    /// The modules whose compile has its line.
    compiled: HashSet<String>,
    /// The captions of the jobs that failed, in the order in which they ended.
    failures: Vec<String>,
}

/// A run that speaks as Lake.
pub struct Front {
    options: Options,
    has_colors: bool,
    said: Mutex<Said>,
}

fn locked<T>(what: &Mutex<T>) -> MutexGuard<'_, T> {
    what.lock().unwrap_or_else(PoisonError::into_inner)
}

/// How long a job took, as Lake writes it.
fn time(ms: u64) -> String {
    match ms {
        10_001.. => format!("{}s", ms / 1000),
        1_001..=10_000 => format!("{}.{}s", ms / 1000, (ms + 50) / 100 % 10),
        _ => format!("{ms}ms"),
    }
}

impl Front {
    /// A run that speaks so.
    pub fn new(options: Options) -> Self {
        let has_colors = options.has_colors.unwrap_or_else(|| std::io::stdout().is_terminal());
        let said = Said { ended: 0, jobs: 0, compiled: HashSet::new(), failures: Vec::new() };
        Self { options, has_colors, said: Mutex::new(said) }
    }

    /// How many jobs the build has, as far as that is known before it.
    pub fn expects(&self, jobs: usize) {
        locked(&self.said).jobs = jobs;
    }

    /// The lines of a job that ended (`Lake.Monitor.reportJob`). It counts the job too.
    fn job(&self, said: &mut Said, action: Action, caption: &str, log: &[(Level, String)], took_ms: u64) -> String {
        said.ended += 1;
        said.jobs = said.jobs.max(said.ended);
        let most = log.iter().map(|(level, _)| *level).max();
        let failed = most.is_some_and(|most| most >= self.options.fails_from);
        if failed {
            said.failures.push(caption.to_owned());
        }
        let has_output = most.filter(|most| failed || *most >= self.options.shows_from());
        let is_quiet = self.options.is_quiet || self.has_colors;
        if has_output.is_none() && (is_quiet || (action == Action::Replayed && !self.options.is_verbose)) {
            return String::new();
        }
        let verb = match (action, failed) {
            (Action::Built, false) => "Built",
            (Action::Built, true) => "Building",
            (Action::Replayed, false) => "Replayed",
            (Action::Replayed, true) => "Replaying",
            (Action::Ran, false) => "Ran",
            (Action::Ran, true) => "Running",
        };
        let icon = has_output.map_or('✔', Level::icon);
        let shows_time = (self.options.is_verbose || !self.has_colors) && took_ms > 0;
        let time = if shows_time { format!(" ({})", time(took_ms)) } else { String::new() };
        let line = format!("{icon} [{}/{}] {verb} {caption}{time}", said.ended, said.jobs);
        let mut text = match self.has_colors {
            true => chalk(has_output.map_or("32", Level::color), &line),
            false => line,
        };
        text.push('\n');
        if has_output.is_some() {
            let from = if failed { Level::Trace } else { self.options.shows_from() };
            for (level, message) in log.iter().filter(|(level, _)| *level >= from) {
                let name = format!("{}:", level.name());
                let name = if self.has_colors { chalk(level.color(), &name) } else { name };
                let _ = writeln!(text, "{name} {message}");
            }
        }
        text
    }

    /// The compile of a module ended.
    fn compiled(&self, name: &str, compiled: &Compiled) {
        let Some(log) = compiled.log.as_ref().filter(|_| compiled.again.is_none()) else { return };
        let log: Log =
            log.iter().map(|(level, text)| (Level::of(level).unwrap_or(Level::Info), text.clone())).collect();
        let mut said = locked(&self.said);
        let text = self.job(&mut said, Action::Built, name, &log, compiled.took_ms);
        said.compiled.insert(name.to_owned());
        print(&text);
    }

    /// Prints what there is to print once all is decided, and gives the exit status. An error says why Lake has to build it.
    /// `log_of` has the messages of a unit that did not compile in this run. Of the `problems` only those of the modules that the
    /// build wanted are said.
    pub fn end(
        &self,
        ends: &BTreeMap<String, End>,
        log_of: impl Fn(&str) -> Result<Log>,
        problems: &[Problem],
    ) -> Result<u8> {
        let mut said = locked(&self.said);
        said.jobs = said.jobs.max(ends.len());
        for (unit, end) in ends {
            let is_said = said.compiled.contains(unit) || problems.iter().any(|problem| problem.unit == *unit);
            match end {
                End::Failed(_, why) if !is_said => return Err(Error::new(format!("{unit}: {why}"))),
                End::Unplaced(what) => return Err(Error::new(format!("{unit}: {what:?}"))),
                _ => {}
            }
        }
        let mut text = String::new();
        for (unit, end) in ends {
            match end {
                End::Kept(_) | End::Restored(_) => {
                    // A module can have compiled and then have got an earlier result back.
                    if !said.compiled.contains(unit) {
                        text += &self.job(&mut said, Action::Replayed, unit, &log_of(unit)?, 0);
                    }
                }
                End::Ran(..) if !said.compiled.contains(unit) => {
                    text += &self.job(&mut said, Action::Built, unit, &[], 0);
                }
                _ => {}
            }
        }
        for problem in problems {
            let is_wanted = ends.get(&problem.of).is_some_and(|end| !end.is_good());
            if is_wanted && !said.compiled.contains(&problem.unit) {
                text += &self.job(&mut said, problem.action, &problem.unit, &problem.log, 0);
            }
        }
        if said.failures.is_empty() {
            if let Some((unit, end)) = ends.iter().find(|(_, end)| !end.is_good()) {
                return Err(Error::new(format!("{unit} has no result, and no compile failed: {end:?}")));
            }
            if !self.options.is_quiet {
                let jobs = ends.len();
                text += &match jobs {
                    0 => "Nothing to build.\n".to_owned(),
                    1 => "Build completed successfully (1 job).\n".to_owned(),
                    _ => format!("Build completed successfully ({jobs} jobs).\n"),
                };
            }
            print(&text);
            return Ok(0);
        }
        text += "Some required targets logged failures:\n";
        for caption in &said.failures {
            let _ = writeln!(text, "- {caption}");
        }
        print(&text);
        eprintln!("error: build failed");
        Ok(1)
    }
}

fn chalk(color: &str, text: &str) -> String {
    format!("\x1b[1;{color}m{text}\x1b[m")
}

/// Prints it at once. Nobody may read it any more.
fn print(text: &str) {
    let mut out = std::io::stdout().lock();
    let _ = out.write_all(text.as_bytes()).and_then(|()| out.flush());
}

/// The messages of a compile from the file that it left ([`Compiled::log`]). None where it has none.
pub fn log_at(file: &Path) -> Result<Log> {
    let text = match std::fs::read_to_string(file) {
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        text => text.on(file.display())?,
    };
    if text == "[]" {
        return Ok(Vec::new());
    }
    let damaged = || Error::new(format!("{} holds no log that can be read", file.display()));
    let entries: Vec<Value> = serde_json::from_str(&text).map_err(|_| damaged())?;
    let entry = |entry: &Value| Some((Level::of(entry["level"].as_str()?)?, entry["message"].as_str()?.to_owned()));
    entries.iter().map(entry).collect::<Option<_>>().ok_or_else(damaged)
}

/// The notes of the last run ([`NOTES`]), for a reader who asks why something compiled.
pub fn write_notes(dir: &Path, notes: &str) -> Result<PathBuf> {
    let (file, new) = (dir.join(NOTES), dir.join(format!("{NOTES}.{}", std::process::id())));
    std::fs::create_dir_all(dir).on(dir.display())?;
    std::fs::write(&new, notes).on(new.display())?;
    std::fs::rename(&new, &file).on(file.display())?;
    Ok(file)
}

/// A compiler whose compiles are said as they end.
pub struct Says {
    /// Who compiles.
    pub of: Box<dyn Compiler>,
    /// Who says it.
    pub front: Arc<Front>,
}

impl Compiler for Says {
    fn compile(&self, project: &Project, graph: &Graph, node: usize) -> Result<Compiled> {
        let compiled = self.of.compile(project, graph, node)?;
        self.front.compiled(&graph.nodes[node].name, &compiled);
        Ok(compiled)
    }

    fn refuses(&self, lib: &Lib) -> Option<String> {
        self.of.refuses(lib)
    }

    fn loads(&self) -> bool {
        self.of.loads()
    }

    fn make(&self, project: &Project, graph: &Graph, step: &Step) -> Result<Linked> {
        self.of.make(project, graph, step)
    }

    fn bring(&self, project: &Project, graph: &Graph, unit: &str) -> Result<std::result::Result<usize, String>> {
        self.of.bring(project, graph, unit)
    }

    fn unlike(&self) -> Vec<String> {
        self.of.unlike()
    }

    fn lost(&self, results: &[Vec<String>]) -> Result<HashSet<String>> {
        self.of.lost(results)
    }

    fn end(&self) -> Option<String> {
        self.of.end()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use incremental::message::{Observer, Why};

    fn front(options: Options) -> Front {
        let front = Front::new(Options { has_colors: Some(false), ..options });
        front.expects(3);
        front
    }

    fn line(front: &Front, action: Action, log: &[(Level, &str)], ms: u64) -> String {
        let log: Log = log.iter().map(|(level, text)| (*level, (*text).to_owned())).collect();
        front.job(&mut locked(&front.said), action, "Look.C", &log, ms)
    }

    #[test]
    fn a_job_has_the_lines_that_lake_gives_it() {
        let says = front(Options::default());
        assert_eq!(line(&says, Action::Built, &[], 123), "✔ [1/3] Built Look.C (123ms)\n");
        assert_eq!(
            line(&says, Action::Built, &[(Level::Warning, "Look/C.lean:5:8: w")], 1_234),
            "⚠ [2/3] Built Look.C (1.2s)\nwarning: Look/C.lean:5:8: w\n"
        );
        assert_eq!(line(&says, Action::Replayed, &[(Level::Info, "i")], 0), "ℹ [3/3] Replayed Look.C\ninfo: i\n");
        assert_eq!(line(&says, Action::Replayed, &[], 0), "", "Lake says nothing of a job that only looked");
        let failed = [(Level::Trace, "t"), (Level::Error, "e")];
        assert_eq!(line(&says, Action::Built, &failed, 12_345), "✖ [5/5] Building Look.C (12s)\ntrace: t\nerror: e\n");
        assert_eq!(locked(&says.said).failures, ["Look.C"]);
    }

    #[test]
    fn the_options_change_what_is_printed_and_what_fails() {
        let quiet = front(Options { is_quiet: true, ..Options::default() });
        assert_eq!(line(&quiet, Action::Built, &[], 1), "");
        assert_eq!(line(&quiet, Action::Built, &[(Level::Info, "i")], 1), "");
        assert_eq!(line(&quiet, Action::Built, &[(Level::Warning, "w")], 0), "⚠ [3/3] Built Look.C\nwarning: w\n");
        let verbose = front(Options { is_verbose: true, ..Options::default() });
        assert_eq!(line(&verbose, Action::Replayed, &[], 0), "✔ [1/3] Replayed Look.C\n");
        let strict = front(Options { fails_from: Level::Warning, ..Options::default() });
        let text = line(&strict, Action::Replayed, &[(Level::Warning, "w")], 0);
        assert_eq!(text, "⚠ [1/3] Replaying Look.C\nwarning: w\n");
        assert_eq!(locked(&strict.said).failures.len(), 1);
    }

    fn ends(ends: &[(&str, End)]) -> BTreeMap<String, End> {
        ends.iter().map(|(unit, end)| ((*unit).to_owned(), end.clone())).collect()
    }

    #[test]
    fn a_failure_that_no_compile_said_is_given_to_lake() {
        let none = |_: &str| Ok(Vec::new());
        let says = front(Options::default());
        let failed = End::Failed(Why::NoRecord, "the build service did not compile it".to_owned());
        let all = ends(&[("A", failed), ("B", End::CannotRun("A".to_owned()))]);
        assert!(says.end(&all, none, &[]).is_err());
        // The same where `lean` said it.
        let log = Some(vec![("error", "A.lean:1:0: e".to_owned())]);
        says.compiled("A", &Compiled { failed: Some("e".to_owned()), log, ..Compiled::default() });
        assert_eq!(says.end(&all, none, &[]).unwrap(), 1);
        // No failure, and a module without a result.
        let says = front(Options::default());
        assert!(says.end(&ends(&[("B", End::CannotRun("A".to_owned()))]), none, &[]).is_err());
        assert_eq!(says.end(&ends(&[("B", End::Kept(Observer::PlugIn))]), none, &[]).unwrap(), 0);
    }

    #[test]
    fn a_log_that_can_not_be_read_is_an_error() {
        let file = std::env::temp_dir().join(format!("leanplug-front-{}", std::process::id()));
        assert!(log_at(&file).unwrap().is_empty(), "a unit that is no module has none");
        std::fs::write(&file, r#"[{"level":"warning","message":"w"}]"#).unwrap();
        assert_eq!(log_at(&file).unwrap(), [(Level::Warning, "w".to_owned())]);
        std::fs::write(&file, r#"[{"level":"loud","message":"w"}]"#).unwrap();
        assert!(log_at(&file).is_err());
        std::fs::remove_file(&file).unwrap();
    }
}
