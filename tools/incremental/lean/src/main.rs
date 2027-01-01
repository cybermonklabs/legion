//! `leanplug`: builds the modules of a Lake project as `lake build` does, and compiles again only those that used something
//! that changed.

use incremental::apart::{self, Opens};
use incremental::drive::{End, drive};
use incremental::engine::{Engine, Ready};
use incremental::memory;
use incremental::message::{Question, Why};
use incremental::profile;
use incremental::say::line;
use incremental::store::{Maker, Store};
use incremental::world::World;
use incremental::{Error, On, Result};
use leanplug::check::{Before, Modules};
use leanplug::graph::Graph;
use leanplug::plug::{Compiler, Lake, Lean, VERSION};
use leanplug::project::{Project, changed_since_load};
use leanplug::service::Service;
use leanplug::taken::Taken;
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::time::Instant;

const USAGE: &str = "\
usage: leanplug run --store <dir> [--root <dir>] [--cache <dir>] [--jobs <n>] [--check] [--from-runs]
                    [--taken <dir>] [<module>...]
       leanplug version     prints the commit from which this program was built, with +dirty where its tree differed

Builds these modules of the Lake project in the root, or those of its default targets, with all that they import, and says of
each what became of it.

--store      where the results are kept
--cache      where it keeps what saves time in the next run: `cache` in the store where it is not given
--jobs       how many modules compile at once: as many as there are processors where it is not given, and on a
             build service as many as Lake has requests out at once (LAKE_REMOTE_EXEC_MAX_REQUESTS, 256)
--check      a check: each compile also writes down every answer that it got, and at the end those of every module that has a
             result are compared with the answers of now, so that a change is found that the decision did not see
--from-runs  compares each module with the records of its own last compile alone, whatever later runs found: a check
--taken      a test: takes the files of each module that has to compile from the build of the same project in this directory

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
    is_check: bool,
    is_from_runs: bool,
    taken: Option<PathBuf>,
    modules: Vec<String>,
}

fn options(mut given: impl Iterator<Item = String>) -> Result<Options> {
    let usage = |what: String| Error::new(format!("{what}\n{USAGE}"));
    if given.next().as_deref() != Some("run") {
        return Err(usage("it can only run".to_owned()));
    }
    let (mut store, mut root, mut cache, mut taken) = (None, PathBuf::from("."), None, None);
    let mut jobs = None;
    let (mut is_check, mut is_from_runs, mut modules) = (false, false, Vec::new());
    while let Some(option) = given.next() {
        let mut value = || given.next().ok_or_else(|| usage(format!("{option} needs a value")));
        match option.as_str() {
            "--store" => store = Some(PathBuf::from(value()?)),
            "--root" => root = value()?.into(),
            "--cache" => cache = Some(PathBuf::from(value()?)),
            "--jobs" => jobs = Some(value()?.parse().map_err(|_| usage("--jobs needs a number".to_owned()))?),
            "--check" => is_check = true,
            "--from-runs" => is_from_runs = true,
            "--taken" => taken = Some(PathBuf::from(value()?)),
            module if !module.starts_with('-') => modules.push(module.to_owned()),
            _ => return Err(usage(format!("{option} is no option"))),
        }
    }
    if is_check && taken.is_some() {
        return Err(usage("--taken compiles nothing, so --check would have nothing to compare".to_owned()));
    }
    let store = store.ok_or_else(|| usage("--store is missing".to_owned()))?;
    let cache = cache.unwrap_or_else(|| store.join("cache"));
    Ok(Options { store, root, cache, jobs, is_check, is_from_runs, taken, modules })
}

/// A program beside this one, or at the path that a variable names.
fn beside(name: &str, variable: &str) -> Result<PathBuf> {
    if let Some(path) = std::env::var_os(variable) {
        return Ok(path.into());
    }
    let here = std::env::current_exe().on("the path of this program")?;
    Ok(here.with_file_name(name))
}

/// The project as Lake loads it, and the modules that its targets and these named ones need.
fn load(lakeside: &Path, root: &Path, cache: &Path, named: &[String]) -> Result<(Project, Graph)> {
    let mut project = Project::load(lakeside, root, cache)?;
    // No default target has to need a module that somebody names. The engine refuses a name that is no module.
    let named: Vec<String> = named.iter().filter(|name| project.module(name).is_some()).cloned().collect();
    project.targets.extend(named);
    let graph = Graph::find(&project, cache)?;
    project.end_lakeside();
    profile::event_at("the project is loaded");
    Ok((project, graph))
}

