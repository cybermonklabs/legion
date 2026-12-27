//! What is found today, and the layers: answers that are kept with what they rest on.

use crate::decide::holds;
use crate::message::{Answer, Complete, Fact, Full, Given, Kept, Question};
use crate::plugin::Plugin;
use crate::store::{Store, output};
use crate::world::{World, digest};
use crate::{Error, Result};
use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::rc::Rc;

/// Who asks, or `None` where the answer is the same for all.
type Asker = Option<String>;

/// A question of one asker.
type Key = (Asker, Question);

/// An answer that is kept, with what it rests on.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
struct Layer {
    answer: Answer,
    value: Option<Rc<Value>>,
    notes: Vec<Fact>,
}

#[derive(Clone)]
struct Found {
    answer: Answer,
    value: Option<Rc<Value>>,
}

/// What the layers did.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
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
    found: HashMap<Key, Found>,
    by_asker: HashSet<Question>,
    layers: HashMap<Key, Layer>,
    /// What the layers did.
    pub counts: Counts,
}

/// Where answers come from.
pub struct Sources<'a> {
    /// Files, variables and programs.
    pub world: &'a World,
    /// Gives the time of the file system.
    pub store: &'a Store,
    /// The rest. There is none where a host gives all answers.
    pub plugin: Option<&'a mut dyn Plugin>,
    /// The outputs of each unit that is settled.
    pub settled: &'a HashMap<String, BTreeMap<String, Kept>>,
}

/// A question that the plug-in has to be asked, with those whose values it gets.
type Ask = (Question, Vec<Question>);

impl Today {
    /// Forgets each answer, but no layer. An answer counts for a unit only if it was given, or what it rests on was looked
    /// at, after everything that the unit needs was settled. So this has to be called whenever a unit is settled.
    pub fn forget(&mut self) {
        self.found.clear();
        self.by_asker.clear();
    }

    /// Takes an answer that somebody else found.
    pub fn insert(&mut self, asker: Option<&str>, question: Question, answer: Answer, value: Option<Value>) {
        if asker.is_some() {
            self.by_asker.insert(question.clone());
        }
        self.found.insert((asker.map(str::to_owned), question), Found { answer, value: value.map(Rc::new) });
    }

    /// The answer for this asker. What nobody found is not known.
    pub fn answer(&self, asker: Option<&str>, question: &Question) -> Answer {
        self.found.get(&self.key(asker, question)).map_or(Answer::Unknown, |found| found.answer.clone())
    }

    /// The value that came with the answer.
    pub fn value(&self, question: &Question) -> Option<Rc<Value>> {
        self.found.get(&(None, question.clone()))?.value.clone()
    }

    /// Whether there is an answer already.
    pub fn has(&self, question: &Question) -> bool {
        self.is_settled(&(None, question.clone()))
    }

    fn key(&self, asker: Option<&str>, question: &Question) -> Key {
        (asker.filter(|_| self.by_asker.contains(question)).map(str::to_owned), question.clone())
    }

    /// Finds the answers for one asker, or for all.
    pub fn find(&mut self, from: &mut Sources, asker: Option<&str>, questions: &[Question]) -> Result<()> {
        self.settle(from, asker, questions, &mut HashSet::new())
    }

    fn settle(
        &mut self,
        from: &mut Sources,
        asker: Option<&str>,
        questions: &[Question],
        open: &mut HashSet<Key>,
    ) -> Result<()> {
        let keys = loop {
            let (keys, for_all) = self.below(asker, questions, open);
            if for_all.is_empty() {
                break keys;
            }
            self.settle(from, None, &for_all, open)?;
        };
        let mut layered = HashSet::new();
        let mut ask = Vec::new();
        for key in keys {
            if self.layers.contains_key(&key) {
                layered.insert(key);
            } else if let Question::Output(unit, name) = &key.1 {
                let kept = from.settled.get(unit).and_then(|outputs| outputs.get(name));
                let answer = kept.map_or(Answer::Unknown, output);
                self.found.insert(key, Found { answer, value: None });
            } else if let Some(answer) = from.world.answer(&key.1) {
                self.found.insert(key, Found { answer, value: None });
            } else if from.plugin.is_some() {
                ask.push((key.1, Vec::new()));
            } else {
                self.found.insert(key, Found { answer: Answer::Unknown, value: None });
            }
        }
        self.ask(from, asker, ask, open)?;
        while !layered.is_empty() {
            let (mut ready, later): (Vec<Key>, Vec<Key>) = layered.iter().cloned().partition(|key| {
                self.layers[key].notes.iter().all(|(rest, _)| !layered.contains(&self.key(asker, rest)))
            });
            layered = later.into_iter().collect();
            if ready.is_empty() {
                ready.extend(layered.drain());
            }
            let mut ask = Vec::new();
            for key in ready.into_iter().filter(|key| !self.is_settled(key)).collect::<Vec<_>>() {
                let layer = &self.layers[&key];
                if layer.notes.iter().all(|(rest, then)| holds(then, &self.answer(asker, rest))) {
                    self.counts.kept += 1;
                    self.found.insert(key, Found { answer: layer.answer.clone(), value: layer.value.clone() });
                } else {
                    self.counts.dropped += 1;
                    let rests = self.layers.remove(&key).into_iter().flat_map(|layer| layer.notes);
                    ask.push((key.1, rests.map(|(rest, _)| rest).collect()));
                }
            }
            self.ask(from, asker, ask, open)?;
        }
        Ok(())
    }

    fn is_settled(&self, key: &Key) -> bool {
        self.found.contains_key(key) || key.0.is_none() && self.by_asker.contains(&key.1)
    }

