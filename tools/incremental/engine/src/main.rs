//! `incremental`: runs a piece of work again only when something it used changed.

use incremental::drive::{End, Now, drive, rerun, status};
use incremental::engine::Engine;
use incremental::kit::{change_what_the_plug_in_read, in_another_place, unwaited};
use incremental::message::{Answer, Load, Observer, Question, Why};
use incremental::plugin::{Plugin, Program};
use incremental::sets::{self, Left, Settings};
use incremental::start::{PLUG_IN, Plain, Start, Watch, handed, never_compared, recorder};
use incremental::store::{Maker, Store, Withdrawal};
use incremental::world::World;
use incremental::{Error, Result, host, profile};
use serde_json::json;
use std::collections::BTreeMap;
use std::ffi::OsString;
use std::fs::File;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::time::{Duration, Instant};

const USAGE: &str = "\
usage: incremental-engine run  --store <dir> [--root <dir>] [--jobs <n>] [--force] [--by <name>=<text>]... [--fact <name>=<text>]... [<watch>] [<unit>...] -- <plug-in>...
       incremental-engine run --if-unchanged --maker <name>=<version> --store <dir> [--root <dir>] [--by <name>=<text>]... [--fact <name>=<text>]... [<watch>] [-- <plug-in>...]
       incremental-engine status --store <dir> [--root <dir>] [--force] [<watch>] [<unit>...] -- <plug-in>...
       incremental-engine check --store <dir> [--root <dir>] [--jobs <n>] [--rerun <n> | --beside <n> | --elsewhere <dir>] [<watch>] [<unit>...] -- <plug-in>...
       incremental-engine show --store <dir> <unit>...
       incremental-engine host --store <dir> [--root <dir>] [--by <name>=<text>]... [--maker <name>=<version>] [<watch>] [-- <plug-in>...]
       incremental-engine withdraw --store <dir> (--record <id> | --off | --on) [--why <text>]
       incremental-engine collect --store <dir> [--days <n>] [--drop-refused]

run       settles the units, or all where none is given, and what they need. A run of all in which every unit has a
          result keeps what they rested on, for a run without the plug-in; where it cannot, it says why on stderr
status    says of each unit whether it holds now, and why not, and runs nothing
check     asks the plug-in all that the kept answers spare it, and prints each answer that is another one now;
          then runs so many units again that hold, and prints each that gives something else.
          With --beside it changes so many files that only the plug-in itself read, one at a time. It prints each answer
          that changed and does not say that it rests on that file, and each unit that is kept then and gives something else.
          Use a copy of the project, and a store of its own.
          With --elsewhere it settles all units, and then all again in another copy of the project, which can also have
          its outputs in other directories. It prints each unit that is kept there and that a new run gives otherwise
show      prints the records of these units, the newest first, one line of JSON for each
host      answers the lines of a host that holds the order itself
withdraw  forbids one record, or switches all reuse off or on
collect   removes records that nobody used for 30 days or that were replaced 16 times, and outputs that no record names

--if-unchanged  starts no plug-in. Where all that a run of all with this version of this plug-in rested on is the same,
          and so are the options, it keeps each unit, puts back what is missing of their outputs, and prints the lines
          of that run. Else it prints nothing, says why on stderr, and ends with 3. The command of the plug-in counts
          where it is given; nothing starts it
--force   each unit runs, whatever holds. Its record is as that of any run, so the next run without --force keeps it
--fact    something that the client knows and the engine does not, such as the version of a tool. It counts as a fact
--by      who made a record, such as the directory of the project. It is no question: a unit kept on a record made with
          another text for a name given now says that text

<watch> is [--watch] [--give <variable>]... [--accept <what>]...
--watch   the engine sees what each unit uses. Without it, a unit has a record only if the plug-in vouches for it
--give    a variable that the plug-in gets, beside PATH. It then gets no other. A watched plug-in never gets one that is not
          named so. Each counts for each unit of a watched run
