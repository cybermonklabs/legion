//! What both ways to run the engine share: which units hold, and the records of what ran.

use crate::decide::{Decision, Entry, Failure, decide, holds};
use crate::facts::{Facts, Map, Note, NoteNo, Notes, QuestionNo, Set};
use crate::message::{
    Answer, Asked, Asks, Before, Complete, Do, Ended, Full, Given, Kept, Observer, Output, Question, Ran, Unit,
    Verdict, Why,
};
use crate::plugin::{Event, Plugin};
use crate::store::{Maker, Record, Store, output};
use crate::today::{AskerNo, Back, Counts, Difference, Found, Sources, Today, found};
use crate::world::World;
use crate::{Error, On, Result};
use serde::de::DeserializeOwned;
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::rc::Rc;
use std::time::{Duration, Instant, SystemTime};

/// Why a record is not used for which nobody vouches.
const UNSEEN: &str = "nobody saw all that its run did";

/// So many records at most wait to be written together, and none for longer than this. One file for each unit would be
/// many files, and records of units with a standpoint share what has to be asked for them.
const PENDING: usize = 256;
const WAITS: Duration = Duration::from_secs(1);

/// The engine, for one directory in which work is done.
pub struct Engine<'a> {
    world: World,
    store: Store,
    plugin: Option<&'a mut dyn Plugin>,
    maker: Rc<Maker>,
    today: Today,
    given: Vec<(Option<String>, Question, Given)>,
    held: HashMap<String, Held>,
    settled: HashMap<String, BTreeMap<String, Kept>>,
    open: HashMap<u64, Vec<String>>,
    next: u64,
    facts: Vec<Told>,
    shared: HashMap<String, Vec<Told>>,
    ran: HashMap<String, (Ran, BTreeMap<String, Kept>)>,
    pending: Vec<Record>,
    pending_since: Instant,
    states: Vec<State>,
}

/// A unit about which a decision was made.
struct Held {
    standpoint: Option<NoteNo>,
    asks: Asks,
    before: Vec<NoteNo>,
    at: SystemTime,
    number: u64,
    kept: Option<(Observer, BTreeMap<String, Kept>)>,
    record: Option<Rc<Record>>,
    again: Option<Record>,
}

/// A unit about which a decision is made.
struct Candidate<'u> {
    unit: &'u str,
    asker: Option<AskerNo>,
    asks: Asks,
    before: Vec<NoteNo>,
    standpoint: Option<NoteNo>,
    records: Vec<Rc<Record>>,
}

impl Candidate<'_> {
    /// Whether its asker sees what it saw when this record was made.
    fn sees_the_same(&self, record: &Record) -> bool {
        self.standpoint.is_some() && self.standpoint == record.standpoint
    }
}

/// Something that a unit asked, as far as it is known before the end of its run.
#[derive(Clone, Copy)]
enum Told {
    Note(NoteNo),
    Alone(QuestionNo),
}

