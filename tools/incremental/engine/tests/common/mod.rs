//! A project in a scratch directory, with a plug-in made of closures.
#![allow(missing_docs, dead_code)]

use incremental::Result;
use incremental::clock::{Clock, settle};
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::foreseen::Entry;
use incremental::message::{
    Answer, Asked, Claim, Complete, Do, Ended, Full, Given, Group, Handed, Observer, Output, PutAnswer, Question, Ran,
    ToPut, Two, Unit, Use, Why,
};
use incremental::plugin::{Coming, Event, OutOfDate, OwnName, Plugin, StartsLater, WithoutRun};
use incremental::store::{Maker, Store};
use incremental::world::World;
use serde::Serialize;
use serde_json::{Value, json};
use std::cell::RefCell;
use std::collections::{BTreeMap, BTreeSet, VecDeque};
use std::ffi::OsStr;
use std::fs;
use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::rc::Rc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::{Duration, Instant, SystemTime};

/// A program that a test starts. It gets the few variables that any program needs, as the test has them, and the test names
/// each other one itself. So it does the same in every session, and nothing of a session gets into a store: a session can
/// have a password among its variables.
pub fn program(path: impl AsRef<OsStr>) -> Command {
    let mut program = Command::new(path);
    program.env_clear();
    program
        .envs(["PATH", "HOME", "LANG", "TMPDIR"].into_iter().filter_map(|name| Some((name, std::env::var_os(name)?))));
    program
}

/// The file of a program of this package, by what its `CARGO_BIN_EXE_` says. Cargo says the whole path. Bazel says one from where
/// the test starts, and a link is there.
pub fn program_at(at: &'static str) -> &'static str {
    if Path::new(at).is_absolute() {
        return at;
    }
    fs::canonicalize(at).expect(at).into_os_string().into_string().expect(at).leak()
}

/// The name that a test of this file has in its program: the one of Bazel has more files, each as a module, and the module's name
/// stands before it.
pub fn test_named(test: &str) -> String {
    let modules: Vec<&str> = module_path!().split("::").collect();
    [&modules[1..modules.len() - 1], &[test]].concat().join("::")
}

/// The program of the engine, as [`program`] starts it.
pub fn engine_program() -> Command {
    program(program_at(env!("CARGO_BIN_EXE_incremental-engine")))
}

/// The first bytes of a file, mapped for reading and writing, and the file where it is open beside that.
#[cfg(target_os = "linux")]
pub struct Map(*mut u8, Option<fs::File>);

#[cfg(target_os = "linux")]
pub const PAGE: usize = 4096;

#[cfg(target_os = "linux")]
impl Map {
    /// The file itself is closed. A layered file system does not count such a map where it says who has the file open.
    pub fn new(path: &Path) -> Self {
        let mut map = Self::held(path);
        map.1 = None;
        map
    }

    pub fn held(path: &Path) -> Self {
        let file = fs::File::options().read(true).write(true).open(path).unwrap();
        let rights = libc::PROT_READ | libc::PROT_WRITE;
        let at = unsafe {
            libc::mmap(std::ptr::null_mut(), PAGE, rights, libc::MAP_SHARED, std::os::fd::AsRawFd::as_raw_fd(&file), 0)
        };
        assert_ne!(at, libc::MAP_FAILED);
        Self(at.cast(), Some(file))
    }

    pub fn put(&self, letter: u8) {
        unsafe { self.0.write_volatile(letter) };
    }
}

#[cfg(target_os = "linux")]
impl Drop for Map {
    fn drop(&mut self) {
        unsafe { libc::munmap(self.0.cast(), PAGE) };
    }
}

/// The time of the last change of a file.
pub fn time(path: &Path) -> (i64, i64) {
    let there = fs::metadata(path).unwrap();
    (std::os::unix::fs::MetadataExt::ctime(&there), std::os::unix::fs::MetadataExt::ctime_nsec(&there))
}

pub struct Scratch(PathBuf);

impl Scratch {
    pub fn new() -> Self {
        Self::in_dir(&std::env::temp_dir())
    }

    /// One in the memory of the machine, for what changes through a [`Map`]. On a disk the kernel can write the page back at any
    /// moment, and the next change moves the time of the file then.
    pub fn in_memory() -> Self {
        let memory = Path::new("/dev/shm");
        if memory.is_dir() { Self::in_dir(memory) } else { Self::new() }
    }

    /// A scratch directory in this one, in place of the system's directory for temporary files.
    pub fn in_dir(parent: &Path) -> Self {
        static NEXT: AtomicUsize = AtomicUsize::new(0);
        let name = format!("incremental-{}-{}", std::process::id(), NEXT.fetch_add(1, Ordering::Relaxed));
        let dir = parent.join(name);
        fs::create_dir_all(dir.join("project")).unwrap();
        Self(dir)
    }

    /// The scratch directory of the process that started this one, which that one removes: for a child that a test kills.
    pub fn of_parent(dir: &Path) -> std::mem::ManuallyDrop<Self> {
        std::mem::ManuallyDrop::new(Self(dir.to_owned()))
    }

    /// The directory that holds the project and the store.
    pub fn dir(&self) -> &Path {
        &self.0
    }

    /// The one that another process left there, which goes with this one.
    pub fn at(dir: PathBuf) -> Self {
        Self(dir)
    }

    pub fn path(&self, path: &str) -> PathBuf {
        self.0.join("project").join(path)
    }

    pub fn write(&self, path: &str, text: &str) {
        let path = self.path(path);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(path, text).unwrap();
    }

    pub fn read(&self, path: &str) -> String {
        fs::read_to_string(self.path(path)).unwrap()
    }

    pub fn store_dir(&self) -> PathBuf {
        self.0.join("store")
    }

    pub fn store(&self) -> Store {
        Store::open(&self.store_dir()).unwrap()
    }

    pub fn engine<'a>(&self, plugin: &'a mut Closures) -> Engine<'a> {
        plugin.root = Some(self.path(""));
        Engine::new(World::new(self.path("")), self.store(), Some(plugin), Maker::default()).unwrap()
    }

    /// An engine for a host that gives all answers.
    pub fn engine_of_host<'a>(&self) -> Engine<'a> {
        Engine::new(World::new(self.path("")), self.store(), None, Maker::default()).unwrap()
    }

    /// Settles all units with a new engine.
    pub fn drive(&self, plugin: &mut Closures) -> BTreeMap<String, End> {
        drive(&mut self.engine(plugin), &[], 4).unwrap()
    }
}

