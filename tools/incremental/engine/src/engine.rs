//! What both ways to run the engine share: which units hold, and the records of what ran.

use crate::clock::Clock;
use crate::decide::{Decision, Entry, Failure, decide, holds};
use crate::drive::End;
use crate::facts::{Facts, Map, Note, NoteNo, Notes, QuestionNo, Set};
use crate::load;
use crate::message::{
    Answer, Asked, Asks, Before, Complete, Do, Ended, Fact, Full, Given, Kept, Load, Observer, Output, Question, Ran,
    Unit, Verdict, Why,
};
use crate::place::Search;
use crate::plugin::{Event, Plugin, Program};
use crate::profile;
use crate::sets::{FactSet, Left, SetUnit, Settings};
use crate::start::Handover;
use crate::store::{Maker, Record, Store, Withdrawal, Withdrawn, output};
use crate::today::{
    Answers, AskedBy, AskerNo, Back, Counts, Difference, Found, Key, Made, Settled, Sources, Today, found,
};
use crate::world::{Moment, Since, Stamps, World};
use crate::{Error, On, Result};
use serde::de::DeserializeOwned;
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::path::PathBuf;
use std::rc::Rc;
use std::time::{Duration, Instant, SystemTime};

/// Why a record is not used for which nobody vouches.
const UNSEEN: &str = "nobody saw all that its run did";

/// How many records are looked at that are not among the newest.
const OLDER: usize = 4;

/// So many records at most wait to be written together, and none for longer than this. One file for each unit would be
/// many files. For records of units with a standpoint the plug-in has to be asked for the answers for all, and it is asked
/// the same for each file, so they wait longer.
const PENDING: usize = 256;
const WAITS: Duration = Duration::from_secs(1);
const WAITS_TO_ASK: Duration = Duration::from_secs(60);

/// The engine, for one directory in which work is done.
pub struct Engine<'a> {
    world: World,
    store: Store,
    plugin: Option<&'a mut dyn Plugin>,
    maker: Rc<Maker>,
    today: Today,
    given: Vec<(Option<String>, Question, Given)>,
    held: HashMap<String, Held>,
    settled: HashMap<String, Settled>,
    /// The unit that each output in the project is of.
    made: BTreeMap<PathBuf, String>,
    /// How many decisions there were.
    turn: u64,
    /// The units that run whatever holds.
    forced: BTreeSet<String>,
    /// Whether all do.
    forces_all: bool,
    /// The units whose result was given out, each under a withdrawal number.
    out: BTreeMap<String, u64>,
    open: HashMap<u64, Vec<String>>,
    next: u64,
    facts: Vec<Told>,
    shared: HashMap<String, Vec<Told>>,
    /// The units that ended and have no record yet.
    ran: HashMap<String, Over>,
    pending: Vec<Record>,
    pending_since: Instant,
    /// When the first of the units that wait to be written was decided.
    pending_at: Option<Moment>,
    states: Vec<State>,
    part: usize,
    /// Each file system whose clock does not tell a unit's writes from a later change, with why: nothing there is kept.
    clocks: BTreeMap<u64, String>,
    /// The record that each unit's run made in this engine, once it is written.
    made_now: HashMap<String, Rc<Record>>,
    /// The newest answer to the units of the project, and to those that each unit makes.
    listed: BTreeMap<Option<String>, Answer>,
    /// The load of the plug-in, where it names one ([`crate::load`]).
    load: Option<load::State>,
}

/// A unit about which a decision was made.
struct Held {
    asker: Option<AskerNo>,
    standpoint: Option<NoteNo>,
    asks: Asks,
    before: Vec<NoteNo>,
    /// What the engine found for the questions of the newest record that it answers itself.
    seen: Map<QuestionNo, Answer>,
    at: Moment,
    turn: u64,
    number: u64,
    kept: Option<(Observer, BTreeMap<String, Kept>)>,
    record: Option<Rc<Record>>,
    again: Option<Record>,
    /// Whether it ended since it was decided that it runs.
    ended: bool,
    /// Whether something that it asked for changed while it ran, so that nobody knows what it saw.
    moved: bool,
}

/// A unit about which a decision is made.
struct Candidate<'u> {
    unit: &'u str,
    asker: Option<AskerNo>,
    asks: Asks,
    before: Vec<NoteNo>,
    standpoint: Option<NoteNo>,
    /// Each with why it may not be used, whatever is found today.
    records: Vec<(Rc<Record>, Option<String>)>,
}

impl Candidate<'_> {
    /// Whether its asker sees what it saw when this record was made.
    fn sees_the_same(&self, record: &Record) -> bool {
        self.asker.is_some() && self.standpoint.is_some() && self.standpoint == record.standpoint
    }
}

/// Something that a unit asked, as far as it is known before the end of its run.
#[derive(Clone, Copy)]
enum Told {
    Note(NoteNo),
    Alone(QuestionNo),
}

/// A shared list by its name and the files that a unit used only in part: its notes without those files, the questions in it
/// that the engine answered itself, and the places that it names.
type SharedLists = HashMap<(String, Vec<String>), (Notes, Vec<NoteNo>, BTreeSet<String>)>;

/// A unit that ended: how, its outputs, and what the engine itself saw of it.
type Over = (Ran, BTreeMap<String, Kept>, Vec<Asked>);

/// How many questions of an asker are asked before anybody looks at the answers. Each later part is so many times as large as
/// the one before.
const PART: usize = 64;

/// What has to be asked for the asker of one unit, in the order in which its records are compared.
struct Walk {
    asker: AskerNo,
    /// The record that is looked at, and those behind it.
    now: Compared,
    later: std::vec::IntoIter<Compared>,
}

/// The notes of a record that its asker has to answer.
struct Compared {
    notes: Vec<NoteNo>,
    /// How many of them were found to hold.
    held: usize,
    /// Behind them is one that does not hold for anybody.
    fails: bool,
}

impl Walk {
    /// `None` where nothing has to be asked.
    fn new(asker: AskerNo, records: Vec<Compared>) -> Option<Self> {
        let mut later = records.into_iter();
        let now = later.next()?;
        Self { asker, now, later }.go_on()
    }

    /// The notes that are asked next.
    fn part(&self, size: usize) -> &[NoteNo] {
        let notes = &self.now.notes[self.now.held..];
        &notes[..size.min(notes.len())]
    }

    /// Goes behind that part where it holds, and else to the next record.
    fn behind(mut self, size: usize, holds: impl FnMut(&NoteNo) -> bool) -> Option<Self> {
        let part = self.part(size);
        let count = part.len();
        if part.iter().all(holds) {
            self.now.held += count;
        } else {
            self.now = self.later.next()?;
        }
        self.go_on()
    }

    /// Goes to the record that has something left to ask. `None` where one before it holds, or where there is none.
    fn go_on(mut self) -> Option<Self> {
        while self.now.held == self.now.notes.len() {
            if !self.now.fails {
                return None;
            }
            self.now = self.later.next()?;
        }
        Some(self)
    }
}

/// What the engine heard of the units that run.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Heard {
    /// Something that counts later.
    More,
    /// A unit ended. Its record is written with those of its request.
    Ended {
        /// Its name.
        unit: String,
        /// How it ended.
        ended: Ended,
        /// How the language says that.
        word: Option<String>,
    },
    /// Every unit of this request ended.
    Done(u64),
}

/// What a note comes to today, as far as that is the same for every asker.
#[derive(Clone, Copy, PartialEq, Eq)]
enum State {
    /// No unit has it.
    NotAsked,
    /// The answer is the same.
    Holds,
    /// It is another one, or not known.
    Fails,
    /// It depends on the asker, and the answer for all is the same.
    SameForAll,
    /// It depends on the asker, and the answer for all is another one.
    Depends,
}

/// What one list of notes comes to today, for every asker.
struct Look {
    /// The place of the first note that does not hold, of those that do not depend on the asker.
    fails: Option<usize>,
    /// The places of the notes before that which do, and whether the answer for all is the same as then.
    depends: Vec<(usize, bool)>,
}

impl Look {
    fn at(list: &Notes, states: &[State]) -> Self {
        let mut depends = Vec::new();
        for (place, note) in list.iter().enumerate() {
            match states[*note as usize] {
                State::Holds => {}
                State::SameForAll => depends.push((place, true)),
                State::Depends => depends.push((place, false)),
                State::Fails | State::NotAsked => return Self { fails: Some(place), depends },
            }
        }
        Self { fails: None, depends }
    }
}

impl<'a> Engine<'a> {
    /// `maker` says who runs this engine; its plug-in and version are those of `plugin`, where there is one.
    pub fn new(
        mut world: World,
        mut store: Store,
        mut plugin: Option<&'a mut dyn Plugin>,
        mut maker: Maker,
    ) -> Result<Self> {
        if let Some(plugin) = &mut plugin {
            maker.plugin = plugin.name().to_owned();
            maker.version = plugin.version().to_owned();
            world.name_places(plugin.places())?;
            plugin.clock(&Clock::new(store.clock_dir(), world.places().clone()));
        }
        let today = Today::open(&mut store, &maker)?;
        world.remember(store.stamps()?);
        store.clean(world.root())?;
        Ok(Self {
            world,
            store,
            plugin,
            maker: Rc::new(maker),
            today,
            given: Vec::new(),
            held: HashMap::new(),
            settled: HashMap::new(),
            made: BTreeMap::new(),
            turn: 0,
            forced: BTreeSet::new(),
            forces_all: false,
            out: BTreeMap::new(),
            open: HashMap::new(),
            next: 0,
            facts: Vec::new(),
            shared: HashMap::new(),
            ran: HashMap::new(),
            pending: Vec::new(),
            pending_since: Instant::now(),
            pending_at: None,
            states: Vec::new(),
            part: PART,
            clocks: BTreeMap::new(),
            made_now: HashMap::new(),
            listed: BTreeMap::new(),
            load: None,
        })
    }

    /// The store.
    pub fn store(&self) -> &Store {
        &self.store
    }

    /// What the layers did.
    pub fn counts(&self) -> Counts {
        self.today.counts
    }

    /// Asks each asker for so many answers before it looks at them, and for more only while none of them differs.
    pub fn ask_first(&mut self, count: usize) {
        self.part = count.max(1);
    }

    /// Writes what is not written yet: records, and the layers.
    pub fn close(&mut self) -> Result<()> {
        self.flush()?;
        self.store.keep_uses()?;
        self.store.keep_stamps(&self.world.seen())?;
        self.today.close(&self.store, &self.maker)
    }

