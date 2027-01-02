//! `leanplug`: builds the modules of a Lake project as `lake build` does, and compiles again only those that used something
//! that changed.

use incremental::apart::{self, Opens};
use incremental::drive::{End, drive};
use incremental::engine::{Engine, Ready};
use incremental::mark;
use incremental::memory;
use incremental::message::{Kept, Question, Why};
use incremental::profile;
use incremental::say::line;
use incremental::store::{Maker, Store, Withdrawal};
use incremental::world::World;
use incremental::{Error, On, Result};
use leanplug::check::{Before, Modules};
use leanplug::compile::THERE;
use leanplug::decisions;
use leanplug::front::{self, Front};
use leanplug::graph::Graph;
use leanplug::plug::{Compiler, Lake, Lean, VERSION};
use leanplug::project::{Project, changed_since_load};
use leanplug::service::Service;
use leanplug::taken::Taken;
use std::collections::{BTreeMap, HashSet};
use std::io::Write as _;
use std::os::unix::process::CommandExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, ExitCode};
use std::sync::Arc;
use std::time::{Instant, SystemTime, UNIX_EPOCH};

const USAGE: &str = "\
usage: leanplug run --store <dir> [--root <dir>] [--cache <dir>] [--jobs <n>] [--files] [--check] [--from-runs]
                    [--decisions <file>] [--taken <dir>] [--as-lake [--quiet] [--verbose] [--fail-level <level>]
                    [--colors yes|no]] [<module>...]
       leanplug bring --store <dir> [--root <dir>] [--cache <dir>] <source>...
                            brings the files of the modules that these sources import, where an earlier build left them on the
                            build service. It builds nothing
       leanplug version     prints the commit from which this program was built, with +dirty where its tree differed

Builds these modules of the Lake project in the root, or those of its default targets, with all that they import, and says of
each what became of it.

--store      where the results are kept
--cache      where it keeps what saves time in the next run: `cache` in the store where it is not given
--jobs       how many modules compile at once: as many as there are processors where it is not given, and on a
             build service as many as Lake has requests out at once (LAKE_REMOTE_EXEC_MAX_REQUESTS, 256)
--files      also brings the files of the modules here that LAKE_REMOTE_EXEC_LAZY=1 leaves on the build service
--decisions  writes a line of JSON for each module into this file: what became of it, why, and the earlier run whose result it has
--check      a check: each compile also writes down every answer that it got, and at the end those of every module that has a
             result are compared with the answers of now, so that a change is found that the decision did not see
--from-runs  compares each module with the records of its own last compile alone, whatever later runs found: a check
--taken      a test: takes the files of each module that has to compile from the build of the same project in this directory
--as-lake    prints what `lake build` prints, takes the names that it takes, and ends with its exit status. Status 86: Lake has to do
             this build. The program `lake` beside this one starts it so

The program `lakeside` has to be in the directory of this one, or at the path that LAKESIDE names. With --check so has the
program `answers`, or at the path that ANSWERS names.

Where LAKE_REMOTE_EXEC names a build service, the modules compile there, with the settings that Lake takes from
LAKE_REMOTE_EXEC_TOOLCHAIN and the other variables of that name. Then the program `farside` has to be there too, or at the path that
FARSIDE names.

Exit status 0: every module has a result. 1: one has none. 2: it could not do its work. With --check also 3: an answer is
another one than a module's result rests on, whatever else is so. 4: every module has a result, and one was not checked, or not
all of it.";

struct Options {
    store: PathBuf,
    root: PathBuf,
    cache: PathBuf,
    jobs: Option<usize>,
    has_files: bool,
    decisions: Option<PathBuf>,
    is_check: bool,
    is_from_runs: bool,
    taken: Option<PathBuf>,
    /// What the first run of this command found lost on the build service, if this one is the second ([`begin_again`]).
    lost: Option<HashSet<String>>,
    /// How it speaks where it speaks as Lake ([`front`]).
    as_lake: Option<front::Options>,
    modules: Vec<String>,
}