--accept  something that the engine may miss or not compare, by its kind or the start of its text, such as \"host: cpus\"

Exit status 0: every unit has a result, or no answer differs. 1: a unit has none, or an answer differs.
2: the engine could not do its work, or not all of it, which it says. 3: with --if-unchanged, nothing held.";

#[derive(Clone, Default)]
struct Options {
    store: Option<PathBuf>,
    root: PathBuf,
    jobs: usize,
    maker: Maker,
    withdrawal: Option<Withdrawal>,
    why: String,
    days: u64,
    rerun: usize,
    drop_refused: bool,
    units: Vec<String>,
    elsewhere: Option<PathBuf>,
    plugin: Vec<OsString>,
    is_watched: bool,
    beside: usize,
    watch: Watch,
    if_unchanged: bool,
    is_forced: bool,
    facts: BTreeMap<String, String>,
}

fn options(mut given: impl Iterator<Item = OsString>) -> Result<Options> {
    let jobs = std::thread::available_parallelism().map_or(1, usize::from);
    let mut options = Options { root: PathBuf::from("."), jobs, days: 30, ..Options::default() };
    let text = |value: OsString| value.into_string().map_err(|_| Error::new("an option is not UTF-8"));
    while let Some(option) = given.next() {
        let mut value = || given.next().ok_or_else(|| Error::new(format!("{} needs a value", option.display())));
        let pair = |value: String| match value.split_once('=') {
            Some((name, text)) => Ok((name.to_owned(), text.to_owned())),
            None => Err(Error::new(format!("{value} is not <name>=<text>"))),
        };
        match option.to_str() {
            Some("--store") => options.store = Some(value()?.into()),
            Some("--root") => options.root = value()?.into(),
            Some("--jobs") => {
                options.jobs = text(value()?)?.parse().map_err(|_| Error::new("--jobs needs a number"))?;
            }
            Some("--days") => {
                options.days = text(value()?)?.parse().map_err(|_| Error::new("--days needs a number"))?;
            }
            Some("--drop-refused") => options.drop_refused = true,
            Some("--if-unchanged") => options.if_unchanged = true,
            Some("--force") => options.is_forced = true,
            Some("--fact") => {
                let (name, text) = pair(text(value()?)?)?;
                options.facts.insert(name, text);
            }
            Some("--watch") => options.is_watched = true,
            Some("--beside") => {
                options.beside = text(value()?)?.parse().map_err(|_| Error::new("--beside needs a number"))?;
            }
            Some("--elsewhere") => options.elsewhere = Some(value()?.into()),
            Some("--give") => options.watch.given.push(text(value()?)?),
            Some("--accept") => options.watch.accepted.push(text(value()?)?),
            Some("--rerun") => {
                options.rerun = text(value()?)?.parse().map_err(|_| Error::new("--rerun needs a number"))?;
            }
            Some("--by") => {
                let (name, text) = pair(text(value()?)?)?;
                options.maker.by.insert(name, text);
            }
            Some("--maker") => (options.maker.plugin, options.maker.version) = pair(text(value()?)?)?,
            Some("--record") => {
                options.withdrawal = Some(Withdrawal::Record { id: text(value()?)?, why: String::new() })
            }
            Some("--off") => options.withdrawal = Some(Withdrawal::Off { why: String::new() }),
            Some("--on") => options.withdrawal = Some(Withdrawal::On),
            Some("--why") => options.why = text(value()?)?,
            Some("--") => {
                options.plugin = given.collect();
                break;
            }
            Some(unit) if !unit.starts_with('-') => options.units.push(unit.to_owned()),
            _ => return Err(Error::new(format!("{} is no option\n{USAGE}", option.display()))),
        }
    }
    Ok(options)
}

