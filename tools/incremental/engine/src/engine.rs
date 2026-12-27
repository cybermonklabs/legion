//! What both ways to run the engine share: which units hold, and the records of what ran.

use crate::decide::{Entry, Failure, Verdict as Decided, decide};
use crate::message::{
    Answer, Asked, Asks, Complete, Ended, Fact, Given, Kept, Output, Question, Ran, Unit, Verdict, Why,
};
use crate::plugin::{Plugin, Rans};
use crate::store::{Maker, Record, Store, output};
use crate::today::{Sources, Today};
use crate::world::{World, digest};
use crate::{Error, On, Result};
use serde::de::DeserializeOwned;
use serde_json::Value;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::rc::Rc;
use std::time::SystemTime;

/// The engine, for one directory in which work is done.
pub struct Engine<'a> {
    world: World,
    store: Store,
    plugin: Option<&'a mut dyn Plugin>,
    maker: Maker,
    today: Today,
    given: Vec<(Option<String>, Question, Answer, Option<Value>)>,
    held: HashMap<String, Held>,
    settled: HashMap<String, BTreeMap<String, Kept>>,
}

/// A unit about which a decision was made.
struct Held {
    asker: Option<String>,
    asks: Asks,
    before: Vec<Fact>,
    at: SystemTime,
    number: u64,
    outputs: Option<BTreeMap<String, Kept>>,
}

impl<'a> Engine<'a> {
    /// `maker` says who runs this engine; its plug-in and version are those of `plugin`, where there is one.
    pub fn new(world: World, store: Store, plugin: Option<&'a mut dyn Plugin>, mut maker: Maker) -> Self {
        if let Some(plugin) = &plugin {
            maker.plugin = plugin.name().to_owned();
            maker.version = plugin.version().to_owned();
        }
        let (given, held, settled) = (Vec::new(), HashMap::new(), HashMap::new());
        Self { world, store, plugin, maker, today: Today::default(), given, held, settled }
    }

    /// The store.
    pub fn store(&self) -> &Store {
        &self.store
    }

    /// What the layers did.
    pub fn counts(&self) -> crate::today::Counts {
        self.today.counts
    }

    /// Takes answers that a host found. They count for the next [`Engine::hold`] only.
    pub fn found(&mut self, asker: Option<&str>, facts: Vec<(Question, Given)>) -> Result<()> {
        for (question, given) in facts {
            let (answer, value) = match given {
                Given::Answer(answer) => (answer, None),
                Given::Full(full) => {
                    let of_value = full.value.as_ref().map(|value| Answer::Found(digest(value.to_string().as_bytes())));
                    (full.answer.or(of_value).unwrap_or(Answer::Unknown), full.value)
                }
                Given::ByAsker { .. } | Given::First { .. } => {
                    return Err(Error::new(format!("the host found no answer to {}", text(&question))));
                }
            };
            self.given.push((asker.map(str::to_owned), question, answer, value));
        }
        Ok(())
    }

    fn find(&mut self, asker: Option<&str>, questions: &[Question]) -> Result<()> {
        let plugin = self.plugin.as_mut().map(|plugin| &mut **plugin as _);
        let mut from = Sources { world: &self.world, store: &self.store, plugin, settled: &self.settled };
        self.today.find(&mut from, asker, questions)
    }

    /// The units of the project, or those that a unit makes.
    pub fn units(&mut self, of: Option<&str>) -> Result<Vec<Unit>> {
        let question = Question::Units(of.map(str::to_owned));
        self.today.forget();
        self.find(None, std::slice::from_ref(&question))?;
        read(&question, self.today.value(&question))
    }

    /// Which of these units hold. All that they need is settled. Each answer is found within this call, so after all that
    /// they need was settled: an answer that came before is asked again, or its layer is looked at again.
    pub fn hold(&mut self, units: &[Unit]) -> Result<Vec<Verdict>> {
        let given = std::mem::take(&mut self.given);
        loop {
            let at = self.store.tick()?;
            let withdrawn = self.store.withdrawn()?;
            self.today.forget();
            for (asker, question, answer, value) in given.iter().cloned() {
                self.today.insert(asker.as_deref(), question, answer, value);
            }
            let first =
                units.iter().flat_map(|unit| [Question::MayKeep(unit.unit.clone()), Question::Asks(unit.unit.clone())]);
            let first: Vec<Question> = first.collect();
            if self.plugin.is_none() {
                for question in first.iter().filter(|question| matches!(question, Question::Asks(_))) {
                    if !self.today.has(question) {
                        let nothing = serde_json::to_value(Asks::default()).on("the known questions")?;
                        self.today.insert(None, question.clone(), Answer::Found(String::new()), Some(nothing));
                    }
                }
            }
            self.find(None, &first)?;
            let mut known = Vec::with_capacity(units.len());
            for unit in units {
                let question = Question::Asks(unit.unit.clone());
                known.push(match self.today.value(&question) {
                    None => Asks::default(),
                    value => read(&question, value)?,
                });
            }
            let mut by_asker: BTreeMap<Option<&str>, Vec<Question>> = BTreeMap::new();
            for (unit, asks) in units.iter().zip(&known) {
                let records = self.store.records(&unit.unit).iter().flat_map(|record| &record.notes);
                let questions = by_asker.entry(unit.asker.as_deref()).or_default();
                questions.extend(asks.asks.iter().chain(records.map(|(question, _)| question)).cloned());
            }
            for (asker, questions) in by_asker {
                self.find(asker, &questions)?;
            }
            let forbids = |id: &str| withdrawn.forbids(id);
            let verdicts: Vec<Verdict> = units.iter().map(|unit| self.decide(unit, forbids)).collect();
            for ((unit, asks), verdict) in units.iter().zip(known).zip(&verdicts) {
                let first = [Question::MayKeep(unit.unit.clone()), Question::Asks(unit.unit.clone())];
                let before = first.into_iter().chain(asks.asks.iter().cloned()).map(|question| {
                    let answer = self.today.answer(unit.asker.as_deref(), &question);
                    (question, answer)
                });
                let before = before.collect();
                let outputs = match verdict {
                    Verdict::Keep { outputs } | Verdict::Restore { outputs } => Some(outputs.clone()),
                    Verdict::Run(_) | Verdict::CannotRun(_) => None,
                };
                let held = Held { asker: unit.asker.clone(), asks, before, at, number: withdrawn.number, outputs };
                self.held.insert(unit.unit.clone(), held);
            }
            if self.store.withdrawn()?.number == withdrawn.number {
                return Ok(verdicts);
            }
        }
    }