fn run(options: Options) -> Result<u8> {
    let answers = options.is_check.then(|| beside("answers", "ANSWERS")).transpose()?;
    if let Some(program) = answers.as_ref().filter(|program| !program.is_file()) {
        return Err(Error::new(format!("--check needs the program {}, which is not there", program.display())));
    }
    let open = profile::Span::new(profile::Class::Open);
    let root = options.root.canonicalize().on(options.root.display())?;
    let world = World::new(root.clone());
    let _lock = world.lock()?;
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
    let loads = move || load(&lakeside, &root, &cache, &named);
    let loading = std::thread::Builder::new().spawn(loads.clone());
    let mut store = Store::open_to_run(&options.store)?;
    for refused in &store.refused {
        eprintln!("not used: {refused}");
    }
    // The layers and the stamps of the store, which the engine would read once it is made. They rest on the store and on
    // the maker alone, and this thread would otherwise only wait for Lake here.
    let maker = Maker { plugin: "lean".to_owned(), version: VERSION.to_owned(), ..Maker::default() };
    let ready = Ready::of(&mut store, maker)?;
    drop(open);
    let start = profile::Span::new(profile::Class::Start);
    let (mut project, graph) = match loading {
        Ok(loading) => loading.join().map_err(|_| Error::new("the thread that loads the project ended"))??,
        // The system gives no more threads.
        Err(_) => loads()?,
    };
    let (loaded, root) = (std::mem::take(&mut project.loaded), project.root.clone());
    for other in &project.others {
        eprintln!("leanplug: `lake build` makes {other} too, and this program does not");
    }
    let here = std::thread::available_parallelism().map_or(1, usize::from);
    let (compiler, jobs): (Box<dyn Compiler>, usize) = match (options.taken, service) {
        (Some(from), _) => (Box::new(Taken { from }), here),
        (None, Some(service)) => {
            let service = service.answered()?;
            project.compiles_elsewhere(service.runtime(), service.launcher_sha256());
            let jobs = service.jobs();
            (Box::new(service), jobs)
        }
        (None, None) => (Box::new(Lean { is_full: options.is_check }), here),
    };
    let jobs = options.jobs.unwrap_or(jobs);
    let mut plugin = Lake::new(project, graph, compiler, jobs)?;
    let gone = store.units().filter(|unit| !plugin.has(unit)).cloned().collect();
    drop(start);
    let before = options.is_check.then(|| Before::of(&store));
    let mut engine = Engine::with(world, store, Some(&mut plugin), Maker::default(), ready)?;
    // Compile-time code can write where Lean's records do not say so.
    engine.look_back();
    if options.is_from_runs {
        engine.compare_with_runs();
    }
    // Lean looks for a module in the build directories too, and would find one that the project does not have any more.
    engine.clear_gone(&gone)?;
    let ends = drive(&mut engine, &options.modules, jobs)?;
    let counts = engine.counts();
    profile::note("answers_from_layers", counts.kept as u64);
    profile::note("questions_to_the_plug_in", counts.asked as u64);
    profile::note("paths_looked_at", engine.paths_looked_at() as u64);
    let modules = before.map(|before| Modules::of(&engine, &ends, &before));
    // All is written, and the process ends soon: that gives the memory back at once, and not part by part.
    std::mem::forget(engine);
    // The setup file of a module that was put back is written where its outputs come back (`Plugin::outputs_come_back`
    // of the plug-in), and not here: a run that is killed between the two would leave outputs without their file, and
    // the next run, which keeps them, writes none. A build where nothing changed writes and reads no setup file.
    let lines: String = ends.iter().map(|(unit, end)| line(unit, end, "") + "\n").collect();
    std::io::stdout().write_all(lines.as_bytes()).on("what became of each module")?;
    let is_for_toolchain = |end: &&End| match end {
        End::Ran(Why::Changed { question: Question::Own(kind, _), .. }, _) => kind == "toolchain",
        _ => false,
    };
    for line in plugin.of_toolchain(ends.values().filter(is_for_toolchain).count()) {
        eprintln!("leanplug: {line}");
    }
    let changed = changed_since_load(&loaded);
    if !changed.is_empty() {
        let names: Vec<String> =
            changed.iter().map(|path| path.strip_prefix(&root).unwrap_or(path).display().to_string()).collect();
        eprintln!("leanplug: {} changed while this run had it loaded; the next run loads it again", names.join(", "));
    }
    for (why, count) in plugin.counts() {
        eprintln!("leanplug: {count} modules compile again whenever something below them changes: {why}");
    }
    let doubtful = plugin.doubtful();
    if let Some(first) = doubtful.first() {
        eprintln!("leanplug: the records of {} modules do not say all, such as that of {first}", doubtful.len());
    }
    plugin.graph().keep_headers();
    plugin.wait_for_lakeside();
    if let Some(what) = plugin.end_compiler() {
        eprintln!("leanplug: {what}");
    }
    let is_built = ends.values().all(End::is_good);
    let report = match (modules, answers) {
        (Some(modules), Some(program)) => modules.check(&plugin, &program, &options.cache, jobs)?,
        _ => {
            std::mem::forget((plugin, ends));
            return Ok(u8::from(!is_built));
        }
    };
    println!("{report}");
    Ok(match (report.has_faults(), is_built, report.is_whole()) {
        (true, _, _) => 3,
        (_, false, _) => 1,
        (_, _, false) => 4,
        _ => 0,
    })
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
    let done = options(std::env::args().skip(1)).and_then(run);
    if profile::is_on() {
        profile::write(began);
    }
    match done {
        Ok(status) => ExitCode::from(status),
        Err(error) => {
            eprintln!("leanplug: {error}");
            ExitCode::from(2)
        }
    }
}