impl Drop for Scratch {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

/// What a unit does right before its end.
type AtLast<'a> = Box<dyn Fn(&mut Ran) + 'a>;

type AnswerWith<'a> = Box<dyn FnMut(Option<&str>, &Question) -> Given + 'a>;
type RunWith<'a> = Box<dyn FnMut(&str) -> Ran + 'a>;
type DiffersWith<'a> = Box<dyn FnMut(&Two) -> Option<Vec<Group>> + 'a>;
type ClaimWith<'a> = Box<dyn FnMut(&str, Use) -> Claim + 'a>;
type PutWith<'a> = Box<dyn FnMut(&str, &[ToPut]) -> Vec<PutAnswer> + 'a>;
pub type DisturbedWith<'a> = Box<dyn FnMut(&str) -> bool + 'a>;

/// A unit, its output, what lies there once it is put back, what the file has in it where it is one, and how many questions
/// came before.
pub type PutBack = (String, String, Vec<(PathBuf, Entry)>, Option<String>, usize);

/// What a plug-in does with the units that the next run starts.
pub type GoneWith<'a> = Box<dyn FnMut(&BTreeSet<String>) -> BTreeSet<String> + 'a>;
pub type HearsLater<'a> = Box<dyn FnMut(&[StartsLater]) -> Result<bool> + 'a>;

/// What a plug-in does with the results that may be out of date.
pub type HearsOutOfDate<'a> = Box<dyn FnMut(&[OutOfDate]) -> Result<bool> + 'a>;

/// Each unit may be kept and nothing is known of it before, except where `answer` says something else than `null`.
pub struct Closures<'a> {
    pub version: &'a str,
    pub units: Vec<Unit>,
    pub answer: AnswerWith<'a>,
    pub run: RunWith<'a>,
    /// Where two answers differ. It does not know, where no test says it.
    pub differs: DiffersWith<'a>,
    /// All two answers that it was asked about.
    pub compared: RefCell<Vec<Two>>,
    /// What each process shares. A question alone gets the answer that it has when the process starts, where `root` is known.
    pub shared: Vec<Asked>,
    /// The root of the project, which [`Scratch::engine`] sets.
    pub root: Option<PathBuf>,
    /// Each question that was asked, with the asker.
    pub asked: RefCell<Vec<(Option<String>, Question)>>,
    /// For each request for one asker: who asks, and how many questions.
    pub many: RefCell<Vec<(String, usize)>>,
    /// Each value that the engine handed back.
    pub handed: RefCell<Vec<Handed>>,
    /// Each request to run units.
    pub started: RefCell<Vec<Vec<Do>>>,
    /// The places that it names.
    pub places: BTreeMap<String, String>,
    /// What [`Plugin::look`] said, each time that it was not what it said before.
    pub looks: Vec<(Option<u64>, Option<Vec<PathBuf>>)>,
    /// What it does at the start of each request for answers, as a plug-in that looks at the project once for each.
    pub begin: Option<Box<dyn FnMut() + 'a>>,
    /// Why no later run may use what ended, if there is a reason ([`Plugin::vouch`]).
    pub refuses: Option<&'static str>,
    /// Whether its runs replace an output that can't be read ([`Plugin::replaces_unread`]).
    pub replaces_unread: bool,
    /// Whether it gives other units what a run left, whatever lies there ([`Plugin::gives_what_was_left`]).
    pub gives_what_was_left: bool,
    /// The units that it leaves to another run ([`Plugin::leaves`]).
    pub leaves: Vec<&'static str>,
    /// What it read before the engine asked anything, and since when.
    pub loaded: Option<(Instant, SystemTime, Vec<Question>)>,
    /// What it says when units are claimed, where it knows of other runs. It says [`Claim::Mine`] else.
    pub claim: Option<ClaimWith<'a>>,
    /// Each unit that the engine claimed or let go, in turn.
    pub claims: Rc<RefCell<Vec<String>>>,
    /// What it does with the units that the next run starts ([`Plugin::starts_next_run`]). Without it, the engine says a line.
    pub hears_later: Option<HearsLater<'a>>,
    /// Which units it says are gone, where it says that ([`Plugin::gone`]).
    pub gone: Option<GoneWith<'a>>,
    /// Whether it says that this unit, which ran, was disturbed ([`Plugin::disturbed`]).
    pub disturbed: Option<DisturbedWith<'a>>,
    /// The same for the results that may be out of date ([`Plugin::out_of_date`]).
    pub hears_out_of_date: Option<HearsOutOfDate<'a>>,
    /// Each unit that ended without a run, with how many requests to run units came before the engine said so.
    pub without_run: RefCell<Vec<(usize, WithoutRun)>>,
    /// What [`Plugin::foresees`] said, in turn.
    pub foreseen: Vec<PutBack>,
    /// What it says of the outputs that would be put back ([`Plugin::before_put`]). Without it, it has no word for them.
    pub before_put: Option<PutWith<'a>>,
    /// Each time that [`Plugin::before_put`] was asked: the unit, and the names of its outputs.
    pub puts_asked: RefCell<Vec<(String, Vec<String>)>>,
    /// Each unit that [`Plugin::outputs_come_back`] named, in turn, with the names of the outputs of the result that comes.
    pub come_back: RefCell<Vec<(String, Vec<String>)>>,
    /// What somebody does as [`Plugin::outputs_come_back`] names this unit, once: after the plug-in said that the outputs may be put
    /// back, and before the first of them is written.
    pub comes_back: Option<(String, Box<dyn FnOnce() + 'a>)>,
    /// Each list of names that the store made itself, which [`Plugin::named`] heard, in turn.
    pub named: RefCell<Vec<Vec<OwnName>>>,
    /// Where it takes the times of the file systems of the outputs when a unit ended, which the engine gives.
    clock: Option<Clock>,
    /// How many requests it takes at a time.
    pub takes: usize,
    /// The unit whose end comes only once nothing else is there to tell and the engine waits for it alone.
    pub slowest: Option<String>,
    /// What that unit still does right before its end, and says of it.
    pub at_last: Option<AtLast<'a>>,
    /// How many questions were asked when the first end of that unit came.
    pub asked_by_slowest: Option<usize>,
    /// The units that never end.
    pub endless: Vec<String>,
    events: VecDeque<Event>,
    last: VecDeque<Event>,
    /// What it hears and checks, beside its version.
    pub abilities: Vec<incremental::ability::Ability>,
    /// The units that run for a while: each request with one of them ends later, and each of its units runs at that end.
    pub lasts: BTreeMap<String, Lasts>,
    /// The units of each such request that ended at its time, though it waited for others to start.
    pub timed_out: RefCell<Vec<String>>,
    running: Vec<Running>,
}

/// How long a unit runs ([`Closures::lasts`]).
#[derive(Clone, Default)]
pub struct Lasts {
    /// How long it runs at most.
    pub time: Duration,
    /// The units for which it waits in its own code: it ends as soon as each of them started after it.
    pub waits_for: Vec<String>,
}

/// A request that runs for a while.
struct Running {
    id: u64,
    units: Vec<Do>,
    since: Instant,
    until: Instant,
    /// The units for which it still waits ([`Lasts::waits_for`]).
    waits_for: BTreeSet<String>,
    did_wait: bool,
}

impl Running {
    /// When it ends.
    fn due(&self) -> Instant {
        if self.did_wait && self.waits_for.is_empty() { self.since } else { self.until }
    }
}

impl<'a> Closures<'a> {
    pub fn new(
        units: Vec<Unit>,
        answer: impl FnMut(Option<&str>, &Question) -> Given + 'a,
        run: impl FnMut(&str) -> Ran + 'a,
    ) -> Self {
        Self {
            version: "1",
            units,
            answer: Box::new(answer),
            run: Box::new(run),
            differs: Box::new(|_| None),
            compared: RefCell::default(),
            shared: Vec::new(),
            root: None,
            asked: RefCell::default(),
            many: RefCell::default(),
            handed: RefCell::default(),
            started: RefCell::default(),
            places: BTreeMap::new(),
            looks: Vec::new(),
            begin: None,
            refuses: None,
            disturbed: None,
            replaces_unread: false,
            gives_what_was_left: false,
            leaves: Vec::new(),
            loaded: None,
            claim: None,
            claims: Rc::default(),
            hears_later: None,
            gone: None,
            hears_out_of_date: None,
            without_run: RefCell::default(),
            foreseen: Vec::new(),
            before_put: None,
            puts_asked: RefCell::default(),
            come_back: RefCell::default(),
            comes_back: None,
            named: RefCell::default(),
            clock: None,
            takes: 1,
            slowest: None,
            at_last: None,
            endless: Vec::new(),
            asked_by_slowest: None,
            events: VecDeque::new(),
            last: VecDeque::new(),
            abilities: Vec::new(),
            lasts: BTreeMap::new(),
            timed_out: RefCell::default(),
            running: Vec::new(),
        }
    }

