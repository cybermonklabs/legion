//! Random runs with `collect` between them, of units that rest on no earlier run (`older` 0). After each run, and at each
//! moment of a collection, the files that the engine leaves in `out` are those that runs from nothing leave there: one output of
//! each unit, with what it reads now.
//!
//! One case is known, and counted apart: a unit whose results lie at two places leaves the file of one beside the other where
//! the result of the other is put back and no record that the engine reads names the first place any more (`of_others` in the
//! engine knows only those records). Every other difference fails the test.
//!
//! Some runs miss a change: a unit beside changed what the run read after it read it. Such a run writes what no fresh run
//! writes, and its record says that it is complete. A later file states that record anew as not complete, as the engine does
//! ([`strike`]). Then the next run starts the unit again, and no moment of a collection may bring the complete record back.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::file::write_records;
use incremental::message::{Answer, Asked, Complete, Full, Given, Kept, Question, Ran};
use incremental::store::{LOOKED_AT, Maker, Record, Store};
use incremental::world::World;
use serde_json::{Value, json};
use std::cell::{Cell, RefCell};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::{ErrorKind, Read};
use std::os::fd::{AsRawFd, FromRawFd};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::rc::Rc;
use std::time::{Duration, SystemTime};

const HOUR: u64 = 60 * 60;
const DAY: u64 = 24 * HOUR;
const INPUTS: [&str; 4] = ["a", "b", "c", "d"];
const PLACES: [&str; 2] = ["x", "y"];
/// What is answered for all to what `u0` and `u2` ask, so that their records are stated anew when it changes.
const FOR_ALL: [&str; 3] = ["x", "x y", "x z"];
const VERSIONS: [&str; 2] = ["1", "2"];
/// How long ago a file of records was used last.
const AGES: [u64; 5] = [0, 30 * HOUR, 60 * HOUR, 10 * DAY, 40 * DAY];
/// Enough for a unit to have more records than a decision reads ([`LOOKED_AT`]) in some histories.
const STEPS: usize = 60;
const UNITS: [&str; 5] = ["u0", "u1", "u2", "u3", "w"];
/// What a run that missed a change writes in place of the texts that it read.
const MISSED: &str = "missed a change";

/// A small generator of numbers that is the same in each run.
struct Dice(u64);

impl Dice {
    fn roll(&mut self, sides: usize) -> usize {
        self.0 = self.0.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
        usize::try_from((self.0 >> 33) % u64::try_from(sides).unwrap()).unwrap()
    }
}

/// A world of the project: the text of each input; for each of `u0` to `u3` which inputs it reads (a mask) and at which place
/// it puts its output; what is answered for all; and the version of the plug-in. `u0` and `u1` keep their output at one
/// place, as nearly every stage of a pipeline does; `u2` and `u3` move it.
#[derive(Clone, Copy, Debug, PartialEq)]
struct Inputs {
    texts: [usize; 4],
    reads: [usize; 4],
    places: [usize; 4],
    all: usize,
    version: usize,
}

impl Inputs {
    const FIRST: Self = Self { texts: [0; 4], reads: [1, 2, 4, 8], places: [0; 4], all: 0, version: 0 };

    /// The same world with one thing changed.
    fn edited(mut self, roll: &dyn Fn(usize) -> usize) -> Self {
        match roll(6) {
            0..=2 => self.texts[roll(4)] = roll(3),
            3 => self.reads[roll(4)] = 1 + roll(15),
            4 => {
                let unit = 2 + roll(2);
                self.places[unit] = 1 - self.places[unit];
            }
            _ if roll(2) == 0 => self.all = roll(3),
            _ => self.version = usize::from(roll(4) == 0),
        }
        self
    }

    /// The inputs that a unit reads, with their places in [`INPUTS`].
    fn read_by(&self, unit: usize) -> Vec<(usize, &'static str)> {
        INPUTS.iter().copied().enumerate().filter(|(place, _)| self.reads[unit] & (1 << place) != 0).collect()
    }