fn open(options: &Options) -> Result<(World, Store)> {
    let dir = options.store.as_ref().ok_or_else(|| Error::new("--store is missing"))?;
    let store = Store::open(dir)?;
    for refused in &store.refused {
        eprintln!("not used: {refused}");
    }
    let root =
        options.root.canonicalize().map_err(|error| Error::new(format!("{}: {error}", options.root.display())))?;
    let world = World::new(root).accepting(options.watch.accepted.clone());
    Ok((world.starting(options.given(), options.plugin.clone()), store))
}

/// The options of a run that count as facts for a run without the plug-in, and for the load of the plug-in.
fn settings(options: &Options) -> Settings {
    let mut settings: Settings =
        options.facts.iter().map(|(name, text)| (format!("fact {name}"), text.clone())).collect();
    if options.is_watched {
        settings.insert(sets::WATCH.to_owned(), String::new());
    }
    for (name, all) in [("give", &options.watch.given), ("accept", &options.watch.accepted)] {
        if !all.is_empty() {
            settings.insert(name.to_owned(), all.join("\n"));
        }
    }
    settings
}

/// Keeps each unit without the plug-in, where all that the last runs of all rested on is the same. Gives 3 where that is
/// not so.
fn if_unchanged(options: &Options) -> Result<u8> {
    if !options.units.is_empty() {
        return Err(Error::new("--if-unchanged is for all units, and takes none by name"));
    }
    if options.is_forced {
        return Err(Error::new("--if-unchanged runs nothing, and --force runs each unit"));
    }
    if options.maker.plugin.is_empty() {
        return Err(Error::new("--if-unchanged needs --maker <name>=<version>: no plug-in starts that could say it"));
    }
    let dir = options.store.as_ref().ok_or_else(|| Error::new("--store is missing"))?;
    let mut store = Store::open_without_records(dir)?;
    let root =
        options.root.canonicalize().map_err(|error| Error::new(format!("{}: {error}", options.root.display())))?;
    let world = World::new(root).accepting(options.watch.accepted.clone());
    let world = world.starting(options.given(), options.plugin.clone());
    let _lock = world.lock()?;
    put_back(&world, &store)?;
    match sets::unchanged(&world, &mut store, &options.maker, &settings(options))? {
        Ok(done) => {
            report(&done.ends, &done.by, &options.maker.by);
            report_lines(&done.lines);
            Ok(0)
        }
        Err(why) => {
            eprintln!("incremental: no fact set holds: {}", because(&why));
            Ok(3)
        }
    }
}

/// The same, with the project for this engine alone, and as it was before a check that was killed.
fn enter(options: &Options) -> Result<(World, Store, File)> {
    let (world, store) = open(options)?;
    let lock = world.lock()?;
    put_back(&world, &store)?;
    Ok((world, store, lock))
}

/// Puts the files of the project back that a check changed and that it could not put back, because it was killed.
fn put_back(world: &World, store: &Store) -> Result<()> {
    for (path, was) in store.put_back(world.root())? {
        let (path, was) = (path.display(), was.display());
        eprintln!(
            "{path}: a check that was killed had changed this file, and somebody edited it since. It is left as it is."
        );
        eprintln!(
            "    What it was before the check is in {was}. Remove the directory of that file when you are done with it"
        );
    }
    Ok(())
}

impl Options {
    /// The variables that the plug-in gets beside `PATH`, or `None` where it gets all.
    fn given(&self) -> Option<Vec<String>> {
        (self.is_watched || !self.watch.given.is_empty()).then(|| self.watch.given.clone())
    }
}

/// Starts the plug-in, under the recorder if this run is watched.
fn start(options: &Options, world: &World, store: &mut Store) -> Result<Program> {
    let starter: Box<dyn Start> = if options.is_watched {
        recorder(Watch { stamps: store.stamps()?, ..options.watch.clone() })?
    } else {
        Box::new(Plain { given: options.given() })
    };
    Program::start_with(starter, options.plugin.clone(), world.place(""))
}