    fn decide(&self, unit: &Unit, forbids: impl Fn(&str) -> Option<String>) -> Verdict {
        let records = self.store.records(&unit.unit);
        let entries =
            records.iter().map(|record| Entry { excluded: self.excluded(record, &forbids), notes: &record.notes });
        let today = |question: &Question| self.today.answer(unit.asker.as_deref(), question);
        match decide(entries, today) {
            Decided::Reuse(place) => self.in_place(&records[place].outputs),
            Decided::Run(None) => Verdict::Run(Why::NoRecord),
            Decided::Run(Some(Failure::Excluded(why))) => Verdict::Run(Why::Excluded(why)),
            Decided::Run(Some(Failure::Changed((question, then)))) => {
                Verdict::Run(Why::Changed { question: question.clone(), then: then.clone(), now: today(question) })
            }
        }
    }

    fn in_place(&self, outputs: &BTreeMap<String, Kept>) -> Verdict {
        let outputs = outputs.clone();
        let is_there = |kept: &Kept| match kept {
            Kept::Path(path, content) => self.world.has(path, content),
            Kept::Text(_) => true,
        };
        if outputs.values().all(is_there) { Verdict::Keep { outputs } } else { Verdict::Restore { outputs } }
    }

    fn excluded(&self, record: &Record, forbids: impl Fn(&str) -> Option<String>) -> Option<String> {
        let maker = &record.maker;
        if (&maker.plugin, &maker.version) != (&self.maker.plugin, &self.maker.version) {
            let now = &self.maker;
            return Some(format!(
                "{} {} made it, and this is {} {}",
                maker.plugin, maker.version, now.plugin, now.version
            ));
        }
        if record.ended != Ended::Done {
            return Some(format!("it failed: {}", record.word.as_deref().unwrap_or("nobody said why")));
        }
        if let Complete::No(why) = &record.complete {
            return Some(format!("its record may miss something: {why}"));
        }
        forbids(&record.id)
    }

    /// Gives out the result of a unit that [`Engine::hold`] said to keep or to restore: puts each output in its place, and
    /// settles the unit. Where that can no longer be done, the unit has to run.
    pub fn give(&mut self, unit: &str) -> Result<Verdict> {
        let held = self.held.get(unit).and_then(|held| Some((held.number, held.outputs.clone()?)));
        let (number, outputs) = held.ok_or_else(|| Error::new(format!("{unit} has no result to give out")))?;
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
        Ok(Verdict::Keep { outputs })
    }

    /// Runs these units with the plug-in, and keeps their records.
    pub fn run(&mut self, units: &[String], jobs: usize) -> Result<Rans> {
        let plugin = self.plugin.as_deref_mut().ok_or_else(|| Error::new("the engine has no plug-in to run units"))?;
        let rans = plugin.run(units, jobs, &mut |_| {})?;
        self.record(&rans)?;
        Ok(rans)
    }