    /// Puts it on the disk, `out` aside.
    fn set(&self, scratch: &Scratch) {
        for (name, text) in INPUTS.iter().zip(self.texts) {
            scratch.write(&format!("in/{name}"), &text.to_string());
        }
        for unit in 0..4 {
            let letters: String = self.read_by(unit).into_iter().map(|(_, name)| name).collect();
            scratch.write(&format!("cfg/u{unit}"), &format!("{letters} {}", PLACES[self.places[unit]]));
        }
    }

    /// What runs from nothing leave in `out`, each file by its path.
    fn fresh(&self) -> BTreeMap<String, String> {
        let mut all = BTreeMap::new();
        for unit in 0..4 {
            let read = self.read_by(unit);
            let letters: String = read.iter().map(|(_, name)| *name).collect();
            let texts: Vec<String> = read.iter().map(|(place, _)| self.texts[*place].to_string()).collect();
            let path = format!("out/u{unit}/{}", PLACES[self.places[unit]]);
            all.insert(path, made_of(&format!("u{unit}"), &letters, &texts));
        }
        let of_u0 = format!("w: {}", all["out/u0/x"]);
        all.insert("out/w/x".to_owned(), of_u0);
        all
    }
}

/// What a unit writes, with the letters and the texts of the inputs that it read.
fn made_of(unit: &str, letters: &str, texts: &[String]) -> String {
    format!("{unit} {letters}: {}", texts.join(" "))
}

/// A run of a unit. It takes away all that it put in `out/UNIT` before, and writes one output there, at the place that its
/// script names, with the texts that it read. `w` writes what it read of the output of `u0`. Each file that a run writes is
/// noted with its text. Where `skips` says so, the run says that it skipped a part, so its record is not complete. Where
/// `misses` names the unit, its run misses a change: it writes [`MISSED`] in place of the texts, says that it is complete, and
/// takes the name out of `misses`.
fn run(
    scratch: &Scratch,
    made: &RefCell<BTreeSet<(String, String)>>,
    skips: &Cell<bool>,
    misses: &Cell<Option<&'static str>>,
    name: &str,
) -> Ran {
    let dir = scratch.path(&format!("out/{name}"));
    if dir.exists() {
        fs::remove_dir_all(&dir).unwrap();
    }
    let (asked, path, text) = if name == "w" {
        let from = "out/u0/x";
        let text = fs::read_to_string(scratch.path(from)).unwrap_or_default();
        (vec![Asked::Alone(file(from))], "out/w/x".to_owned(), format!("w: {text}"))
    } else {
        let script = format!("cfg/{name}");
        let said = scratch.read(&script);
        let (letters, place) = said.split_once(' ').unwrap();
        let mut asked = vec![Asked::Alone(file(&script))];
        let mut texts = Vec::new();
        for letter in letters.chars() {
            let input = format!("in/{letter}");
            texts.push(scratch.read(&input));
            asked.push(Asked::Alone(file(&input)));
        }
        if name == "u0" || name == "u2" {
            asked.push(got(own("who gives", "C"), "x"));
        }
        let text = if misses.get() == Some(name) {
            misses.set(None);
            format!("{name} {letters}: {MISSED}")
        } else {
            made_of(name, letters, &texts)
        };
        (asked, format!("out/{name}/{place}"), text)
    };
    scratch.write(&path, &text);
    made.borrow_mut().insert((path.clone(), text));
    let ran = with_path(done(name, asked), "out", &path);
    if skips.get() { Ran { complete: Complete::No("it skipped a part".into()), ..ran } } else { ran }
}

/// The units; `u0` and `u2` have an asker that answers for itself what is also answered for all.
fn units() -> Value {
    let point = own("view", "A");
    json!([
        {"unit": "u0", "asker": "A", "standpoint": point.clone()},
        {"unit": "u1"},
        {"unit": "u2", "asker": "A", "standpoint": point},
        {"unit": "u3"},
        needs("w", &["u0"]),
    ])
}

fn answers(units: &Value, all: &str, asker: Option<&str>, asked: &Question) -> Given {
    match asked {
        Question::Units(None) => value(units.clone()),
        Question::Own(kind, _) if kind == "view" => steady("x"),
        Question::Own(..) if asker.is_none() => {
            let (answer, rests_on) = (Some(Answer::Found(all.to_owned())), vec![Question::Made(())]);
            Given::Full(Full { answer, by_asker: true, rests_on, complete: Complete::Yes, ..full() })
        }
        Question::Own(..) => steady("x"),
        _ => yes(asked),
    }
}