/// How the load program that the plug-in names starts: under the recorder, with the variables and in the directory of the
/// plug-in, and marking nothing. The digests that the engine knows go in only where it starts.
fn load_watch(options: &Options) -> Watch {
    let given = options
        .given()
        .unwrap_or_else(|| std::env::vars_os().filter_map(|(name, _)| name.into_string().ok()).collect());
    let accepted = options.watch.accepted.iter().filter(|one| *one != PLUG_IN).cloned().collect();
    Watch { given, accepted, unmarked: true, ..Watch::default() }
}

/// Starts the load program that the plug-in names ([`load_watch`]), where the recorded load was handed other things than
/// it would be now, with other options of the run, or what it read is not all the same now ([`incremental::load`]).
fn start_load(options: &Options, engine: &mut Engine, load: &Load, root: PathBuf) -> Option<Program> {
    let command: Vec<OsString> = load.command.iter().map(OsString::from).collect();
    let handover = handed(&load_watch(options), &command, &root).ok();
    let holds = engine.hold_load(load, handover.as_ref(), settings(options));
    if holds.inspect_err(|error| eprintln!("load: not recorded: {error}")).unwrap_or(true) {
        return None;
    }
    match launch_load(options, engine, load, root) {
        Ok(program) => {
            engine.begin_load();
            Some(program)
        }
        Err(error) => {
            eprintln!("load: not recorded: {error}");
            None
        }
    }
}

/// Starts the load program that the plug-in names, in the way of [`load_watch`].
fn launch_load(options: &Options, engine: &Engine, load: &Load, root: PathBuf) -> std::result::Result<Program, String> {
    let command: Vec<OsString> = load.command.iter().map(OsString::from).collect();
    let watch = Watch { stamps: engine.stamps(), ..load_watch(options) };
    recorder(watch)
        .and_then(|starter| Program::launch(starter, command, root))
        .map_err(|error| format!("it did not start: {error}"))
}

/// Lets the load program end and keeps what it read ([`Engine::end_load`]). Where the recorded load held, and an answer of
/// this run that rests on it asks what it was not asked, the load program starts now, after the units.
fn end_load(
    options: &Options,
    engine: &mut Engine,
    (load, root): (Option<Load>, PathBuf),
    loader: Option<Program>,
    left: Option<Left>,
) -> Result<Option<Left>> {
    match (loader, load) {
        (Some(program), _) => engine.end_load(Ok(program), left),
        (None, Some(load)) if engine.needs_load() => {
            engine.begin_late_load();
            let program = launch_load(options, engine, &load, root);
            engine.end_load(program, left)
        }
        _ => Ok(left),
    }
}

fn run(options: &Options) -> Result<bool> {
    let (world, mut store, _lock) = enter(options)?;
    let mut plugin = start(options, &world, &mut store)?;
    let named = &options.maker;
    if !named.plugin.is_empty() && (named.plugin.as_str(), named.version.as_str()) != (plugin.name(), plugin.version())
    {
        let (name, version) = (plugin.name(), plugin.version());
        eprintln!("the plug-in is {name} {version}, and --maker says {} {}", named.plugin, named.version);
    }
    let (load, root) = (plugin.load().cloned(), world.place(""));
    if options.is_forced {
        store.forget_sets()?;
    }
    let mut engine = Engine::new(world, store, Some(&mut plugin), options.maker.clone())?;
    if options.is_forced {
        engine.force_all();
    }
    let loader = load.as_ref().and_then(|load| start_load(options, &mut engine, load, root.clone()));
    let ends = drive(&mut engine, &options.units, options.jobs)?;
    let left = if options.units.is_empty() { Some(engine.left(&ends, settings(options))?) } else { None };
    let left = end_load(options, &mut engine, (load, root), loader, left)?;
    tell_clocks(&engine);
    note_counts(&engine);
    let lines = engine.lines();
    let kept = ends.iter().filter(|(_, end)| matches!(end, End::Kept(_) | End::Restored(_)));
    let made_by: MadeBy =
        kept.filter_map(|(unit, _)| Some((unit.clone(), engine.used(unit)?.maker.by.clone()))).collect();
    let mut store = engine.into_store();
    plugin.end()?;
    report(&ends, &made_by, &options.maker.by);
    report_lines(&lines);
    // Only a run that ended well keeps a set.
    if let Some(left) = left {
        if let Left::Reasons(reasons) = &left {
            let count = reasons.len();
            eprintln!("no fact set is kept for a run without the plug-in, for {count} reasons:");
            reasons.iter().for_each(|why| eprintln!("    {why}"));
        }
        store.keep_left(left)?;
    }
    Ok(ends.values().all(End::is_good))
}

