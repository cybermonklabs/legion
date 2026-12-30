//! `incremental`: runs a piece of work again only when something it used changed.

use incremental::accept;
use incremental::answers::{self, Said};
use incremental::apart::{self, Opens};
use incremental::drive::{End, Now, drive, rerun, status};
use incremental::engine::Engine;
use incremental::facts::Notes;
use incremental::hidden::Key;
use incremental::kit::{change_what_the_plug_in_read, in_another_place, unwaited};
use incremental::message::{Kept, Load, Question};
use incremental::plugin::{Plugin, Program};
use incremental::say::{because, line, seen};
use incremental::start::{PLUG_IN, Plain, Start, Watch, environment, never_compared, recorder};
use incremental::store::{self, Maker, Record, Store, Withdrawal};
use incremental::world::World;
use incremental::{Error, Result, host, profile, recording};
use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet};
use std::ffi::OsString;
use std::fs::File;
use std::path::{Path, PathBuf};
use std::process::ExitCode;
use std::rc::Rc;
use std::sync::Arc;
use std::time::{Duration, Instant};

const USAGE: &str = "\
usage: incremental-engine run  --store <dir> [--root <dir>] [--jobs <n>] [--force] [--then-record] [--by <name>=<text>]... [<watch>] [<unit>...] -- <plug-in>...
       incremental-engine status --store <dir> [--root <dir>] [--force] [<watch>] [<unit>...] -- <plug-in>...
       incremental-engine check --store <dir> [--root <dir>] [--jobs <n>] [--rerun <n> | --beside <n> | --elsewhere <dir>] [<watch>] [<unit>...] -- <plug-in>...
       incremental-engine show --store <dir> <unit>...
       incremental-engine host --store <dir> [--root <dir>] [--by <name>=<text>]... [--maker <name>=<version>] [<watch>] [-- <plug-in>...]
       incremental-engine withdraw --store <dir> (--record <id> | --off | --on) [--why <text>]
       incremental-engine collect --store <dir> [--days <n>] [--drop-refused]
       incremental-engine version

run       settles the units, or all where none is given, and what they need
status    says of each unit whether it holds now, and why not, and runs nothing. Of a unit that rests on the load of the
          project it says that only a run can know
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
collect   removes records that nobody used for 30 days or that were replaced 16 times, outputs that no record names, and
          the directories sets and loads that older engines kept
version   prints the commit from which this program was built, with +dirty where its tree differed from it

--jobs    so many requests to run units are open at once at most. Without it the plug-in alone says how many it takes
--force   each unit runs, whatever holds. Its record is as that of any run, so the next run without --force keeps it.
          One that fails though nothing changed takes its earlier results with it: the next run starts it
--then-record  without --watch: gives the results without the recorder, and then starts the same run once more behind you,
          with it. That one makes the records. The next command in this project ends it. Your program gets only the
          variables that --give names, as with --watch
--by      who made a record, such as the directory of the project. It is no question: a unit kept on a record made with
          another text for a name given now says that text

<watch> is [--watch] [--give <variable>]... [--key <file>] [--plain <variable>]... [--accept <what>]... [--answers <file>]
--watch   the engine sees what each unit uses. Without it, a unit has a record only if the plug-in vouches for it
--give    a variable that the plug-in gets, beside PATH. It then gets no other. A watched plug-in never gets one that is not
          named so. Each counts for each unit of a watched run
--key     a file of 32 random bytes. No record has the value of a variable, but a digest made with these. Machines that share
          a store share the key too, or a unit that used a variable runs again on each. Without it the store has its own
--plain   a variable that holds no secret, beside the usual ones such as TZ: its digest needs no key. NAME* names many
--accept  something that the engine may miss or not compare: a kind, such as \"moved\", or the very text, such as
          \"host: cpus\", or a beginning of the text that ends with *, such as \"moved: /proc/meminfo: *\"
