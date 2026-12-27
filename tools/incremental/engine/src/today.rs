//! What is found today, and the layers: answers that are kept with what they rest on.

use crate::decide::holds;
use crate::facts::{Map, NoteNo, Numbers, QuestionNo, Set};
use crate::message::{Answer, Complete, Fact, Full, Given, Handed, Kept, Question};
use crate::plugin::Plugin;
use crate::store::{Maker, Store, output};
use crate::world::{World, digest};
use crate::{Error, Result};
use serde_json::Value;
use std::collections::{BTreeMap, HashMap};
use std::rc::Rc;
use std::time::SystemTime;

/// The number of an asker.
pub type AskerNo = u32;

/// A question of one asker, or for all.
pub type Key = (Option<AskerNo>, QuestionNo);

/// An answer that was found.
#[derive(Clone, Debug, PartialEq)]
pub struct Found {
    /// The answer.
    pub answer: Answer,
    /// It depends on who asks. The answer is then the one for all.
    pub by_asker: bool,
    /// What the plug-in wants back.
    pub back: Option<Back>,
}

impl Found {
    fn plain(answer: Answer) -> Self {
        Self { answer, by_asker: false, back: None }
    }
}

/// What a plug-in wants back with an answer.
#[derive(Clone, Debug, PartialEq)]
pub enum Back {
    /// A value.
    Value(Rc<Value>),
    /// The content of a file in the store.
    File(String),
}

/// An answer that is kept, with what it rests on.
#[derive(Clone, Debug, PartialEq)]
pub struct Layer {
    /// The answer.
    pub found: Found,
    /// The questions on which it rests, with their answers at that time.
    pub notes: Vec<NoteNo>,
}

/// What the layers did.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub struct Counts {
    /// Answers taken from a layer.
    pub kept: usize,
    /// Answers whose layer no longer holds.
    pub dropped: usize,
    /// Questions that the plug-in was asked.
    pub asked: usize,
}

/// The answers of one attempt, and the layers of all.
#[derive(Default)]
pub struct Today {
    found: Map<Key, Found>,
    layers: Map<Key, Layer>,
    askers: Numbers<String>,
    /// What the layers did.
    pub counts: Counts,
}

/// An answer of a layer that holds, to which the plug-in has another one.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Difference {
    /// Who asks, where that matters.
    pub asker: Option<String>,
    /// The question.
    pub question: Question,
    /// The answer of the layer.
    pub kept: Answer,
    /// The answer of the plug-in. Where it is equal, the value is another one.
    pub now: Answer,
    /// What the layer rests on, each with the answer that it had and still has.
    pub rests_on: Vec<Fact>,
}

/// Where answers come from.
pub struct Sources<'a> {
    /// Files, variables and programs.
    pub world: &'a World,
    /// The files that a plug-in wants back, and the numbers of questions.
    pub store: &'a mut Store,
    /// The rest. There is none where a host gives all answers.
    pub plugin: Option<&'a mut dyn Plugin>,
    /// The outputs of each unit that is settled.
    pub settled: &'a HashMap<String, BTreeMap<String, Kept>>,
}

/// A question that the plug-in has to be asked, with those whose values it gets.
type Ask = (QuestionNo, Vec<QuestionNo>);

impl Today {
    /// Takes the layers that the store kept.
    pub fn open(store: &mut Store, maker: &Maker) -> Result<Self> {
        let mut askers = Numbers::default();
        let layers = store.layers(maker, |asker| askers.number(asker))?;
        Ok(Self { layers, askers, ..Self::default() })
    }

    /// Keeps the layers in the store.
    pub fn close(&self, store: &Store, maker: &Maker) -> Result<()> {
        store.keep_layers(maker, self.askers.all(), &self.layers)
    }

    /// The number of an asker.
    pub fn asker(&mut self, asker: &str) -> AskerNo {
        self.askers.number(asker.to_owned())
    }

    /// Forgets each answer, but no layer. An answer counts for a unit only if it was given, or what it rests on was looked
    /// at, after everything that the unit needs was settled. So this has to be called whenever a unit is settled.
    pub fn forget(&mut self) {
        self.found = Map::default();
    }