/// For each unit that makes others, the text that the plug-in gave beside them.
fn report_lines(lines: &[(String, String)]) {
    for (unit, text) in lines {
        println!("units     {unit}: {text}");
    }
}

/// Notes what the layers did for the line of `INCREMENTAL_PROFILE`.
fn note_counts(engine: &Engine) {
    let counts = engine.counts();
    profile::note("answers_from_layers", counts.kept as u64);
    profile::note("layers_that_no_longer_held", counts.dropped as u64);
    profile::note("questions_to_the_plug_in", counts.asked as u64);
    profile::note("paths_looked_at", engine.paths_looked_at() as u64);
    profile::note("paths_looked_at_again", engine.looked_again() as u64);
}

fn say_status(options: &Options) -> Result<()> {
    let (world, mut store, _lock) = enter(options)?;
    let mut plugin = start(options, &world, &mut store)?;
    let (load, root) = (plugin.load().cloned(), world.place(""));
    let mut engine = Engine::new(world, store, Some(&mut plugin), options.maker.clone())?;
    // Nothing runs here, so no load program starts: an answer that rests on the load holds only where its record does.
    if let Some(load) = load {
        let command: Vec<OsString> = load.command.iter().map(OsString::from).collect();
        let handover = handed(&load_watch(options), &command, &root).ok();
        engine.hold_load(&load, handover.as_ref(), settings(options))?;
    }
    if options.is_forced {
        engine.force_all();
    }
    for (unit, now) in status(&mut engine, &options.units)? {
        match now {
            Now::Holds(by) => println!("holds     {unit}: {}", seen(by)),
            Now::Restores => println!("restores  {unit}"),
            Now::Runs(why) => println!("runs      {unit}: {}", because(&why)),
            Now::Waits(need) => println!("waits     {unit}: it needs {need}"),
        }
    }
    note_counts(&engine);
    drop(engine);
    plugin.end()
}

/// Changes what only the plug-in itself read.
fn check_beside(options: &Options) -> Result<bool> {
    if !options.is_watched || !options.watch.accepted.iter().any(|one| one == PLUG_IN) {
        return Err(Error::new("--beside needs --watch and --accept plug-in: without them all that is seen counts"));
    }
    let (_, _, _lock) = enter(options)?;
    let (mut open, mut start) = (|| open(options), |world: &World, store: &mut Store| start(options, world, store));
    let report = change_what_the_plug_in_read(&mut open, &mut start, &options.maker, options.beside, options.jobs)?;
    for one in &report.unsaid {
        let (file, changed, one) = (&one.file, one.change.text(), &one.answer);
        let one = json!({
            "file": file, "changed": changed, "asker": one.asker, "question": one.question, "kept": one.kept, "now": one.now,
            "rests_on": one.rests_on,
        });
        println!("{one}");
    }
    for one in &report.missed {
        let one = json!({
            "file": one.file, "changed": one.change.text(), "unit": one.unit.unit, "kept": one.unit.kept, "now": one.unit.now,
            "failed": one.unit.failed,
        });
        println!("{one}");
    }
    for (file, change, why) in &report.stopped {
        eprintln!("with {file} changed ({}) the plug-in stopped: {why}", change.text());
    }
    if report.files.is_empty() {
        return Err(Error::new("nothing was checked: the plug-in read no file of the project outside the units"));
    }
    let (files, units, missed) = (report.files.len(), report.units, report.missed.len());
    eprintln!("{files} files were changed, {units} kept units ran again, and {missed} gave something else");
    let (answers, unsaid) = (report.answers, report.unsaid.len());
    eprintln!("{answers} answers were compared, and {unsaid} changed without saying that they rest on that file");
    let is_good = report.missed.is_empty() && report.unsaid.is_empty();
    let open: Vec<&str> = report.files.difference(&report.judged).map(String::as_str).collect();
    if is_good && !open.is_empty() {
        let what = "with each change of them the plug-in stopped, so nobody knows what would be kept";
        return Err(Error::new(format!("{} files were not checked: {what}: {}", open.len(), open.join(", "))));
    }
    Ok(is_good)
}