/// What lies in `out`, each file by its path, with its text.
fn on_disk(scratch: &Scratch) -> BTreeMap<String, String> {
    let (out, mut all) = (scratch.path("out"), BTreeMap::new());
    for unit in names(&out) {
        let dir = out.join(&unit);
        if !dir.is_dir() {
            all.insert(format!("out/{unit}"), "(not a directory)".to_owned());
            continue;
        }
        for name in names(&dir) {
            let text = fs::read_to_string(dir.join(&name)).unwrap_or_else(|_| "(no text)".to_owned());
            all.insert(format!("out/{unit}/{name}"), text);
        }
    }
    all
}

/// How what lies in `out` stands to what runs from nothing leave there. `Ok` with the files that are left of results of the
/// same unit at another place, as a run of it wrote them (the known case), or `Err` with all else that is different.
fn compare(
    disk: &BTreeMap<String, String>,
    fresh: &BTreeMap<String, String>,
    made: &BTreeSet<(String, String)>,
) -> Result<Vec<String>, String> {
    let mut wrong = Vec::new();
    for (path, text) in fresh {
        match disk.get(path) {
            Some(there) if there == text => {}
            Some(there) => wrong.push(format!("{path} has {there:?}, and a fresh run writes {text:?}")),
            None => wrong.push(format!("{path} is not there")),
        }
    }
    let dir_of = |path: &str| path.rsplit_once('/').map(|(dir, _)| dir.to_owned());
    let mut left = Vec::new();
    for (path, text) in disk.iter().filter(|(path, _)| !fresh.contains_key(*path)) {
        let is_of_unit = fresh.keys().any(|one| dir_of(one) == dir_of(path));
        if is_of_unit && made.contains(&(path.clone(), text.clone())) {
            left.push(path.clone());
        } else {
            wrong.push(format!("{path} has {text:?}, and no fresh run writes it"));
        }
    }
    if wrong.is_empty() { Ok(left) } else { Err(wrong.join("; ")) }
}

#[derive(Clone, Copy, Debug, PartialEq)]
enum Mode {
    /// No collection, and more runs than a decision reads records.
    NoCollect,
    /// `collect` with the age 0, which takes all records.
    AgeZero,
    /// `collect` with an age of 30 days and so many newest records; `pivot gc` keeps 100.
    Newest(usize),
    /// The control: a record that a newer one rests on is taken away by hand ([`by_hand`]).
    ByHand,
}

const MODES: [Mode; 8] = [
    Mode::NoCollect,
    Mode::AgeZero,
    Mode::Newest(1),
    Mode::Newest(2),
    Mode::Newest(3),
    Mode::Newest(16),
    Mode::Newest(100),
    Mode::ByHand,
];

/// What histories found.
#[derive(Debug, Default)]
struct Tally {
    seeds: usize,
    drives: usize,
    /// Moments of collections at which all units were settled.
    states: usize,
    kept: usize,
    restored: usize,
    ran: usize,
    /// Records stated anew, counted after each run.
    stated_anew: usize,
    /// Units with more records than a decision reads, counted after each run.
    beyond: usize,
    collections: usize,
    /// Files of records that collections took away.
    gone: usize,
    /// Files of records that collections wrote.
    anew: usize,
    /// Files of records taken away by hand.
    by_hand: usize,
    /// Steps with two engines at once.
    at_once: usize,
    /// Records of runs that missed a change, stated anew as not complete.
    struck: usize,
    leftover: BTreeSet<u64>,
    other: BTreeSet<u64>,
    first_leftover: Vec<String>,
    first_other: Vec<String>,
}

impl Tally {
    fn judge(
        &mut self,
        seed: u64,
        what: &str,
        ends: &BTreeMap<String, End>,
        scratch: &Scratch,
        fresh: &BTreeMap<String, String>,
        made: &BTreeSet<(String, String)>,
    ) {
        for end in ends.values() {
            match end {
                End::Kept(_) => self.kept += 1,
                End::Restored(_) => self.restored += 1,
                End::Ran(..) => self.ran += 1,
                _ => {}
            }
        }
        match compare(&on_disk(scratch), fresh, made) {
            Ok(left) if left.is_empty() => {}
            Ok(left) => {
                self.leftover.insert(seed);
                if self.first_leftover.len() < 3 {
                    self.first_leftover.push(format!("seed {seed}, {what}: {left:?} left; ends {ends:?}"));
                }
            }
            Err(why) => {
                self.other.insert(seed);
                if self.first_other.len() < 6 {
                    self.first_other.push(format!("seed {seed}, {what}: {why}; ends {ends:?}"));
                }
            }
        }
    }