    /// What has to be found for these questions through the layers, and which of it must first be asked for all.
    fn below(&self, asker: Option<&str>, questions: &[Question], open: &HashSet<Key>) -> (Vec<Key>, Vec<Question>) {
        let mut seen = HashSet::new();
        let mut keys = Vec::new();
        let mut for_all = Vec::new();
        let mut next: Vec<&Question> = questions.iter().rev().collect();
        while let Some(question) = next.pop() {
            let key = self.key(asker, question);
            if self.is_settled(&key) || open.contains(&key) || !seen.insert(key.clone()) {
                continue;
            }
            if key.0.is_none() && asker.is_some() {
                for_all.push(key.1);
                continue;
            }
            next.extend(self.layers.get(&key).into_iter().flat_map(|layer| layer.notes.iter().map(|(rest, _)| rest)));
            keys.push(key);
        }
        (keys, for_all)
    }

    fn ask(
        &mut self,
        from: &mut Sources,
        asker: Option<&str>,
        mut asks: Vec<Ask>,
        open: &mut HashSet<Key>,
    ) -> Result<()> {
        while !asks.is_empty() {
            let Some(plugin) = from.plugin.as_deref_mut() else { return Ok(()) };
            let moment = from.store.moment()?;
            self.counts.asked += asks.len();
            let questions: Vec<Question> = asks.iter().map(|(question, _)| question.clone()).collect();
            let mut once = HashSet::new();
            let values = asks.iter().flat_map(|(_, with)| with).filter(|rest| once.insert(*rest)).filter_map(|rest| {
                let value = self.found.get(&self.key(asker, rest))?.value.as_deref()?;
                Some((rest.clone(), value.clone()))
            });
            let values = values.collect();
            let given = plugin.answer(asker, &questions, values)?;
            let wrong = |question: &Question, what: &str| {
                let question = serde_json::to_string(question).unwrap_or_default();
                Error::new(format!("plug-in {}: of {question} it says {what}", plugin.name()))
            };
            let mut again: Vec<Ask> = Vec::new();
            let mut layers: Vec<(Key, Full)> = Vec::new();
            let mut below = Vec::new();
            for ((question, mut with), given) in asks.into_iter().zip(given) {
                let key = (asker.map(str::to_owned), question);
                match given {
                    Given::Answer(answer) => {
                        self.found.insert(key, Found { answer, value: None });
                    }
                    Given::ByAsker { .. } if asker.is_some() || !matches!(key.1, Question::Own(..)) => {
                        return Err(wrong(&key.1, "that it depends on who asks, and it cannot"));
                    }
                    Given::ByAsker { .. } => {
                        self.by_asker.insert(key.1);
                    }
                    Given::First { first } => {
                        if first.iter().all(|one| with.contains(one)) {
                            return Err(wrong(
                                &key.1,
                                "that it first needs what it was given already, or what needs it",
                            ));
                        }
                        below.extend(first.iter().cloned());
                        with.extend(first);
                        again.push((key.1, with));
                    }
                    Given::Full(mut full) => {
                        if full.answer.is_none() {
                            let value = full.value.as_ref().ok_or_else(|| wrong(&key.1, "no answer and no value"))?;
                            full.answer = Some(Answer::Found(digest(value.to_string().as_bytes())));
                        }
                        if full.complete == Complete::Yes && !matches!(key.1, Question::MayKeep(_)) {
                            below.extend(full.rests_on.iter().cloned());
                            layers.push((key, full));
                        } else {
                            let answer = full.answer.unwrap_or(Answer::Unknown);
                            self.found.insert(key, Found { answer, value: full.value.map(Rc::new) });
                        }
                    }
                }
            }
            let busy = layers.iter().map(|(key, _)| key.clone());
            let busy: Vec<Key> =
                busy.chain(again.iter().map(|(question, _)| (asker.map(str::to_owned), question.clone()))).collect();
            let added: Vec<Key> = busy.into_iter().filter(|key| open.insert(key.clone())).collect();
            self.settle(from, asker, &below, open)?;
            for key in &added {
                open.remove(key);
            }
            self.keep(from, asker, layers, moment);
            asks = again;
        }
        Ok(())
    }

    /// Takes these answers, and keeps those as layers that rest on what is known and did not change since they were asked.
    fn keep(
        &mut self,
        from: &Sources,
        asker: Option<&str>,
        mut layers: Vec<(Key, Full)>,
        moment: std::time::SystemTime,
    ) {
        while asker.is_none() {
            let count = layers.len();
            layers.retain(|(key, full)| {
                let by_asker = full.rests_on.iter().any(|rest| self.by_asker.contains(rest));
                if by_asker {
                    self.by_asker.insert(key.1.clone());
                }
                !by_asker
            });
            if layers.len() == count {
                break;
            }
        }
        let mut kept = Vec::with_capacity(layers.len());
        for (key, full) in layers {
            let found = Found { answer: full.answer.unwrap_or(Answer::Unknown), value: full.value.map(Rc::new) };
            self.found.insert(key.clone(), found.clone());
            kept.push((key, found, full.rests_on));
        }
        for (key, Found { answer, value }, rests_on) in kept {
            let notes = rests_on.into_iter().map(|rest| {
                let answer = self.answer(asker, &rest);
                (rest, answer)
            });
            let notes: Vec<Fact> = notes.collect();
            let steady = |(rest, then): &Fact| *then != Answer::Unknown && !from.world.changed_since(rest, moment);
            if answer != Answer::Unknown && notes.iter().all(steady) {
                self.layers.insert(key, Layer { answer, value, notes });
            }
        }
    }
}