    /// Asks the plug-in every question that a layer answers today, and gives how many those are and which answers differ.
    /// Such a layer rests on too little: something changed the answer and nothing that it rests on. It is dropped.
    pub fn check(&mut self, from: &mut Sources) -> Result<(usize, Vec<Difference>)> {
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        for (asker, question) in self.layers.keys() {
            of_asker.entry(*asker).or_default().push(*question);
        }
        self.forget();
        for (asker, questions) in &of_asker {
            self.find(from, *asker, questions)?;
        }
        let mut layers = std::mem::take(&mut self.layers);
        let kept = std::mem::take(&mut self.found);
        for (asker, questions) in &of_asker {
            self.find(from, *asker, questions)?;
        }
        let mut differences = Vec::new();
        for key in layers.keys().filter(|key| kept.get(key) != self.found.get(key)) {
            let answer = |found: Option<&Found>| found.map_or(Answer::Unknown, |found| found.answer.clone());
            let notes = layers[key].notes.iter().map(|note| from.store.facts.notes.get(*note));
            differences.push((
                *key,
                Difference {
                    asker: key.0.map(|asker| self.askers.get(asker).clone()),
                    question: from.store.facts.questions.get(key.1).clone(),
                    kept: answer(kept.get(key)),
                    now: answer(self.found.get(key)),
                    rests_on: notes
                        .map(|note| (from.store.facts.questions.get(note.question).clone(), note.answer.clone()))
                        .collect(),
                },
            ));
        }
        differences.iter().for_each(|(key, _)| drop(layers.remove(key)));
        let count = layers.len() + differences.len();
        self.layers = layers;
        let mut differences: Vec<Difference> = differences.into_iter().map(|(_, difference)| difference).collect();
        differences.sort_by(|a, b| (&a.question, &a.asker).cmp(&(&b.question, &b.asker)));
        Ok((count, differences))
    }

    /// Takes an answer that somebody else found. False where there is another answer to the same question already.
    pub fn insert(&mut self, asker: Option<AskerNo>, question: QuestionNo, found: Found) -> bool {
        if asker.is_some() {
            let for_all = Found { by_asker: true, ..Found::plain(Answer::Unknown) };
            let for_all = self.found.entry((None, question)).or_insert(for_all);
            if !for_all.by_asker {
                return false;
            }
        }
        let before = self.found.insert((asker, question), found.clone());
        before.is_none_or(|before| (before.answer, before.by_asker) == (found.answer, found.by_asker))
    }

    /// The answer for all, if there is one already.
    pub fn for_all(&self, question: QuestionNo) -> Option<&Found> {
        self.found.get(&(None, question))
    }

    /// The answer for this asker. What nobody found is not known.
    pub fn answer(&self, asker: Option<AskerNo>, question: QuestionNo) -> &Answer {
        self.found.get(&self.key(asker, question)).map_or(&Answer::Unknown, |found| &found.answer)
    }

    fn key(&self, asker: Option<AskerNo>, question: QuestionNo) -> Key {
        (asker.filter(|_| self.for_all(question).is_some_and(|found| found.by_asker)), question)
    }

    /// Finds the answers for one asker, or for all.
    pub fn find(&mut self, from: &mut Sources, asker: Option<AskerNo>, questions: &[QuestionNo]) -> Result<()> {
        self.settle(from, asker, questions, &mut Set::default())
    }

    fn settle(
        &mut self,
        from: &mut Sources,
        asker: Option<AskerNo>,
        questions: &[QuestionNo],
        open: &mut Set<Key>,
    ) -> Result<()> {
        let keys = loop {
            let (keys, for_all) = self.below(from, asker, questions, open);
            if for_all.is_empty() {
                break keys;
            }
            self.settle(from, None, &for_all, open)?;
        };
        let mut layered = Set::default();
        let mut ask = Vec::new();
        for key in keys {
            if self.layers.contains_key(&key) {
                layered.insert(key);
                continue;
            }
            let question = from.store.facts.questions.get(key.1);
            let answer = if let Question::Output(unit, name) = question {
                let kept = from.settled.get(unit).and_then(|outputs| outputs.get(name));
                Some(kept.map_or(Answer::Unknown, output))
            } else {
                from.world.answer(question)
            };
            match answer {
                Some(answer) => drop(self.found.insert(key, Found::plain(answer))),
                None if from.plugin.is_some() => ask.push((key.1, Vec::new())),
                None => drop(self.found.insert(key, Found::plain(Answer::Unknown))),
            }
        }
        self.ask(from, asker, ask, open)?;
        while !layered.is_empty() {
            let (mut ready, later): (Vec<Key>, Vec<Key>) = layered.iter().partition(|key| {
                let mut rests = self.layers[*key].notes.iter().map(|note| from.store.facts.notes.get(*note).question);
                rests.all(|rest| !layered.contains(&self.key(asker, rest)))
            });
            layered = later.into_iter().collect();
            if ready.is_empty() {
                ready.extend(layered.drain());
            }
            let mut ask = Vec::new();
            for key in ready.into_iter().filter(|key| !self.found.contains_key(key)).collect::<Vec<_>>() {
                let layer = &self.layers[&key];
                if self.rests(from, asker, layer) {
                    self.counts.kept += 1;
                    self.found.insert(key, layer.found.clone());
                } else {
                    self.counts.dropped += 1;
                    let notes = layer.notes.iter().map(|note| from.store.facts.notes.get(*note).question).collect();
                    self.layers.remove(&key);
                    ask.push((key.1, notes));
                }
            }
            self.ask(from, asker, ask, open)?;
        }
        Ok(())
    }