    fn add(&mut self, other: Self) {
        let numbers = [
            (&mut self.seeds, other.seeds),
            (&mut self.drives, other.drives),
            (&mut self.states, other.states),
            (&mut self.kept, other.kept),
            (&mut self.restored, other.restored),
            (&mut self.ran, other.ran),
            (&mut self.stated_anew, other.stated_anew),
            (&mut self.beyond, other.beyond),
            (&mut self.collections, other.collections),
            (&mut self.gone, other.gone),
            (&mut self.anew, other.anew),
            (&mut self.by_hand, other.by_hand),
            (&mut self.at_once, other.at_once),
            (&mut self.struck, other.struck),
        ];
        numbers.into_iter().for_each(|(sum, one)| *sum += one);
        self.leftover.extend(other.leftover);
        self.other.extend(other.other);
        self.first_leftover
            .extend(other.first_leftover.into_iter().take(3usize.saturating_sub(self.first_leftover.len())));
        self.first_other.extend(other.first_other.into_iter().take(6usize.saturating_sub(self.first_other.len())));
    }
}

/// The project of one history, with what the plug-in reads.
struct Lab<'s> {
    scratch: &'s Scratch,
    all: &'s Cell<usize>,
    made: &'s RefCell<BTreeSet<(String, String)>>,
}

impl Lab<'_> {
    fn set(&self, world: &Inputs, plugin: &mut Closures) {
        world.set(self.scratch);
        self.all.set(world.all);
        plugin.version = VERSIONS[world.version];
    }

    /// Beside the project and its store.
    fn aside(&self, name: &str) -> PathBuf {
        self.scratch.store_dir().with_file_name(name)
    }

    /// Settles all units with a copy of this store, in this world, with `out` as it is or emptied, and judges what lies in `out`
    /// then. The project and the store are as before afterwards.
    #[allow(clippy::too_many_arguments)]
    fn check(
        &self,
        store: &Path,
        world: &Inputs,
        emptied: bool,
        plugin: &mut Closures,
        seed: u64,
        what: &str,
        tally: &mut Tally,
    ) {
        let (out, saved, copy) = (self.scratch.path("out"), self.aside("saved"), self.aside("copy"));
        self.set(world, plugin);
        copy_dir(&out, &saved);
        copy_dir(store, &copy);
        if emptied {
            empty(&out);
        }
        let ends = {
            let store = Store::open(&copy).unwrap();
            let mut engine =
                Engine::new(World::new(self.scratch.path("")), store, Some(&mut *plugin), Maker::default()).unwrap();
            drive(&mut engine, &[], 4).unwrap()
        };
        tally.states += 1;
        tally.judge(seed, what, &ends, self.scratch, &world.fresh(), &self.made.borrow());
        fs::remove_dir_all(&out).unwrap();
        fs::rename(&saved, &out).unwrap();
        fs::remove_dir_all(&copy).unwrap();
    }
}

fn empty(dir: &Path) {
    fs::remove_dir_all(dir).unwrap();
    fs::create_dir_all(dir).unwrap();
}

fn copy_dir(from: &Path, to: &Path) {
    assert!(Command::new("cp").arg("-a").args([from, to]).status().unwrap().success());
}

fn files(scratch: &Scratch, part: &str) -> Vec<PathBuf> {
    let dir = scratch.store_dir().join(part);
    names(&dir).iter().map(|name| dir.join(name)).collect()
}

fn ago(file: &Path, seconds: u64) {
    let then = SystemTime::now() - Duration::from_secs(seconds);
    fs::File::options().append(true).open(file).unwrap().set_modified(then).unwrap();
}