    /// What a run of the whole project leaves for a run without the plug-in ([`crate::sets`]): the facts on which every unit
    /// rests, as far as the engine answers them itself, or why there are none, once for each unit. An answer of the plug-in
    /// counts through what it rests on, where the plug-in said in this run that this is all and the engine looked at it in
    /// this run; any other answer of the plug-in is the reason, by name. Where a unit has no result, nothing is left.
    pub fn left(&mut self, ends: &BTreeMap<String, End>, settings: Settings) -> Result<Left> {
        if !ends.values().all(End::is_good) {
            return Ok(Left::Nothing);
        }
        // What waits to be written is part of what this run did.
        self.flush()?;
        if !self.world.places().only_root() {
            return Ok(Left::Reasons(vec!["the plug-in names places, and only it can say where they are".to_owned()]));
        }
        let withdrawn = self.store.withdrawn()?;
        let records: Vec<_> = ends.iter().map(|(unit, end)| (unit, self.held_record(unit, end, &withdrawn))).collect();
        // An answer of the plug-in that a unit got in its run, and that this run did not look up, is asked now, after the
        // units ran. So is one that rests on what is another one since, because a unit changed it. Where that is another
        // answer, the set is not made.
        let listed = self.listed.clone();
        let listed: Vec<QuestionNo> = listed.into_keys().map(|of| self.number(Question::Units(of))).collect();
        let held = records.iter().filter_map(|(_, record)| record.as_ref().ok());
        let notes = held.flat_map(|(record, _)| record.notes.iter().flat_map(|list| list.iter()));
        let open = self.not_of_now(notes.map(|note| self.store.facts.notes.get(*note).question).chain(listed));
        if !open.is_empty() {
            let now = self.now()?;
            self.today.begin(now, self.ended());
            self.find(None, &open)?;
        }
        let (mut reasons, mut facts, mut done) = (Vec::new(), Set::default(), Set::default());
        for (of, answer) in self.listed.clone() {
            if of.as_ref().is_some_and(|of| !ends.contains_key(of)) {
                continue;
            }
            let question = self.number(Question::Units(of.clone()));
            let note = self.store.facts.notes.number(Note { question, answer, for_all: None });
            if let Err(why) = self.base(note, ends, &mut facts, &mut done) {
                let what =
                    of.map_or_else(|| "the units of the project".to_owned(), |of| format!("the units that {of} makes"));
                reasons.push(format!("{what}: {why}"));
            }
        }
        let mut units = Vec::with_capacity(ends.len());
        for (unit, record) in records {
            let based = record.and_then(|(record, observed_by)| {
                let mut notes = record.notes.iter().flat_map(|list| list.iter());
                notes.try_for_each(|note| self.base(*note, ends, &mut facts, &mut done))?;
                Ok((record, observed_by))
            });
            match based {
                Ok((record, observed_by)) => units.push(SetUnit {
                    unit: unit.clone(),
                    record: record.first().to_owned(),
                    observed_by,
                    outputs: record.outputs.clone(),
                    by: record.maker.by.clone(),
                }),
                Err(why) => reasons.push(format!("{unit}: {why}")),
            }
        }
        if !reasons.is_empty() {
            return Ok(Left::Reasons(reasons));
        }
        // What the plug-in gets of the environment counts as well.
        let given = self.world.given().map(<[String]>::to_vec).unwrap_or_default();
        for name in std::iter::once("PATH".to_owned()).chain(given) {
            let question = Question::Variable(name);
            let answer = self.world.answer(&question).unwrap_or(Answer::Unknown);
            facts.insert(self.store.facts.note(question, answer));
        }
        let mut facts: Vec<NoteNo> = facts.into_iter().collect();
        facts.sort_unstable();
        let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
        let at_ms = u64::try_from(since.as_millis()).unwrap_or(u64::MAX);
        let (maker, lines) = ((*self.maker).clone(), self.lines());
        Ok(Left::Set(FactSet { maker, at_ms, withdrawn: withdrawn.number, settings, facts, units, lines }))
    }

    /// Which of these questions of the plug-in, and of those on which their answers rest, this run has to ask once more: it
    /// did not say what the answer rests on, or something that the engine answers itself has another answer since.
    fn not_of_now(&self, questions: impl Iterator<Item = QuestionNo>) -> Vec<QuestionNo> {
        let facts = &self.store.facts;
        let is_other = |note: &NoteNo| {
            let Note { question, answer, .. } = facts.notes.get(*note);
            let asked = facts.questions.get(*question);
            World::answers(asked) && self.world.answer(asked).is_some_and(|now| !holds(answer, &now))
        };
        let (mut next, mut once, mut open): (Vec<QuestionNo>, _, _) = (questions.collect(), Set::default(), Vec::new());
        while let Some(question) = next.pop() {
            let asked = facts.questions.get(question);
            let is_plugin = !World::answers(asked) && !matches!(asked, Question::Output(..) | Question::Made(()));
            if !is_plugin || !once.insert(question) {
                continue;
            }
            let ground = self.today.ground(question).map(|(_, rests)| rests);
            next.extend(ground.into_iter().flatten().map(|rest| facts.notes.get(*rest).question));
            if ground.is_none_or(|rests| rests.iter().any(is_other)) {
                open.push(question);
            }
        }
        open
    }

    /// The record that a unit ended with in this run, and who vouches for it, where it holds for a run without the plug-in.
    fn held_record(
        &self,
        unit: &str,
        end: &End,
        withdrawn: &Withdrawn,
    ) -> std::result::Result<(Rc<Record>, Observer), String> {
        // A unit that ran has the record that this run wrote; one that was kept, the record that it was kept on. Only a unit
        // with an asker gets a record that states anew what a kept one rests on, and such a unit has no set.
        let held = self.held.get(unit);
        let record = match end {
            End::Kept(_) | End::Restored(_) => held.and_then(|held| held.record.clone()),
            End::Ran(..) => self.made_now.get(unit).cloned(),
            End::Failed(..) | End::CannotRun(_) | End::Unplaced(_) => None,
        };
        let record = record.ok_or_else(|| "the engine has no record of what it ended with".to_owned())?;
        if held.is_some_and(|held| held.asker.is_some()) || record.standpoint.is_some() {
            return Err("what it asks depends on its asker, and a run without the plug-in has nobody to ask".to_owned());
        }
        if let Some(why) = self.excluded(&record, withdrawn) {
            return Err(format!("its record is not used: {why}"));
        }
        if self.settled.get(unit).map(|one| &one.outputs) != Some(&record.outputs) {
            return Err("its outputs are not those of its record".to_owned());
        }
        if let Some(why) = self.other_maker(unit, &record.outputs) {
            return Err(why);
        }
        let observed_by = record.observed_by.ok_or_else(|| UNSEEN.to_owned())?;
        Ok((record, observed_by))
    }

    /// Adds the facts on which a note rests: itself, where the engine answers it, and else what the answer of the plug-in
    /// rests on. Says why where that is not known.
    fn base(
        &self,
        note: NoteNo,
        ends: &BTreeMap<String, End>,
        facts: &mut Set<NoteNo>,
        done: &mut Set<NoteNo>,
    ) -> std::result::Result<(), String> {
        if !done.insert(note) {
            return Ok(());
        }
        let Note { question, answer, for_all } = self.store.facts.notes.get(note);
        let asked = self.store.facts.questions.get(*question);
        if for_all.is_some() {
            return Err(format!("its answer to {} depends on who asks", text(asked)));
        }
        if *answer == Answer::Unknown {
            return Err(format!("the answer to {} is not known", text(asked)));
        }
        match asked {
            Question::Output(unit, name) => {
                let now = self.settled.get(unit).filter(|_| ends.contains_key(unit));
                match now.and_then(|one| one.outputs.get(name)).map(output) {
                    Some(now) if holds(answer, &now) => Ok(()),
                    _ => Err(format!("{} is not what {unit} ended with", text(asked))),
                }
            }
            Question::Made(()) => Err("it rests on what the units of this build made, which has no answer".to_owned()),
            // What the load read counts in its place. While the load program runs, the note stands for it until the end.
            Question::Load(_) => match &self.load {
                Some(state) if holds(answer, &state.answer) => {
                    if state.runs {
                        facts.insert(note);
                    } else {
                        facts.extend(state.read.iter().copied());
                    }
                    Ok(())
                }
                _ => Err("it rests on what the load of the project read, and that is not recorded".to_owned()),
            },
            _ if World::answers(asked) => {
                facts.insert(note);
                Ok(())
            }
            _ => match self.today.ground(*question) {
                None => Err(format!("the plug-in does not say all that its answer to {} rests on", text(asked))),
                Some((then, _)) if !holds(answer, then) => {
                    Err(format!("the answer to {} changed while the units were settled", text(asked)))
                }
                Some((_, rests)) => rests.iter().try_for_each(|rest| self.base(*rest, ends, facts, done)),
            },
        }
    }

    /// For each unit that makes others, the text that the plug-in gave beside the answer to which units those are.
    pub fn lines(&self) -> Vec<(String, String)> {
        let facts = &self.store.facts;
        let line = |(of, answer): (&Option<String>, &Answer)| {
            let of = of.as_ref()?;
            let question = facts.questions.find(&Question::Units(Some(of.clone())))?;
            Some((of.clone(), facts.text(question, answer)?.clone()))
        };
        self.listed.iter().filter_map(line).collect()
    }

    /// The store, once the engine is done.
    pub fn into_store(self) -> Store {
        self.store
    }

    /// Whether the recorded load of the plug-in was handed what a load would be handed now, with these options of the run,
    /// and all that it read is the same now ([`crate::load`]). The answer to `{"load": "project"}` is then the record's, and
    /// else it is not known. Without a [`Handover`], no load can start, and none holds.
    pub fn hold_load(&mut self, load: &Load, handover: Option<&Handover>, settings: Settings) -> Result<bool> {
        let handed = handover.and_then(|handover| load::handed(handover, &self.maker, load, &settings).ok());
        let (was, read, asked) = self.store.load(&self.maker, load)?;
        let is_same = |(question, answer): &Fact| self.world.answer(question).is_some_and(|now| holds(answer, &now));
        let handed = handed.filter(|handed| *handed == was);
        let does = handed.is_some() && !read.is_empty() && read.iter().all(is_same);
        let (answer, read, asked) = match handed {
            Some(handed) if does => {
                let answer = load::answer_of(&handed, &read);
                let read = read.into_iter().map(|(question, got)| self.store.facts.note(question, got)).collect();
                (answer, read, asked.into_iter().collect())
            }
            _ => (Answer::Unknown, vec![], BTreeSet::new()),
        };
        self.world.set_load(load::PROJECT, answer.clone());
        self.load = Some(load::State { load: load.clone(), settings, asked, answer, read, runs: false });
        Ok(does)
    }

    /// Says that the load program runs. Until it ends, the answer to the load is one of this run alone: a layer made with it
    /// holds in no other run, whatever becomes of this one.
    pub fn begin_load(&mut self) {
        let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
        let answer = Answer::Found(format!("{} {} {}", load::LOADING, std::process::id(), since.as_nanos()));
        self.world.set_load(load::PROJECT, answer.clone());
        if let Some(state) = &mut self.load {
            (state.answer, state.runs) = (answer, true);
        }
    }

    /// Whether the load program has to run after the units, although the recorded load held: an answer that rests on it
    /// asks what the recorded load was not asked, so what a load reads for it is in no record.
    pub fn needs_load(&mut self) -> bool {
        let held = self.load.as_ref().filter(|state| !state.runs && state.answer != Answer::Unknown);
        let Some(answer) = held.map(|state| state.answer.clone()) else { return false };
        let note = self.store.facts.note(Question::Load(load::PROJECT.to_owned()), answer);
        let resting = self.today.resting_on(note);
        let (Some(state), questions) = (&self.load, &self.store.facts.questions) else { return false };
        resting.iter().any(|((_, question), _)| !state.asked.contains(questions.get(*question)))
    }

    /// Says that the load program runs after the units, where the recorded load held ([`Engine::needs_load`]). It is asked
    /// each answer that rests on the held load, and the record is of what it reads; where that does not hold, nothing that
    /// rests on the load is kept.
    pub fn begin_late_load(&mut self) {
        if let Some(state) = &mut self.load {
            state.runs = true;
        }
    }

    /// The digests that the engine knows, for a program that it starts beside the plug-in.
    pub fn stamps(&self) -> Stamps {
        self.world.seen().clone()
    }