    /// Whether a layer holds: each question on which it rests has the answer that it had.
    fn rests(&self, from: &Sources, asker: Option<AskerNo>, layer: &Layer) -> bool {
        layer.notes.iter().all(|note| {
            let note = from.store.facts.notes.get(*note);
            let for_all = asker.is_none() && !layer.found.by_asker;
            holds(&note.answer, self.answer(asker, note.question))
                && !(for_all && self.for_all(note.question).is_some_and(|found| found.by_asker))
        })
    }

    /// What has to be found for these questions through the layers, and which of it must first be asked for all.
    fn below(
        &self,
        from: &Sources,
        asker: Option<AskerNo>,
        questions: &[QuestionNo],
        open: &Set<Key>,
    ) -> (Vec<Key>, Vec<QuestionNo>) {
        let mut seen = Set::default();
        let mut keys = Vec::new();
        let mut for_all = Vec::new();
        let mut next: Vec<QuestionNo> = questions.iter().rev().copied().collect();
        while let Some(question) = next.pop() {
            let key = self.key(asker, question);
            if self.found.contains_key(&key) || open.contains(&key) || !seen.insert(key) {
                continue;
            }
            if key.0.is_none() && asker.is_some() {
                for_all.push(question);
                continue;
            }
            let notes = self.layers.get(&key).into_iter().flat_map(|layer| &layer.notes);
            next.extend(notes.map(|note| from.store.facts.notes.get(*note).question));
            keys.push(key);
        }
        (keys, for_all)
    }

    fn ask(
        &mut self,
        from: &mut Sources,
        asker: Option<AskerNo>,
        mut asks: Vec<Ask>,
        open: &mut Set<Key>,
    ) -> Result<()> {
        while !asks.is_empty() {
            let moment = from.store.moment()?;
            self.counts.asked += asks.len();
            let given = self.say(from, asker, &asks)?;
            let mut again: Vec<Ask> = Vec::new();
            let mut layers: Vec<(Key, Found, Vec<QuestionNo>)> = Vec::new();
            let mut below = Vec::new();
            for ((question, mut with), given) in asks.into_iter().zip(given) {
                let key = (asker, question);
                match given {
                    Given::Answer(answer) => drop(self.found.insert(key, Found::plain(answer))),
                    Given::First { first } => {
                        let first: Vec<QuestionNo> =
                            first.into_iter().map(|one| from.store.facts.questions.number(one)).collect();
                        if first.iter().all(|one| with.contains(one)) {
                            return Err(wrong(from, question, "that it first needs what it has, or what needs it"));
                        }
                        below.extend(&first);
                        with.extend(first);
                        again.push((question, with));
                    }
                    Given::Full(mut full) => {
                        let rests_on = std::mem::take(&mut full.rests_on);
                        let is_layer = full.complete == Complete::Yes;
                        let found = found(from, question, full)?;
                        if asker.is_some() && found.by_asker {
                            return Err(wrong(from, question, "that it depends on who asks, and it was asked for one"));
                        }
                        let number = |one| from.store.facts.questions.number(one);
                        let rests_on: Vec<QuestionNo> = rests_on.into_iter().map(number).collect();
                        if is_layer && !matches!(from.store.facts.questions.get(question), Question::MayKeep(_)) {
                            below.extend(&rests_on);
                            layers.push((key, found, rests_on));
                        } else {
                            self.found.insert(key, found);
                        }
                    }
                }
            }
            let busy = layers.iter().map(|(key, ..)| *key).chain(again.iter().map(|(question, _)| (asker, *question)));
            let added: Vec<Key> = busy.filter(|key| open.insert(*key)).collect();
            self.settle(from, asker, &below, open)?;
            for key in &added {
                open.remove(key);
            }
            self.keep(from, asker, layers, moment);
            asks = again;
        }
        Ok(())
    }