/// The option with which this program starts itself, with a file that has a digest in each line. Nobody else gives it.
const AGAIN: &str = "--begun-again";

/// How a run ended.
enum Done {
    With(u8),
    /// It withdrew the results of which the build service lost files, and a second run in the same command can do without them. These
    /// are the digests of such files.
    BeginsAgain(HashSet<String>),
}

fn options(mut given: impl Iterator<Item = String>) -> Result<Options> {
    let usage = |what: String| Error::new(format!("{what}\n{USAGE}"));
    if !given.next().is_some_and(|what| ["run", "bring"].contains(&what.as_str())) {
        return Err(usage("it can only run or bring".to_owned()));
    }
    let (mut store, mut root, mut cache, mut taken) = (None, PathBuf::from("."), None, None);
    let (mut jobs, mut decisions) = (None, None);
    let (mut has_files, mut is_check, mut is_from_runs, mut modules) = (false, false, false, Vec::new());
    let (mut lost, mut is_as_lake, mut speaks) = (None, false, front::Options::default());
    while let Some(option) = given.next() {
        let mut value = || given.next().ok_or_else(|| usage(format!("{option} needs a value")));
        match option.as_str() {
            "--store" => store = Some(PathBuf::from(value()?)),
            "--root" => root = value()?.into(),
            "--cache" => cache = Some(PathBuf::from(value()?)),
            "--jobs" => jobs = Some(value()?.parse().map_err(|_| usage("--jobs needs a number".to_owned()))?),
            "--files" => has_files = true,
            "--decisions" => decisions = Some(PathBuf::from(value()?)),
            "--check" => is_check = true,
            "--from-runs" => is_from_runs = true,
            "--taken" => taken = Some(PathBuf::from(value()?)),
            "--as-lake" => is_as_lake = true,
            "--quiet" => speaks.is_quiet = true,
            "--verbose" => speaks.is_verbose = true,
            "--fail-level" => {
                let level = front::Level::of(&value()?);
                speaks.fails_from = level.ok_or_else(|| usage("--fail-level needs a level".to_owned()))?;
            }
            "--colors" => speaks.has_colors = Some(value()? == "yes"),
            AGAIN => {
                let file = value()?;
                let text = std::fs::read_to_string(&file).on(&file)?;
                std::fs::remove_file(&file).on(&file)?;
                lost = Some(text.lines().map(str::to_owned).collect());
            }
            module if !module.starts_with('-') => modules.push(module.to_owned()),
            _ => return Err(usage(format!("{option} is no option"))),
        }
    }
    if is_check && taken.is_some() {
        return Err(usage("--taken compiles nothing, so --check would have nothing to compare".to_owned()));
    }
    let store = store.ok_or_else(|| usage("--store is missing".to_owned()))?;
    let cache = cache.unwrap_or_else(|| store.join("cache"));
    let as_lake = is_as_lake.then_some(speaks);
    Ok(Options {
        store,
        root,
        cache,
        jobs,
        has_files,
        decisions,
        is_check,
        is_from_runs,
        taken,
        lost,
        as_lake,
        modules,
    })
}

/// A program beside this one, or at the path that a variable names.
fn beside(name: &str, variable: &str) -> Result<PathBuf> {
    if let Some(path) = std::env::var_os(variable) {
        return Ok(path.into());
    }
    let here = std::env::current_exe().on("the path of this program")?;
    Ok(here.with_file_name(name))
}

/// The project as Lake loads it, the modules that its targets and these named ones need, and the named ones.
fn load(lakeside: &Path, root: &Path, cache: &Path, named: &[String], is_lake: bool) -> Result<Loaded> {
    let (mut project, named) = if is_lake {
        let mut project = Project::load_for(named, lakeside, root, cache)?;
        let others = if named.is_empty() { &project.others } else { &project.named_others };
        if let Some(other) = others.first() {
            return Err(Error::new(format!("{other} is no module or library")));
        }
        let modules = std::mem::take(&mut project.named);
        if modules.is_empty() && !named.is_empty() {
            return Err(Error::new(format!("{} has no modules", named.join(" "))));
        }
        (project, modules)
    } else {
        (Project::load(lakeside, root, cache)?, named.to_vec())
    };
    // No default target has to need a module that somebody names. The engine refuses a name that is no module.
    let known: Vec<String> = named.iter().filter(|name| project.module(name).is_some()).cloned().collect();
    project.targets.extend(known);
    let find = if is_lake { Graph::find_beside_circles } else { Graph::find };
    let graph = find(&project, cache)?;
    project.end_lakeside();
    profile::event_at("the project is loaded");
    Ok((project, graph, named))
}

