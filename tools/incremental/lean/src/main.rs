//! `leanplug`: builds the modules of a Lake project as `lake build` does, and compiles again only those that used something
//! that changed.

use incremental::apart::{self, Opens};
use incremental::drive::{End, drive};
use incremental::engine::{Engine, Gate, Ready};
use incremental::message::{Question, Why};
use incremental::profile;
use incremental::say::line;
use incremental::store::{Maker, Store};
use incremental::world::World;
use incremental::{Error, On, Result};
use leanplug::check::{Before, Modules};
use leanplug::door;
use leanplug::graph::{Graph, Sources};
use leanplug::hold;
use leanplug::kept;
use leanplug::plug::{Compiler, Lake, Lean, VERSION};
use leanplug::project::Project;
use leanplug::taken::Taken;
use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::rc::Rc;
use std::sync::Arc;
use std::thread::JoinHandle;
use std::time::Instant;

const USAGE: &str = "\
usage: leanplug run --store <dir> [--root <dir>] [--cache <dir>] [--jobs <n>] [--check] [--from-runs]
                    [--taken <dir>] [<module>...]

Builds these modules of the Lake project in the root, or those of its default targets, with all that they import, and says of
each what became of it.

--store      where the results are kept
--cache      where it keeps what saves time in the next run: `cache` in the store where it is not given
--jobs       how many modules compile at once
--check      a check: each compile also writes down every answer that it got, and at the end those of every module that has a
             result are compared with the answers of now, so that a change is found that the decision did not see
--from-runs  compares each module with the records of its own last compile alone, whatever later runs found: a check
--taken      a test: takes the files of each module that has to compile from the build of the same project in this directory

The program `lakeside` has to be in the directory of this one, or at the path that LAKESIDE names. With --check so has the
program `answers`, or at the path that ANSWERS names.

Exit status 0: every module has a result. 1: one has none. 2: it could not do its work. With --check also 3: an answer is
another one than a module's result rests on, whatever else is so. 4: every module has a result, and one was not checked, or not
all of it.";