--answers a JSON list of lines {\"accept\": <an --accept of the run>, \"program\": [<path from the root>, <argument>...],
          \"says\": <text>}: the program says what the accepted gap rests on, such as the version and settings of a server.
          It runs before the first unit and after the last, in the root, with PATH and the --give variables alone. A record
          rests on the digest of its bytes, its arguments and what it said, made with the key as for a variable, so one made
          without that or with another key runs once more. Where it fails, says nothing or takes more than 10 s, no unit
          that rests on it is kept; the line names its exit, its time and its says, never its output. Where it says
          something else after the last unit, the run withdraws its records that rest on it. Such a record holds for another
          run only once its run found the same answer after its last unit: a run killed before then leaves none that holds.
          The run ends with \"<n> units <says>\" for each line

Exit status 0: every unit has a result, or no answer differs. 1: a unit has none, or an answer differs.
2: the engine could not do its work, or not all of it, which it says.";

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
    is_forced: bool,
    /// The results first and the record afterwards ([`recording`]), and that this is the second of the two runs.
    then_records: bool,
    is_recording: bool,
    /// It is the part of that run which works behind the user.
    is_behind: bool,
    key: Option<PathBuf>,
    plain: Vec<String>,
    answers: Option<PathBuf>,
    /// What the programs of `--answers` said before the first unit.
    said: Arc<Said>,
}