type Loaded = (Project, Graph, Vec<String>);

/// What only this program has to say of a run: on its error output, or in a file where it speaks as Lake.
struct Notes {
    is_kept: bool,
    text: String,
}

impl Notes {
    fn say(&mut self, text: &str) {
        if self.is_kept {
            self.text.push_str(text);
            self.text.push('\n');
        } else {
            eprintln!("{text}");
        }
    }
}

/// `leanplug bring`: the modules of the options are the sources.
fn bring(options: Options) -> Result<Done> {
    let places = leanplug::bring::Places {
        lakeside: beside("lakeside", "LAKESIDE")?,
        farside: beside("farside", "FARSIDE")?,
        store: options.store,
        cache: options.cache,
        root: options.root,
    };
    let sources: Vec<PathBuf> = options.modules.iter().map(PathBuf::from).collect();
    let (_, failed) = leanplug::bring::for_sources(&places, &sources)?;
    for why in &failed {
        eprintln!("leanplug: {why}");
    }
    Ok(Done::With(u8::from(!failed.is_empty())))
}

fn run(options: Options) -> Result<Done> {
    let answers = options.is_check.then(|| beside("answers", "ANSWERS")).transpose()?;
    if let Some(program) = answers.as_ref().filter(|program| !program.is_file()) {
        return Err(Error::new(format!("--check needs the program {}, which is not there", program.display())));
    }
    let front = options.as_lake.map(|speaks| Arc::new(Front::new(speaks)));
    let mut notes = Notes { is_kept: front.is_some(), text: String::new() };
    let open = profile::Span::new(profile::Class::Open);
    let began_ms = SystemTime::now().duration_since(UNIX_EPOCH).map_or(0, |since| since.as_millis() as u64);
    let root = options.root.canonicalize().on(options.root.display())?;
    let world = World::new(root.clone());
    let _lock = world.lock()?;
    // Before the other thread writes there: `cache` can be in the store.
    mark::make(&options.store)?;
    // Lake loads the project while this thread reads the store. Neither needs anything of the other.
    let (lakeside, cache, named) = (beside("lakeside", "LAKESIDE")?, options.cache.clone(), options.modules.clone());
    let has_service = options.taken.is_none() && leanplug::service::is_named();
    if has_service && options.is_check {
        return Err(Error::new(
            "--check compares what compiles on this machine recorded; unset LAKE_REMOTE_EXEC for it",
        ));
    }
    // It asks the service for its runtime while Lake loads the project.
    let service = has_service.then(|| Service::open(&beside("farside", "FARSIDE")?, &root)).transpose()?;
    let is_lake = front.is_some();
    let loads = move || load(&lakeside, &root, &cache, &named, is_lake);
    let loading = std::thread::Builder::new().spawn(loads.clone());
    let mut store = Store::open_to_run(&options.store)?;
    for refused in &store.refused {
        notes.say(&format!("not used: {refused}"));
    }
    // The layers and the stamps of the store, which the engine would read once it is made. They rest on the store and on
    // the maker alone, and this thread would otherwise only wait for Lake here.
    // Several checkouts can have one store, and only what this one had says whose a file here can be.
    let by: BTreeMap<String, String> = [("root".to_owned(), world.root().display().to_string())].into();
    let own = by.iter().map(|(key, name)| (key.clone(), [(name.clone(), None)].into())).collect();
    let maker = Maker { plugin: "lean".to_owned(), version: VERSION.to_owned(), by };
    let ready = Ready::of(&mut store, maker.clone())?;
    drop(open);
    let start = profile::Span::new(profile::Class::Start);
    let (mut project, graph, wanted) = match loading {
        Ok(loading) => loading.join().map_err(|_| Error::new("the thread that loads the project ended"))??,
        // The system gives no more threads.
        Err(_) => loads()?,
    };
    leanplug::ended::clear_compiles(&project);
    let (loaded, root) = (std::mem::take(&mut project.loaded), project.root.clone());
    for other in &project.others {
        notes.say(&format!("leanplug: `lake build` makes {other} too, and this program does not"));
    }
    let here = std::thread::available_parallelism().map_or(1, usize::from);
    let mut brings = false;
    let (compiler, jobs): (Box<dyn Compiler>, usize) = match (options.taken, service) {
        (Some(from), _) => (Box::new(Taken { from }), here),
        (None, Some(service)) => {
            let service = service.answered(options.lost.clone().unwrap_or_default())?;
            project.compiles_elsewhere(service.runtime(), service.launcher_sha256(), service.tools());
            project.knows_from(store.objects());
            let jobs = service.jobs();
            // Without the laziness they come with each compile. What an earlier build left there comes now.
            brings = options.has_files || !service.is_lazy();
            (Box::new(service), jobs)
        }
        (None, None) => (Box::new(Lean { is_full: options.is_check }), here),
    };
    let jobs = options.jobs.unwrap_or(jobs);
    let compiler = match &front {
        Some(front) => {
            front.expects(graph.nodes.iter().filter(|node| node.module.is_some()).count());
            Box::new(front::Says { of: compiler, front: front.clone() })
        }
        None => compiler,
    };
    let mut plugin = Lake::new(project, graph, compiler, jobs)?;
    let gone = store.units().filter(|unit| !plugin.has(unit)).cloned().collect();
    drop(start);
    let before = options.is_check.then(|| Before::of(&store));
    let mut engine = Engine::with(world, store, Some(&mut plugin), maker, ready)?;
    engine.own_first(own);
    // Compile-time code can write where Lean's records do not say so.
    engine.look_back();
    if options.is_from_runs {
        engine.compare_with_runs();
    }
    // Lean looks for a module in the build directories too, and would find one that the project does not have any more.
    engine.clear_gone(&gone)?;
    let ends = drive(&mut engine, &wanted, jobs)?;
    let counts = engine.counts();
    profile::note("answers_from_layers", counts.kept as u64);
    profile::note("questions_to_the_plug_in", counts.asked as u64);
    profile::note("paths_looked_at", engine.paths_looked_at() as u64);
    let modules = before.map(|before| Modules::of(&engine, &ends, &before));
    let is_away = |unit: &String| engine.outputs(unit).is_some_and(|outputs| outputs.contains_key(THERE));
    let built = ends.iter().filter(|(unit, end)| brings && end.is_good() && is_away(unit));
    let away: Vec<&str> = built.map(|(unit, _)| unit.as_str()).collect();
    if let Some(file) = &options.decisions {
        let build = decisions::of_build(began_ms, &root, &options.store, has_service);
        decisions::write(file, options.lost.is_some(), &build, &engine, &ends)?;
    }
    if is_lake && has_service {
        let there = |unit: &String| match engine.outputs(unit).and_then(|outputs| outputs.get(THERE)) {
            Some(Kept::Text(text)) => Some(text.as_str()),
            _ => None,
        };
        let good = ends.iter().filter(|(_, end)| end.is_good());
        leanplug::bring::Last::note(&root, good.map(|(unit, _)| (unit.as_str(), there(unit))))?;
    }
    // All is written, and the process ends soon: that gives the memory back at once, and not part by part.
    std::mem::forget(engine);
    let is_lost = !plugin.unlike().is_empty() && options.lost.is_none();
    // What has no result for a lost file has one after the second run, which says what became of it.
    let said = ends.iter().filter(|(_, end)| end.is_good() || !is_lost);
    let lines: String = said.map(|(unit, end)| line(unit, end, "") + "\n").collect();
    match &front {
        Some(_) => notes.text += &lines,
        None => std::io::stdout().write_all(lines.as_bytes()).on("what became of each module")?,
    }
    let is_for_toolchain = |end: &&End| match end {
        End::Ran(Why::Changed { question: Question::Own(kind, _), .. }, _) => kind == "toolchain",
        _ => false,
    };
    for line in plugin.of_toolchain(ends.values().filter(is_for_toolchain).count()) {
        notes.say(&format!("leanplug: {line}"));
    }
    let changed = changed_since_load(&loaded);
    if !changed.is_empty() {
        let names: Vec<String> =
            changed.iter().map(|path| path.strip_prefix(&root).unwrap_or(path).display().to_string()).collect();
        let names = names.join(", ");
        notes.say(&format!("leanplug: {names} changed while this run had it loaded; the next run loads it again"));
    }
    for (why, count) in plugin.counts() {
        notes.say(&format!("leanplug: {count} modules compile again whenever something below them changes: {why}"));
    }
    let doubtful = plugin.doubtful();
    if let Some(first) = doubtful.first() {
        let count = doubtful.len();
        notes.say(&format!("leanplug: the records of {count} modules do not say all, such as that of {first}"));
    }
    let (came, not_here) = plugin.bring(&away);
    if came > 0 {
        notes.say(&format!("leanplug: {came} files came from the build service"));
    }
    let unlike = plugin.unlike();
    let begins_again = !unlike.is_empty() && options.lost.is_none();
    for why in not_here.iter().filter(|_| !begins_again) {
        notes.say(&format!("leanplug: {why}"));
    }
    let (also, lost) = forbid(&options.store, &plugin, &ends, &unlike, begins_again)?;
    plugin.graph().keep_headers();
    plugin.wait_for_lakeside();
    if let Some(what) = plugin.end_compiler() {
        notes.say(&format!("leanplug: {what}"));
    }
    if begins_again {
        let names = unlike.join(", ");
        let more = if also > 0 { format!(", and files of {also} more results") } else { String::new() };
        notes.say(&format!(
            "leanplug: the build service lost files of {names}, which compiles to other ones now{more}; the build begins once more without what it lost"
        ));
        std::mem::forget((plugin, ends));
        return Ok(Done::BeginsAgain(lost));
    }
    if let Some(front) = &front {
        let project = plugin.project();
        let dir = project.root.join(".lake");
        front::write_notes(&dir, &format!("leanplug {}\n{}", incremental::COMMIT, notes.text))?;
        if let Some(why) = not_here.first() {
            return Err(Error::new(why.clone()));
        }
        let log_of = |unit: &str| match project.module(unit).map(|at| &project.modules[at]) {
            Some(module) => front::log_at(&project.lib(module).lib_dir.join(format!("{}.log.json", module.path))),
            None => Ok(Vec::new()),
        };
        let status = front.end(&ends, log_of, &front::problems(project, plugin.graph()))?;
        std::mem::forget((plugin, ends));
        return Ok(Done::With(status));
    }
    let is_built = ends.values().all(End::is_good) && not_here.is_empty();
    let report = match (modules, answers) {
        (Some(modules), Some(program)) => modules.check(&plugin, &program, &options.cache, jobs)?,
        _ => {
            std::mem::forget((plugin, ends));
            return Ok(Done::With(u8::from(!is_built)));
        }
    };
    println!("{report}");
    Ok(Done::With(match (report.has_faults(), is_built, report.is_whole()) {
        (true, _, _) => 3,
        (_, false, _) => 1,
        (_, _, false) => 4,
        _ => 0,
    }))
}