struct Options {
    store: PathBuf,
    root: PathBuf,
    cache: PathBuf,
    jobs: usize,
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
    let mut jobs = std::thread::available_parallelism().map_or(1, usize::from);
    let (mut is_check, mut is_from_runs, mut modules) = (false, false, Vec::new());
    while let Some(option) = given.next() {
        let mut value = || given.next().ok_or_else(|| usage(format!("{option} needs a value")));
        match option.as_str() {
            "--store" => store = Some(PathBuf::from(value()?)),
            "--root" => root = value()?.into(),
            "--cache" => cache = Some(PathBuf::from(value()?)),
            "--jobs" => jobs = value()?.parse().map_err(|_| usage("--jobs needs a number".to_owned()))?,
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

/// The project as Lake loads it, and the modules that its targets need.
type Loaded = (Project, Graph);

fn load(lakeside: &Path, root: &Path, cache: &Path, sources: &Sources) -> Result<Loaded> {
    let project = Project::load(lakeside, root, cache)?;
    leanplug::native::loaded(&project);
    let graph = Graph::find(&project, cache, sources)?;
    project.end_lakeside();
    profile::event_at("the project is loaded");
    Ok((project, graph))
}

/// Says once what else Lake makes, before anything runs: a run that fails after this says it too.
fn tell_others(project: &mut Project) -> Result<()> {
    for other in std::mem::take(&mut project.others) {
        door::tell(format_args!("leanplug: `lake build` makes {other} too, and this program does not"))?;
    }
    Ok(())
}

/// The thread that loads the project, and then what it gave.
enum Loading {
    Runs(JoinHandle<Result<Loaded>>),
    Is(Box<Loaded>),
    /// It ended with an error, which nobody told yet.
    Fails(Error),
    /// It ended with an error, which was told.
    Failed,
}

/// What the thread gave that loads the project. It waits for it.
fn joined(thread: JoinHandle<Result<Loaded>>) -> Result<Box<Loaded>> {
    let loaded = thread.join().map_err(|_| Error::new("the thread that loads the project ended"))?;
    loaded.map(Box::new)
}

impl Loading {
    /// Waits for the project.
    fn wait(&mut self) -> Result<&mut Loaded> {
        *self = match std::mem::replace(self, Self::Failed) {
            Self::Runs(thread) => Self::Is(joined(thread)?),
            Self::Fails(error) => return Err(error),
            other => other,
        };
        match self {
            Self::Is(loaded) => Ok(loaded),
            _ => Err(Error::new("the project could not be loaded")),
        }
    }

    /// The project, where it is there by now. That it could not be loaded is told to whoever waits for it.
    fn look(&mut self) -> Option<&Loaded> {
        if matches!(self, Self::Runs(thread) if thread.is_finished())
            && let Self::Runs(thread) = std::mem::replace(self, Self::Failed)
        {
            *self = joined(thread).map_or_else(Self::Fails, Self::Is);
        }
        match self {
            Self::Is(loaded) => Some(loaded),
            _ => None,
        }
    }

    fn take(mut self) -> Result<Loaded> {
        self.wait()?;
        match self {
            Self::Is(loaded) => Ok(*loaded),
            _ => Err(Error::new("the project could not be loaded")),
        }
    }
}

/// What the engine is made of, but for the plug-in.
struct Opened {
    world: World,
    store: Store,
    ready: Ready,
}

impl Opened {
    fn new(world: World, store: &Path) -> Result<Self> {
        let mut store = Store::open_to_run(store)?;
        // The layers and the stamps of the store, which the engine would read once it is made. They rest on the store and on
        // the maker alone, and this thread would otherwise only wait for Lake here.
        let maker = Maker { plugin: "lean".to_owned(), version: VERSION.to_owned(), ..Maker::default() };
        let ready = Ready::of(&mut store, maker)?;
        Ok(Self { world, store, ready })
    }
}

/// What became of each unit, and with `--check` what is to be compared.
struct Built {
    ends: BTreeMap<String, End>,
    modules: Option<Modules>,
}

/// Decides about each unit, and runs those that have to. With a `gate` the project of the plug-in is a guess, and nothing that
/// stays is done before the gate opens ([`Engine::behind`]).
fn build<'a>(opened: Opened, plugin: &'a mut Lake, options: &Options, gate: Option<Gate<'a>>) -> Result<Built> {
    let Opened { world, store, ready } = opened;
    let gone = store.units().filter(|unit| !plugin.has(unit)).cloned().collect();
    let before = options.is_check.then(|| Before::of(&store));
    let mut engine = match gate {
        Some(gate) => Engine::behind(world, store, Some(plugin), Maker::default(), ready, gate)?,
        None => Engine::with(world, store, Some(plugin), Maker::default(), ready)?,
    };
    // Compile-time code can write where Lean's records do not say so.
    engine.look_back();
    if options.is_from_runs {
        engine.compare_with_runs();
    }
    // Lean looks for a module in the build directories too, and would find one that the project does not have any more.
    engine.clear_gone(&gone)?;
    let ends = drive(&mut engine, &options.modules, options.jobs)?;
    // Whatever comes after this is told, or written below the cache.
    engine.pass()?;
    let counts = engine.counts();
    profile::note("answers_from_layers", counts.kept as u64);
    profile::note("questions_to_the_plug_in", counts.asked as u64);
    profile::note("paths_looked_at", engine.paths_looked_at() as u64);
    profile::note("tools_looked_at", leanplug::native::looks_at_tools());
    profile::note("tools_found_again", leanplug::native::tools_found_again());
    profile::note("steps_asked_for_scripts", leanplug::native::steps_asked());
    let modules = before.map(|before| Modules::of(&engine, &ends, &before));
    // All is written, and the process ends soon: that gives the memory back at once, and not part by part.
    std::mem::forget(engine);
    Ok(Built { ends, modules })
}

fn plugin((project, graph): Loaded, options: &Options) -> Result<Lake> {
    let compiler: Box<dyn Compiler> = match &options.taken {
        Some(from) => Box::new(Taken { from: from.clone() }),
        None => Box::new(Lean { is_full: options.is_check }),
    };
    Lake::new(project, graph, compiler, options.jobs)
}

/// Builds with the project that the last run kept, while Lake loads it anew. `None` where that was another one: then nothing
/// was done that stays.
fn build_ahead(
    opened: Opened,
    guess: Loaded,
    loading: &Rc<RefCell<Loading>>,
    options: &Options,
) -> Result<Option<(Built, Lake)>> {
    let is_asked = Rc::new(Cell::new(false));
    let built = plugin(guess, options).and_then(|mut plugin| {
        let guess = plugin.guess();
        // Lake is ready long before all is decided. Where it says another project, there is nothing to go on for.
        let (of_loading, of_guess, was_asked) = (loading.clone(), plugin.guess(), is_asked.clone());
        plugin.ask_first(Box::new(move || {
            if was_asked.get() {
                return Ok(true);
            }
            let mut loading = of_loading.borrow_mut();
            let Some((project, graph)) = loading.look() else { return Ok(false) };
            match of_guess.is_another(project, graph) {
                None => Ok(true),
                Some(why) => {
                    profile::event_at(&why);
                    Err(Error::guessed_wrong(why))
                }
            }
        }));
        let gate = || {
            hold::at("decided");
            is_asked.set(true);
            profile::event_at("the gate is asked");
            let mut loading = loading.borrow_mut();
            let (project, graph) = loading.wait()?;
            let wrong = guess.is_wrong(project, graph);
            if wrong.is_none() {
                door::open();
                tell_others(project)?;
            }
            profile::event_at(wrong.as_deref().unwrap_or("the gate is open"));
            Ok(wrong.is_none())
        };
        let built = build(opened, &mut plugin, options, Some(Box::new(gate)))?;
        Ok((built, plugin))
    });
    match built {
        Ok(built) => Ok(Some(built)),
        // What fails before anybody asked whether the guess holds can fail because it does not.
        Err(error) if error.starts_over() || !is_asked.get() => {
            profile::event_at(&format!("this run starts over: {error}"));
            Ok(None)
        }
        Err(error) => Err(error),
    }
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
    let (lakeside, cache, at) = (beside("lakeside", "LAKESIDE")?, options.cache.clone(), root.clone());
    let sources = Arc::new(Sources::default());
    let of_loading = sources.clone();
    let load = move || {
        let loaded = load(&lakeside, &at, &cache, &of_loading);
        hold::at("loaded");
        loaded
    };
    let loading =
        std::thread::Builder::new().name("load".to_owned()).spawn(load).on("the thread that loads the project")?;
    let loading = Rc::new(RefCell::new(Loading::Runs(loading)));
    // A check compares what each compile saw with what is so now, and saves nothing by a guess.
    let (cache, at) = (options.cache.clone(), root.clone());
    let guess = (!options.is_check).then(|| std::thread::spawn(move || kept::guess(&at, &cache, &sources)));
    let opened = Opened::new(world, &options.store)?;
    for refused in &opened.store.refused {
        door::tell(format_args!("not used: {refused}"))?;
    }
    drop(open);
    let start = profile::Span::new(profile::Class::Start);
    let guess = guess.and_then(|guess| guess.join().ok().flatten());
    drop(start);
    profile::note("runs_that_began_with_a_guess", u64::from(guess.is_some()));
    // With a guess all is decided while Lake loads the project, and without one, or where it was wrong, after that.
    let (ahead, opened) = match guess {
        None => (None, Some(opened)),
        Some(guess) => {
            profile::event_at("the guess is there");
            hold::at("guessed");
            door::shut();
            let ahead = build_ahead(opened, guess, &loading, &options)?;
            profile::note("runs_that_started_over", u64::from(ahead.is_none()));
            (ahead, None)
        }
    };
    let (Built { ends, modules }, plugin) = match ahead {
        Some(ahead) => ahead,
        None => {
            let start = profile::Span::new(profile::Class::Start);
            let mut loaded = loading.replace(Loading::Failed).take()?;
            let opened = match opened {
                Some(opened) => opened,
                None => {
                    door::open();
                    Opened::new(World::new(root), &options.store)?
                }
            };
            tell_others(&mut loaded.0)?;
            let mut plugin = plugin(loaded, &options)?;
            drop(start);
            (build(opened, &mut plugin, &options, None)?, plugin)
        }
    };
    // The setup file of a module that was put back is written where its outputs come back (`Plugin::outputs_come_back`
    // of the plug-in), and not here: a run that is killed between the two would leave outputs without their file, and
    // the next run, which keeps them, writes none. A build where nothing changed writes and reads no setup file.
    door::pass()?;
    let lines: String = ends.iter().map(|(unit, end)| line(unit, end, "") + "\n").collect();
    std::io::stdout().write_all(lines.as_bytes()).on("what became of each module")?;
    let is_for_toolchain = |end: &&End| match end {
        End::Ran(Why::Changed { question: Question::Own(kind, _), .. }, _) => kind == "toolchain",
        _ => false,
    };
    for line in plugin.of_toolchain(ends.values().filter(is_for_toolchain).count()) {
        door::tell(format_args!("leanplug: {line}"))?;
    }
    for (why, count) in plugin.counts() {
        let what = "modules compile again whenever something below them changes";
        door::tell(format_args!("leanplug: {count} {what}: {why}"))?;
    }
    let doubtful = plugin.doubtful();
    if let Some(first) = doubtful.first() {
        let count = doubtful.len();
        door::tell(format_args!("leanplug: the records of {count} modules do not say all, such as that of {first}"))?;
    }
    // The project that Lake loaded in this run, which is that of the plug-in where the run did not begin with a guess.
    let loaded = loading.borrow();
    let (project, graph) = match &*loaded {
        Loading::Is(loaded) => (&loaded.0, &loaded.1),
        _ => (plugin.project(), plugin.graph()),
    };
    kept::keep(project, graph, &options.cache)?;
    project.wait_for_lakeside();
    let is_built = ends.values().all(End::is_good);
    let report = match (modules, answers) {
        (Some(modules), Some(program)) => modules.check(&plugin, &program, &options.cache, options.jobs)?,
        _ => {
            std::mem::forget((plugin, ends, loading.clone()));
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
    profile::begin();
    // Nobody else has a file open in this process.
    apart::set(Opens::Here);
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