    /// Keeps the records and the outputs of units that ran. Each was in a call of [`Engine::hold`] before it ran. What
    /// changed since that call makes its record incomplete, because nobody knows which of the two the run saw.
    pub fn record(&mut self, rans: &Rans) -> Result<()> {
        let mut run = Run { rans, shared: HashMap::new(), done: HashMap::new(), open: HashSet::new() };
        run.shared.extend(rans.shared.iter().map(|(name, asked)| (name.as_str(), &asked[..])));
        let mut records = Vec::with_capacity(rans.ran.len());
        for ran in &rans.ran {
            if ran.ended == Ended::NotRun {
                continue;
            }
            let (notes, complete) = self.notes(ran, &mut run)?;
            let mut outputs = BTreeMap::new();
            for (name, output) in ran.outputs.iter().filter(|_| ran.ended == Ended::Done) {
                outputs.insert(name.clone(), self.keep(&ran.unit, output)?);
            }
            if ran.ended == Ended::Done {
                self.settled.insert(ran.unit.clone(), outputs.clone());
            }
            records.push(Record {
                id: String::new(),
                unit: ran.unit.clone(),
                maker: Rc::default(),
                at_ms: 0,
                under: self.held.get(&ran.unit).map_or(0, |held| held.number),
                took_ms: ran.took_ms,
                ended: ran.ended,
                word: ran.word.clone(),
                complete,
                outputs,
                notes,
            });
        }
        self.store.write(self.maker.clone(), records)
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

    /// All that counts for a unit that ran, and whether it is complete.
    fn notes(&self, ran: &Ran, run: &mut Run) -> Result<(Vec<Fact>, Complete)> {
        if let Some(done) = run.done.get(&ran.unit) {
            return Ok(done.clone());
        }
        let unit = &ran.unit;
        if !run.open.insert(unit.clone()) {
            return Err(Error::new(format!("{unit} ran after itself")));
        }
        let held = self.held.get(unit);
        let held = held.ok_or_else(|| Error::new(format!("{unit} ran, and nobody asked before whether it holds")))?;
        let mut complete = match (&held.asks.complete, &ran.complete) {
            (Complete::Yes, _) => Complete::Yes,
            (_, said) => said.clone(),
        };
        let mut miss = |why: String| {
            if complete == Complete::Yes {
                complete = Complete::No(why);
            }
        };
        let mut notes = held.before.clone();
        for (question, _) in notes.iter().filter(|(question, _)| self.world.changed_since(question, held.at)) {
            miss(format!("{} changed while it ran", text(question)));
        }
        let mut asked: Vec<&Asked> = ran.asked.iter().collect();
        for name in &ran.shared {
            let of_all = run.shared.get(name.as_str()).copied();
            asked.extend(of_all.ok_or_else(|| Error::new(format!("{unit} shares {name}, which nobody gave")))?);
        }
        let mut more = Vec::with_capacity(asked.len());
        for one in asked {
            let one = match one {
                Asked::Fact(place) => run.rans.facts.get(*place),
                other => Some(other),
            };
            match one {
                Some(Asked::Got(question, answer)) => more.push((question.clone(), answer.clone())),
                Some(Asked::Alone(question)) => {
                    if self.world.changed_since(question, held.at) {
                        miss(format!("{} changed while it ran", text(question)));
                    }
                    more.push((question.clone(), self.now(question)?));
                }
                Some(Asked::Fact(_)) | None => return Err(Error::new(format!("{unit} asked a fact that nobody gave"))),
            }
        }
        for earlier in &ran.after {
            let other = run.rans.ran.iter().find(|other| other.unit == *earlier);
            let other =
                other.ok_or_else(|| Error::new(format!("{unit} ran after {earlier}, which is not in this run")))?;
            let (notes, all) = self.notes(other, run)?;
            if let Complete::No(why) = all {
                miss(format!("the record of {earlier} may miss something: {why}"));
            }
            if self.held.get(earlier).is_some_and(|other| other.asker != held.asker) {
                miss(format!("{earlier}, whose traces it used, has another asker"));
            }
            more.extend(notes.into_iter().filter(|(question, _)| !matches!(question, Question::MayKeep(_))));
        }
        let known: HashSet<&Question> = held.before.iter().map(|(question, _)| question).collect();
        let mut seen: HashSet<Fact> = notes.iter().cloned().collect();
        for fact in more {
            if held.asks.complete == Complete::Yes && !known.contains(&fact.0) {
                miss(format!("it asked {}, which was not known before", text(&fact.0)));
            }
            if seen.insert(fact.clone()) {
                notes.push(fact);
            }
        }
        run.open.remove(unit);
        run.done.insert(unit.clone(), (notes.clone(), complete.clone()));
        Ok((notes, complete))
    }

    fn now(&self, question: &Question) -> Result<Answer> {
        if let Question::Output(unit, name) = question {
            let kept = self.settled.get(unit).and_then(|outputs| outputs.get(name));
            return Ok(kept.map_or(Answer::Unknown, output));
        }
        let answer = self.world.answer(question);
        answer.ok_or_else(|| Error::new(format!("{} came without its answer, and the engine has none", text(question))))
    }
}

/// What is worked out while the records of one run are made.
struct Run<'a> {
    rans: &'a Rans,
    shared: HashMap<&'a str, &'a [Asked]>,
    done: HashMap<String, (Vec<Fact>, Complete)>,
    open: HashSet<String>,
}

fn text(question: &Question) -> String {
    serde_json::to_string(question).unwrap_or_default()
}

fn read<T: DeserializeOwned>(question: &Question, value: Option<Rc<Value>>) -> Result<T> {
    let value = value.ok_or_else(|| Error::new(format!("the answer to {} has no value", text(question))))?;
    T::deserialize(&*value).on(format_args!("the value of {}", text(question)))
}