/// Forbids the results of which the build service lost files that no compile brings back, since these modules compile to something
/// else now. So the next run compiles them anew.
///
/// A service that lost one file lost others too, mostly. Where this command begins again (`is_all`), it asks for the files of every
/// result that the second run can take, since that one can not begin again itself. Gives how many more results it forbade, and the
/// digests that are lost.
fn forbid(
    store: &Path,
    plugin: &Lake,
    ends: &BTreeMap<String, End>,
    unlike: &[String],
    is_all: bool,
) -> Result<(usize, HashSet<String>)> {
    if unlike.is_empty() {
        return Ok((0, HashSet::new()));
    }
    let store = Store::open(store)?;
    // Each of these results, by its record, with its unit and the digests of its files there.
    let mut results: BTreeMap<String, (&String, Vec<String>)> = BTreeMap::new();
    for (unit, end) in ends.iter().filter(|(unit, _)| is_all || unlike.contains(unit)) {
        // What the result of this build left there
        let here = plugin.stayed_text_of(unit);
        for record in store.records(unit).iter().chain(store.older(unit)) {
            let Some(Kept::Text(there)) = record.outputs.get(THERE) else { continue };
            // A unit without a result can get any of them.
            if here.as_ref() == Some(there) || (is_all && !end.is_good()) {
                let digests = there.lines().filter_map(|line| Some(line.split_once('\t')?.1.to_owned())).collect();
                results.insert(record.first().to_owned(), (unit, digests));
            }
        }
    }
    let files: Vec<Vec<String>> = results.values().map(|(_, files)| files.clone()).collect();
    let lost = if is_all { plugin.lost(&files) } else { Ok(HashSet::new()) };
    let lost = lost.unwrap_or_else(|error| {
        eprintln!("leanplug: the build service does not say what else it lost: {error}");
        HashSet::new()
    });
    let mut also = 0;
    for (id, (unit, files)) in results {
        let is_unlike = unlike.contains(unit);
        if is_unlike || files.iter().any(|digest| lost.contains(digest)) {
            let then = if is_unlike { ", and its compile gives other ones" } else { "" };
            store.withdraw(&Withdrawal::Record { id, why: format!("the build service lost files of {unit}{then}") })?;
            also += usize::from(!is_unlike);
        }
    }
    Ok((also, lost))
}