/// Does the work, and gives each file that came into the records of the store or went out of them meanwhile, in turn: true for
/// one that came.
fn steps(scratch: &Scratch, work: impl FnOnce()) -> Vec<(bool, String)> {
    let text = std::ffi::CString::new(scratch.store_dir().join("records").to_str().unwrap()).unwrap();
    // SAFETY: it takes no memory of this process.
    let events = unsafe { libc::inotify_init1(libc::IN_CLOEXEC | libc::IN_NONBLOCK) };
    assert!(events >= 0);
    // SAFETY: nobody else has this descriptor.
    let mut events = unsafe { fs::File::from_raw_fd(events) };
    let kinds = libc::IN_DELETE | libc::IN_MOVED_TO | libc::IN_CREATE;
    // SAFETY: the text ends with its zero and lives until the call returns.
    assert!(unsafe { libc::inotify_add_watch(events.as_raw_fd(), text.as_ptr(), kinds) } >= 0);
    work();
    let mut told = [0; 1 << 16];
    let length = match events.read(&mut told) {
        Err(error) if error.kind() == ErrorKind::WouldBlock => 0,
        length => length.unwrap(),
    };
    // Each event is four numbers, the second says its kind and the last how long the name after it is, with zeros at its end.
    let (mut rest, mut steps) = (&told[..length], Vec::new());
    while let Some((head, after)) = rest.split_at_checked(size_of::<libc::inotify_event>()) {
        let number = |place: usize| u32::from_ne_bytes(head[4 * place..][..4].try_into().unwrap());
        let (named, next) = after.split_at(number(3) as usize);
        let name = named.iter().copied().take_while(|byte| *byte != 0).collect();
        steps.push((number(1) & libc::IN_DELETE == 0, String::from_utf8(name).unwrap()));
        rest = next;
    }
    steps
}

/// The path of the output that a record names.
fn output_of(record: &Record) -> Option<String> {
    record.outputs.values().find_map(|kept| match kept {
        Kept::Path(below, _) => Some(below.path.clone()),
        Kept::Text(_) => None,
    })
}

/// The control: takes away by hand the file of a record of `u2` or `u3` that names the output that lies on the disk, where a
/// newer record of the unit has the other place. When that one is put back, the file on the disk is no output of any record
/// that the engine reads. Gives how many files went.
fn by_hand(scratch: &Scratch) -> usize {
    let mut goes = None;
    let store = scratch.store();
    for unit in ["u2", "u3"] {
        let all: Vec<&Record> = store.records(unit).iter().chain(store.older(unit)).map(|record| &**record).collect();
        let file_of = |record: &Record| record.id.split(':').next().unwrap().to_owned();
        for (at, old) in all.iter().enumerate() {
            let Some(path) = output_of(old).filter(|path| scratch.path(path).exists()) else { continue };
            let elsewhere = |newer: &&&Record| {
                output_of(newer).is_some_and(|other| other != path) && file_of(newer) != file_of(old)
            };
            if goes.is_none() && all[..at].iter().any(|newer| elsewhere(&newer)) {
                goes = Some(file_of(old));
            }
        }
    }
    drop(store);
    goes.map_or(0, |name| {
        fs::remove_file(scratch.store_dir().join("records").join(name)).unwrap();
        1
    })
}

/// A unit beside changed what the runs of this unit since `since` (milliseconds) read, after they read it. A later file states
/// each of their records that says it is complete anew as not complete, as the engine does. Gives how many it struck.
fn strike(scratch: &Scratch, unit: &str, since: u64) -> usize {
    let store = scratch.store();
    let complete = Complete::No("another unit changed what it read".into());
    let again = |record: &Rc<Record>| Record {
        id: String::new(),
        of: Some(record.first().to_owned()),
        complete: complete.clone(),
        ..Record::clone(record)
    };
    let of_run = |record: &&Rc<Record>| record.at_ms >= since && !matches!(record.complete, Complete::No(_));
    let struck: Vec<Record> = store.records(unit).iter().filter(of_run).map(again).collect();
    let newest = UNITS.iter().filter_map(|unit| store.records(unit).first().map(|record| record.at_ms)).max();
    let Some((first, newest)) = struck.first().zip(newest) else { return 0 };
    let (name, bytes) = write_records(&store.facts, &first.maker, newest + 1, &struck);
    drop(store);
    fs::write(scratch.store_dir().join("records").join(name), bytes).unwrap();
    struck.len()
}