    /// Ends each request that runs for a while and whose time came: its units run now, and their records say how long
    /// they took.
    fn end_due(&mut self) {
        let now = Instant::now();
        let (due, running): (Vec<Running>, Vec<Running>) =
            std::mem::take(&mut self.running).into_iter().partition(|one| one.due() <= now);
        self.running = running;
        for one in due {
            if !one.waits_for.is_empty() {
                self.timed_out.borrow_mut().extend(one.units.iter().map(|unit| unit.unit.clone()));
            }
            for unit in &one.units {
                let mut ran = (self.run)(&unit.unit);
                ran.took_ms = u64::try_from(one.since.elapsed().as_millis()).unwrap_or(u64::MAX);
                self.ends(&mut ran);
                self.events.push_back(Event::Ran(ran));
            }
            self.events.push_back(Event::Done(one.id));
        }
    }

    /// As a plug-in does: it waits until the clock moved after the unit's writes, and the line comes.
    fn ends(&self, ran: &mut Ran) {
        if let Some(clock) = &self.clock {
            settle(&clock.paths(&ran.wrote()));
            ran.said_at = Some(clock.take(&ran.wrote()));
        }
    }

    pub fn times(&self, question: &Question) -> usize {
        self.asked.borrow().iter().filter(|(_, asked)| asked == question).count()
    }