/// Starts this program anew in its own process, so that the second run has nothing of the first one but the store and what is lost. It
/// comes back only where that can not be.
fn begin_again(lost: &HashSet<String>) -> Error {
    let started = || {
        let program = std::env::current_exe().on("the path of this program")?;
        let file = std::env::temp_dir().join(format!("leanplug-{}-lost", std::process::id()));
        let lines: String = lost.iter().map(|digest| format!("{digest}\n")).collect();
        let written = std::fs::File::create_new(&file).and_then(|mut to| to.write_all(lines.as_bytes()));
        written.on(file.display())?;
        let error = Command::new(&program).args(std::env::args_os().skip(1)).arg(AGAIN).arg(&file).exec();
        let _ = std::fs::remove_file(&file);
        Err(Error::new(format!("{} can not begin again: {error}", program.display())))
    };
    let ended: Result<std::convert::Infallible> = started();
    ended.map_or_else(|error| error, |never| match never {})
}

fn main() -> ExitCode {
    let began = Instant::now();
    memory::in_large_pages();
    profile::begin();
    // Nobody else has a file open in this process.
    apart::set(Opens::Here);
    if std::env::args().nth(1).as_deref() == Some("version") {
        println!("leanplug {}", incremental::COMMIT);
        return ExitCode::SUCCESS;
    }
    let options = options(std::env::args().skip(1));
    let is_lake = options.as_ref().is_ok_and(|options| options.as_lake.is_some());
    let is_bring = std::env::args().nth(1).as_deref() == Some("bring");
    let done = options.and_then(if is_bring { bring } else { run });
    if profile::is_on() {
        profile::write(began);
    }
    let status = done.and_then(|done| match done {
        Done::With(status) => Ok(status),
        Done::BeginsAgain(lost) => Err(begin_again(&lost)),
    });
    match status {
        Ok(status) => ExitCode::from(status),
        Err(error) if is_lake => {
            eprintln!("lake: Lake itself runs this build: {error}");
            ExitCode::from(front::GIVES_TO_LAKE)
        }
        Err(error) => {
            eprintln!("leanplug: {error}");
            ExitCode::from(2)
        }
    }
}