/// Looks if what is kept in another place is what a new run gives there.
fn check_elsewhere(options: &Options, root: &Path) -> Result<bool> {
    run(options)?;
    let store = options.store.as_ref().ok_or_else(|| Error::new("--store is missing"))?.join("elsewhere");
    if store.exists() {
        return Err(Error::new(format!("{} is of another check: remove it", store.display())));
    }
    let there = Options { root: root.to_owned(), ..options.clone() };
    let anew = Options { store: Some(store.clone()), ..there.clone() };
    let (world, mut moved_store, _lock) = enter(&there)?;
    let (new_world, mut new_store) = open(&anew)?;
    let mut plugin = start(&there, &world, &mut moved_store)?;
    let mut new_plugin = start(&anew, &new_world, &mut new_store)?;
    let mut moved = Engine::new(world, moved_store, Some(&mut plugin), options.maker.clone())?;
    let mut fresh = Engine::new(new_world, new_store, Some(&mut new_plugin), options.maker.clone())?;
    let done = in_another_place(&mut moved, &mut fresh, options.jobs);
    drop((moved, fresh));
    let removed = std::fs::remove_dir_all(&store).map_err(|error| Error::new(format!("{}: {error}", store.display())));
    let (units, differ) = done?;
    removed?;
    plugin.end()?;
    new_plugin.end()?;
    for one in &differ {
        println!("{}", json!({"unit": one.unit, "kept": one.kept, "now": one.now, "failed": one.failed}));
    }
    if units == 0 {
        return Err(Error::new("nothing was checked: no unit is kept in the other place"));
    }
    eprintln!("{units} units are kept in the other place, and {} of them would give something else", differ.len());
    Ok(differ.is_empty())
}

fn check(options: &Options) -> Result<bool> {
    if options.beside > 0 {
        return check_beside(options);
    }
    if let Some(root) = &options.elsewhere {
        return check_elsewhere(options, root);
    }
    let (world, mut store, _lock) = enter(options)?;
    let mut plugin = start(options, &world, &mut store)?;
    let mut engine = Engine::new(world, store, Some(&mut plugin), options.maker.clone())?;
    let (answers, differences) = engine.check()?;
    for one in &differences {
        let one = json!({
            "asker": one.asker, "question": one.question, "kept": one.kept, "now": one.now, "rests_on": one.rests_on,
        });
        println!("{one}");
    }
    let (units, reruns) = rerun(&mut engine, &options.units, options.rerun, options.jobs)?;
    for one in &reruns {
        let one = json!({"unit": one.unit, "kept": one.kept, "now": one.now, "failed": one.failed, "new": one.new});
        println!("{one}");
    }
    let (looked, unwaited) = unwaited(&mut engine, &options.units)?;
    for (unit, why) in &unwaited {
        println!("{}", json!({"unit": unit, "unwaited": why}));
    }
    tell_clocks(&engine);
    drop(engine);
    plugin.end()?;
    if answers + units + looked == 0 {
        return Err(Error::new(
            "nothing was checked: the store has no kept answer and no record, and no unit that holds ran again",
        ));
    }
    eprintln!("{answers} kept answers were asked again, and {} differ", differences.len());
    eprintln!("{units} units that hold ran again, and {} gave something else", reruns.len());
    let what = "say that the plug-in did not wait for the clock after their last write before it said that they ended";
    eprintln!("{looked} units have a record, and the newest records of {} of them {what}", unwaited.len());
    Ok(differences.is_empty() && reruns.is_empty() && unwaited.is_empty())
}