    fn answer_now(&mut self, asker: Option<&str>, questions: Vec<Question>, values: Vec<Handed>) -> Vec<Given> {
        self.handed.borrow_mut().extend(values);
        let mut given = Vec::new();
        for question in questions {
            self.asked.borrow_mut().push((asker.map(str::to_owned), question.clone()));
            given.push(match ((self.answer)(asker, &question), question) {
                (Given::Answer(Answer::Unknown), Question::Units(None)) => value(json!(self.units)),
                (Given::Answer(Answer::Unknown), Question::Asks(_)) => value(json!({})),
                (given, _) => given,
            });
        }
        given
    }
}

impl Plugin for Closures<'_> {
    fn name(&self) -> &str {
        "closures"
    }

    fn version(&self) -> &str {
        self.version
    }

    fn abilities(&self) -> Vec<incremental::ability::Ability> {
        self.abilities.clone()
    }

    fn takes(&self) -> usize {
        self.takes
    }

    fn places(&self) -> BTreeMap<String, String> {
        self.places.clone()
    }

    fn replaces_unread(&self) -> bool {
        self.replaces_unread
    }

    fn gives_what_was_left(&self) -> bool {
        self.gives_what_was_left
    }

    fn leaves(&mut self, unit: &str) -> Result<bool> {
        Ok(self.leaves.contains(&unit))
    }

    fn loaded(&self) -> Option<(Instant, SystemTime, Vec<Question>)> {
        self.loaded.clone()
    }

    fn look(&mut self, number: Option<u64>, put: Option<Vec<PathBuf>>) {
        if self.looks.last().is_none_or(|(before, _)| *before != number) {
            self.looks.push((number, put));
        }
    }

    fn answer(&mut self, asker: Option<&str>, questions: Vec<Question>, values: Vec<Handed>) -> Result<Vec<Given>> {
        if let Some(asker) = asker {
            self.many.borrow_mut().push((asker.to_owned(), questions.len()));
        }
        if let Some(begin) = &mut self.begin {
            begin();
        }
        Ok(self.answer_now(asker, questions, values))
    }

    fn disturbed(&mut self, ended: &[&str]) -> Vec<(String, String)> {
        let Some(disturbed) = &mut self.disturbed else { return Vec::new() };
        let units = ended.iter().filter(|unit| disturbed(unit));
        units.map(|unit| ((*unit).to_owned(), "somebody wrote into what it read".to_owned())).collect()
    }

    fn vouch(&mut self, _: &[&str]) -> Option<String> {
        self.refuses.map(str::to_owned)
    }