    /// Asks the plug-in, with the values that it needs.
    fn say(&self, from: &mut Sources, asker: Option<AskerNo>, asks: &[Ask]) -> Result<Vec<Given>> {
        let mut once = Set::default();
        let with = asks.iter().flat_map(|(_, with)| with).filter(|rest| once.insert(**rest));
        let values = with.filter_map(|rest| {
            let question = from.store.facts.questions.get(*rest).clone();
            let (value, file) = match self.found.get(&self.key(asker, *rest))?.back.as_ref()? {
                Back::Value(value) => (Some(value.clone()), None),
                Back::File(content) => (None, Some(from.store.file(content)?)),
            };
            Some(Handed { question, value, file })
        });
        let values = values.collect();
        let questions = asks.iter().map(|(question, _)| from.store.facts.questions.get(*question).clone()).collect();
        let asker = asker.map(|asker| self.askers.get(asker).as_str());
        match from.plugin.as_deref_mut() {
            Some(plugin) => plugin.answer(asker, questions, values),
            None => Err(Error::new("there is no plug-in to ask")),
        }
    }

    /// Takes these answers, and keeps those as layers that rest on what is known and did not change since they were asked.
    fn keep(
        &mut self,
        from: &mut Sources,
        asker: Option<AskerNo>,
        mut layers: Vec<(Key, Found, Vec<QuestionNo>)>,
        moment: SystemTime,
    ) {
        while asker.is_none() {
            let count = layers.len();
            layers.retain(|(key, found, rests_on)| {
                let mut rests = rests_on.iter().filter_map(|rest| self.for_all(*rest));
                let lost = !found.by_asker && rests.any(|rest| rest.by_asker);
                if lost {
                    self.found.insert(*key, Found { by_asker: true, ..Found::plain(Answer::Unknown) });
                }
                !lost
            });
            if layers.len() == count {
                break;
            }
        }
        for (key, found, _) in &layers {
            self.found.insert(*key, found.clone());
        }
        for (key, found, rests_on) in layers {
            let mut steady = found.answer != Answer::Unknown || found.by_asker;
            let mut notes = Vec::with_capacity(rests_on.len());
            for rest in rests_on {
                let answer = self.answer(asker, rest).clone();
                let question = from.store.facts.questions.share(rest);
                let is_same = !from.world.changed_since(&question, moment) && !from.world.has_no_times(&question);
                steady = steady && answer != Answer::Unknown && is_same;
                notes.push(from.store.facts.notes.number(crate::facts::Note { question: rest, answer, for_all: None }));
            }
            if steady {
                self.layers.insert(key, Layer { found, notes });
            }
        }
    }
}

fn wrong(from: &Sources, question: QuestionNo, what: &str) -> Error {
    let question = serde_json::to_string(from.store.facts.questions.get(question)).unwrap_or_default();
    let name = from.plugin.as_ref().map_or("the host", |plugin| plugin.name());
    Error::new(format!("{name}: of {question} it says {what}"))
}

/// An answer with all that came beside it, but what it rests on.
pub fn found(from: &mut Sources, question: QuestionNo, full: Full) -> Result<Found> {
    let back = match (full.value, full.file) {
        (Some(_), Some(_)) => return Err(wrong(from, question, "both a value and a file")),
        (Some(value), None) => Some(Back::Value(Rc::new(value))),
        (None, Some(path)) => {
            let content = from.store.put(&from.world.place(&path.to_string_lossy()))?;
            Some(Back::File(content.ok_or_else(|| wrong(from, question, "a file that is not there"))?))
        }
        (None, None) => None,
    };
    let answer = match (full.answer, &back) {
        (Some(answer), _) => answer,
        (None, Some(Back::Value(value))) => Answer::Found(digest(value.to_string().as_bytes())),
        (None, Some(Back::File(content))) => Answer::Found(content.clone()),
        (None, None) if full.by_asker => Answer::Unknown,
        (None, None) => return Err(wrong(from, question, "no answer and no value")),
    };
    if let Some(text) = full.text {
        from.store.facts.say(question, answer.clone(), text);
    }
    Ok(Found { answer, by_asker: full.by_asker, back })
}