fn now_ms() -> u64 {
    u64::try_from(SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap().as_millis()).unwrap()
}

/// One history of [`STEPS`] steps. Each step goes back to an earlier world (one time in three) or changes one thing, takes
/// `out` away sometimes, settles all units and judges `out`. Then the files of records get random ages, and in some steps a
/// collection comes, by the mode: at each moment of it all units are settled with a copy of the store, in the world of now and
/// in an earlier one, and in one in which a run missed a change, where there was one. Which unit misses a change, and that
/// third world, come from dice of their own, so the other dice give the same history as without them.
fn history(seed: u64, mode: Mode) -> Tally {
    let mut tally = Tally { seeds: 1, ..Tally::default() };
    let dice = RefCell::new(Dice(seed));
    let roll = |sides: usize| dice.borrow_mut().roll(sides);
    // The first numbers of near seeds are alike.
    (0..5).for_each(|_| assert!(roll(2) < 2));
    let scratch = Scratch::new();
    let (all, made, skips) = (Cell::new(0), RefCell::new(BTreeSet::new()), Cell::new(false));
    let (misses, missing, mut struck) = (Cell::new(None), RefCell::new(Dice(seed ^ 0x5eed_5717)), Vec::new());
    let lab = Lab { scratch: &scratch, all: &all, made: &made };
    let units = units();
    let answer = |asker: Option<&str>, asked: &Question| answers(&units, FOR_ALL[all.get()], asker, asked);
    let mut plugin = Closures::new(Vec::new(), answer, |name: &str| run(&scratch, &made, &skips, &misses, name));
    plugin.root = Some(scratch.path(""));
    fs::create_dir_all(scratch.path("out")).unwrap();
    let (mut world, mut past) = (Inputs::FIRST, Vec::new());
    for step in 0..STEPS {
        world = match past.len() {
            0 => world,
            len if roll(3) == 0 => past[roll(len)],
            _ => world.edited(&roll),
        };
        lab.set(&world, &mut plugin);
        if roll(4) == 0 {
            empty(&scratch.path("out"));
        }
        if roll(6) == 0 {
            // Two engines at once: neither knows what the other one's run asked, and their records can have one millisecond.
            let unit = UNITS[roll(4)].to_owned();
            for store in [scratch.store(), scratch.store()] {
                let mut engine =
                    Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
                engine.force(vec![unit.clone()]);
                drive(&mut engine, &[], 1).unwrap();
            }
            tally.at_once += 1;
        }
        skips.set(roll(6) == 0);
        let aims = missing.borrow_mut().roll(6) == 0;
        let aimed = aims.then(|| UNITS[missing.borrow_mut().roll(4)]).filter(|_| !skips.get());
        misses.set(aimed);
        let since = now_ms();
        let mut ends = scratch.drive(&mut plugin);
        skips.set(false);
        tally.drives += 1;
        if let Some(unit) = aimed.filter(|_| misses.take().is_none()) {
            // Where the engine said already that the run is not complete, nothing is struck, and it starts again all the same.
            let count = strike(&scratch, unit, since);
            tally.struck += count;
            if count > 0 {
                struck.push(world);
            }
            ends = scratch.drive(&mut plugin);
            tally.drives += 1;
        }
        tally.judge(seed, &format!("{mode:?}, step {step}, its run"), &ends, &scratch, &world.fresh(), &made.borrow());
        past.push(world);
        let store = scratch.store();
        for unit in UNITS {
            let records: Vec<&Record> =
                store.records(unit).iter().chain(store.older(unit)).map(|record| &**record).collect();
            tally.beyond += usize::from(records.len() > LOOKED_AT);
            tally.stated_anew += records.iter().filter(|record| record.of.is_some()).count();
        }
        drop(store);
        for file in files(&scratch, "records") {
            ago(&file, AGES[roll(5)]);
        }
        let (age, newest) = match mode {
            Mode::NoCollect => continue,
            Mode::ByHand => {
                if roll(2) == 0 {
                    tally.by_hand += by_hand(&scratch);
                }
                continue;
            }
            _ if roll(2) == 0 => continue,
            Mode::AgeZero => (0, 1 + roll(3)),
            Mode::Newest(newest) => (30 * DAY, newest),
        };
        let state = lab.aside("state");
        copy_dir(&scratch.store_dir(), &state);
        let events = steps(&scratch, || {
            tally.gone += scratch.store().collect(Duration::from_secs(age), newest).unwrap().records;
        });
        tally.collections += 1;
        let earlier = past[roll(past.len())];
        let then = (!struck.is_empty()).then(|| struck[missing.borrow_mut().roll(struck.len())]);
        let what = |moment: String| format!("{mode:?}, step {step}, collect({age} s, {newest}) {moment}");
        let emptied = |place: usize| if place < 2 { roll(2) == 0 } else { missing.borrow_mut().roll(2) == 0 };
        for (count, (comes, name)) in events.iter().enumerate() {
            let (place, from) = (state.join("records").join(name), scratch.store_dir().join("records").join(name));
            if *comes {
                tally.anew += 1;
                if from.exists() {
                    fs::copy(&from, &place).unwrap();
                }
            } else if place.exists() {
                fs::remove_file(&place).unwrap();
            }
            for (place, one) in [world, earlier].into_iter().chain(then).enumerate() {
                lab.check(
                    &state,
                    &one,
                    emptied(place),
                    &mut plugin,
                    seed,
                    &what(format!("after {} steps", count + 1)),
                    &mut tally,
                );
            }
        }
        for (place, one) in [world, earlier].into_iter().chain(then).enumerate() {
            lab.check(
                &scratch.store_dir(),
                &one,
                emptied(place),
                &mut plugin,
                seed,
                &what("at its end".to_owned()),
                &mut tally,
            );
        }
        fs::remove_dir_all(&state).unwrap();
        lab.set(&world, &mut plugin);
    }
    tally
}