    fn differs(&mut self, two: Vec<Two>) -> Result<Vec<Option<Vec<Group>>>> {
        self.compared.borrow_mut().extend(two.iter().cloned());
        Ok(two.iter().map(|two| (self.differs)(two)).collect())
    }

    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
        self.started.borrow_mut().push(units.clone());
        for running in &mut self.running {
            for one in &units {
                running.waits_for.remove(&one.unit);
            }
        }
        let lasts: Vec<&Lasts> = units.iter().filter_map(|one| self.lasts.get(&one.unit)).collect();
        if !lasts.is_empty() {
            assert!(self.shared.is_empty(), "a request that runs for a while shares nothing here");
            let time = lasts.iter().map(|lasts| lasts.time).max().unwrap_or_default();
            let waits_for: BTreeSet<String> = lasts.iter().flat_map(|lasts| lasts.waits_for.iter().cloned()).collect();
            let since = Instant::now();
            let did_wait = !waits_for.is_empty();
            self.running.push(Running { id, units, since, until: since + time, waits_for, did_wait });
            return Ok(());
        }
        let shared = format!("process {}", self.started.borrow().len());
        let world = self.root.clone().map(World::new);
        let got = |one: &Asked| match (one, &world) {
            (Asked::Alone(question), Some(world)) => {
                world.answer(question).map_or_else(|| one.clone(), |answer| Asked::Got(question.clone(), answer))
            }
            _ => one.clone(),
        };
        let shares: Vec<Asked> = self.shared.iter().map(got).collect();
        let is_slow = units.iter().any(|one| self.slowest.as_ref() == Some(&one.unit));
        let is_endless = units.iter().any(|one| self.endless.contains(&one.unit));
        for unit in units {
            let mut ran = (self.run)(&unit.unit);
            if is_endless {
                continue;
            }
            if !self.shared.is_empty() {
                ran.shared.push(shared.clone());
            }
            if self.slowest.as_ref() == Some(&unit.unit) {
                self.last.push_back(Event::Ran(ran));
            } else {
                self.ends(&mut ran);
                self.events.push_back(Event::Ran(ran));
            }
        }
        if is_endless {
            return Ok(());
        }
        let events = if is_slow { &mut self.last } else { &mut self.events };
        if !self.shared.is_empty() {
            events.push_back(Event::Shared(shared, shares));
        }
        events.push_back(Event::Done(id));
        Ok(())
    }

    fn event(&mut self, until: Option<Instant>) -> Result<Option<Event>> {
        self.end_due();
        let event = self.events.pop_front();
        if event.is_none()
            && let Some(next) = self.running.iter().map(Running::due).min()
        {
            // It waits for the end of a request that runs, as a plug-in does, but not past the time that the engine gave.
            let to = until.map_or(next, |until| until.min(next));
            std::thread::sleep(to.saturating_duration_since(Instant::now()));
            self.end_due();
            return Ok(self.events.pop_front());
        }
        if event.is_some() || until.is_some() {
            return Ok(event);
        }
        let mut event = self.last.pop_front();
        if event.is_some() {
            self.asked_by_slowest.get_or_insert(self.asked.borrow().len());
        }
        // It ends now, and could write until now.
        if let Some(Event::Ran(ran)) = &mut event {
            self.at_last.iter().for_each(|does| does(ran));
            self.ends(ran);
        }
        Ok(event)
    }

    fn clock(&mut self, clock: &Clock) {
        self.clock = Some(clock.clone());
    }

    fn claim(&mut self, units: &[&str], what: Use) -> Result<Vec<Claim>> {
        let Some(claim) = &mut self.claim else { return Ok(vec![Claim::Mine; units.len()]) };
        let mut said = Vec::new();
        for unit in units {
            said.push(claim(unit, what));
            self.claims.borrow_mut().push(format!("{unit} {what:?} {:?}", said[said.len() - 1]));
        }
        Ok(said)
    }

    fn let_go(&mut self, units: &[&str]) -> Result<()> {
        if self.claim.is_some() {
            self.claims.borrow_mut().extend(units.iter().map(|unit| format!("{unit} let go")));
        }
        Ok(())
    }

    fn ended_without_run(&mut self, units: Vec<WithoutRun>) -> Result<()> {
        let started = self.started.borrow().len();
        self.without_run.borrow_mut().extend(units.into_iter().map(|unit| (started, unit)));
        Ok(())
    }

    fn says_who_is_gone(&self) -> bool {
        self.gone.is_some()
    }
    fn gone(&mut self, units: &BTreeSet<String>) -> Result<BTreeSet<String>> {
        Ok(self.gone.as_mut().map_or(BTreeSet::new(), |gone| gone(units)))
    }
    fn starts_next_run(&mut self, units: &[StartsLater]) -> Result<bool> {
        self.hears_later.as_mut().map_or(Ok(false), |hears| hears(units))
    }

    fn out_of_date(&mut self, units: &[OutOfDate]) -> Result<bool> {
        self.hears_out_of_date.as_mut().map_or(Ok(false), |hears| hears(units))
    }

    fn before_put(&mut self, unit: &str, puts: &[ToPut]) -> Result<Option<Vec<PutAnswer>>> {
        let names = puts.iter().map(|put| put.name.clone()).collect();
        self.puts_asked.borrow_mut().push((unit.to_owned(), names));
        Ok(self.before_put.as_mut().map(|answer| answer(unit, puts)))
    }

    fn outputs_come_back(&mut self, coming: &[Coming<'_>]) -> Result<()> {
        for Coming { unit, outputs } in coming {
            let names = outputs.iter().map(|name| (*name).to_owned()).collect();
            self.come_back.borrow_mut().push(((*unit).to_owned(), names));
            if let Some((_, does)) = self.comes_back.take_if(|(of, _)| of == unit) {
                does();
            }
        }
        Ok(())
    }

    fn named(&mut self, names: Vec<OwnName>) -> Result<()> {
        assert!(!names.is_empty(), "the plug-in hears no empty list of names");
        self.named.borrow_mut().push(names);
        Ok(())
    }

    fn foresees(&mut self, unit: &str, output: &str, entries: &[(PathBuf, Entry)], file: Option<&Path>) -> Result<()> {
        let before = self.asked.borrow().len();
        let text = file.map(|file| fs::read_to_string(file).unwrap());
        self.foreseen.push((unit.to_owned(), output.to_owned(), entries.to_vec(), text, before));
        Ok(())
    }

    fn restart(&mut self) -> Result<()> {
        self.events.clear();
        self.last.clear();
        Ok(())
    }
}