    /// Asks the load program each answer that rests on the load, once the units ended, and keeps what it read where each
    /// answer is the same, the recorder saw all, and all that it read still is as it read it. Else nothing that rests on the
    /// load is kept, a set of this run is none, and standard error says why. `left` is what the run leaves for a run
    /// without the plug-in.
    pub fn end_load(
        &mut self,
        program: std::result::Result<Program, String>,
        mut left: Option<Left>,
    ) -> Result<Option<Left>> {
        let Some(state) = self.load.as_ref().filter(|state| state.runs) else { return Ok(left) };
        let (load, settings, was) = (state.load.clone(), state.settings.clone(), state.answer.clone());
        // Where the recorded load held and the program runs after the units, what the record read and was asked stays in
        // it: both were so in the same state, and the next run checks all of it.
        let facts = &self.store.facts;
        let fact = |note: &NoteNo| {
            let note = facts.notes.get(*note);
            (facts.questions.get(note.question).clone(), note.answer.clone())
        };
        let (held, before): (Vec<Fact>, Vec<Question>) =
            (state.read.iter().map(fact).collect(), state.asked.iter().cloned().collect());
        let old = self.store.facts.note(Question::Load(load::PROJECT.to_owned()), was);
        let (began, cpu) = (Instant::now(), profile::children_cpu_ms());
        let settled = program.and_then(|program| {
            // What the program was handed as it started, and not what a program would be handed now.
            let handed = program.handover().map(|handover| load::handed(handover, &self.maker, &load, &settings));
            self.settle_load(program, &load, old).and_then(|read| match handed {
                Some(Ok(handed)) => Ok((handed, read)),
                Some(Err(error)) => Err(format!("what it was handed has no digest: {error}")),
                None => Err("nobody watched it".to_owned()),
            })
        });
        profile::note("load_wait_ms", u64::try_from(began.elapsed().as_millis()).unwrap_or(u64::MAX));
        profile::note("load_cpu_ms", profile::children_cpu_ms().saturating_sub(cpu));
        let (answer, read, asked) = match settled {
            Ok((handed, (mut read, mut asked))) => {
                read.extend(held);
                read.sort();
                read.dedup();
                asked.extend(before);
                asked.sort();
                asked.dedup();
                self.store.keep_load(&self.maker, &load, &handed, &read, &asked)?;
                let answer = load::answer_of(&handed, &read);
                let read: Vec<NoteNo> =
                    read.into_iter().map(|(asked, got)| self.store.facts.note(asked, got)).collect();
                let new = self.store.facts.note(Question::Load(load::PROJECT.to_owned()), answer.clone());
                self.today.replace_note(old, Some(new));
                if let Some(Left::Set(set)) = &mut left {
                    set.facts.retain(|one| *one != old);
                    set.facts.extend(&read);
                    set.facts.sort_unstable();
                    set.facts.dedup();
                }
                (answer, read, asked.into_iter().collect())
            }
            Err(why) => {
                eprintln!("load: not recorded: {why}");
                self.today.replace_note(old, None);
                if let Some(Left::Set(_)) = left {
                    left = Some(Left::Reasons(vec![format!("the load of the project is not recorded: {why}")]));
                }
                (Answer::Unknown, Vec::new(), BTreeSet::new())
            }
        };
        self.world.set_load(load::PROJECT, answer.clone());
        self.load = Some(load::State { load, settings, asked, answer, read, runs: false });
        self.today.close(&self.store, &self.maker)?;
        Ok(left)
    }

    /// What the load program read, and the questions that it was asked, or why it is not recorded.
    fn settle_load(
        &mut self,
        mut program: Program,
        load: &Load,
        old: NoteNo,
    ) -> std::result::Result<(Vec<Fact>, Vec<Question>), String> {
        program.greet().map_err(|error| format!("it did not say which plug-in it is: {error}"))?;
        let (name, version) = (program.name().to_owned(), program.version().to_owned());
        if (name.as_str(), version.as_str()) != (self.maker.plugin.as_str(), self.maker.version.as_str()) {
            let plugin = format!("{} {}", self.maker.plugin, self.maker.version);
            return Err(format!("it says that it is {name} {version}, and the plug-in is {plugin}"));
        }
        let asked = self.today.resting_on(old);
        if asked.iter().any(|((asker, _), _)| asker.is_some()) {
            return Err("an answer that rests on it depends on who asks".to_owned());
        }
        let questions: Vec<Question> =
            asked.iter().map(|((_, question), _)| self.store.facts.questions.get(*question).clone()).collect();
        if !questions.is_empty() {
            let given = program.answer(None, questions.clone(), Vec::new()).map_err(|error| error.to_string())?;
            if given.len() != questions.len() {
                return Err(format!("it gave {} answers to {} questions", given.len(), questions.len()));
            }
            for ((question, (_, kept)), given) in questions.iter().zip(&asked).zip(given) {
                if !holds(kept, &load::given(given, question)?) {
                    return Err(format!("the two loads differ: {}", text(question)));
                }
            }
        }
        let (failed, seen) = program.end_seen(&load.leaves_out).map_err(|error| format!("it did not end: {error}"))?;
        if let Some(how) = failed {
            return Err(format!("it ended with {how}"));
        }
        let seen = seen.ok_or_else(|| "nobody watched it".to_owned())?;
        if let Some(missing) = &seen.missing {
            return Err(format!("the recorder did not see all that it used: {missing}"));
        }
        let read = load::read(seen, self.world.root(), &load.leaves_out);
        // What it read is looked at anew, after the units: a change between the two loads, or since, shows here.
        self.world.moved();
        let is_other = |(question, answer): &&Fact| !self.world.answer(question).is_some_and(|now| holds(answer, &now));
        if let Some((question, _)) = read.iter().find(is_other) {
            return Err(format!("{} is not as it was when it read it", text(question)));
        }
        Ok((read, questions))
    }

    /// Asks the plug-in every question that a layer answers today, and gives how many those are and which answers differ.
    pub fn check(&mut self) -> Result<(usize, Vec<Difference>)> {
        // As in each other command, a plug-in is first asked for its units. It may learn there what it needs for the rest.
        self.units(None)?;
        let (now, ended) = (self.now()?, self.ended());
        let (today, mut from) = self.sources();
        today.check(&mut from, now, ended)
    }

    /// A moment that has begun. What changed right before it can count as changed since then, which only costs time.
    fn now(&self) -> Result<Moment> {
        self.store.moment().map(Moment::now)
    }

    fn ended(&self) -> u64 {
        self.plugin.as_ref().map_or(0, |plugin| plugin.ended())
    }