fn show(options: &Options) -> Result<()> {
    let (_, store) = open(options)?;
    for record in options.units.iter().flat_map(|unit| store.records(unit)) {
        let notes = record.notes.iter().flat_map(|list| list.iter()).map(|note| {
            let note = store.facts.notes.get(*note);
            (store.facts.questions.get(note.question), &note.answer)
        });
        let record = json!({
            "id": record.first(), "unit": record.unit, "at_ms": record.at_ms, "took_ms": record.took_ms,
            "by": record.maker.by, "plugin": [record.maker.plugin, record.maker.version], "ended": record.ended,
            "word": record.word, "complete": record.complete, "observed_by": record.observed_by,
            "never_compared": never_compared(record.observed_by),
            "outputs": record.outputs,
            "asked": notes.collect::<Vec<_>>(),
        });
        println!("{record}");
    }
    Ok(())
}

/// The texts of `--by` with which records were made, for each unit.
type MadeBy = BTreeMap<String, BTreeMap<String, String>>;

fn report(ends: &BTreeMap<String, End>, made_by: &MadeBy, given: &BTreeMap<String, String>) {
    for (unit, end) in ends {
        // Where the record was made with another text for a name given now, that text: nothing runs for it.
        let by = made_by.get(unit);
        let then = given.iter().filter_map(|(name, now)| {
            let then = by?.get(name).filter(|then| *then != now)?;
            Some(format!("{name}={then}"))
        });
        let then: Vec<String> = then.collect();
        let from = if then.is_empty() { String::new() } else { format!("from {}: ", then.join(", ")) };
        match end {
            End::Kept(by) => println!("kept      {unit}: {from}{}", seen(*by)),
            End::Restored(by) => println!("restored  {unit}: {from}{}", seen(*by)),
            End::Ran(why, None) => println!("ran       {unit}: {}", because(why)),
            End::Ran(why, Some(word)) => println!("ran       {unit} ({word}): {}", because(why)),
            End::Failed(why, word) => println!("failed    {unit}: {word}; it ran, because {}", because(why)),
            End::CannotRun(why) => println!("no run    {unit}: {why}"),
            End::Unplaced(word) => println!("failed    {unit}: {word}"),
        }
    }
}

fn seen(by: Observer) -> &'static str {
    match by {
        Observer::Engine => "nothing that it used changed; the engine saw its run",
        Observer::PlugIn => "nothing that it used changed; the plug-in vouches that this is all",
    }
}

fn because(why: &Why) -> String {
    // A fact of the machine is a list of short values, and which of them moved is what a reader needs to see.
    let is_whole =
        |question: &Question| matches!(question, Question::Variables(()) | Question::Arguments(()) | Question::Host(_));
    let short = |question: &Question, answer: &Answer, text: &Option<String>| match (text, answer) {
        (Some(text), _) => text.clone(),
        (_, Answer::Found(text)) if text.chars().count() > 20 && !is_whole(question) => {
            text.chars().take(12).chain("…".chars()).collect()
        }
        (_, Answer::Found(text)) => text.clone(),
        (_, Answer::Absent) => "nothing".to_owned(),
        (_, Answer::Unknown) => "not known".to_owned(),
    };
    match why {
        Why::NoRecord => "it has no record".to_owned(),
        Why::Excluded(why) => format!("its record is not used: {why}"),
        Why::Changed { question, then, now, then_text, now_text } => {
            let (then, now) = (short(question, then, then_text), short(question, now, now_text));
            format!("{} was {then}, and is {now}", serde_json::to_string(question).unwrap_or_default())
        }
        Why::OutputLost(name) => format!("its output {name} is gone, and the store does not have it"),
    }
}