/// The known case alone: `u2` put its output at `y`, then at `x`, and then the result with `y` is put back, and its file lies on
/// the disk. A collection that keeps one record takes that of `y`. When the result with `x` is put back, `y` stays. The
/// comparison counts that as the known case and as nothing else.
#[test]
fn a_file_whose_record_went_is_the_known_case() {
    let scratch = Scratch::new();
    let (all, made, skips) = (Cell::new(0), RefCell::new(BTreeSet::new()), Cell::new(false));
    let lab = Lab { scratch: &scratch, all: &all, made: &made };
    let units = units();
    let answer = |asker: Option<&str>, asked: &Question| answers(&units, FOR_ALL[all.get()], asker, asked);
    let misses = Cell::new(None);
    let mut plugin = Closures::new(Vec::new(), answer, |name: &str| run(&scratch, &made, &skips, &misses, name));
    plugin.root = Some(scratch.path(""));
    fs::create_dir_all(scratch.path("out")).unwrap();
    let at = |place: usize| Inputs { places: [0, 0, place, 0], ..Inputs::FIRST };
    for place in [1, 0, 1] {
        lab.set(&at(place), &mut plugin);
        scratch.drive(&mut plugin);
        assert_eq!(compare(&on_disk(&scratch), &at(place).fresh(), &made.borrow()), Ok(Vec::new()));
    }
    scratch.store().collect(Duration::from_secs(30 * DAY), 1).unwrap();
    lab.set(&at(0), &mut plugin);
    let ends = scratch.drive(&mut plugin);
    assert_eq!(ends["u2"], RESTORED);
    assert_eq!(compare(&on_disk(&scratch), &at(0).fresh(), &made.borrow()), Ok(vec!["out/u2/y".to_owned()]));
}

/// Seeds 52 and 71 of the random test of `collect` for all `older` (with `newest` 16, records from behind the 16 newest came
/// into view there), first, with `newest` 16 and 100. The seed is only a number here: these histories are of this test.
const FIRST_SCENES: [(u64, Mode); 4] =
    [(52, Mode::Newest(16)), (71, Mode::Newest(16)), (52, Mode::Newest(100)), (71, Mode::Newest(100))];