    /// Forgets which outputs are of units that are not among these.
    pub fn only<'u>(&mut self, units: impl Iterator<Item = &'u str>) {
        let units: BTreeSet<&str> = units.collect();
        self.made.retain(|_, unit| units.contains(unit.as_str()));
    }

    /// Makes these units run, also where a record holds.
    pub fn force(&mut self, units: impl IntoIterator<Item = String>) {
        self.forced = units.into_iter().collect();
    }

    /// The same for each unit, also one that another unit makes.
    pub fn force_all(&mut self) {
        self.forces_all = true;
    }

    /// The record that [`Engine::hold`] found to hold.
    pub fn used(&self, unit: &str) -> Option<Rc<Record>> {
        self.held.get(unit)?.record.clone()
    }

    /// The outputs of a unit that is settled.
    pub fn outputs(&self, unit: &str) -> Option<&BTreeMap<String, Kept>> {
        self.settled.get(unit).map(|one| &one.outputs)
    }

    /// The units that make something that each of these units asked about by its path when it ran, as far as the results of
    /// all these units say what each makes. Every result counts that a decision can use, since an older one can come back.
    pub fn reads<'u>(
        &self,
        units: &[Unit],
        makers: impl Iterator<Item = &'u str>,
    ) -> BTreeMap<String, BTreeSet<String>> {
        let made = || {
            let mut made = BTreeSet::new();
            for unit in makers {
                let records = self.store.records(unit).iter().chain(self.store.older(unit));
                let done = records.filter(|record| record.ended == Ended::Done);
                for kept in done.flat_map(|record| record.outputs.values()) {
                    if let Kept::Path(path, _) = kept
                        && let Some(at) = self.world.places().at(path)
                    {
                        made.insert((at, unit.to_owned()));
                    }
                }
            }
            made
        };
        self.store.reads(units, made, |path| self.world.place(path))
    }

    /// Whether this unit may have seen something else than what is there now at some path where one of these others makes
    /// something, by the record that it was kept for or that its run made.
    pub fn sees_another(&self, unit: &str, others: &BTreeSet<&str>) -> bool {
        if self.held.get(unit).is_some_and(|held| held.moved) {
            return true;
        }
        let record = self.used(unit).or_else(|| self.store.records(unit).first().cloned());
        let Some(record) = record else { return true };
        let is_theirs = |path: &str| {
            let place = self.world.place(path);
            let above = place.ancestors().filter_map(|place| self.made.get(place));
            let below = self.made.range(place.clone()..).take_while(|(one, _)| one.starts_with(&place));
            above.chain(below.map(|(_, unit)| unit)).any(|unit| others.contains(unit.as_str()))
        };
        let notes = record.notes.iter().flat_map(|list| list.iter()).map(|note| self.store.facts.notes.get(*note));
        notes.into_iter().any(|note| match self.store.facts.questions.get(note.question) {
            question @ (Question::File(path)
            | Question::Link(path)
            | Question::Dir(path)
            | Question::DirWithout(path, _)
            | Question::OthersIn(path, _)
            | Question::Tree(path)) => is_theirs(path) && self.world.answer(question).as_ref() != Some(&note.answer),
            _ => false,
        })
    }

    /// Says whether units run now that this engine did not start. Nobody hears when one of them ends.
    pub fn others_run(&mut self, others_run: bool) {
        self.today.others_run = others_run;
    }

    /// Where the times of the file systems of outputs can be had ([`crate::clock`]).
    pub fn clock(&self) -> Clock {
        Clock::new(self.store.clock_dir(), self.world.places().clone())
    }

    /// Why nothing can be kept that units wrote on some file system, once for each such file system that held an output.
    pub fn clocks(&self) -> impl Iterator<Item = &String> {
        self.clocks.values()
    }

    /// The paths of all outputs of units that are settled.
    pub fn made(&self) -> impl Iterator<Item = &PathBuf> {
        self.made.keys()
    }

    /// The questions of the plug-in in the records that [`Engine::hold`] found to hold, each with who asks it there.
    pub fn asked(&self) -> BTreeSet<AskedBy> {
        let facts = &self.store.facts;
        let mut all = BTreeSet::new();
        for held in self.held.values() {
            let asker = held.asker.map(|asker| self.today.name(asker).to_owned());
            let notes = held.record.iter().flat_map(|record| &record.notes).flat_map(|list| list.iter());
            let own = notes.map(|note| facts.question(*note)).filter(|question| matches!(question, Question::Own(..)));
            all.extend(own.map(|question| (asker.clone(), question.clone())));
            all.extend(held.standpoint.map(|note| (None, facts.question(note).clone())));
        }
        all
    }

    /// Asks the plug-in all these questions, and what their answers rest on, whatever a layer holds.
    pub fn anew(&mut self, asked: &BTreeSet<AskedBy>) -> Result<Answers> {
        self.units(None)?;
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        for (asker, question) in asked {
            let asker = asker.as_deref().map(|asker| self.today.asker(asker));
            let question = self.number(question.clone());
            of_asker.entry(asker).or_default().push(question);
        }
        let (now, ended) = (self.now()?, self.ended());
        let (today, mut from) = self.sources();
        today.anew(&mut from, now, ended, &of_asker)
    }

    /// The answers of [`Engine::anew`], if it was just called, that are others than these from before a moment, although by
    /// all that they rest on nothing changed since then.
    pub fn unsaid(&mut self, before: &Answers, moment: Moment) -> Vec<Difference> {
        let (today, from) = self.sources();
        today.unsaid(&from, before, moment)
    }

    /// Whether the plug-in can be asked something now.
    pub fn can_ask(&self) -> bool {
        self.plugin.as_ref().is_none_or(|plugin| self.open.len() < plugin.takes())
    }

    /// How many requests are open.
    pub fn open(&self) -> usize {
        self.open.len()
    }

    /// Takes answers that a host found. They count for the next [`Engine::hold`] only.
    pub fn found(&mut self, asker: Option<String>, facts: Vec<(Question, Given)>) {
        self.given.extend(facts.into_iter().map(|(question, given)| (asker.clone(), question, given)));
    }

    fn sources(&mut self) -> (&mut Today, Sources<'_>) {
        let plugin = self.plugin.as_mut().map(|plugin| &mut **plugin as _);
        let from = Sources { world: &self.world, store: &mut self.store, plugin, settled: &self.settled };
        (&mut self.today, from)
    }

    fn find(&mut self, asker: Option<AskerNo>, questions: &[QuestionNo]) -> Result<()> {
        let (today, mut from) = self.sources();
        today.find(&mut from, asker, questions)
    }

    fn number(&mut self, question: Question) -> QuestionNo {
        self.store.facts.questions.number(question)
    }

    /// The value of the answer for all to this question, which the engine itself has to read.
    fn read<T: DeserializeOwned>(&self, question: QuestionNo) -> Result<Option<T>> {
        let name = || text(self.store.facts.questions.get(question));
        match self.today.for_all(question).and_then(|found| found.back.as_ref()) {
            None => Ok(None),
            Some(Back::Value(value)) => T::deserialize(&**value).on(format_args!("the value of {}", name())).map(Some),
            Some(Back::File(_)) => Err(Error::new(format!("the value of {} is a file", name()))),
        }
    }

    /// The units of the project, or those that a unit makes.
    pub fn units(&mut self, of: Option<&str>) -> Result<Vec<Unit>> {
        let question = self.number(Question::Units(of.map(str::to_owned)));
        let now = self.now()?;
        self.today.begin(now, self.ended());
        self.find(None, &[question])?;
        self.listed.insert(of.map(str::to_owned), self.answer(None, question).clone());
        let units = self.read(question)?;
        units.ok_or_else(|| Error::new(format!("{} has no value", text(self.store.facts.questions.get(question)))))
    }

    /// Which of these units hold. All that they need is settled. Each answer is found within this call, so after all that
    /// they need was settled: an answer that came before is asked again, or its layer is looked at again.
    ///
    /// All answers have to be of one moment. Where something changes while they are found, they are found once more, and a
    /// unit under which it still changes has to run.
    pub fn hold(&mut self, units: &[Unit]) -> Result<Vec<Verdict>> {
        let given = std::mem::take(&mut self.given);
        let mut is_last = false;
        loop {
            self.turn += 1;
            // While no unit runs, the looks of an earlier turn serve this one, and so does that turn's moment, which is before
            // all of them: what someone else changes after a look counts in the next run (contract, draft 29).
            let keeps = self.open.is_empty() && !self.today.others_run;
            let at = match self.world.looks_moment().filter(|_| keeps) {
                Some(at) => at,
                None => {
                    self.world.moved();
                    let at = self.store.tick().map(Moment::now)?;
                    if keeps { self.world.begin_looks(at) } else { at }
                }
            };
            // What was settled before this tick has its outputs in their places, and nobody who reads them started yet.
            for one in self.settled.values_mut() {
                one.at.get_or_insert(at);
            }
            let withdrawn = self.store.withdrawn()?;
            self.today.begin(at, self.ended());
            for (asker, question, given) in &given {
                self.take(asker.as_deref(), question, given)?;
            }
            let candidates = self.candidates(units, &withdrawn)?;
            let looks = self.look(&candidates)?;
            let decided: Vec<_> = candidates.iter().map(|candidate| self.decide(candidate, &looks)).collect();
            let changed = {
                let (today, from) = self.sources();
                today.changed(&from)
            };
            if !changed.is_empty() && !is_last {
                is_last = true;
                continue;
            }
            let mut verdicts = Vec::with_capacity(units.len());
            let mut lists = Map::default();
            for (candidate, (mut verdict, mut record)) in candidates.into_iter().zip(decided) {
                if let Some(question) = record.as_ref().and_then(|record| self.first_of(&changed, &candidate, record)) {
                    verdict =
                        Verdict::Run(Why::Excluded(format!("{} changed while it was decided", self.text(question))));
                    record = None;
                }
                let again = record.as_ref().and_then(|record| self.again(&candidate, record, &looks, &mut lists, at));
                let kept = match &verdict {
                    Verdict::Keep { observed_by, outputs } | Verdict::Restore { observed_by, outputs } => {
                        Some((*observed_by, outputs.clone()))
                    }
                    Verdict::Run(_) => None,
                };
                let seen = if kept.is_none() { self.seen(&candidate) } else { Map::default() };
                let Candidate { unit, asker, asks, before, standpoint, .. } = candidate;
                let (turn, number) = (self.turn, withdrawn.number);
                // A unit that is held again before it has a record may run already, since the first time.
                let open = self.held.remove(unit).filter(|old| old.kept.is_none() && !old.ended);
                let held = match open {
                    Some(old) => Held { kept, record, again, ..old },
                    None => {
                        let (ended, moved) = (false, false);
                        Held {
                            asker,
                            standpoint,
                            asks,
                            before,
                            seen,
                            at,
                            turn,
                            number,
                            kept,
                            record,
                            again,
                            ended,
                            moved,
                        }
                    }
                };
                // What is given out is given out under today's number.
                self.held.insert(unit.to_owned(), Held { number, ..held });
                verdicts.push(verdict);
            }
            if self.store.withdrawn()?.number == withdrawn.number {
                return Ok(verdicts);
            }
        }
    }

    /// Keeps looks in [`Engine::hold`] from now on: the engine starts every unit itself, so it knows when one may write.
    pub fn share_looks(&self) {
        self.world.share_looks();
    }

    /// Runs `work`, which starts no unit and writes nothing, with looks kept as in [`Engine::share_looks`]. Where they were
    /// not kept before, they are dropped after it: the caller can change a file next, and the engine has to see that.
    pub fn with_shared_looks<R>(&mut self, work: impl FnOnce(&mut Self) -> R) -> R {
        if self.world.shares_looks() {
            return work(self);
        }
        self.world.share_looks();
        let done = work(self);
        self.world.stop_sharing_looks();
        done
    }

    /// How many looks were at a path that had been looked at before ([`World::looked_again`]).
    /// With nothing changed, none.
    pub fn looked_again(&self) -> usize {
        self.world.looked_again()
    }

    /// How many paths were looked at, each once ([`World::paths_looked_at`]).
    pub fn paths_looked_at(&self) -> usize {
        self.world.paths_looked_at()
    }

    /// The first question of this record that is among these.
    fn first_of(&self, changed: &Set<Key>, candidate: &Candidate, record: &Record) -> Option<QuestionNo> {
        if changed.is_empty() {
            return None;
        }
        let questions =
            record.notes.iter().flat_map(|list| list.iter()).map(|note| self.store.facts.notes.get(*note).question);
        questions.into_iter().find(|one| changed.contains(&(None, *one)) || changed.contains(&(candidate.asker, *one)))
    }

    /// What the engine finds now for the questions of the newest record that it answers itself, whether that may be used or
    /// not. A run that asks them again then has something to compare.
    fn seen(&self, candidate: &Candidate) -> Map<QuestionNo, Answer> {
        let newest =
            candidate.records.iter().take(1).flat_map(|(record, _)| &record.notes).flat_map(|list| list.iter());
        let questions = newest.map(|note| self.store.facts.notes.get(*note).question);
        let answer = |question: QuestionNo| {
            let of = self.store.facts.questions.get(question);
            let found = self.today.for_all(question).map(|found| found.answer.clone());
            Some((question, found.or_else(|| self.world.answer(of))?))
        };
        let own = questions.filter(|question| World::answers(self.store.facts.questions.get(*question)));
        own.filter_map(answer).collect()
    }

    fn text(&self, question: QuestionNo) -> String {
        text(self.store.facts.questions.get(question))
    }

    fn take(&mut self, asker: Option<&str>, question: &Question, given: &Given) -> Result<()> {
        let number = self.number(question.clone());
        let asker = asker.map(|asker| self.today.asker(asker));
        let full = match given.clone() {
            Given::Full(full) => full,
            Given::Answer(answer) => Full {
                answer: Some(answer),
                text: None,
                value: None,
                file: None,
                by_asker: false,
                rests_on: Vec::new(),
                complete: Complete::Unsaid,
            },
            Given::First { .. } => return Err(Error::new(format!("the host found no answer to {}", text(question)))),
        };
        let (today, mut from) = self.sources();
        let found = found(&mut from, number, full, &mut Search::nothing())?;
        if today.insert(asker, number, found) {
            Ok(())
        } else {
            Err(Error::new(format!("the host found two answers to {}, so nothing holds", text(question))))
        }
    }

    /// The answer for a unit with this asker. An answer that depends on who asks is not known to a unit without one.
    fn answer(&self, asker: Option<AskerNo>, question: QuestionNo) -> &Answer {
        match self.today.for_all(question) {
            Some(found) if found.by_asker && asker.is_none() => &Answer::Unknown,
            _ => self.today.answer(asker, question),
        }
    }

    /// Finds what is known of each unit before it runs, and the records that may hold: the newest, and older ones for which
    /// the known questions had the same answers.
    fn candidates<'u>(&mut self, units: &'u [Unit], withdrawn: &Withdrawn) -> Result<Vec<Candidate<'u>>> {
        let first =
            units.iter().flat_map(|unit| [Question::MayKeep(unit.unit.clone()), Question::Asks(unit.unit.clone())]);
        let first: Vec<QuestionNo> = first.map(|question| self.number(question)).collect();
        if self.plugin.is_none() {
            for asks in first.iter().skip(1).step_by(2) {
                if self.today.for_all(*asks).is_none() {
                    self.today.insert(None, *asks, Found::plain(Answer::Found(String::new())));
                }
            }
        }
        self.find(None, &first)?;
        let mut candidates = Vec::with_capacity(units.len());
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        for (unit, first) in units.iter().zip(first.chunks(2)) {
            let asks: Asks = self.read(first[1])?.unwrap_or_default();
            let asker = unit.asker.as_deref().map(|asker| self.today.asker(asker));
            let known = asks.asks.iter().map(|question| self.number(question.clone()));
            let questions: Vec<QuestionNo> = first.iter().copied().chain(known).collect();
            of_asker.entry(asker).or_default().extend(&questions);
            let standpoint = unit.standpoint.clone().map(|question| self.number(question));
            of_asker.entry(None).or_default().extend(standpoint);
            candidates.push((unit, asker, asks, questions, standpoint));
        }
        self.find_all(&of_asker)?;
        let candidates = candidates.into_iter().map(|(unit, asker, asks, questions, standpoint)| {
            let mut note = |asker, question| {
                let answer = self.answer(asker, question).clone();
                self.store.facts.notes.number(Note { question, answer, for_all: None })
            };
            let before: Vec<NoteNo> = questions.into_iter().map(|question| note(asker, question)).collect();
            let standpoint = standpoint.map(|question| note(None, question));
            let standpoint = standpoint.filter(|note| self.store.facts.notes.get(*note).answer != Answer::Unknown);
            let of_same = |record: &&Rc<Record>| record.notes[0].starts_with(&before);
            let older = self.store.older(&unit.unit).iter().filter(of_same).take(OLDER);
            let records = self.store.records(&unit.unit).iter().chain(older);
            let records = records.map(|record| (record.clone(), self.excluded(record, withdrawn))).collect();
            Candidate { unit: &unit.unit, asker, asks, before, standpoint, records }
        });
        Ok(candidates.collect())
    }

    /// Finds the answers for each of these askers. The plug-in is asked in one request what is the same for all.
    fn find_all(&mut self, of_asker: &BTreeMap<Option<AskerNo>, Vec<QuestionNo>>) -> Result<()> {
        let all: Vec<QuestionNo> = of_asker.values().flatten().copied().collect();
        self.find(None, &all)?;
        of_asker.iter().try_for_each(|(asker, questions)| self.find(*asker, questions))
    }

    /// Finds all that has to be known to decide about these units, and looks at each list of notes once. What only the plug-in
    /// answers is asked first, for all lists at once, so this asks it no more often. A record holds up to its first note that
    /// does not, and nothing after that note decides: so the engine looks at what it answers itself only up to the first
    /// answer of the plug-in that is another one, and at a record's later lists only while the lists before them hold.
    fn look(&mut self, candidates: &[Candidate]) -> Result<Map<*const NoteNo, Look>> {
        let records = candidates.iter().flat_map(|candidate| &candidate.records);
        let records = records.filter(|(record, excluded)| excluded.is_none() && !record.notes.is_empty());
        let records: Vec<&Record> = records.map(|(record, _)| &**record).collect();
        let mut states = std::mem::take(&mut self.states);
        states.resize(self.store.facts.notes.len(), State::NotAsked);
        let mut asked = Vec::new();
        let all = records.iter().flat_map(|record| record.notes.iter()).flat_map(|list| list.iter());
        let of_plugin: Vec<NoteNo> = all.copied().filter(|note| !self.engine_answers(*note)).collect();
        self.find_notes(&mut states, &mut asked, of_plugin)?;
        let mut looks: Map<*const NoteNo, Look> = Map::default();
        let mut open: Vec<(&Record, usize)> = records.iter().map(|record| (*record, 0)).collect();
        while !open.is_empty() {
            let lists = open.iter().map(|(record, place)| &record.notes[*place]);
            let lists: Map<*const NoteNo, &Notes> =
                lists.filter(|list| !looks.contains_key(&list.as_ptr())).map(|list| (list.as_ptr(), list)).collect();
            let mut notes = Vec::new();
            for list in lists.values() {
                // All of the plug-in's answers are known now, so a failed one is a real failure, not one still asked.
                let fails = |note: &NoteNo| states[*note as usize] == State::Fails && !self.engine_answers(*note);
                notes.extend(list.iter().take(list.iter().position(fails).unwrap_or(list.len())));
            }
            self.find_notes(&mut states, &mut asked, notes)?;
            looks.extend(lists.iter().map(|(place, list)| (*place, Look::at(list, &states))));
            open.retain_mut(|(record, place)| {
                let holds = looks[&record.notes[*place].as_ptr()].fails.is_none();
                *place += 1;
                holds && *place < record.notes.len()
            });
        }
        for note in asked {
            states[note as usize] = State::NotAsked;
        }
        self.states = states;
        self.ask_askers(candidates, &looks)?;
        Ok(looks)
    }

    /// Whether the engine answers the question of this note itself.
    fn engine_answers(&self, note: NoteNo) -> bool {
        World::answers(self.store.facts.questions.get(self.store.facts.notes.get(note).question))
    }

    /// Finds the answers to the questions of those of these notes that nobody asked yet in this look, and what each comes to.
    fn find_notes(
        &mut self,
        states: &mut [State],
        asked: &mut Vec<NoteNo>,
        notes: impl IntoIterator<Item = NoteNo>,
    ) -> Result<()> {
        let mut new = Vec::new();
        for note in notes {
            // A note found in an earlier round keeps its state; one that is new is marked so it comes once.
            if states[note as usize] == State::NotAsked {
                states[note as usize] = State::Fails;
                new.push(note);
            }
        }
        asked.extend(&new);
        let mut questions: Vec<QuestionNo> =
            new.iter().map(|note| self.store.facts.notes.get(*note).question).collect();
        questions.sort_unstable();
        questions.dedup();
        self.find(None, &questions)?;
        for note in new {
            states[note as usize] = self.state(self.store.facts.notes.get(note));
        }
        Ok(())
    }

    /// Asks what the records of these units need for one asker. A unit runs at the first answer that differs, so it is asked
    /// in parts, in the order of the record: for all units their first part, and then a larger one for those that are open.
    fn ask_askers(&mut self, candidates: &[Candidate], looks: &Map<*const NoteNo, Look>) -> Result<()> {
        let walk = |candidate: &Candidate| {
            let compared = |record: &Record| {
                let same = candidate.sees_the_same(record);
                let (mut notes, mut fails) = (Vec::new(), false);
                for list in record.notes.iter() {
                    let look = &looks[&list.as_ptr()];
                    let depends = look.depends.iter().filter(|(_, for_all)| !(same && *for_all));
                    notes.extend(depends.map(|(place, _)| list[*place]));
                    fails = look.fails.is_some();
                    if fails {
                        break;
                    }
                }
                Compared { notes, held: 0, fails }
            };
            let records = candidate.records.iter().filter(|(_, excluded)| excluded.is_none());
            Walk::new(candidate.asker?, records.map(|(record, _)| compared(record)).collect())
        };
        let mut walks: Vec<Walk> = candidates.iter().filter_map(walk).collect();
        let mut size = self.part;
        while !walks.is_empty() {
            let mut of_asker: BTreeMap<AskerNo, Set<QuestionNo>> = BTreeMap::new();
            for walk in &walks {
                let questions = walk.part(size).iter().map(|note| self.store.facts.notes.get(*note).question);
                of_asker.entry(walk.asker).or_default().extend(questions);
            }
            let sorted = |questions: Set<QuestionNo>| {
                let mut questions: Vec<QuestionNo> = questions.into_iter().collect();
                questions.sort_unstable();
                questions
            };
            let asks: Vec<_> = of_asker.into_iter().map(|(asker, questions)| (asker, sorted(questions))).collect();
            let (today, mut from) = self.sources();
            today.find_many(&mut from, &asks)?;
            let behind = |walk: Walk| {
                let asker = Some(walk.asker);
                walk.behind(size, |note| {
                    let note = self.store.facts.notes.get(*note);
                    holds(&note.answer, self.answer(asker, note.question))
                })
            };
            walks = walks.into_iter().filter_map(behind).collect();
            size = size.saturating_mul(PART);
        }
        Ok(())
    }

    /// What a note comes to today, for every asker.
    fn state(&self, note: &Note) -> State {
        match self.today.for_all(note.question) {
            _ if note.answer == Answer::Unknown => State::Fails,
            Some(now) if now.by_asker => match &note.for_all {
                Some(then) if holds(then, &now.answer) => State::SameForAll,
                _ => State::Depends,
            },
            Some(now) if holds(&note.answer, &now.answer) => State::Holds,
            _ => State::Fails,
        }
    }

    /// The record of a unit that holds with today's answers for all, where the asker had to be asked again because one of
    /// them, or its standpoint, is another one now. Without it the asker would be asked each time until the unit runs.
    fn again(
        &mut self,
        candidate: &Candidate,
        record: &Record,
        looks: &Map<*const NoteNo, Look>,
        lists: &mut Map<*const NoteNo, Notes>,
        at: Moment,
    ) -> Option<Record> {
        candidate.standpoint.and(candidate.asker)?;
        let same = candidate.sees_the_same(record);
        let is_spared = |for_all: bool| same && for_all;
        let spared = |list: &Notes| looks[&list.as_ptr()].depends.iter().all(|(_, for_all)| is_spared(*for_all));
        if record.notes.iter().all(spared) {
            return None;
        }
        let depends = record.notes.iter().flat_map(|list| {
            let question = |place: usize| self.store.facts.notes.get(list[place]).question;
            looks[&list.as_ptr()].depends.iter().map(move |(place, for_all)| (question(*place), is_spared(*for_all)))
        });
        let depends: Set<(QuestionNo, bool)> = depends.collect();
        let mut seen = Map::default();
        let (today, from) = self.sources();
        let made = today.made(&from);
        // This record is for a later run: what it rests on is looked at anew where the kept look is older than the request.
        let fresh = today.asked_at();
        let mut is_same =
            |key| from.world.anew_since(fresh, || today.since(&from, key, at, made, &mut seen)) == Since::Same;
        // The two answers to a question were found one after the other. They belong together only if nothing changed.
        // Where the asker was spared, both are as the record has them already.
        let belong = |(question, is_spared): &(QuestionNo, bool)| {
            *is_spared || is_same((None, *question)) && is_same((candidate.asker, *question))
        };
        if !depends.iter().all(belong) {
            return None;
        }
        let notes = record.notes.iter().map(|list| {
            let with = || with_for_all(&self.today, &mut self.store.facts, list);
            lists.entry(list.as_ptr()).or_insert_with(with).clone()
        });
        let notes: Vec<Notes> = notes.collect();
        let is_new = !same || notes != record.notes;
        let (id, of) = (String::new(), Some(record.first().to_owned()));
        is_new.then(|| Record { id, of, standpoint: candidate.standpoint, notes, ..record.clone() })
    }

    /// The verdict, and the record that holds.
    fn decide(&self, candidate: &Candidate, looks: &Map<*const NoteNo, Look>) -> (Verdict, Option<Rc<Record>>) {
        let Candidate { unit, asker, records, .. } = candidate;
        let entries = records.iter().map(|(record, excluded)| Entry {
            excluded: excluded.clone(),
            changed: || {
                let same = candidate.sees_the_same(record);
                record.notes.iter().find_map(|list| {
                    let look = &looks[&list.as_ptr()];
                    let mut depends = look.depends.iter().filter(|(_, for_all)| !(same && *for_all));
                    let changed = depends.find(|(place, _)| {
                        let note = self.store.facts.notes.get(list[*place]);
                        !holds(&note.answer, self.answer(*asker, note.question))
                    });
                    changed.map(|(place, _)| *place).or(look.fails).map(|place| list[place])
                })
            },
        });
        let verdict = match decide(entries) {
            // Where something changed, it says that.
            Decision::Reuse(_) if self.forces_all || self.forced.contains(*unit) => {
                Verdict::Run(Why::Excluded("it was asked to run".to_owned()))
            }
            Decision::Reuse(place) => return (self.in_place(&records[place].0), Some(records[place].0.clone())),
            Decision::Run(None) => Verdict::Run(Why::NoRecord),
            Decision::Run(Some(Failure::Excluded(why))) => Verdict::Run(Why::Excluded(why)),
            Decision::Run(Some(Failure::Changed(note))) => {
                let facts = &self.store.facts;
                let note = facts.notes.get(note);
                let now = self.answer(*asker, note.question);
                Verdict::Run(Why::Changed {
                    question: facts.questions.get(note.question).clone(),
                    then: note.answer.clone(),
                    now: now.clone(),
                    then_text: facts.text(note.question, &note.answer).cloned(),
                    now_text: facts.text(note.question, now).cloned(),
                })
            }
        };
        (verdict, None)
    }

    fn in_place(&self, record: &Record) -> Verdict {
        let Some(observed_by) = record.observed_by else { return Verdict::Run(Why::Excluded(UNSEEN.to_owned())) };
        let outputs = record.outputs.clone();
        let without = outputs.values().find_map(|kept| match kept {
            Kept::Path(path, _) if self.world.places().at(path).is_none() => Some(path),
            _ => None,
        });
        if let Some(path) = without {
            return Verdict::Run(Why::Excluded(format!("the plug-in does not say where the place of {path} is")));
        }
        let is_there = |kept: &Kept| match kept {
            Kept::Path(path, content) => self.world.has(path, content),
            Kept::Text(_) => true,
        };
        if outputs.values().all(is_there) {
            Verdict::Keep { observed_by, outputs }
        } else {
            Verdict::Restore { observed_by, outputs }
        }
    }

    /// Settles a unit that [`Engine::hold`] said to keep, and changes nothing.
    pub fn settle(&mut self, unit: &str) {
        if let Some((_, outputs)) = self.held.get(unit).and_then(|held| held.kept.clone()) {
            self.settle_with(unit, outputs);
        }
    }

    /// Forbids the result of this record, and of each that has the same result for the same answers.
    pub fn withdraw(&mut self, record: &Record, why: &str) -> Result<()> {
        let ids: BTreeSet<String> = self.store.same(record).iter().map(|one| one.first().to_owned()).collect();
        for id in ids {
            self.store.withdraw(&Withdrawal::Record { id, why: why.to_owned() })?;
        }
        Ok(())
    }

    /// Another unit whose output is at one of these paths, or above or below it, with that path.
    fn other_maker(&self, unit: &str, outputs: &BTreeMap<String, Kept>) -> Option<String> {
        let paths = outputs.values().filter_map(|kept| match kept {
            Kept::Path(path, _) => Some(path),
            Kept::Text(_) => None,
        });
        paths.into_iter().find_map(|path| {
            let place = self.world.places().at(path)?;
            let above = place.ancestors().filter_map(|place| self.made.get(place));
            let below =
                self.made.range(place.clone()..).take_while(|(one, _)| one.starts_with(&place)).map(|(_, one)| one);
            let other = above.chain(below).find(|other| *other != unit)?;
            Some(format!("{path} is, wholly or in part, an output of {other} too"))
        })
    }

    /// Notes the outputs of a unit that has its end.
    fn settle_with(&mut self, unit: &str, outputs: BTreeMap<String, Kept>) {
        if self.settled.contains_key(unit) {
            self.made.retain(|_, other| other != unit);
        }
        for kept in outputs.values() {
            if let Kept::Path(path, _) = kept
                && let Some(at) = self.world.places().at(path)
            {
                self.made.insert(at, unit.to_owned());
            }
        }
        // A unit that can read them starts after the next decision, whose tick of the clock gives their moment.
        self.settled.insert(unit.to_owned(), Settled { turn: self.turn, at: None, outputs });
    }

    /// Why the result of this record may not be given to anybody.
    fn forbidden(&self, record: &Record, withdrawn: &Withdrawn) -> Option<String> {
        let (then, now) = (&record.maker, &self.maker);
        if (&then.plugin, &then.version) != (&now.plugin, &now.version) {
            let what = format!("{} {} made it, and this is {} {}", then.plugin, then.version, now.plugin, now.version);
            return Some(what);
        }
        withdrawn.forbids(record.first())
    }

    fn excluded(&self, record: &Record, withdrawn: &Withdrawn) -> Option<String> {
        if record.ended != Ended::Done {
            return Some(format!("it failed: {}", record.word.as_deref().unwrap_or("nobody said why")));
        }
        if let Complete::No(why) = &record.complete {
            return Some(format!("its record may miss something: {why}"));
        }
        if record.observed_by.is_none() {
            return Some(UNSEEN.to_owned());
        }
        self.forbidden(record, withdrawn)
    }

    /// Why a unit that [`Engine::hold`] said to restore runs all the same where [`Engine::give`] tries it now, or nothing.
    /// It changes nothing.
    pub fn why_not_restored(&self, unit: &str, outputs: &BTreeMap<String, Kept>) -> Result<Option<Why>> {
        if let Some(why) = self.other_maker(unit, outputs) {
            return Ok(Some(Why::Excluded(why)));
        }
        let places = self.world.places();
        for (name, kept) in outputs {
            if let Kept::Path(path, content) = kept
                && !self.world.has(path, content)
                && (places.at(path).filter(|_| places.is_below(path)).is_none() || !self.store.can_restore(content)?)
            {
                return Ok(Some(Why::OutputLost(name.clone())));
            }
        }
        Ok(None)
    }

    /// Gives out the result of a unit that [`Engine::hold`] said to keep or to restore: puts each output in its place, and
    /// settles the unit. Where that can no longer be done, the unit has to run. Where an output can not be put in its place,
    /// gives why: the unit can not be kept, and it does not run either.
    pub fn give(&mut self, unit: &str) -> Result<std::result::Result<Verdict, String>> {
        let held = self.held.get(unit).and_then(|held| Some((held.number, held.kept.clone()?)));
        let (number, (observed_by, outputs)) =
            held.ok_or_else(|| Error::new(format!("{unit} has no result to give out")))?;
        let withdrawn = || Why::Excluded("something was withdrawn since it was decided".to_owned());
        if self.store.withdrawn()?.number != number {
            return Ok(Ok(Verdict::Run(withdrawn())));
        }
        if let Some(why) = self.other_maker(unit, &outputs) {
            return Ok(Ok(Verdict::Run(Why::Excluded(why))));
        }
        for (name, kept) in &outputs {
            if let Kept::Path(path, content) = kept
                && !self.world.has(path, content)
            {
                // The engine writes here: no look from before serves a later decision.
                self.world.moved();
                let at = self.world.places().at(path).filter(|_| self.world.places().is_below(path));
                match at.map_or(Ok(false), |at| self.store.restore(content, &at)) {
                    Ok(true) => {}
                    Ok(false) => return Ok(Ok(Verdict::Run(Why::OutputLost(name.clone())))),
                    Err(error) => return Ok(Err(format!("its output {name} can not be put back: {error}"))),
                }
            }
        }
        if self.store.withdrawn()?.number != number {
            return Ok(Ok(Verdict::Run(withdrawn())));
        }
        self.settle_with(unit, outputs.clone());
        self.out.insert(unit.to_owned(), number);
        if let Some(record) = self.held.get(unit).and_then(|held| held.record.as_ref()) {
            self.store.uses(record);
        }
        if let Some(again) = self.held.get_mut(unit).and_then(|held| held.again.take()) {
            self.keep_later(again);
        }
        Ok(Ok(Verdict::Keep { observed_by, outputs }))
    }

    /// Asks the plug-in to run these units. Gives the number of the request.
    pub fn start(&mut self, units: Vec<(String, Why)>) -> Result<u64> {
        // The units can write anything: no look from before serves a later decision, nor what they read ([`Engine::hold`]).
        self.world.moved();
        let id = self.next;
        self.next += 1;
        let names = units.iter().map(|(unit, _)| unit.clone()).collect();
        let withdrawn = self.store.withdrawn()?;
        let one = |(unit, why): (String, Why)| Do { outputs: self.before(&unit, &withdrawn), unit, why };
        let units = units.into_iter().map(one).collect();
        let plugin = self.plugin.as_deref_mut().ok_or_else(|| Error::new("there is no plug-in to run units"))?;
        plugin.start(id, units)?;
        self.open.insert(id, names);
        Ok(id)
    }

    /// The outputs of the newest result of a unit that is not forbidden, where they still are somewhere.
    fn before(&self, unit: &str, withdrawn: &Withdrawn) -> BTreeMap<String, Before> {
        let is_free = |record: &&Rc<Record>| record.ended == Ended::Done && self.forbidden(record, withdrawn).is_none();
        let done = self.store.records(unit).iter().find(is_free);
        let outputs = done.into_iter().flat_map(|record| &record.outputs).filter_map(|(name, kept)| {
            let before = match kept {
                Kept::Text(text) => Before::Text(text.clone()),
                Kept::Path(path, content) if self.world.has(path, content) => {
                    Before::Path(self.world.places().at(path)?)
                }
                Kept::Path(_, content) => Before::Path(self.store.file(content)?),
            };
            Some((name.clone(), before))
        });
        outputs.collect()
    }

    /// Waits for the next thing that the plug-in says of the units that run. `None` where it says nothing until then.
    pub fn event(&mut self, until: Option<Instant>) -> Result<Option<Heard>> {
        let plugin = self.plugin.as_deref_mut().ok_or_else(|| Error::new("there is no plug-in to wait for"))?;
        match plugin.event(until)? {
            Some(event) => self.hear(event).map(Some),
            None => Ok(None),
        }
    }

    /// Writes the records of the units that ended, though their request did not. The plug-in cannot be asked again whether
    /// its own known questions have the same answers, so a record with one of them is not complete.
    pub fn rescue(&mut self) -> Result<()> {
        for (_, (ran, outputs, used)) in std::mem::take(&mut self.ran) {
            if ran.ended != Ended::NotRun
                && let Ok(record) = self.record(ran, outputs, used, &mut SharedLists::new(), None)
            {
                self.keep_later(record);
            }
        }
        self.write()
    }

    /// Ends all that runs. Gives the units that had not ended.
    pub fn abandon(&mut self) -> Result<Vec<String>> {
        let open: Vec<String> = std::mem::take(&mut self.open).into_values().flatten().collect();
        let plugin = self.plugin.as_deref_mut().ok_or_else(|| Error::new("there is no plug-in to end"))?;
        plugin.restart()?;
        let ended: Vec<String> = open.iter().filter(|unit| self.ran.contains_key(*unit)).cloned().collect();
        let open = open.into_iter().filter(|unit| !self.ran.contains_key(unit)).collect();
        self.finish(ended, true)?;
        self.facts.clear();
        self.shared.clear();
        Ok(open)
    }

    /// Takes what was said of the units that run.
    pub fn hear(&mut self, event: Event) -> Result<Heard> {
        match event {
            Event::Facts(facts) => {
                for one in facts {
                    let told = self.told(one)?;
                    self.facts.push(told);
                }
            }
            Event::Stamps(stamps) => self.world.remember(stamps),
            Event::Shared(name, asked) => {
                let asked = asked.into_iter().map(|one| self.told(one)).collect::<Result<_>>()?;
                if self.shared.insert(name.clone(), asked).is_some() {
                    return Err(Error::new(format!("two shared lists have the name {name}")));
                }
            }
            Event::Ran(ran) if ran.observed_by == Some(Observer::Engine) => {
                return Err(Error::new(format!(
                    "of {} it says that the engine saw it, which only the engine can say",
                    ran.unit
                )));
            }
            Event::Ran(ran) => return self.hear_end(ran, Vec::new()),
            Event::Watched(ran, used, moved) => {
                let unit = ran.unit.clone();
                let heard = self.hear_end(Ran { observed_by: Some(Observer::Engine), ..ran }, used)?;
                self.held.entry(unit).and_modify(|held| held.moved = moved);
                return Ok(heard);
            }
            Event::Done(id) => {
                let units = self.open.remove(&id);
                self.finish(units.ok_or_else(|| Error::new(format!("no request has the number {id}")))?, false)?;
                return Ok(Heard::Done(id));
            }
        }
        Ok(Heard::More)
    }

    /// Takes that a unit ended.
    fn hear_end(&mut self, mut ran: Ran, mut used: Vec<Asked>) -> Result<Heard> {
        let unit = ran.unit.clone();
        if !self.held.contains_key(&unit) || self.ran.contains_key(&unit) {
            return Err(Error::new(format!("{unit} ended, and it was not asked to run")));
        }
        let mut outputs = BTreeMap::new();
        if ran.ended == Ended::Done {
            // Where nobody took the times when the line came, the plug-in is in this process and says it now.
            let said = ran.said_at.take().unwrap_or_else(|| self.clock().take(ran.outputs.values()));
            let mut search = self.world.places().search();
            for (name, output) in &ran.outputs {
                match self.keep(output, &mut search)? {
                    Ok(kept) => drop(outputs.insert(name.clone(), kept)),
                    Err(why) => {
                        ran.ended = Ended::Failed;
                        ran.word = Some(why);
                    }
                }
            }
            // What changed after the line came is no part of what the unit made, though the store took it.
            let changed = |(name, output): (&String, &Output)| match output {
                Output::Path(path) => Some((name.clone(), said.changed(&self.world.places().at(path)?)?)),
                Output::Text(_) => None,
            };
            if let Some((name, doubt)) = ran.outputs.iter().find_map(changed) {
                if let Some((device, why)) = &doubt.clock {
                    self.clocks.entry(*device).or_insert_with(|| why.clone());
                }
                if !matches!(ran.complete, Complete::No(_)) {
                    ran.complete = Complete::No(format!("its output {name} {}", doubt.why));
                }
            }
            for place in search.found() {
                used.extend(self.knows(place));
            }
            if let Some(why) = self.other_maker(&unit, &outputs) {
                ran.ended = Ended::Failed;
                ran.word = Some(why);
            }
        }
        if ran.ended == Ended::Done {
            self.out.remove(&unit);
            self.settle_with(&unit, outputs.clone());
        }
        let (ended, word) = (ran.ended, ran.word.clone());
        self.ran.insert(unit.clone(), (ran, outputs, used));
        Ok(Heard::Ended { unit, ended, word })
    }

    fn told(&mut self, asked: Asked) -> Result<Told> {
        let facts = &mut self.store.facts;
        Ok(match asked {
            Asked::Fact(place) => {
                *self.facts.get(place).ok_or_else(|| Error::new(format!("no fact has the number {place}")))?
            }
            Asked::Got(question, answer) => Told::Note(facts.note(question, answer)),
            Asked::Said(question, answer, text) => {
                let question = facts.questions.number(question);
                facts.say(question, answer.clone(), text);
                Told::Note(facts.notes.number(Note { question, answer, for_all: None }))
            }
            Asked::Alone(question) => Told::Alone(facts.questions.number(question)),
        })
    }

    /// That a unit knows where this place is.
    fn knows(&self, place: String) -> Option<Asked> {
        let question = Question::Place(place);
        let answer = self.world.answer(&question)?;
        Some(Asked::Got(question, answer))
    }

    /// Keeps an output, or says why that cannot be one.
    fn keep(&self, output: &Output, search: &mut Search) -> Result<std::result::Result<Kept, String>> {
        let path = match output {
            Output::Text(text) => {
                search.whole(text.as_bytes());
                return Ok(Ok(Kept::Text(text.clone())));
            }
            Output::Path(path) => path,
        };
        let places = self.world.places();
        let Some(at) = places.at(path) else {
            return Ok(Err(format!("it says that it made {path}, and the plug-in does not say where that place is")));
        };
        if !places.is_below(path) {
            return Ok(Err(format!("it says that it made {:?}, which is no path below the project", path.path)));
        }
        Ok(match self.store.put(&at, search)? {
            Some(content) => Ok(Kept::Path(places.relative(path), content)),
            None => Err(format!("it says that it made {path}, which is not there")),
        })
    }

    /// Makes the records of all units that ran and have none yet, for a host. Gives the units whose result was given out
    /// before something was withdrawn.
    pub fn finish_all(&mut self) -> Result<Vec<String>> {
        let units = self.ran.keys().cloned().collect();
        self.finish(units, false)?;
        self.shared.clear();
        self.flush()?;
        let number = self.store.withdrawn()?.number;
        let old: Vec<String> =
            self.out.iter().filter(|(_, one)| **one != number).map(|(unit, _)| unit.clone()).collect();
        self.out.retain(|_, one| *one == number);
        Ok(old)
    }

    /// Makes the records of these units, which all ended. What changed since they were decided makes a record
    /// incomplete, because nobody knows which of the two the run saw.
    /// `is_cut` says that the plug-in was ended before it had said all.
    fn finish(&mut self, units: Vec<String>, is_cut: bool) -> Result<()> {
        let mut lists = SharedLists::new();
        let mut ran = Vec::with_capacity(units.len());
        for unit in units {
            let one = self.ran.remove(&unit).ok_or_else(|| Error::new(format!("nobody said how {unit} ended")))?;
            if one.0.ended != Ended::NotRun {
                ran.push(one);
            }
        }
        self.ask_again(ran.iter().map(|(ran, ..)| ran.unit.as_str()))?;
        let mut seen = HashMap::new();
        for (ran, outputs, used) in ran {
            let changed = self.changed(&ran.unit, &mut seen);
            let mut short = is_cut.then(|| (ran.clone(), outputs.clone()));
            let record = match (self.record(ran, outputs, used, &mut lists, Some(&changed)), short.take()) {
                (Err(_), Some((mut ran, outputs))) => {
                    ran.asked.clear();
                    ran.parts.clear();
                    ran.shared.clear();
                    ran.complete = Complete::No("the plug-in was ended before it had said all of it".to_owned());
                    self.record(ran, outputs, Vec::new(), &mut lists, Some(&changed))?
                }
                (record, _) => record?,
            };
            self.keep_later(record);
        }
        if self.write_by().is_some_and(|by| by <= Instant::now()) { self.flush() } else { Ok(()) }
    }

    /// The known questions of the plug-in for this unit, and its standpoint, each with what was found before it ran.
    fn known_of_plugin(&self, unit: &str) -> Vec<(Key, Answer)> {
        let Some(held) = self.held.get(unit).filter(|_| self.plugin.is_some()) else { return Vec::new() };
        let notes =
            held.before.iter().map(|note| (held.asker, note)).chain(held.standpoint.iter().map(|one| (None, one)));
        let notes = notes.map(|(asker, note)| (asker, self.store.facts.notes.get(*note)));
        let is_own = |note: &Note| {
            matches!(self.store.facts.questions.get(note.question), Question::Own(..) | Question::Asks(_))
        };
        let notes = notes.filter(|(_, note)| is_own(note));
        notes.map(|(asker, note)| ((asker, note.question), note.answer.clone())).collect()
    }

    /// Asks the plug-in again what was known of these units before they ran. A host has no plug-in to ask, and has to see to
    /// this itself.
    fn ask_again<'u>(&mut self, units: impl Iterator<Item = &'u str>) -> Result<()> {
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        for (asker, question) in units.flat_map(|unit| self.known_of_plugin(unit)).map(|(key, _)| key) {
            of_asker.entry(asker).or_default().push(question);
        }
        if of_asker.is_empty() {
            return Ok(());
        }
        let now = self.now()?;
        self.today.begin(now, self.ended());
        self.find_all(&of_asker)
    }

    /// The questions among those of [`Engine::ask_again`] of which nobody can say that they are the same since this unit was
    /// decided, each with what is known. What a unit of this build wrote since then at a path on which a known question rests
    /// counts as a change, because this one may have read it half made. It does not for a standpoint, which rests on what the
    /// unit needs.
    /// `seen` has what was found for units that were decided at the same turn.
    fn changed(&mut self, unit: &str, seen: &mut HashMap<(u64, bool), Map<Key, Since>>) -> Map<Key, Since> {
        let known = self.known_of_plugin(unit);
        let mut changed = Map::default();
        let Some((at, turn, standpoint)) = self.held.get(unit).map(|held| (held.at, held.turn, held.standpoint)) else {
            return changed;
        };
        let standpoint = standpoint.map(|note| self.store.facts.notes.get(note).question);
        for (key, then) in known {
            let is_other = *self.answer(key.0, key.1) != then;
            let is_standpoint = Some(key.1) == standpoint && key.0.is_none();
            let made = if is_standpoint { Made::All } else { Made::Named };
            let (today, from) = self.sources();
            let seen = seen.entry((turn, is_standpoint)).or_default();
            match today.since(&from, key, at, made, seen) {
                Since::Same if !is_other => {}
                Since::CannotTell if !is_other => drop(changed.insert(key, Since::CannotTell)),
                _ => drop(changed.insert(key, Since::Changed)),
            }
        }
        changed
    }

    fn keep_later(&mut self, record: Record) {
        if self.pending.is_empty() {
            self.pending_since = Instant::now();
            self.pending_at = None;
        }
        if let Some(held) = self.held.get(&record.unit).filter(|_| record.of.is_none()) {
            self.pending_at = Some(self.pending_at.map_or(held.at, |at| at.min(held.at)));
        }
        self.pending.push(record);
    }

    /// When [`Engine::flush`] has to be called, so that no result waits for long. `None` where nothing waits, or where the
    /// plug-in has to be asked first and cannot be now.
    pub fn write_by(&self) -> Option<Instant> {
        let asks = self.pending.iter().any(|record| record.standpoint.is_some());
        let by = if self.pending.len() >= PENDING {
            self.pending_since
        } else {
            self.pending_since + if asks { WAITS_TO_ASK } else { WAITS }
        };
        (!self.pending.is_empty() && (!asks || self.can_ask())).then_some(by)
    }

    /// Makes the record of a unit that ran. `changed` has the known questions of the plug-in that are not surely the same
    /// since it was decided, or is `None` where the plug-in cannot be asked.
    fn record(
        &mut self,
        ran: Ran,
        outputs: BTreeMap<String, Kept>,
        used: Vec<Asked>,
        lists: &mut SharedLists,
        changed: Option<&Map<Key, Since>>,
    ) -> Result<Record> {
        let unit = ran.unit;
        let held = self.held.get(&unit).ok_or_else(|| Error::new(format!("nobody asked whether {unit} holds")))?;
        let (under, asker, before) = (held.number, held.asker, held.before.clone());
        let asks_all = held.asks.complete == Complete::Yes;
        let mut parts: Vec<String> = ran.parts.iter().flat_map(|part| part.files.iter().cloned()).collect();
        parts.sort_unstable();
        let asked = ran.asked.into_iter().chain(ran.parts.into_iter().flat_map(|part| part.asked));
        let asked = asked.map(|one| self.told(one)).collect::<Result<Vec<Told>>>()?;
        let (own, mut alone) = self.notes(&asked, &[])?;
        let used = used.into_iter().map(|one| self.told(one)).collect::<Result<Vec<Told>>>()?;
        let (used, _) = self.notes(&used, &parts)?;
        let mut first: Vec<NoteNo> = before.iter().copied().chain(own).chain(used).collect();
        let mut knows = self.named_by(&first);
        let mut shared: Vec<Notes> = Vec::new();
        // A process that lives through several units read what it shares before all of them but the first were decided, so
        // the answer of today is not what it saw. Only the plug-in knows when it read.
        let mut unanswered = None;
        for name in ran.shared {
            let key = (name, parts.clone());
            if !lists.contains_key(&key) {
                let list = self.shared.get(&key.0).cloned();
                let list = list.ok_or_else(|| Error::new(format!("{unit} shares {}, which nobody gave", key.0)))?;
                let (list, alone) = self.notes(&list, &parts)?;
                let of_list = self.named_by(&list);
                lists.insert(key.clone(), (list.into(), alone, of_list));
            }
            let (list, of_list, places) = &lists[&key];
            unanswered = unanswered.or_else(|| of_list.first().copied());
            alone.extend(of_list);
            knows.extend(places.iter().cloned());
            shared.push(list.clone());
        }
        for place in knows {
            if let Some(Asked::Got(question, answer)) = self.knows(place) {
                let note = self.store.facts.note(question, answer);
                if !first.contains(&note) {
                    first.push(note);
                }
            }
        }
        let notes: Vec<Notes> = std::iter::once(first.into()).chain(shared).collect();
        let mut complete = match ran.complete {
            Complete::Unsaid if asks_all => Complete::Yes,
            said => said,
        };
        let mut miss = |why: String| {
            if complete == Complete::Yes {
                complete = Complete::No(why);
            }
        };
        if let Some(note) = unanswered {
            let question = self.store.facts.notes.get(note).question;
            miss(format!("{} is shared without the answer that the process got", self.text(question)));
        }
        let held = &self.held[&unit];
        let mut moved = held.moved;
        let is_said = |note: &NoteNo| {
            let own = &notes[0][before.len()..];
            !alone.contains(note) && (own.contains(note) || notes[1..].iter().any(|list| list.contains(note)))
        };
        for note in alone.iter().chain(&before) {
            match self.doubt(held, *note, before.contains(note)) {
                None => {}
                // The run says that it got this answer too, so what came and went made no difference to it.
                Some((Since::CannotTell, _)) if is_said(note) => {}
                Some((_, why)) => {
                    moved = true;
                    miss(why);
                }
            }
        }
        let facts = &self.store.facts;
        for note in &before {
            let question = facts.notes.get(*note).question;
            let is_list = matches!(facts.questions.get(question), Question::Asks(_));
            if !is_list && !matches!(facts.questions.get(question), Question::Own(..)) {
                continue;
            }
            let Some(changed) = changed else {
                miss(format!("{} was not asked again after it ran", self.text(question)));
                continue;
            };
            match changed.get(&(asker, question)) {
                Some(Since::Changed) => {
                    moved = true;
                    miss(format!("{} changed while it ran", self.text(question)));
                }
                // For a list of questions its own answers count.
                Some(Since::CannotTell) if !is_list && !is_said(note) => {
                    moved = true;
                    let why =
                        "nothing says what it rests on, and the plug-in does not give the answer that the run got";
                    miss(format!("nobody can tell if {} changed while it ran, because {why}", self.text(question)));
                }
                _ => {}
            }
        }
        if asks_all {
            let known: Set<QuestionNo> = before.iter().map(|note| facts.notes.get(*note).question).collect();
            for note in notes.iter().flat_map(|list| list.iter()) {
                let question = facts.question(*note);
                // A place is no input that the plug-in forgot. The engine found that the unit knows it.
                if !matches!(question, Question::Place(_)) && !known.contains(&facts.notes.get(*note).question) {
                    miss(format!("it asked {}, which was not known before", text(question)));
                }
            }
        }
        // Without its standpoint the asker is asked, which is always right.
        let is_steady =
            |note: &NoteNo| changed.is_some_and(|all| !all.contains_key(&(None, facts.notes.get(*note).question)));
        let standpoint = held.standpoint.filter(is_steady);
        self.held.entry(unit.clone()).and_modify(|held| (held.ended, held.moved) = (true, moved));
        let (maker, id) = (self.maker.clone(), String::new());
        let (took_ms, ended, word) = (ran.took_ms, ran.ended, ran.word);
        Ok(Record {
            id,
            of: None,
            unit,
            maker,
            at_ms: 0,
            standpoint,
            under,
            took_ms,
            ended,
            word,
            complete,
            observed_by: ran.observed_by,
            outputs,
            notes,
        })
    }

    /// Why this note may not be what the run got, where the engine found the answer: before the run where `is_before`, else
    /// after it.
    fn doubt(&self, held: &Held, note: NoteNo, is_before: bool) -> Option<(Since, String)> {
        let note = self.store.facts.notes.get(note);
        let question = self.store.facts.questions.get(note.question);
        let changed = |question: &Question| Some((Since::Changed, format!("{} changed while it ran", text(question))));
        let of_path = |question: &Question, content: &Answer, is_known: bool| {
            if is_known && self.world.answer(question).as_ref() != Some(content) {
                return changed(question);
            }
            match self.world.since(question, held.at, is_known) {
                Since::Same => None,
                Since::Changed => changed(question),
                Since::CannotTell => {
                    let what = "changed while it ran, because the plug-in does not give the answer that the run got";
                    Some((Since::CannotTell, format!("nobody can tell if {} {what}", text(question))))
                }
            }
        };
        if let Question::Output(unit, name) = question {
            let one = self.settled.get(unit).filter(|one| one.turn < held.turn);
            return match one.and_then(|one| one.outputs.get(name)) {
                None => {
                    let what = "was not there when it was decided: its needs do not name";
                    Some((Since::Changed, format!("{} {what} {unit}", text(question))))
                }
                Some(Kept::Text(_)) => None,
                Some(Kept::Path(path, content)) => {
                    of_path(&self.world.question(path, content), &Answer::Found(content.clone()), true)
                }
            };
        }
        if !World::answers(question) {
            return None;
        }
        let seen = held.seen.get(&note.question);
        if seen.is_some_and(|seen| *seen != note.answer) {
            return changed(question);
        }
        of_path(question, &note.answer, is_before || seen.is_some())
    }

    /// The places whose location these notes name.
    fn named_by(&self, notes: &[NoteNo]) -> BTreeSet<String> {
        self.world.places().named_by(notes.iter().map(|note| self.store.facts.question(*note)))
    }

    /// These as notes, each once and without the files that were used only in part, and those among them that the engine
    /// answers now.
    fn notes(&mut self, told: &[Told], parts: &[String]) -> Result<(Vec<NoteNo>, Vec<NoteNo>)> {
        let mut seen = Set::with_capacity_and_hasher(told.len(), Default::default());
        let mut notes = Vec::with_capacity(told.len());
        let mut alone = Vec::new();
        for one in told {
            let (note, is_alone) = match one {
                Told::Note(note) => (*note, false),
                Told::Alone(question) => {
                    let answer = self.answer_now(*question)?;
                    (self.store.facts.notes.number(Note { question: *question, answer, for_all: None }), true)
                }
            };
            if is_in_part(self.store.facts.question(note), parts) {
                continue;
            }
            if is_alone {
                alone.push(note);
            }
            if seen.insert(note) {
                notes.push(note);
            }
        }
        // What the run also says with its answer needs no word of the engine.
        if !alone.is_empty() {
            let said = |one: &Told| if let Told::Note(note) = one { Some(*note) } else { None };
            let said: Set<NoteNo> = told.iter().filter_map(said).collect();
            alone.retain(|note| !said.contains(note));
        }
        Ok((notes, alone))
    }

    fn answer_now(&self, question: QuestionNo) -> Result<Answer> {
        let question = self.store.facts.questions.get(question);
        if let Question::Output(unit, name) = question {
            let kept = self.settled.get(unit).and_then(|one| one.outputs.get(name));
            return Ok(kept.map_or(Answer::Unknown, output));
        }
        let answer = self.world.answer(question);
        answer.ok_or_else(|| Error::new(format!("{} came without its answer, and the engine has none", text(question))))
    }

    /// Writes the records that wait.
    pub fn flush(&mut self) -> Result<()> {
        let mut records = std::mem::take(&mut self.pending);
        let added = if self.plugin.is_some() { self.add_for_all(&mut records) } else { Ok(()) };
        self.pending = records;
        self.write()?;
        added
    }

    /// Writes the records that wait, as they are.
    fn write(&mut self) -> Result<()> {
        let records = std::mem::take(&mut self.pending);
        let ran = records.iter().filter(|record| record.of.is_none()).map(|record| record.unit.clone());
        let ran: Vec<String> = ran.collect();
        let mut of_maker: Vec<(Rc<Maker>, Vec<Record>)> = Vec::new();
        for record in records {
            match of_maker.iter_mut().find(|(maker, _)| *maker == record.maker) {
                Some((_, records)) => records.push(record),
                None => of_maker.push((record.maker.clone(), vec![record])),
            }
        }
        of_maker.into_iter().try_for_each(|(maker, records)| self.store.write(&maker, records))?;
        // A record that is written is newer than all others of its unit.
        for unit in ran {
            if let Some(record) = self.store.records(&unit).first() {
                self.made_now.insert(unit, record.clone());
            }
        }
        Ok(())
    }

    /// Adds the answer for all to each note whose answer depends on the asker, where the asker has a standpoint. It is asked
    /// later than the run, and the two belong together only if the asker would get the same answer now as in its run. A unit
    /// that ended since then can make another one of it only for a unit that needs it. So the answer for all is left out where
    /// the unit needs one now that was not settled before it was decided, as after an edit since the units were listed. What it
    /// needs now says what it needed then only if its run would ask the same now, so it is also left out of a record of which
    /// anything else is not surely the same. The asker is then asked the next time.
    fn add_for_all(&mut self, records: &mut [Record]) -> Result<()> {
        let lacks = |record: &&mut Record| record.standpoint.is_some() && record.of.is_none();
        let mut records: Vec<&mut Record> = records.iter_mut().filter(lacks).collect();
        let facts = &self.store.facts;
        let notes = records.iter().flat_map(|record| record.notes.iter().flat_map(|list| list.iter()));
        let notes: Set<NoteNo> = notes.copied().collect();
        let of_plugin = |question: &QuestionNo| {
            matches!(facts.questions.get(*question), Question::Own(..) | Question::Asks(_) | Question::MayKeep(_))
        };
        let questions = notes.iter().map(|note| facts.notes.get(*note).question).filter(of_plugin);
        let mut questions: Vec<QuestionNo> = questions.collect::<Set<_>>().into_iter().collect();
        questions.sort_unstable();
        let has_own = questions.iter().any(|question| matches!(facts.questions.get(*question), Question::Own(..)));
        let Some(at) = self.pending_at.filter(|_| has_own) else { return Ok(()) };
        let listed = self.number(Question::Units(None));
        let now = self.now()?;
        self.today.begin(now, self.ended());
        self.find(None, &[&questions[..], &[listed]].concat())?;
        let units: Vec<Unit> = self.read(listed)?.unwrap_or_default();
        let needs = self.needs_settled(&units);
        let mut seen = Map::default();
        let (today, from) = self.sources();
        questions.retain(|question| today.since(&from, (None, *question), at, Made::All, &mut seen) == Since::Same);
        let steady: Set<QuestionNo> = questions.into_iter().collect();
        let others: Set<NoteNo> = notes.into_iter().filter(|note| !self.is_the_same_now(*note, &steady)).collect();
        records.retain(|record| {
            let turn = self.held.get(&record.unit).map(|held| held.turn);
            let needs = needs.get(record.unit.as_str()).copied().flatten();
            needs.zip(turn).is_some_and(|(needs, turn)| needs < turn)
                && !record.notes.iter().flat_map(|list| list.iter()).any(|note| others.contains(note))
        });
        let mut with: Map<*const NoteNo, Notes> = Map::default();
        for list in records.iter_mut().flat_map(|record| &mut record.notes) {
            let with =
                with.entry(list.as_ptr()).or_insert_with(|| with_for_all(&self.today, &mut self.store.facts, list));
            *list = with.clone();
        }
        Ok(())
    }

    /// Whether this note is what is found now. For one that depends on the asker that is known where what it rests on is the
    /// same since the run, as for these.
    fn is_the_same_now(&self, note: NoteNo, steady: &Set<QuestionNo>) -> bool {
        let note = self.store.facts.notes.get(note);
        match self.today.for_all(note.question) {
            Some(found) if found.by_asker => steady.contains(&note.question),
            Some(found) => found.answer == note.answer,
            None => self.answer_now(note.question).is_ok_and(|now| now == note.answer),
        }
    }

    /// The turn by which all was settled that each of these units needs. `None` where nobody knows: something of it is not
    /// settled or not among these units, or it makes units of its own, or some need each other.
    fn needs_settled<'u>(&self, units: &'u [Unit]) -> HashMap<&'u str, Option<u64>> {
        let by_name: HashMap<&str, &Unit> = units.iter().map(|unit| (unit.unit.as_str(), unit)).collect();
        let mut turns = HashMap::with_capacity(units.len());
        let mut open: Vec<(&Unit, bool)> = units.iter().map(|unit| (unit, false)).collect();
        while let Some((unit, are_known)) = open.pop() {
            if are_known {
                let turn = |need: &String| {
                    let one = by_name.get(need.as_str()).filter(|one| !one.makes)?;
                    Some(self.settled.get(need)?.turn.max(turns.get(one.unit.as_str()).copied().flatten()?))
                };
                let last = unit.needs.iter().map(turn).try_fold(0, |last, turn| Some(turn?.max(last)));
                turns.insert(unit.unit.as_str(), last);
            } else if !turns.contains_key(unit.unit.as_str()) {
                turns.insert(unit.unit.as_str(), None);
                open.push((unit, true));
                let needs = unit.needs.iter().filter_map(|need| by_name.get(need.as_str()));
                open.extend(needs.map(|need| (*need, false)));
            }
        }
        turns
    }
}