fn serve(options: &Options) -> Result<()> {
    let (world, mut store, _lock) = enter(options)?;
    let (from, to) = (std::io::stdin(), std::io::stdout().lock());
    if options.plugin.is_empty() {
        let mut engine = Engine::new(world, store, None, options.maker.clone())?;
        let served = host::serve(&mut engine, from, to);
        tell_clocks(&engine);
        return served;
    }
    let mut plugin = start(options, &world, &mut store)?;
    let plugged: &mut dyn Plugin = &mut plugin;
    let mut engine = Engine::new(world, store, Some(plugged), options.maker.clone())?;
    let served = host::serve(&mut engine, from, to);
    tell_clocks(&engine);
    drop(engine);
    served?;
    plugin.end()
}

/// Says once for each file system that held an output and whose clock does not serve that nothing there can be kept.
fn tell_clocks(engine: &Engine) {
    for why in engine.clocks() {
        eprintln!("nothing here can be kept: {why}");
    }
}

fn withdraw(options: &Options) -> Result<()> {
    let withdrawal = match options.withdrawal.clone().ok_or_else(|| Error::new("give --record, --off or --on"))? {
        Withdrawal::Record { id, .. } => Withdrawal::Record { id, why: options.why.clone() },
        Withdrawal::Off { .. } => Withdrawal::Off { why: options.why.clone() },
        Withdrawal::On => Withdrawal::On,
    };
    let (_, store) = open(options)?;
    let withdrawal = match withdrawal {
        Withdrawal::Record { id, why } => {
            let record = store.record(&id).ok_or_else(|| Error::new(format!("the store has no record {id}")))?;
            Withdrawal::Record { id: record.first().to_owned(), why }
        }
        other => other,
    };
    println!("{}", store.withdraw(&withdrawal)?);
    Ok(())
}

fn collect(options: &Options) -> Result<()> {
    let (_, mut store) = open(options)?;
    if options.drop_refused {
        store.drop_refused()?;
    }
    let collected = store.collect(Duration::from_secs(options.days * 24 * 60 * 60))?;
    println!("removed {} files of records and {} objects", collected.records, collected.objects);
    Ok(())
}

fn main() -> ExitCode {
    let began = Instant::now();
    let mut given = std::env::args_os().skip(1);
    let command = given.next();
    let done = options(given).and_then(|options| match command.as_deref().and_then(|command| command.to_str()) {
        Some("run") if options.if_unchanged => if_unchanged(&options),
        Some("run") => run(&options).map(|good| u8::from(!good)),
        Some("status") => say_status(&options).map(|()| 0),
        Some("check") => check(&options).map(|good| u8::from(!good)),
        Some("show") => show(&options).map(|()| 0),
        Some("host") => serve(&options).map(|()| 0),
        Some("withdraw") => withdraw(&options).map(|()| 0),
        Some("collect") => collect(&options).map(|()| 0),
        _ => Err(Error::new(USAGE)),
    });
    if profile::is_on() {
        eprintln!("{}", profile::line(began));
    }
    match done {
        Ok(code) => ExitCode::from(code),
        Err(error) => {
            eprintln!("incremental: {error}");
            ExitCode::from(2)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::because;
    use incremental::message::{Answer, Question, Why};

    #[test]
    fn a_fact_of_the_machine_that_changed_is_shown_whole() {
        let (then, now) = ("-1 -1, 8192 8192, -1 -1, nice 0", "-1 -1, 8192 8192, -1 -1, nice 5");
        let found = |text: &str| Answer::Found(text.to_owned());
        let question = Question::Host("limits".to_owned());
        let why = Why::Changed { question, then: found(then), now: found(now), then_text: None, now_text: None };
        let said = because(&why);
        assert!(said.contains(then) && said.contains(now), "{said}");
    }
}