pub fn own(kind: &str, of: &str) -> Question {
    Question::Own(kind.to_owned(), of.to_owned())
}

pub fn file(path: &str) -> Question {
    Question::File(path.to_owned())
}

pub fn unit(name: &str) -> Unit {
    needs(name, &[])
}

/// Waits until what was written up to now counts as written before a load that begins next. To the engine a load begins
/// 50 ms before the time that it works out for it, and that time is too early by as long as this thread stood still between
/// two looks at a clock: 12 ms were seen on a busy machine. After a shorter wait a run can end as one that read too early. That
/// is right, costs one more run, and is not what these tests ask.
pub fn before_a_load() {
    std::thread::sleep(Duration::from_millis(500));
}

pub fn needs(name: &str, needs: &[&str]) -> Unit {
    let needs = needs.iter().map(|need| (*need).to_owned()).collect();
    Unit {
        unit: name.to_owned(),
        asker: None,
        needs,
        after: Vec::new(),
        makes: false,
        needed_alone: false,
        beside: None,
        time_ms: None,
        carry_runs: 0,
        writes: Vec::new(),
        leaves: Vec::new(),
        sees: None,
        views: BTreeMap::new(),
    }
}

pub fn asker(name: &str, asker: &str) -> Unit {
    Unit { asker: Some(asker.to_owned()), ..unit(name) }
}

/// Yes to "may it be kept", and `null` to all else.
pub fn yes(question: &Question) -> Given {
    match question {
        Question::MayKeep(_) => found("yes"),
        _ => Given::Answer(Answer::Unknown),
    }
}

pub fn found(text: &str) -> Given {
    Given::Answer(Answer::Found(text.to_owned()))
}

pub fn full() -> Full {
    Full {
        answer: None,
        text: None,
        value: None,
        file: None,
        by_asker: false,
        rests_on: Vec::new(),
        complete: Complete::default(),
    }
}

pub fn value(value: Value) -> Given {
    Given::Full(Full { value: Some(value), ..full() })
}

pub fn by_asker() -> Given {
    Given::Full(Full { by_asker: true, ..full() })
}

pub fn layer(text: &str, rests_on: &[Question]) -> Given {
    let answer = Some(Answer::Found(text.to_owned()));
    Given::Full(Full { answer, rests_on: rests_on.to_vec(), complete: Complete::Yes, ..full() })
}

/// A unit that is done, and asked these questions.
pub fn done(unit: &str, asked: Vec<Asked>) -> Ran {
    Ran {
        unit: unit.to_owned(),
        ended: Ended::Done,
        word: None,
        outputs: BTreeMap::new(),
        left: BTreeMap::new(),
        asked,
        parts: Vec::new(),
        used: None,
        touched: Vec::new(),
        only_made: Vec::new(),
        own: None,
        sets: Vec::new(),
        shared: Vec::new(),
        replaced: Vec::new(),
        added: Vec::new(),
        complete: Complete::Yes,
        observed_by: Some(Observer::PlugIn),
        took_ms: 1,
        said_at: None,
    }
}

pub fn got(question: Question, text: &str) -> Asked {
    Asked::Got(question, Answer::Found(text.to_owned()))
}

pub fn with_path(mut ran: Ran, name: &str, path: &str) -> Ran {
    ran.outputs.insert(name.to_owned(), Output::Path(path.into()));
    ran
}

pub const KEPT: End = End::Kept(Observer::PlugIn);
pub const RESTORED: End = End::Restored(Observer::PlugIn);

/// Whether a unit ran because the answer to this question is another one.
pub fn ran_for(end: &End, question: &Question) -> bool {
    matches!(end, End::Ran(Why::Changed { question: changed, .. }, _) if changed == question)
}

/// Whether a unit ran because its record may not be used, for a reason of this kind ([`kind_of`]) that has these words.
pub fn ran_without(end: &End, kind: &str, words: &str) -> bool {
    matches!(end, End::Ran(Why::Excluded(why), _) if kind_of(why) == kind && why.why.contains(words))
}

/// The kind of a reason as a message has it, with its gap behind a slash where it has one. What a record misses has only a gap.
pub fn kind_of(reason: &impl Serialize) -> String {
    let said = serde_json::to_value(reason).unwrap();
    let words: Vec<&str> = ["kind", "gap"].into_iter().filter_map(|name| said[name].as_str()).collect();
    words.join("/")
}

pub fn names(dir: &Path) -> Vec<String> {
    let names = fs::read_dir(dir).unwrap().map(|entry| entry.unwrap().file_name().into_string().unwrap());
    let mut names: Vec<String> = names.collect();
    names.sort();
    names
}