/// The histories of [`history`]: [`FIRST_SCENES`], then `COLLECTED_SEEDS` seeds (64 where it is not set), each mode as often as
/// the others.
#[test]
fn what_lies_on_the_disk_after_collect_is_what_runs_from_nothing_leave() {
    let seeds: u64 = std::env::var("COLLECTED_SEEDS").ok().and_then(|seeds| seeds.parse().ok()).unwrap_or(64);
    let mode_of = |seed: u64| MODES[usize::try_from(seed).unwrap() % MODES.len()];
    let work: Vec<(u64, Mode)> = FIRST_SCENES.into_iter().chain((0..seeds).map(|seed| (seed, mode_of(seed)))).collect();
    let lanes = 8;
    let all: Vec<(usize, Mode, Tally)> = std::thread::scope(|scope| {
        let work = &work;
        let lanes: Vec<_> = (0..lanes)
            .map(|lane| {
                scope.spawn(move || {
                    let mine = work.iter().enumerate().skip(lane).step_by(lanes);
                    mine.map(|(place, (seed, mode))| (place, *mode, history(*seed, *mode))).collect::<Vec<_>>()
                })
            })
            .collect();
        lanes.into_iter().flat_map(|lane| lane.join().unwrap()).collect()
    });
    for (place, mode, tally) in all.iter().filter(|(place, ..)| *place < FIRST_SCENES.len()) {
        let seed = work[*place].0;
        println!(
            "first scene, seed {seed}, {mode:?}: {} runs, {} moments of {} collections ({} files gone), {} beyond {LOOKED_AT}; \
             KNOWN CASE {}, OTHER {}",
            tally.drives,
            tally.states,
            tally.collections,
            tally.gone,
            tally.beyond,
            !tally.leftover.is_empty(),
            !tally.other.is_empty(),
        );
        tally.first_leftover.iter().chain(&tally.first_other).for_each(|line| println!("    {line}"));
    }
    let all = all.into_iter().map(|(_, mode, tally)| (mode, tally));
    let mut of_mode: Vec<(Mode, Tally)> = MODES.iter().map(|mode| (*mode, Tally::default())).collect();
    for (mode, tally) in all {
        of_mode.iter_mut().find(|(one, _)| *one == mode).unwrap().1.add(tally);
    }
    for (mode, tally) in &of_mode {
        let Tally {
            seeds,
            drives,
            states,
            kept,
            restored,
            ran,
            stated_anew,
            beyond,
            collections,
            gone,
            anew,
            by_hand,
            at_once,
            struck,
            ..
        } = tally;
        println!(
            "{mode:?}: {seeds} seeds, {drives} runs, {at_once} with two engines at once, {states} moments of {collections} \
             collections ({gone} files gone, {anew} written), {by_hand} by hand, {struck} struck; ends {kept} kept, {restored} put back, {ran} \
             ran; {stated_anew} stated anew, {beyond} beyond {LOOKED_AT}; KNOWN CASE in {} seeds, OTHER in {} seeds {:?}",
            tally.leftover.len(),
            tally.other.len(),
            tally.other,
        );
        tally.first_leftover.iter().chain(&tally.first_other).for_each(|line| println!("    {line}"));
    }
    let of = |mode: Mode| &of_mode.iter().find(|(one, _)| *one == mode).unwrap().1;
    assert!(!of(Mode::ByHand).leftover.is_empty(), "the control by hand shows no file left, so this can show nothing");
    for (mode, tally) in &of_mode {
        assert!(tally.kept > 0 && tally.restored > 0 && tally.ran > 0, "{mode:?} shows little: {tally:?}");
        if matches!(mode, Mode::AgeZero | Mode::Newest(_)) {
            assert!(tally.gone > 0 && tally.states > 0, "{mode:?} took nothing away: {tally:?}");
        }
    }
    assert!(of(Mode::NoCollect).beyond > 0, "no unit had more than {LOOKED_AT} records");
    assert!(of_mode.iter().any(|(_, tally)| tally.stated_anew > 0), "no record was stated anew");
    assert!(of_mode.iter().all(|(_, tally)| tally.struck > 0), "a mode has no run that missed a change: {of_mode:?}");
    let other: Vec<&String> = of_mode.iter().flat_map(|(_, tally)| &tally.first_other).collect();
    assert!(of_mode.iter().all(|(_, tally)| tally.other.is_empty()), "{other:#?}");
}