/// A shared list by its name and the files that a unit used only in part: its notes without those files, and the questions
/// in it that the engine answered itself.
type SharedLists = HashMap<(String, Vec<String>), (Notes, Vec<QuestionNo>)>;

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
    pub fn new(world: World, mut store: Store, plugin: Option<&'a mut dyn Plugin>, mut maker: Maker) -> Result<Self> {
        if let Some(plugin) = &plugin {
            maker.plugin = plugin.name().to_owned();
            maker.version = plugin.version().to_owned();
        }
        let today = Today::open(&mut store, &maker)?;
        world.remember(store.stamps()?);
        Ok(Self {
            world,
            store,
            plugin,
            maker: Rc::new(maker),
            today,
            given: Vec::new(),
            held: HashMap::new(),
            settled: HashMap::new(),
            open: HashMap::new(),
            next: 0,
            facts: Vec::new(),
            shared: HashMap::new(),
            ran: HashMap::new(),
            pending: Vec::new(),
            pending_since: Instant::now(),
            states: Vec::new(),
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

    /// Writes what is not written yet: records, and the layers.
    pub fn close(&mut self) -> Result<()> {
        self.flush()?;
        self.store.keep_stamps(&self.world.seen())?;
        self.today.close(&self.store, &self.maker)
    }

    /// Asks the plug-in every question that a layer answers today, and gives how many those are and which answers differ.
    pub fn check(&mut self) -> Result<(usize, Vec<Difference>)> {
        let (today, mut from) = self.sources();
        today.check(&mut from)
    }

    /// The record that [`Engine::hold`] found to hold.
    pub fn used(&self, unit: &str) -> Option<Rc<Record>> {
        self.held.get(unit)?.record.clone()
    }

    /// The outputs of a unit that is settled.
    pub fn outputs(&self, unit: &str) -> Option<&BTreeMap<String, Kept>> {
        self.settled.get(unit)
    }

    /// The units that make something that each of these units asked about by its path when it ran, as far as the newest
    /// results of all these units say what each makes.
    pub fn reads<'u>(
        &self,
        units: &[Unit],
        makers: impl Iterator<Item = &'u str>,
    ) -> BTreeMap<String, BTreeSet<String>> {
        let mut made = BTreeMap::new();
        for unit in makers {
            let done = self.store.records(unit).iter().find(|record| record.ended == Ended::Done);
            for kept in done.into_iter().flat_map(|record| record.outputs.values()) {
                if let Kept::Path(path, _) = kept {
                    made.insert(self.world.place(path), unit.to_owned());
                }
            }
        }
        self.store.reads(units, &made, |path| self.world.place(path))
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
        self.today.forget();
        self.find(None, &[question])?;
        let units = self.read(question)?;
        units.ok_or_else(|| Error::new(format!("{} has no value", text(self.store.facts.questions.get(question)))))
    }

    /// Which of these units hold. All that they need is settled. Each answer is found within this call, so after all that
    /// they need was settled: an answer that came before is asked again, or its layer is looked at again.
    pub fn hold(&mut self, units: &[Unit]) -> Result<Vec<Verdict>> {
        let given = std::mem::take(&mut self.given);
        loop {
            let at = self.store.tick()?;
            let withdrawn = self.store.withdrawn()?;
            self.today.forget();
            for (asker, question, given) in &given {
                self.take(asker.as_deref(), question, given)?;
            }
            let candidates = self.candidates(units)?;
            let looks = self.look(&candidates)?;
            let mut verdicts = Vec::with_capacity(units.len());
            let mut lists = Map::default();
            for candidate in candidates {
                let (verdict, record) = self.decide(&candidate, &looks, |id| withdrawn.forbids(id));
                let record = record.cloned();
                let again = record.as_ref().and_then(|record| self.again(&candidate, record, &looks, &mut lists));
                let kept = match &verdict {
                    Verdict::Keep { observed_by, outputs } | Verdict::Restore { observed_by, outputs } => {
                        Some((*observed_by, outputs.clone()))
                    }
                    Verdict::Run(_) | Verdict::CannotRun(_) => None,
                };
                let Candidate { unit, asks, before, standpoint, .. } = candidate;
                let held = Held { standpoint, asks, before, at, number: withdrawn.number, kept, record, again };
                self.held.insert(unit.to_owned(), held);
                verdicts.push(verdict);
            }
            if self.store.withdrawn()?.number == withdrawn.number {
                return Ok(verdicts);
            }
        }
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
                complete: Complete::default(),
            },
            Given::First { .. } => return Err(Error::new(format!("the host found no answer to {}", text(question)))),
        };
        let (today, mut from) = self.sources();
        let found = found(&mut from, number, full)?;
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

    /// Finds what is known of each unit before it runs, and the records that may hold: the newest, and an older one that
    /// had the same answers where the known questions are all.
    fn candidates<'u>(&mut self, units: &'u [Unit]) -> Result<Vec<Candidate<'u>>> {
        let first =
            units.iter().flat_map(|unit| [Question::MayKeep(unit.unit.clone()), Question::Asks(unit.unit.clone())]);
        let first: Vec<QuestionNo> = first.map(|question| self.number(question)).collect();
        if self.plugin.is_none() {
            for asks in first.iter().skip(1).step_by(2) {
                if self.today.for_all(*asks).is_none() {
                    let nothing = Found { answer: Answer::Found(String::new()), by_asker: false, back: None };
                    self.today.insert(None, *asks, nothing);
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
        for (asker, questions) in of_asker {
            self.find(asker, &questions)?;
        }
        let candidates = candidates.into_iter().map(|(unit, asker, asks, questions, standpoint)| {
            let mut note = |asker, question| {
                let answer = self.answer(asker, question).clone();
                self.store.facts.notes.number(Note { question, answer, for_all: None })
            };
            let before: Vec<NoteNo> = questions.into_iter().map(|question| note(asker, question)).collect();
            let standpoint = standpoint.map(|question| note(None, question));
            let standpoint = standpoint.filter(|note| self.store.facts.notes.get(*note).answer != Answer::Unknown);
            let mut records = self.store.records(&unit.unit).to_vec();
            if asks.complete == Complete::Yes {
                let of_same = |record: &&Rc<Record>| record.notes[0].starts_with(&before);
                records.extend(self.store.older(&unit.unit).iter().find(of_same).cloned());
            }
            Candidate { unit: &unit.unit, asker, asks, before, standpoint, records }
        });
        Ok(candidates.collect())
    }

    /// Finds all that has to be known to decide about these units, and looks at each list of notes once.
    fn look(&mut self, candidates: &[Candidate]) -> Result<Map<*const NoteNo, Look>> {
        let records = || candidates.iter().flat_map(|candidate| &candidate.records);
        let lists = records().flat_map(|record| &record.notes).map(|list| (list.as_ptr(), list));
        let lists: Map<*const NoteNo, &Notes> = lists.collect();
        let mut states = std::mem::take(&mut self.states);
        states.resize(self.store.facts.notes.len(), State::NotAsked);
        let mut notes = Vec::new();
        for note in lists.values().flat_map(|list| list.iter()) {
            if std::mem::replace(&mut states[*note as usize], State::Fails) == State::NotAsked {
                notes.push(*note);
            }
        }
        let questions = notes.iter().map(|note| self.store.facts.notes.get(*note).question);
        let mut questions: Vec<QuestionNo> = questions.collect();
        questions.sort_unstable();
        questions.dedup();
        self.find(None, &questions)?;
        for note in &notes {
            states[*note as usize] = self.state(self.store.facts.notes.get(*note));
        }
        let looks: Map<*const NoteNo, Look> =
            lists.iter().map(|(place, list)| (*place, Look::at(list, &states))).collect();
        for note in notes {
            states[note as usize] = State::NotAsked;
        }
        self.states = states;
        let mut of_asker: BTreeMap<AskerNo, Set<QuestionNo>> = BTreeMap::new();
        for candidate in candidates {
            let Some(asker) = candidate.asker else { continue };
            for record in &candidate.records {
                let same = candidate.sees_the_same(record);
                for list in &record.notes {
                    let depends = looks[&list.as_ptr()].depends.iter().filter(|(_, for_all)| !(same && *for_all));
                    let question = |place: usize| self.store.facts.notes.get(list[place]).question;
                    of_asker.entry(asker).or_default().extend(depends.map(|(place, _)| question(*place)));
                }
            }
        }
        for (asker, questions) in of_asker {
            let mut questions: Vec<QuestionNo> = questions.into_iter().collect();
            questions.sort_unstable();
            self.find(Some(asker), &questions)?;
        }
        Ok(looks)
    }

    /// What a note comes to today, for every asker.
    fn state(&self, note: &Note) -> State {
        match self.today.for_all(note.question) {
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
    ) -> Option<Record> {
        candidate.standpoint?;
        let same = candidate.sees_the_same(record);
        let spared = |list: &Notes| looks[&list.as_ptr()].depends.iter().all(|(_, for_all)| same && *for_all);
        if record.notes.iter().all(spared) {
            return None;
        }
        let notes = record.notes.iter().map(|list| {
            lists.entry(list.as_ptr()).or_insert_with(|| with_for_all(&self.today, &mut self.store.facts, list)).clone()
        });
        let notes: Vec<Notes> = notes.collect();
        let is_new = !same || notes != record.notes;
        let (id, of) = (String::new(), Some(record.first().to_owned()));
        is_new.then(|| Record { id, of, standpoint: candidate.standpoint, notes, ..record.clone() })
    }

    /// The verdict, and the record that holds.
    fn decide<'c>(
        &self,
        candidate: &'c Candidate,
        looks: &Map<*const NoteNo, Look>,
        forbids: impl Fn(&str) -> Option<String>,
    ) -> (Verdict, Option<&'c Rc<Record>>) {
        let Candidate { asker, records, .. } = candidate;
        let entries = records.iter().map(|record| Entry {
            excluded: self.excluded(record, &forbids),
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
            Decision::Reuse(place) => return (self.in_place(&records[place]), Some(&records[place])),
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

    fn excluded(&self, record: &Record, forbids: impl Fn(&str) -> Option<String>) -> Option<String> {
        let (then, now) = (&record.maker, &self.maker);
        if (&then.plugin, &then.version) != (&now.plugin, &now.version) {
            let what = format!("{} {} made it, and this is {} {}", then.plugin, then.version, now.plugin, now.version);
            return Some(what);
        }
        if record.ended != Ended::Done {
            return Some(format!("it failed: {}", record.word.as_deref().unwrap_or("nobody said why")));
        }
        if let Complete::No(why) = &record.complete {
            return Some(format!("its record may miss something: {why}"));
        }
        if record.observed_by.is_none() {
            return Some(UNSEEN.to_owned());
        }
        forbids(record.first())
    }

    /// Gives out the result of a unit that [`Engine::hold`] said to keep or to restore: puts each output in its place, and
    /// settles the unit. Where that can no longer be done, the unit has to run.
    pub fn give(&mut self, unit: &str) -> Result<Verdict> {
        let held = self.held.get(unit).and_then(|held| Some((held.number, held.kept.clone()?)));
        let (number, (observed_by, outputs)) =
            held.ok_or_else(|| Error::new(format!("{unit} has no result to give out")))?;
        let withdrawn = || Why::Excluded("something was withdrawn since it was decided".to_owned());
        if self.store.withdrawn()?.number != number {
            return Ok(Verdict::Run(withdrawn()));
        }
        for (name, kept) in &outputs {
            if let Kept::Path(path, content) = kept
                && !self.world.has(path, content)
                && !self.store.restore(content, &self.world.place(path))?
            {
                return Ok(Verdict::Run(Why::OutputLost(name.clone())));
            }
        }
        if self.store.withdrawn()?.number != number {
            return Ok(Verdict::Run(withdrawn()));
        }
        self.settled.insert(unit.to_owned(), outputs.clone());
        if let Some(again) = self.held.get_mut(unit).and_then(|held| held.again.take()) {
            self.keep_later(again);
        }
        Ok(Verdict::Keep { observed_by, outputs })
    }

    /// Asks the plug-in to run these units. Gives the number of the request.
    pub fn start(&mut self, units: Vec<(String, Why)>) -> Result<u64> {
        let id = self.next;
        self.next += 1;
        let names = units.iter().map(|(unit, _)| unit.clone()).collect();
        let units = units.into_iter().map(|(unit, why)| Do { outputs: self.before(&unit), unit, why }).collect();
        let plugin = self.plugin.as_deref_mut().ok_or_else(|| Error::new("there is no plug-in to run units"))?;
        plugin.start(id, units)?;
        self.open.insert(id, names);
        Ok(id)
    }

    /// The outputs of the newest result of a unit, where they still are somewhere.
    fn before(&self, unit: &str) -> BTreeMap<String, Before> {
        let done = self.store.records(unit).iter().find(|record| record.ended == Ended::Done);
        let outputs = done.into_iter().flat_map(|record| &record.outputs).filter_map(|(name, kept)| {
            let before = match kept {
                Kept::Text(text) => Before::Text(text.clone()),
                Kept::Path(path, content) if self.world.has(path, content) => Before::Path(self.world.place(path)),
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

    /// Ends all that runs. Gives the units that had not ended.
    pub fn abandon(&mut self) -> Result<Vec<String>> {
        let plugin = self.plugin.as_deref_mut().ok_or_else(|| Error::new("there is no plug-in to end"))?;
        plugin.restart()?;
        self.facts.clear();
        self.shared.clear();
        let open = std::mem::take(&mut self.open).into_values().flatten();
        let units = open.filter(|unit| self.ran.remove(unit).is_none()).collect();
        Ok(units)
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
            Event::Shared(name, asked) => {
                let asked = asked.into_iter().map(|one| self.told(one)).collect::<Result<_>>()?;
                if self.shared.insert(name.clone(), asked).is_some() {
                    return Err(Error::new(format!("two shared lists have the name {name}")));
                }
            }
            Event::Ran(ran) => {
                let (unit, ended, word) = (ran.unit.clone(), ran.ended, ran.word.clone());
                if !self.held.contains_key(&unit) || self.ran.contains_key(&unit) {
                    return Err(Error::new(format!("{unit} ended, and it was not asked to run")));
                }
                if ran.observed_by == Some(Observer::Engine) {
                    return Err(Error::new(format!(
                        "of {unit} it says that the engine saw it, which only the engine can say"
                    )));
                }
                let mut outputs = BTreeMap::new();
                if ended == Ended::Done {
                    for (name, output) in &ran.outputs {
                        outputs.insert(name.clone(), self.keep(&unit, output)?);
                    }
                    self.settled.insert(unit.clone(), outputs.clone());
                }
                self.ran.insert(unit.clone(), (ran, outputs));
                return Ok(Heard::Ended { unit, ended, word });
            }
            Event::Done(id) => {
                let units = self.open.remove(&id);
                self.finish(units.ok_or_else(|| Error::new(format!("no request has the number {id}")))?)?;
                return Ok(Heard::Done(id));
            }
        }
        Ok(Heard::More)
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

    fn keep(&self, unit: &str, output: &Output) -> Result<Kept> {
        Ok(match output {
            Output::Text(text) => Kept::Text(text.clone()),
            Output::Path(path) => {
                let content = self.store.put(&self.world.place(path))?;
                let content = content.ok_or_else(|| Error::new(format!("{unit} gives {path}, which is not there")))?;
                Kept::Path(path.clone(), content)
            }
        })
    }

    /// Makes the records of all units that ran and have none yet, for a host.
    pub fn finish_all(&mut self) -> Result<()> {
        let units = self.ran.keys().cloned().collect();
        self.finish(units)?;
        self.shared.clear();
        self.flush()
    }

    /// Makes the records of these units, which all ended. What changed since they were decided makes a record
    /// incomplete, because nobody knows which of the two the run saw.
    fn finish(&mut self, units: Vec<String>) -> Result<()> {
        let mut lists = SharedLists::new();
        for unit in units {
            let (ran, outputs) =
                self.ran.remove(&unit).ok_or_else(|| Error::new(format!("nobody said how {unit} ended")))?;
            if ran.ended == Ended::NotRun {
                continue;
            }
            let record = self.record(ran, outputs, &mut lists)?;
            self.keep_later(record);
        }
        if self.write_by().is_some_and(|by| by <= Instant::now()) { self.flush() } else { Ok(()) }
    }

    fn keep_later(&mut self, record: Record) {
        if self.pending.is_empty() {
            self.pending_since = Instant::now();
        }
        self.pending.push(record);
    }

    /// When [`Engine::flush`] has to be called, so that no result waits for long. `None` where nothing waits, or where the
    /// plug-in has to be asked first and cannot be now.
    pub fn write_by(&self) -> Option<Instant> {
        let asks = self.pending.iter().any(|record| record.standpoint.is_some());
        let by = if self.pending.len() >= PENDING { self.pending_since } else { self.pending_since + WAITS };
        (!self.pending.is_empty() && (!asks || self.can_ask())).then_some(by)
    }

    fn record(&mut self, ran: Ran, outputs: BTreeMap<String, Kept>, lists: &mut SharedLists) -> Result<Record> {
        let unit = ran.unit;
        let held = self.held.get(&unit).ok_or_else(|| Error::new(format!("nobody asked whether {unit} holds")))?;
        let (at, under, standpoint) = (held.at, held.number, held.standpoint);
        let (before, asks_all) = (held.before.clone(), held.asks.complete == Complete::Yes);
        let mut parts: Vec<String> = ran.parts.iter().flat_map(|part| part.files.iter().cloned()).collect();
        parts.sort_unstable();
        let asked = ran.asked.into_iter().chain(ran.parts.into_iter().flat_map(|part| part.asked));
        let asked = asked.map(|one| self.told(one)).collect::<Result<Vec<Told>>>()?;
        let (own, mut alone) = self.notes(&asked, &parts)?;
        alone.extend(before.iter().map(|note| self.store.facts.notes.get(*note).question));
        let mut notes: Vec<Notes> = vec![before.iter().copied().chain(own).collect()];
        for name in ran.shared {
            let key = (name, parts.clone());
            if !lists.contains_key(&key) {
                let list = self.shared.get(&key.0).cloned();
                let list = list.ok_or_else(|| Error::new(format!("{unit} shares {}, which nobody gave", key.0)))?;
                let (list, alone) = self.notes(&list, &parts)?;
                lists.insert(key.clone(), (list.into(), alone));
            }
            let (list, of_list) = &lists[&key];
            alone.extend(of_list);
            notes.push(list.clone());
        }
        let facts = &self.store.facts;
        let mut complete = if asks_all { Complete::Yes } else { ran.complete };
        let mut miss = |why: String| {
            if complete == Complete::Yes {
                complete = Complete::No(why);
            }
        };
        for question in alone.iter().map(|question| facts.questions.get(*question)) {
            if self.world.changed_since(question, at) {
                miss(format!("{} changed while it ran", text(question)));
            }
        }
        for note in before.iter().map(|note| facts.notes.get(*note)) {
            let question = facts.questions.get(note.question);
            if self.world.has_no_times(question) && self.world.answer(question).as_ref() != Some(&note.answer) {
                miss(format!("{} changed while it ran", text(question)));
            }
        }
        if asks_all {
            let known: Set<QuestionNo> = before.iter().map(|note| facts.notes.get(*note).question).collect();
            for note in notes.iter().flat_map(|list| list.iter()) {
                if !known.contains(&facts.notes.get(*note).question) {
                    miss(format!("it asked {}, which was not known before", text(facts.question(*note))));
                }
            }
        }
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

    /// These as notes, each once and without the files that were used only in part, and the questions among them that the
    /// engine answers now.
    fn notes(&mut self, told: &[Told], parts: &[String]) -> Result<(Vec<NoteNo>, Vec<QuestionNo>)> {
        let mut seen = Set::with_capacity_and_hasher(told.len(), Default::default());
        let mut notes = Vec::with_capacity(told.len());
        let mut alone = Vec::new();
        for one in told {
            let note = match one {
                Told::Note(note) => *note,
                Told::Alone(question) => {
                    let answer = self.now(*question)?;
                    alone.push(*question);
                    self.store.facts.notes.number(Note { question: *question, answer, for_all: None })
                }
            };
            let in_part = |path: &String| parts.binary_search(path).is_ok();
            let whole_file = matches!(self.store.facts.question(note), Question::File(path) if in_part(path));
            if !whole_file && seen.insert(note) {
                notes.push(note);
            }
        }
        if !parts.is_empty() {
            let facts = &self.store.facts;
            alone.retain(|question| !matches!(facts.questions.get(*question), Question::File(path) if parts.binary_search(path).is_ok()));
        }
        Ok((notes, alone))
    }

    fn now(&self, question: QuestionNo) -> Result<Answer> {
        let question = self.store.facts.questions.get(question);
        if let Question::Output(unit, name) = question {
            let kept = self.settled.get(unit).and_then(|outputs| outputs.get(name));
            return Ok(kept.map_or(Answer::Unknown, output));
        }
        let answer = self.world.answer(question);
        answer.ok_or_else(|| Error::new(format!("{} came without its answer, and the engine has none", text(question))))
    }

    /// Writes the records that wait.
    pub fn flush(&mut self) -> Result<()> {
        let mut records = std::mem::take(&mut self.pending);
        if self.plugin.is_some() {
            self.add_for_all(&mut records)?;
        }
        let mut of_maker: Vec<(Rc<Maker>, Vec<Record>)> = Vec::new();
        for record in records {
            match of_maker.iter_mut().find(|(maker, _)| *maker == record.maker) {
                Some((_, records)) => records.push(record),
                None => of_maker.push((record.maker.clone(), vec![record])),
            }
        }
        of_maker.into_iter().try_for_each(|(maker, records)| self.store.write(&maker, records))
    }

    /// Adds the answer for all to each note whose answer depends on the asker, where the asker has a standpoint. It is asked
    /// later than the run, which makes no difference: all that the unit needed was settled before it ran, so what it can
    /// see is the same since then.
    fn add_for_all(&mut self, records: &mut [Record]) -> Result<()> {
        let lacks = |record: &&mut Record| record.standpoint.is_some() && record.of.is_none();
        let mut records: Vec<&mut Record> = records.iter_mut().filter(lacks).collect();
        let facts = &self.store.facts;
        let lists = records.iter().flat_map(|record| &record.notes).map(|list| (list.as_ptr(), list.clone()));
        let lists: Map<*const NoteNo, Notes> = lists.collect();
        let questions = lists.values().flat_map(|list| list.iter()).map(|note| facts.notes.get(*note).question);
        let mut questions: Vec<QuestionNo> = questions.collect::<Set<_>>().into_iter().collect();
        questions.retain(|question| matches!(facts.questions.get(*question), Question::Own(..)));
        questions.sort_unstable();
        if questions.is_empty() {
            return Ok(());
        }
        self.today.forget();
        self.find(None, &questions)?;
        let with =
            lists.into_iter().map(|(place, list)| (place, with_for_all(&self.today, &mut self.store.facts, &list)));
        let with: Map<*const NoteNo, Notes> = with.collect();
        for list in records.iter_mut().flat_map(|record| &mut record.notes) {
            *list = with[&list.as_ptr()].clone();
        }
        Ok(())
    }
}

/// These notes, each with today's answer for all where its answer depends on the asker.
fn with_for_all(today: &Today, facts: &mut Facts, list: &Notes) -> Notes {
    let with = |note: &NoteNo| {
        let old = facts.notes.get(*note);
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