/// Runs all units, and then keeps them all.
/// Runs all, and says how each unit ended, and why the next run starts each of which this one says so.
pub fn drive_and_later(scratch: &Scratch, plugin: &mut Closures) -> (BTreeMap<String, End>, BTreeMap<String, Why>) {
    let mut engine = scratch.engine(plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    let starts = engine.later().iter().filter(|(_, later)| later.starts);
    (ends, starts.map(|(unit, later)| (unit.clone(), later.why.clone())).collect())
}

/// After a run that said why the next one starts `one`: that one starts it once, for this reason, says it of no unit, and the
/// one after it keeps all.
pub fn the_next_run_starts(scratch: &Scratch, plugin: &mut Closures, one: &str, why: &Why) {
    plugin.started.borrow_mut().clear();
    let (ends, later) = drive_and_later(scratch, plugin);
    let started = plugin.started.borrow().iter().flatten().filter(|unit| unit.unit == one).count();
    assert_eq!((started, &later), (1, &BTreeMap::new()), "{ends:?}");
    assert!(matches!(&ends[one], End::Ran(because, _) if because == why), "{why:?}: {ends:?}");
    let ends = scratch.drive(plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
}

pub fn runs_nothing(scratch: &Scratch, plugin: &mut Closures) {
    let kept = scratch.drive(plugin);
    assert!(kept.values().all(|end| *end == KEPT), "{kept:?}");
}

pub fn runs_then_keeps(scratch: &Scratch, plugin: &mut Closures) {
    let first = scratch.drive(plugin);
    assert!(first.values().all(|end| *end == End::Ran(Why::NoRecord, None)), "{first:?}");
    let second = scratch.drive(plugin);
    assert!(second.values().all(|end| *end == KEPT), "{second:?}");
}

/// Copies a program that is started right after. Another process does it: what a test beside this one starts has all that this
/// process has open until its own program runs, and no program can start while somebody has it open for writing. The tests
/// write to some of the copies, and the programs that Bazel builds are read-only.
pub fn copy_program(from: impl AsRef<OsStr>, to: &Path) {
    assert!(Command::new("cp").arg(from).arg(to).status().unwrap().success(), "{}", to.display());
    fs::set_permissions(to, fs::Permissions::from_mode(0o755)).unwrap();
}

/// Makes a copy of a directory, with its times, in place of what is there.
pub fn copy(from: &Path, to: &Path) {
    let _ = fs::remove_dir_all(to);
    assert!(Command::new("cp").arg("-a").args([from, to]).status().unwrap().success());
}

/// A program that stops before and after each of its system calls, where a test looks at what it changed, and can kill it there.
/// Only the thread that starts the program stops: the threads that it starts go on, and so do the programs that it starts.
#[cfg(target_os = "linux")]
pub struct Traced {
    child: libc::c_int,
    /// The signal with which it goes on, where it is stopped.
    signal: Option<libc::c_int>,
    /// How it ended, as `waitpid` says it, where it did.
    ended: Option<libc::c_int>,
}

#[cfg(target_os = "linux")]
impl Traced {
    /// It does nothing before [`Traced::until`].
    pub fn start(mut command: Command) -> Self {
        use std::os::unix::process::CommandExt as _;
        let traced = || {
            // SAFETY: it takes no memory of this process.
            let is_traced = unsafe { libc::ptrace(libc::PTRACE_TRACEME, 0, 0, 0) } == 0;
            if is_traced { Ok(()) } else { Err(std::io::Error::last_os_error()) }
        };
        // SAFETY: between the fork and the start of the program it makes one system call.
        unsafe { command.pre_exec(traced) };
        let child = libc::c_int::try_from(command.spawn().unwrap().id()).unwrap();
        Self { child, signal: None, ended: None }
    }

    /// Goes on until `is_there` says so at one of its stops, and stays stopped there. False where it ended first.
    pub fn until(&mut self, mut is_there: impl FnMut() -> bool) -> bool {
        while self.ended.is_none() {
            if let Some(signal) = self.signal.take() {
                // SAFETY: the child is stopped, and this takes no memory of this process.
                let did = unsafe { libc::ptrace(libc::PTRACE_SYSCALL, self.child, 0, signal) };
                assert_eq!(did, 0, "{}", std::io::Error::last_os_error());
            }
            let mut status = 0;
            // SAFETY: the status lives until the call returns. Only this thread waits for this child.
            let did = unsafe { libc::waitpid(self.child, &raw mut status, 0) };
            assert_eq!(did, self.child, "{}", std::io::Error::last_os_error());
            if libc::WIFEXITED(status) || libc::WIFSIGNALED(status) {
                self.ended = Some(status);
            } else {
                // Its start and each system call say SIGTRAP. Any other signal is its own.
                let stopped_by = libc::WSTOPSIG(status);
                self.signal = Some(if stopped_by == libc::SIGTRAP { 0 } else { stopped_by });
                if is_there() {
                    return true;
                }
            }
        }
        false
    }

    /// How it ended, as `waitpid` says it, where it did.
    pub fn ended(&self) -> Option<libc::c_int> {
        self.ended
    }

    /// Kills it by signal 9 where it is stopped, and waits for its end.
    pub fn kill(mut self) {
        assert_eq!(self.ended, None, "it ended before");
        // SAFETY: kill(2) of the child, which has not been waited for.
        assert_eq!(unsafe { libc::kill(self.child, libc::SIGKILL) }, 0, "{}", std::io::Error::last_os_error());
        let mut status = 0;
        // SAFETY: as in [`Traced::until`].
        let did = unsafe { libc::waitpid(self.child, &raw mut status, 0) };
        assert_eq!(did, self.child, "{}", std::io::Error::last_os_error());
        self.ended = Some(status);
        assert!(libc::WIFSIGNALED(status) && libc::WTERMSIG(status) == libc::SIGKILL, "it was not killed: {status}");
    }
}

/// One that is left stopped, as by a test that failed, does not go on after it.
#[cfg(target_os = "linux")]
impl Drop for Traced {
    fn drop(&mut self) {
        if self.ended.is_none() {
            // SAFETY: kill(2) and waitpid(2) of the child, which has not been waited for. What they give does not matter here.
            unsafe {
                libc::kill(self.child, libc::SIGKILL);
                libc::waitpid(self.child, std::ptr::null_mut(), 0);
            }
        }
    }
}

/// A collection of what nobody used for a month, as a program of its own that is stopped each time that another file is in `records/`
/// or one is not there any more, or that there is another file with what stays of results. It is looked at before and after each of its
/// system calls ([`Traced`]), so these are all states that another process can find, and all in which this one can be killed.
#[cfg(target_os = "linux")]
pub struct Collecting {
    store: PathBuf,
    traced: Traced,
}

#[cfg(target_os = "linux")]
impl Collecting {
    /// It does nothing before [`Collecting::goes_on`].
    pub fn start(store: &Path) -> Self {
        let mut collect = engine_program();
        collect.args(["collect", "--days", "30", "--store"]).arg(store).stdout(Stdio::null());
        Self { store: store.to_owned(), traced: Traced::start(collect) }
    }

    fn there(store: &Path) -> (Vec<String>, Option<(u64, u64)>) {
        let left = fs::metadata(store.join("left")).map(|left| (left.ino(), left.len())).ok();
        (names(&store.join("records")), left)
    }

    /// Goes on until it has changed something, and stops there. False once it has ended with no other change.
    pub fn goes_on(&mut self) -> bool {
        let store = &self.store;
        let before = Self::there(store);
        let has_changed = self.traced.until(|| Self::there(store) != before);
        assert!(has_changed || self.traced.ended() == Some(0), "the collection failed");
        has_changed
    }

    /// Goes on to its end.
    pub fn ends(mut self) {
        while self.goes_on() {}
    }
}

/// The states of the store in which a [`Collecting`] stops, each as a copy. The last one is what it leaves.
#[cfg(target_os = "linux")]
pub fn states_of_a_collection(store: &Path, copies: &Path) -> Vec<PathBuf> {
    let _ = fs::remove_dir_all(copies);
    fs::create_dir_all(copies).unwrap();
    let (mut states, mut collecting) = (Vec::new(), Collecting::start(store));
    while collecting.goes_on() {
        let state = copies.join(states.len().to_string());
        copy(store, &state);
        states.push(state);
    }
    states
}

/// The functions of the engine on this stack, nearest first, each as its file and its name: `store.rs: restore`.
///
/// A build for release puts most functions into their callers, and its lines name such a one without its type and module. The
/// file and the name are there in each build.
pub fn engine_frames() -> Vec<String> {
    let all = std::backtrace::Backtrace::force_capture().to_string();
    let lines: Vec<&str> = all.lines().map(str::trim).collect();
    let of_engine = lines.windows(2).filter_map(|two| {
        let (_, name) =
            two[0].split_once(": ").filter(|(number, _)| number.bytes().all(|byte| byte.is_ascii_digit()))?;
        let (dir, file) = two[1].strip_prefix("at ")?.split(':').next()?.rsplit_once('/')?;
        let is_engines = Path::new(dir).ends_with("src") && incremental_has(file);
        is_engines.then(|| format!("{file}: {}", function_in(name)))
    });
    of_engine.take(60).collect()
}

/// Whether the engine has this file of source.
fn incremental_has(file: &str) -> bool {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("src").join(file).exists()
}

/// The name of the function in the name of a frame, as `restore` in `<incremental::store::Store>::restore::{closure#0}`.
fn function_in(name: &str) -> &str {
    let (mut depth, mut start, mut parts) = (0, 0, Vec::new());
    for (at, one) in name.char_indices() {
        match one {
            '<' => depth += 1,
            '>' => depth -= 1,
            ':' if depth == 0 => {
                parts.push(&name[start..at]);
                start = at + 1;
            }
            _ => {}
        }
    }
    parts.push(&name[start..]);
    let is_function = |part: &&str| part.starts_with(|first: char| first.is_alphabetic() || first == '_');
    let last = parts.into_iter().rev().find(is_function).unwrap_or(name);
    last.split('<').next().unwrap_or(last)
}