/// These notes, each with today's answer for all where its answer depends on the asker and this says that the two belong
/// together.
fn with_for_all(today: &Today, facts: &mut Facts, list: &Notes) -> Notes {
    let with = |note: &NoteNo| {
        let old = facts.notes.get(*note);
        if old.answer == Answer::Unknown {
            return *note;
        }
        let now = today.for_all(old.question).filter(|found| found.by_asker);
        let for_all = now.map(|found| found.answer.clone()).filter(|answer| *answer != Answer::Unknown);
        if for_all == old.for_all {
            return *note;
        }
        let note = Note { for_all, ..old.clone() };
        facts.notes.number(note)
    };
    list.iter().map(with).collect()
}

fn text(question: &Question) -> String {
    serde_json::to_string(question).unwrap_or_default()
}

/// Whether a question is about the content of one of these paths, or about something below one that is a directory.
fn is_in_part(question: &Question, parts: &[String]) -> bool {
    let is_part = |path: &str| parts.binary_search_by(|part| part.as_str().cmp(path)).is_ok();
    let is_below = |path: &str| path.match_indices('/').any(|(end, _)| end > 0 && is_part(&path[..end]));
    match question {
        Question::File(path)
        | Question::Dir(path)
        | Question::DirWithout(path, _)
        | Question::OthersIn(path, _)
        | Question::Tree(path) => is_part(path) || is_below(path),
        Question::Link(path) => is_below(path),
        _ => false,
    }
}