fn options(mut given: impl Iterator<Item = OsString>) -> Result<Options> {
    // Without the word, the plug-in alone says how many requests it takes at once.
    let mut options = Options { root: PathBuf::from("."), jobs: usize::MAX, days: 30, ..Options::default() };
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
            Some("--force") => options.is_forced = true,
            Some("--watch") => options.is_watched = true,
            Some(recording::THEN_RECORD) => options.then_records = true,
            Some(recording::RECORDING) => (options.is_watched, options.is_recording) = (true, true),
            Some(recording::BEHIND) => {
                (options.is_watched, options.is_recording, options.is_behind) = (true, true, true);
            }
            Some("--beside") => {
                options.beside = text(value()?)?.parse().map_err(|_| Error::new("--beside needs a number"))?;
            }
            Some("--elsewhere") => options.elsewhere = Some(value()?.into()),
            Some("--key") => options.key = Some(value()?.into()),
            Some("--plain") => options.plain.push(text(value()?)?),
            Some("--give") => options.watch.given.push(text(value()?)?),
            Some("--accept") => options.watch.accepted.push(text(value()?)?),
            Some("--answers") => options.answers = Some(value()?.into()),
            Some("--rerun") => {
                options.rerun = text(value()?)?.parse().map_err(|_| Error::new("--rerun needs a number"))?;
            }
            Some("--by") => {
                let (name, text) = pair(text(value()?)?)?;
                if name == answers::RUN {
                    return Err(Error::new(format!(
                        "--by {name}=… is refused: the engine names a run with answers so"
                    )));
                }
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

fn key_of(path: &Path) -> Result<Key> {
    let bytes = std::fs::read(path).map_err(|error| Error::new(format!("{}: {error}", path.display())))?;
    Key::new(&bytes).ok_or_else(|| Error::new(format!("{} has not the 32 bytes of a key", path.display())))
}

fn open(options: &Options, how: fn(&Path) -> Result<Store>) -> Result<(World, Store)> {
    let dir = options.store.as_ref().ok_or_else(|| Error::new("--store is missing"))?;
    let store = how(dir)?;
    for refused in &store.refused {
        eprintln!("not used: {refused}");
    }
    let root =
        options.root.canonicalize().map_err(|error| Error::new(format!("{}: {error}", options.root.display())))?;
    let key = options.key.as_deref().map(key_of).transpose()?;
    let world = World::new(root).accepting(options.watch.accepted.clone()).answering(options.said.clone());
    let world = world.hiding(key, options.plain.clone());
    Ok((world.starting(options.given(), options.plugin.clone()), store))
}

/// The same, with the project for this engine alone, and as it was before a check that was killed.
fn enter(options: &Options) -> Result<(World, Store, File)> {
    let _span = profile::Span::new(profile::Class::Open);
    if !options.is_recording {
        stop_recording(options)?;
    }
    let (world, store) = open(options, Store::open_to_run)?;
    let lock = world.lock()?;
    put_back(&world, &store)?;
    Ok((world, store, lock))
}

/// Ends the recording that an earlier run left behind it in this project: nobody waits for that one.
fn stop_recording(options: &Options) -> Result<()> {
    match (&options.store, options.root.canonicalize()) {
        (Some(store), Ok(root)) => recording::stop(store, &root),
        // Each of the two is told where it is needed.
        _ => Ok(()),
    }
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
        (self.is_watched || self.then_records || !self.watch.given.is_empty()).then(|| self.watch.given.clone())
    }

    /// Who runs an engine of this command. Where a program of `--answers` gave an answer, the engine gets a name of its own
    /// ([`answers::RUN`]): a record that it writes and that rests on such an answer holds for another run only once its own
    /// second look found the same answer ([`ask_after`]).
    fn maker(&self) -> Maker {
        let mut maker = self.maker.clone();
        if self.said.lines().any(|(_, digest, _)| digest.is_some()) {
            maker.by.insert(answers::RUN.to_owned(), answers::run_name());
        }
        maker
    }
}

/// Starts the plug-in, under the recorder if this run is watched.
fn start(options: &Options, world: &World, store: &mut Store) -> Result<Program> {
    let _span = profile::Span::new(profile::Class::Start);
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

/// Starts the load program that the plug-in names ([`load_watch`]), beside the plug-in, in each run, and gives it to the
/// engine, which confirms the load once the units ended ([`incremental::load`]).
fn start_load(options: &Options, engine: &mut Engine, load: &Load, root: PathBuf) -> Result<()> {
    let command: Vec<OsString> = load.command.iter().map(OsString::from).collect();
    let Watch { given, accepted, .. } = load_watch(options);
    let starts = move |stamps| {
        let (given, accepted) = (given.clone(), accepted.clone());
        let watch = Watch { given, accepted, stamps, unmarked: true, ..Watch::default() };
        let program = recorder(watch).and_then(|starter| Program::launch(starter, command.clone(), root.clone()));
        program.map_err(|error| error.to_string())
    };
    engine.begin_load(load, Box::new(starts))
}

fn run(options: &Options) -> Result<bool> {
    if options.then_records && options.is_watched {
        return Err(Error::new("--then-record is for a run without --watch, which records itself"));
    }
    if options.is_behind {
        recording::step_back();
    } else if options.is_recording {
        let root =
            options.root.canonicalize().map_err(|error| Error::new(format!("{}: {error}", options.root.display())))?;
        let units = recording::behind(options.store.as_deref().unwrap_or(Path::new("")), &root)?;
        return if units.is_empty() { Ok(true) } else { settle(&Options { units, ..options.clone() }) };
    }
    settle(options)
}

fn settle(options: &Options) -> Result<bool> {
    let (world, mut store, _lock) = enter(options)?;
    let newest = store.newest();
    let mut plugin = start(options, &world, &mut store)?;
    let named = &options.maker;
    if !named.plugin.is_empty() && (named.plugin.as_str(), named.version.as_str()) != (plugin.name(), plugin.version())
    {
        let (name, version) = (plugin.name(), plugin.version());
        eprintln!("the plug-in is {name} {version}, and --maker says {} {}", named.plugin, named.version);
    }
    let (load, root) = (plugin.load().cloned(), world.place(""));
    let mut engine = Engine::new(world, store, Some(&mut plugin), options.maker())?;
    if options.is_forced {
        engine.force_all();
    }
    let dir = options.store.clone().unwrap_or_default();
    if !options.is_recording {
        recording::tell(&mut engine, &dir, &root)?;
    }
    if let Some(load) = &load {
        start_load(options, &mut engine, load, root.clone())?;
    }
    let ends = drive(&mut engine, &options.units, options.jobs)?;
    let last = ask_after(options, &engine, &ends, newest)?;
    tell_clocks(&engine);
    note_counts(&engine);
    let lines = engine.lines();
    let kept = ends.iter().filter(|(_, end)| matches!(end, End::Kept(_) | End::Restored(_)));
    let made_by: MadeBy =
        kept.clone().filter_map(|(unit, _)| Some((unit.clone(), engine.used(unit)?.maker.by.clone()))).collect();
    let word = |unit: &String| match engine.outputs(unit)?.get("word")? {
        Kept::Text(word) => Some((unit.clone(), word.clone())),
        Kept::Path(..) => None,
    };
    let words: BTreeMap<String, String> = kept.filter_map(|(unit, _)| word(unit)).collect();
    let ran = ends.iter().filter(|(unit, end)| {
        options.then_records && matches!(end, End::Ran(..) | End::Failed(..)) && !engine.is_recorded(unit)
    });
    let unrecorded: BTreeMap<String, bool> = ran.map(|(unit, end)| (unit.clone(), end.is_good())).collect();
    {
        let _span = profile::Span::new(profile::Class::Free);
        drop(engine);
    }
    plugin.end()?;
    report(&ends, &made_by, &words, &options.maker.by);
    report_lines(&lines);
    tell_unfit();
    for line in last {
        eprintln!("{line}");
    }
    if !unrecorded.is_empty() {
        let count = unrecorded.len();
        let log = recording::begin(&dir, &root, unrecorded)?;
        eprintln!(
            "{count} results are not recorded yet, so each of these units runs again. They are being recorded now, until the next \
             command here: {}",
            log.display()
        );
    }
    Ok(ends.values().all(End::is_good))
}

/// Asks each program of `--answers` once, before the plug-in starts. A line whose accept is no `--accept` of the run is
/// refused, so that only `--accept` accepts. Where a program gives no answer, no unit that rests on its accept is kept. Each
/// says so in one line.
fn ask_first(options: &mut Options) -> Result<()> {
    let Some(file) = options.answers.clone() else { return Ok(()) };
    let root =
        options.root.canonicalize().map_err(|error| Error::new(format!("{}: {error}", options.root.display())))?;
    let variables = environment(Some(options.watch.given.as_slice()), &root);
    let mut said = Vec::new();
    for line in answers::read(&file)? {
        let accept = line.accept.clone();
        if !options.watch.accepted.contains(&accept) {
            eprintln!("{}: the line for \"{accept}\" is refused: the run has no --accept \"{accept}\"", file.display());
            continue;
        }
        let digest = answers::ask(&line, &root, &variables);
        if let Err(why) = &digest {
            let (program, says) = (line.program(), &line.says);
            eprintln!("{program}: {why}, so no unit that rests on \"{accept}\" is kept (the units would {says})");
        }
        said.push((line, digest.ok()));
    }
    options.said = Arc::new(Said::new(said));
    Ok(())
}

/// Asks each program of `--answers` again after the last unit, and gives the lines that end the run. Where one says something
/// else now, or nothing, the records that this run wrote and that rest on its accept are withdrawn. Each line of the file
/// that no gap of the run used is named, and the last lines count the units that rest on each answer.
fn ask_after(options: &Options, engine: &Engine, ends: &BTreeMap<String, End>, newest: u64) -> Result<Vec<String>> {
    let Some(file) = &options.answers else { return Ok(Vec::new()) };
    let root =
        options.root.canonicalize().map_err(|error| Error::new(format!("{}: {error}", options.root.display())))?;
    let variables = environment(Some(options.watch.given.as_slice()), &root);
    let store = engine.store();
    // The record on which each unit's result rests: the one that held, or the one that its run wrote, which is newer than all
    // that were there before.
    let rested = |(unit, end): (&String, &End)| match end {
        End::Kept(_) | End::Restored(_) => Some((engine.used(unit)?, false)),
        _ => store.records(unit).first().filter(|one| one.at_ms > newest).map(|one| (one.clone(), true)),
    };
    let records: Vec<(Rc<Record>, bool)> = ends.iter().filter_map(rested).collect();
    let (mut told, mut counts, mut held) = (Vec::new(), Vec::new(), BTreeSet::new());
    for (line, digest, used) in options.said.lines() {
        if !used {
            told.push(format!("{}: the line for \"{}\" was used by no gap in this run", file.display(), line.accept));
            continue;
        }
        // Nothing rests on a program that gave no answer, and the run said so at its start.
        let Some(digest) = digest else { continue };
        let rests_on = |record: &Record| {
            let mut questions =
                record.notes.iter().flat_map(|list| list.iter()).map(|note| store.facts.question(*note));
            questions.any(|question| matches!(question, Question::Accepted(what) if accept::fits(&line.accept, what)))
        };
        let resting: Vec<&(Rc<Record>, bool)> = records.iter().filter(|(record, _)| rests_on(record)).collect();
        let why = match answers::ask(line, &root, &variables) {
            Ok(again) if again == digest => {
                // The store notes it as the records have it, with the key.
                held.insert(engine.world().answer_digest(digest)?);
                None
            }
            Ok(_) => Some("another answer after the last unit".to_owned()),
            Err(why) => Some(format!("no answer after the last unit: {why}")),
        };
        if let Some(why) = why {
            let why = format!("{}: {why}", line.program());
            let ran: Vec<&Rc<Record>> =
                resting.iter().filter(|(_, is_new)| *is_new).map(|(record, _)| record).collect();
            for record in &ran {
                store.withdraw(&Withdrawal::Record { id: record.first().to_owned(), why: why.clone() })?;
            }
            told.push(format!(
                "{why}, so the {} records of this run that rest on \"{}\" are withdrawn",
                ran.len(),
                line.accept
            ));
        }
        counts.push(format!("{} units {}", resting.len(), line.says));
    }
    told.extend(counts);
    // Only now does a record of this run that rests on one of these answers hold for another run.
    if let Some(run) = engine.maker().by.get(answers::RUN).filter(|_| !held.is_empty()) {
        store.confirm(run, &held)?;
    }
    Ok(told)
}

/// For each unit that makes others, the text that the plug-in gave beside them.
fn report_lines(lines: &[(String, String)]) {
    for (unit, text) in lines {
        println!("units     {unit}: {text}");
    }
}

/// Names each accept that took nothing while a text began with it: it was meant for a beginning, which needs a `*`.
fn tell_unfit() {
    for (one, what) in accept::unfit() {
        eprintln!("{}", accept::unfit_line(&one, &what));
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
    let mut engine = Engine::new(world, store, Some(&mut plugin), options.maker())?;
    if options.is_forced {
        engine.force_all();
    }
    let now = status(&mut engine, &options.units)?;
    engine.keep_digests();
    for path in engine.held_open() {
        println!(
            "open      {}: somebody has it open for writing, so each run reads it. What they write through memory while a \
             unit runs, and take back before it ends, nobody sees",
            path.strip_prefix(&options.root).unwrap_or(&path).display()
        );
    }
    for (unit, now) in now {
        match now {
            Now::Holds(by) => println!("holds     {unit}: {}", seen(by)),
            Now::Restores(by, outputs) => println!("restores  {unit}: {} ({})", outputs.join(", "), seen(by)),
            Now::Runs(why) => println!("runs      {unit}: {}", because(&why)),
            Now::Waits(need) => println!("waits     {unit}: it needs {need}"),
            Now::Unknown => println!("unknown   {unit}: it rests on the load of the project, which only a run starts"),
            Now::Unplaced(unplaced) => println!("fails     {unit}: {unplaced}"),
        }
    }
    note_counts(&engine);
    drop(engine);
    let ended = plugin.end();
    tell_unfit();
    ended
}

/// Changes what only the plug-in itself read.
fn check_beside(options: &Options) -> Result<bool> {
    if !options.is_watched || !options.watch.accepted.iter().any(|one| one == PLUG_IN) {
        return Err(Error::new("--beside needs --watch and --accept plug-in: without them all that is seen counts"));
    }
    let (_, _, _lock) = enter(options)?;
    let (mut open, mut start) =
        (|| open(options, Store::open_to_run), |world: &World, store: &mut Store| start(options, world, store));
    let report = change_what_the_plug_in_read(&mut open, &mut start, &options.maker(), options.beside, options.jobs)?;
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
    let (new_world, mut new_store) = open(&anew, Store::open_to_run)?;
    let mut plugin = start(&there, &world, &mut moved_store)?;
    let mut new_plugin = start(&anew, &new_world, &mut new_store)?;
    let mut moved = Engine::new(world, moved_store, Some(&mut plugin), options.maker())?;
    let mut fresh = Engine::new(new_world, new_store, Some(&mut new_plugin), options.maker())?;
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
    let mut engine = Engine::new(world, store, Some(&mut plugin), options.maker())?;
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
    {
        let _span = profile::Span::new(profile::Class::Free);
        drop(engine);
    }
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
    let (_, store) = open(options, Store::open)?;
    for record in options.units.iter().flat_map(|unit| store.records(unit)) {
        let (asked, carried) = record.asked_and_carried();
        let facts = |lists: &[Notes]| -> Value {
            let notes = lists.iter().flat_map(|list| list.iter()).map(|note| store.facts.notes.get(*note));
            notes.map(|note| json!([store.facts.questions.get(note.question), &note.answer])).collect()
        };
        let mut shown = json!({
            "id": record.first(), "unit": record.unit, "at_ms": record.at_ms, "took_ms": record.took_ms,
            "by": record.maker.by, "plugin": [record.maker.plugin, record.maker.version], "ended": record.ended,
            "complete": record.complete, "observed_by": record.observed_by,
            "never_compared": never_compared(record.observed_by),
            "outputs": record.outputs,
            "asked": facts(asked),
        });
        if !carried.is_empty() {
            let lists = record.carried.iter().zip(carried);
            let notes = lists.flat_map(|(runs, list)| list.iter().map(move |note| (runs, *note)));
            let shown_as = |(runs, note)| {
                let note = store.facts.notes.get(note);
                json!([store.facts.questions.get(note.question), &note.answer, runs])
            };
            shown["carried"] = notes.map(shown_as).collect();
        }
        println!("{shown}");
    }
    Ok(())
}

/// The texts of `--by` with which records were made, for each unit.
type MadeBy = BTreeMap<String, BTreeMap<String, String>>;

fn report(
    ends: &BTreeMap<String, End>,
    made_by: &MadeBy,
    words: &BTreeMap<String, String>,
    given: &BTreeMap<String, String>,
) {
    for (unit, end) in ends {
        // Where the record was made with another text for a name given now, that text: nothing runs for it.
        let by = made_by.get(unit);
        let then = given.iter().filter_map(|(name, now)| {
            let then = by?.get(name).filter(|then| *then != now)?;
            Some(format!("{name}={then}"))
        });
        let then: Vec<String> = then.collect();
        let from = if then.is_empty() { String::new() } else { format!("from {}: ", then.join(", ")) };
        let named = words.get(unit).map_or_else(|| unit.clone(), |word| format!("{unit} ({word})"));
        println!("{}", line(&named, end, &from));
    }
}

fn serve(options: &Options) -> Result<()> {
    let (world, mut store, _lock) = enter(options)?;
    let (from, to) = (std::io::stdin(), std::io::stdout().lock());
    if options.plugin.is_empty() {
        let mut engine = Engine::new(world, store, None, options.maker())?;
        let served = host::serve(&mut engine, from, to);
        tell_clocks(&engine);
        return served;
    }
    let mut plugin = start(options, &world, &mut store)?;
    let plugged: &mut dyn Plugin = &mut plugin;
    let mut engine = Engine::new(world, store, Some(plugged), options.maker())?;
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
    let (_, store) = open(options, Store::open)?;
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
    let (_, mut store) = open(options, Store::open)?;
    if options.drop_refused {
        store.drop_refused()?;
    }
    let collected = store.collect(Duration::from_secs(options.days * 24 * 60 * 60), store::LOOKED_AT)?;
    println!("removed {} files of records and {} objects", collected.records, collected.objects);
    Ok(())
}

fn main() -> ExitCode {
    let began = Instant::now();
    profile::begin();
    // Nobody else has a file open in this process.
    apart::set(Opens::Here);
    let mut given = std::env::args_os().skip(1);
    let command = given.next();
    let command = command.as_deref().and_then(|command| command.to_str());
    let done = options(given).and_then(|mut options| {
        if options.answers.is_some() {
            if !matches!(command, Some("run" | "status" | "check")) {
                return Err(Error::new("--answers is for run, status and check"));
            }
            ask_first(&mut options)?;
        }
        match command {
            Some("run") => run(&options).map(|good| u8::from(!good)),
            Some("status") => say_status(&options).map(|()| 0),
            Some("check") => check(&options).map(|good| u8::from(!good)),
            Some("show") => show(&options).map(|()| 0),
            Some("host") => serve(&options).map(|()| 0),
            Some("withdraw") => withdraw(&options).map(|()| 0),
            Some("collect") => collect(&options).map(|()| 0),
            Some("version") => {
                println!("incremental-engine {}", incremental::COMMIT);
                Ok(0)
            }
            _ => Err(Error::new(USAGE)),
        }
    });
    if profile::is_on() {
        profile::write(began);
    }
    match done {
        Ok(code) => ExitCode::from(code),
        Err(error) => {
            eprintln!("incremental: {error}");
            ExitCode::from(2)
        }
    }
}
