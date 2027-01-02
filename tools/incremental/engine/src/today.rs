//! What is found today, and the layers: answers that are kept with what they rest on.

use crate::ability::ABILITIES;
use crate::decide::holds;
use crate::facts::{Facts, Map, Note, NoteNo, Numbers, QuestionNo, Set, step};
use crate::left::Marks;
use crate::message::{Answer, Complete, Fact, Full, Given, Handed, Kept, Question};
use crate::place::Search;
use crate::plugin::Plugin;
use crate::store::{Maker, Store, output};
use crate::world::{Moment, Since, World, digest};
use crate::{Error, Result};
use serde_json::Value;
use std::cell::{Cell, OnceCell};
use std::collections::{BTreeMap, HashMap};
use std::path::PathBuf;
use std::rc::Rc;
use std::time::SystemTime;

/// For the tests of a plug-in: the variable with the path of a file. Where it is set, each layer that holds is asked anew all the
/// same, and where the plug-in gives another answer then, the run ends with an error that names the layer. The file gets a line of
/// each that was asked, so a run that asked none shows.
pub const ASK_LAYERS: &str = "INCREMENTAL_ASK_LAYERS";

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
    /// The questions on which it rests, where they are all.
    pub under: Option<Rc<[QuestionNo]>>,
}

impl Found {
    /// An answer with nothing beside it.
    pub fn plain(answer: Answer) -> Self {
        Self { answer, by_asker: false, back: None, under: None }
    }

    /// Whether this says the same, whatever it rests on.
    fn is_as(&self, other: &Self) -> bool {
        (&self.answer, self.by_asker, &self.back) == (&other.answer, other.by_asker, &other.back)
    }
}

/// The way from the answers that one asker gets to what they rest on, also through other answers, to look for one thing. What was
/// not found below a question is not looked for there again: a unit can ask thousands of questions whose answers rest on the same
/// ones, and all looks together go through each of these once.
pub struct Grounds<'t> {
    today: &'t Today,
    asker: Option<AskerNo>,
    /// For the layers that the store kept, where they count.
    facts: Option<&'t Facts>,
    /// Whether what a layer rested on that went in this run counts too ([`Today::dropped`]).
    with_dropped: bool,
    /// The questions that rest on it nowhere and are not it.
    without: Set<QuestionNo>,
}

/// The highest number that `own` gives for this question or for one to which `below` leads from it. `known` keeps what each question
/// came to, for the next call with the same two. One that leads to itself comes to the highest number that there is.
pub fn highest(
    first: QuestionNo,
    known: &mut Map<QuestionNo, usize>,
    mut own: impl FnMut(QuestionNo) -> usize,
    below: impl Fn(QuestionNo, &mut Vec<QuestionNo>),
) -> usize {
    let (mut open, mut under) = (vec![(first, false)], Vec::new());
    while let Some((question, has_all_below)) = open.pop() {
        if !has_all_below && known.contains_key(&question) {
            continue;
        }
        under.clear();
        below(question, &mut under);
        if has_all_below {
            let highest = under.iter().filter_map(|one| known.get(one).copied()).chain([own(question)]).max();
            known.insert(question, highest.unwrap_or(usize::MAX));
        } else {
            // Until it has its own number.
            known.insert(question, usize::MAX);
            open.push((question, true));
            open.extend(under.iter().map(|one| (*one, false)));
        }
    }
    known.get(&first).copied().unwrap_or(usize::MAX)
}

impl Grounds<'_> {
    /// Whether `is` holds of this question or of one on which its answer rests. It has to be the same thing in each call.
    pub fn have(&mut self, question: QuestionNo, mut is: impl FnMut(QuestionNo) -> bool) -> bool {
        if self.without.contains(&question) {
            return false;
        }
        // Most questions rest on nothing, and then this makes neither a list nor a set.
        let mut next = Vec::new();
        self.of(question, &mut next);
        if next.is_empty() {
            return is(question);
        }
        next.push(question);
        let mut seen = Set::default();
        while let Some(question) = next.pop() {
            if self.without.contains(&question) || !seen.insert(question) {
                continue;
            }
            if is(question) {
                return true;
            }
            self.of(question, &mut next);
        }
        self.without.extend(seen);
        false
    }

    /// Adds the questions on which the answer to this one rests by itself.
    pub fn of(&self, question: QuestionNo, to: &mut Vec<QuestionNo>) {
        let Self { today, asker, .. } = *self;
        let found = [today.key(asker, question), (None, question)].map(|key| today.found.get(&key));
        to.extend(found.into_iter().flatten().filter_map(|found| found.under.as_deref()).flatten());
        let Some(facts) = self.facts else { return };
        let notes = today.layers_of(asker, question).flat_map(|layer| layer.notes.iter());
        to.extend(notes.map(|note| facts.notes.get(*note).question));
        let keys = [(asker, question), (None, question)];
        to.extend(keys.iter().filter_map(|key| today.unlayered.get(key)).flatten());
        if self.with_dropped {
            to.extend(keys.iter().filter_map(|key| today.dropped.get(key)).flatten());
        }
    }
}

/// The outputs of a unit that has its end.
#[derive(Clone, Debug)]
pub struct Settled {
    /// How many decisions there had been by then. What a later one finds can rest on them.
    pub turn: u64,
    /// The moment of the first decision after it was settled, once there is one. Nobody who reads its outputs started before
    /// it, and what changes them after it has this time or a later one in the file system. The clock of the system can be
    /// ahead of that of the file system, so the moment at which the unit was settled is no such time.
    pub at: Option<Moment>,
    /// The outputs.
    pub outputs: BTreeMap<String, Kept>,
    /// What those can be, once somebody asks where a file of another result is ([`Marks`]).
    pub marks: OnceCell<Marks>,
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
    /// What the engine itself found with the looks that have the number `of_looks`. It stays from one attempt to the next
    /// while those looks are kept, because no look gives another answer before.
    steady: Map<QuestionNo, Found>,
    of_looks: Option<u64>,
    layers: Map<Key, Layer>,
    /// The abilities of the plug-in that gave them ([`Today::heard_with`]).
    abilities: String,
    askers: Numbers<String>,
    /// The answers that a host gave, in whatever form it writes them.
    given: Set<Key>,
    began: Option<Moment>,
    /// When the plug-in was last asked: what it answered may rest on what it read after then ([`World::anew_since`]).
    asked_at: Cell<Option<SystemTime>>,
    /// The same as a moment, for what a layer rests on that only the end of the pass looks at.
    asked_from: Cell<Option<Moment>>,
    /// The layers found since [`Today::take_on_views`] that rest on lists, each with such a list, by its digest, and the moment of the
    /// question.
    on_views: Vec<(Key, String, Moment)>,
    /// The number of the looks with which it was last asked ([`Plugin::look`]).
    asked_with: Cell<Option<u64>>,
    /// What the layers did.
    pub counts: Counts,
    /// On what each answer of this run rests that is no layer: "may it be kept", and one under which something changed while
    /// it was found. A unit can be kept by it, and nothing else says later on what that rests. Of an answer that does not name
    /// all it is what it names.
    unlayered: Map<Key, Set<QuestionNo>>,
    /// On what each layer rested that went in this run. A unit can have been kept by it before that. The answer that came in its
    /// place does not rest on it, and the next run knows nothing of it.
    dropped: Map<Key, Set<QuestionNo>>,
    /// For the tests of a plug-in ([`ASK_LAYERS`]): where each layer that holds is asked anew all the same, and the file that
    /// gets a line of each.
    asks_layers: Option<PathBuf>,
    /// The answers of this run of which the plug-in does not say all on which they rest.
    partly: Set<Key>,
    /// Whether a layer was found in this run ([`Today::has_learned`]).
    has_learned: bool,
    /// The rights on which an answer of the plug-in in this attempt rests, and at which the engine looked only after that
    /// answer came. The plug-in may have seen another right than the engine then did: one that went between the two looks,
    /// with something written after it, shows the same answer at both of the engine's looks and times that say nothing but
    /// a write. So only the times of what such a right is about say whether it is the same ([`since_of`]), and where they
    /// moved the decision gets its one more attempt, in which the looks that are kept come before the plug-in's. Where looks
    /// are not kept from one attempt to the next, as for a host while units of others run, that attempt looks after the
    /// plug-in again, so a unit whose right only had content written to it runs: a needless start, never a wrong keep.
    late: Set<QuestionNo>,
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

/// A question with who asks it, or none where it is asked for all.
pub type AskedBy = (Option<String>, Question);

/// What a plug-in says at one moment.
pub type Answers = HashMap<AskedBy, Found>;

/// Where answers come from.
pub struct Sources<'a> {
    /// Files, variables and programs.
    pub world: &'a World,
    /// The files that a plug-in wants back, and the numbers of questions.
    pub store: &'a mut Store,
    /// The rest. There is none where a host gives all answers.
    pub plugin: Option<&'a mut dyn Plugin>,
    /// The outputs of each unit that is settled.
    pub settled: &'a HashMap<String, Settled>,
    /// What is in each list that the units name which are decided now.
    pub lists: &'a Map<QuestionNo, Answer>,
}

/// A question that the plug-in has to be asked, with those whose values it gets.
type Ask = (QuestionNo, Vec<QuestionNo>);

impl Today {
    /// Takes the layers that the store kept.
    pub fn open(store: &mut Store, maker: &Maker) -> Result<Self> {
        let mut askers = Numbers::default();
        let (abilities, layers) = store.layers(maker, |asker| askers.number(asker))?;
        let asks_layers = std::env::var_os(ASK_LAYERS).map(PathBuf::from);
        Ok(Self { layers, abilities, askers, asks_layers, ..Self::default() })
    }

    /// The plug-in of now has these abilities. What it said of the same version without one of them can lack what that one finds: a list
    /// of inputs without an input. The run that the ability starts would note that list anew and hold for good. So the layers of a plug-in
    /// with others are none. An engine without a plug-in doesn't say it: it takes them as they are, and keeps them as they were.
    pub fn heard_with(&mut self, abilities: &str) {
        if self.abilities != abilities {
            self.layers.clear();
            abilities.clone_into(&mut self.abilities);
        }
    }

    /// Asks each layer that holds anew from now on, as [`ASK_LAYERS`] says, and adds a line of each to this file.
    pub fn ask_layers(&mut self, file: PathBuf) {
        self.asks_layers = Some(file);
    }

    /// Whether the plug-in said in this run on what an answer rests, so that more is known of that than when the run began.
    pub fn has_learned(&self) -> bool {
        self.has_learned
    }

    /// Keeps the layers in the store.
    pub fn close(&self, store: &Store, maker: &Maker) -> Result<()> {
        let by = BTreeMap::from([(ABILITIES.to_owned(), self.abilities.clone())]);
        store.keep_layers(&Maker { by, ..maker.clone() }, self.askers.all(), &self.layers)
    }

    /// The number of an asker.
    pub fn asker(&mut self, asker: &str) -> AskerNo {
        self.askers.number(asker.to_owned())
    }

    /// Forgets each answer, but no layer. An answer counts for a unit only if it was given, or what it rests on was looked
    /// at, after everything that the unit needs was settled. So this has to be called whenever a unit is settled. What was
    /// found with the looks that `world` keeps stays, but for the answers that went since ([`World::gone_since`]). `now` is no
    /// later than each of these looks.
    pub fn begin(&mut self, now: Moment, world: &World, facts: &Facts) {
        let looks = world.looks_number();
        if self.of_looks != looks {
            match self.of_looks.and_then(|of| world.gone_since(of)) {
                Some(gone) => gone.iter().filter_map(|one| facts.questions.find(one)).for_each(|one| {
                    self.steady.remove(&one);
                }),
                None => self.steady = Map::default(),
            }
            self.of_looks = looks;
        }
        self.found = Map::default();
        self.given = Set::default();
        self.late = Set::default();
        self.began = Some(now);
    }

    /// Forgets what the plug-in and a host said in this attempt, and keeps what the engine itself found. What is asked again then
    /// comes in one request, so no answer of an earlier request stands beside one of a later request in one decision.
    pub fn forget_said(&mut self, facts: &Facts) {
        self.found.retain(|(_, question), _| World::answers(facts.questions.get(*question)));
        self.given = Set::default();
    }

    /// How an answer that was found is since a moment, as far as that shows in what it rests on.
    pub fn since(&self, from: &Sources, key: Key, moment: Moment, seen: &mut Map<Key, Since>) -> Since {
        self.since_that(from, key, moment, false, seen)
    }

    /// The same. `is_known` says that what the engine found with the looks that are kept was so at that moment and is so now.
    fn since_that(
        &self,
        from: &Sources,
        key: Key,
        moment: Moment,
        is_known: bool,
        seen: &mut Map<Key, Since>,
    ) -> Since {
        let key = self.key(key.0, key.1);
        if let Some(is) = seen.get(&key) {
            return *is;
        }
        seen.insert(key, Since::CannotTell);
        let question = from.store.facts.questions.get(key.1);
        let is = match question {
            Question::Output(unit, name) => match from.settled.get(unit).and_then(|one| one.outputs.get(name)) {
                None => Since::CannotTell,
                Some(Kept::Text(_)) => Since::Same,
                Some(Kept::Path(path, content)) => from.world.since(&from.world.question(path, content), moment, false),
            },
            Question::Own(..) | Question::Units(_) | Question::Asks(_) => {
                match self.found.get(&key).and_then(|found| found.under.clone()) {
                    None => Since::CannotTell,
                    Some(under) => {
                        let below =
                            under.iter().map(|one| self.since_that(from, (key.0, *one), moment, is_known, seen));
                        below.max().unwrap_or(Since::Same)
                    }
                }
            }
            // It holds while each output in it has the content that it had. Whether somebody wrote one of them while a unit ran
            // that sees the list, the engine looks at once for all units (`Engine::look_at_seen`).
            Question::View(_) if from.lists.contains_key(&key.1) => Since::Same,
            Question::MayKeep(_) | Question::View(_) => Since::CannotTell,
            _ => {
                let then = self.for_all(key.1).map(|found| &found.answer);
                let is_late = self.late.contains(&key.1);
                since_of(from, question, then, moment, is_known && self.is_steady(key.1), is_late)
            }
        };
        seen.insert(key, is);
        is
    }

    /// The answers of this attempt that something changed since it began. An answer of the plug-in counts only where it
    /// said what that rests on.
    ///
    /// What the engine answers itself is read again, and only another answer counts: a new stamp with the same content,
    /// kind, mode and target is no change, as when another environment hard-links the same file (contract, draft 29). An
    /// answer of the plug-in that rests on a file that changed since the attempt began still counts as changed: the plug-in
    /// may have read other content than the engine did, and nobody can compare that. A right is no content: what rests on
    /// one counts as changed only where the right does ([`since_of`]).
    ///
    /// Where looks are kept, what the engine found with them is the answer of the look, and is not asked again.
    pub fn changed(&self, from: &Sources) -> Set<Key> {
        let Some(began) = self.began else { return Set::default() };
        let (mut seen, mut other) = (Map::default(), Set::default());
        for key in self.found.keys() {
            let question = from.store.facts.questions.get(key.1);
            if World::answers(question) && !self.given.contains(key) {
                let is_same = from.world.answer(question).as_ref() == Some(&self.found[key].answer);
                if !is_same {
                    other.insert(*key);
                }
                let since = if is_same {
                    since_of(from, question, Some(&self.found[key].answer), began, true, self.late.contains(&key.1))
                } else {
                    Since::Changed
                };
                seen.insert(*key, since);
            }
        }
        let changed = |key: &&Key| {
            let question = from.store.facts.questions.get(key.1);
            !self.given.contains(*key)
                && if World::answers(question) {
                    other.contains(*key)
                } else {
                    self.since_that(from, **key, began, true, &mut seen) == Since::Changed
                }
        };
        self.found.keys().filter(changed).copied().collect()
    }

    /// Asks the plug-in every question that a layer answers today, and gives how many those are and which answers differ.
    /// Such a layer rests on too little: something changed the answer and nothing that it rests on. It is dropped.
    pub fn check(&mut self, from: &mut Sources, now: Moment) -> Result<(usize, Vec<Difference>)> {
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        for (asker, question) in self.layers.keys() {
            of_asker.entry(*asker).or_default().push(*question);
        }
        self.begin(now, from.world, &from.store.facts);
        for (asker, questions) in &of_asker {
            self.find(from, *asker, questions)?;
        }
        let asked = self.layers.keys().filter(|key| self.key(key.0, key.1) == **key).copied();
        let asked: Vec<Key> = asked.collect();
        let mut layers = std::mem::take(&mut self.layers);
        let kept = std::mem::take(&mut self.found);
        // Where a layer did not hold, the new answer can have brought in questions that no layer had before.
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        for (asker, question) in &asked {
            of_asker.entry(*asker).or_default().push(*question);
        }
        for (asker, questions) in &of_asker {
            self.find(from, *asker, questions)?;
        }
        let mut differences = Vec::new();
        let is_same = |key: &Key| match (kept.get(key), self.found.get(key)) {
            (Some(kept), Some(now)) => kept.is_as(now),
            _ => false,
        };
        for key in asked.iter().filter(|key| !is_same(key)) {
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

    /// Asks the plug-in all these questions, and what their answers rest on, whatever a layer holds.
    pub fn anew(
        &mut self,
        from: &mut Sources,
        now: Moment,
        asked: &BTreeMap<Option<AskerNo>, Vec<QuestionNo>>,
    ) -> Result<Answers> {
        let layers = std::mem::take(&mut self.layers);
        self.begin(now, from.world, &from.store.facts);
        let done = asked.iter().try_for_each(|(asker, questions)| self.find(from, *asker, questions));
        self.layers = layers;
        done?;
        Ok(self.found.iter().map(|(key, found)| (self.asked_by(from, *key), found.clone())).collect())
    }

    /// The answers of the plug-in that are others than these from before a moment, although by all that they rest on nothing
    /// changed since then.
    pub fn unsaid(&self, from: &Sources, before: &Answers, moment: Moment) -> Vec<Difference> {
        let mut seen = Map::default();
        let mut all = Vec::new();
        for (key, now) in &self.found {
            let asked = self.asked_by(from, *key);
            let is_another = |then: &&Found| !World::answers(&asked.1) && !then.is_as(now);
            let Some(then) = before.get(&asked).filter(is_another) else { continue };
            if self.since(from, *key, moment, &mut seen) != Since::Same {
                continue;
            }
            let rest =
                |rest: &QuestionNo| (from.store.facts.questions.get(*rest).clone(), self.answer(key.0, *rest).clone());
            let rests_on = now.under.iter().flat_map(|under| under.iter()).map(rest).collect();
            let (kept, now, (asker, question)) = (then.answer.clone(), now.answer.clone(), asked);
            all.push(Difference { asker, question, kept, now, rests_on });
        }
        all.sort_by(|a, b| (&a.question, &a.asker).cmp(&(&b.question, &b.asker)));
        all
    }

    fn asked_by(&self, from: &Sources, (asker, question): Key) -> AskedBy {
        (asker.map(|asker| self.name(asker).to_owned()), from.store.facts.questions.get(question).clone())
    }

    /// The name of an asker.
    pub fn name(&self, asker: AskerNo) -> &str {
        self.askers.get(asker)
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
        self.given.insert((asker, question));
        let before = self.found.insert((asker, question), found.clone());
        let is_open = |before: &Found| before.by_asker && before.answer == Answer::Unknown && found.by_asker;
        before.is_none_or(|before| before.is_as(&found) || is_open(&before))
    }

    /// The answer for all, if there is one already.
    pub fn for_all(&self, question: QuestionNo) -> Option<&Found> {
        self.found.get(&(None, question)).or_else(|| self.steady.get(&question))
    }

    /// Whether the answer to this question stays the same for as long as the looks that are kept now.
    pub fn is_steady(&self, question: QuestionNo) -> bool {
        self.steady.contains_key(&question) && !self.found.contains_key(&(None, question))
    }

    /// The way from the answers that this asker gets to what they rest on, by what the answers of this attempt say.
    pub fn grounds(&self, asker: Option<AskerNo>) -> Grounds<'_> {
        Grounds { today: self, asker, facts: None, with_dropped: true, without: Set::default() }
    }

    /// [`Today::grounds`], also through the layers that the store kept, for an answer that a layer gave in this attempt and that
    /// nobody found anew: what that layer rests on. And through each answer of this run that is no layer.
    pub fn layered_grounds<'t>(&'t self, facts: &'t Facts, asker: Option<AskerNo>) -> Grounds<'t> {
        Grounds { facts: Some(facts), ..self.grounds(asker) }
    }

    /// The same, as the next run finds it: without what a layer rested on that went in this run.
    pub fn grounds_of_next<'t>(&'t self, facts: &'t Facts, asker: Option<AskerNo>) -> Grounds<'t> {
        Grounds { with_dropped: false, ..self.layered_grounds(facts, asker) }
    }

    /// Every question on which an answer of the plug-in rests, for whoever asks: each to which [`Today::layered_grounds`]
    /// lead from another question, and more.
    pub fn rested<'s>(&'s self, facts: &'s crate::facts::Facts) -> impl Iterator<Item = QuestionNo> + 's {
        let under = self.found.values().filter_map(|found| found.under.as_deref()).flatten().copied();
        let notes = self.layers.values().flat_map(|layer| layer.notes.iter());
        let unlayered = self.unlayered.values().chain(self.dropped.values()).flatten().copied();
        under.chain(notes.map(|note| facts.notes.get(*note).question)).chain(unlayered)
    }

    /// The layers that have the answer to a question: the one for this asker, and the one for all.
    pub fn layers_of(&self, asker: Option<AskerNo>, question: QuestionNo) -> impl Iterator<Item = &Layer> {
        [(asker, question), (None, question)].into_iter().filter_map(|key| self.layers.get(&key))
    }

    /// On what an answer of this run rests that is no layer, or whose layer went, for this asker and for all. Where that has
    /// another answer by now, or had one for a while, nobody knows whether the plug-in still says the same.
    pub fn unlayered(&self, asker: Option<AskerNo>, question: QuestionNo) -> impl Iterator<Item = &Set<QuestionNo>> {
        let keys = [(asker, question), (None, question)].into_iter();
        keys.flat_map(|key| [self.unlayered.get(&key), self.dropped.get(&key)]).flatten()
    }

    /// Whether it is known on what all the answer rests that this asker gets. That it depends on who asks says nothing of that.
    pub fn is_grounded(&self, asker: Option<AskerNo>, question: QuestionNo) -> bool {
        self.layers_of(asker, question).any(|layer| !layer.found.by_asker)
            || [&self.unlayered, &self.dropped].iter().any(|all| all.contains_key(&(asker, question)))
                && !self.partly.contains(&(asker, question))
    }

    /// Whether an answer that is known now for this asker, whoever else asks, is another one than this.
    pub fn is_another(&self, asker: Option<AskerNo>, question: QuestionNo, answer: &Answer) -> bool {
        self.layers_of(asker, question).any(|layer| !layer.found.by_asker && layer.found.answer != *answer)
    }

    /// The answer for this asker. What nobody found is not known.
    pub fn answer(&self, asker: Option<AskerNo>, question: QuestionNo) -> &Answer {
        let found = match self.key(asker, question) {
            (None, question) => self.for_all(question),
            key => self.found.get(&key),
        };
        found.map_or(&Answer::Unknown, |found| &found.answer)
    }

    fn key(&self, asker: Option<AskerNo>, question: QuestionNo) -> Key {
        step();
        (asker.filter(|_| self.for_all(question).is_some_and(|found| found.by_asker)), question)
    }

    /// Finds the answers for one asker, or for all.
    pub fn find(&mut self, from: &mut Sources, asker: Option<AskerNo>, questions: &[QuestionNo]) -> Result<()> {
        self.settle(from, asker, questions, &mut Set::default())
    }

    /// [`Today::find`] for several askers. What only the plug-in can answer is asked first, for one asker after the other.
    pub fn find_many(&mut self, from: &mut Sources, asks: &[(AskerNo, Vec<QuestionNo>)]) -> Result<()> {
        if from.plugin.is_some() {
            let mut waiting = Vec::new();
            for (asker, questions) in asks {
                let (keys, _) = self.below(from, Some(*asker), questions, &Set::default());
                let is_own = |key: &Key| {
                    let is_own = matches!(from.store.facts.questions.get(key.1), Question::Own(..));
                    is_own && key.0.is_some() && !self.layers.contains_key(key)
                };
                let own: Vec<Ask> = keys.into_iter().filter(is_own).map(|key| (key.1, Vec::new())).collect();
                if !own.is_empty() {
                    waiting.push((*asker, own));
                }
            }
            self.ask_many(from, waiting)?;
        }
        // the rest: what a layer holds, and what the engine answers itself
        asks.iter().try_for_each(|(asker, questions)| self.find(from, Some(*asker), questions))
    }

    fn ask_many(&mut self, from: &mut Sources, asks: Vec<(AskerNo, Vec<Ask>)>) -> Result<()> {
        let Some(plugin) = from.plugin.as_deref_mut().filter(|_| !asks.is_empty()) else { return Ok(()) };
        self.asks_now(from.world);
        self.say_looks(from.world, plugin);
        let mut given = Vec::with_capacity(asks.len());
        for (asker, asks) in &asks {
            let questions = asks.iter().map(|(question, _)| from.store.facts.questions.get(*question).clone());
            given.push(plugin.answer(Some(self.askers.get(*asker).as_str()), questions.collect(), Vec::new())?);
        }
        for ((asker, asks), given) in asks.into_iter().zip(given) {
            let mut open = Set::default();
            let again = self.take(from, Some(asker), asks, given, &mut open)?;
            self.ask(from, Some(asker), again, &mut open)?;
        }
        Ok(())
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
        let keeps = self.of_looks.is_some() && self.of_looks == from.world.looks_number();
        let mut layered = Set::default();
        let mut ask = Vec::new();
        for key in keys {
            if self.layers.contains_key(&key) {
                layered.insert(key);
                continue;
            }
            let question = from.store.facts.questions.get(key.1);
            let answer = if let Question::Output(unit, name) = question {
                let kept = from.settled.get(unit).and_then(|one| one.outputs.get(name));
                Some(kept.map_or(Answer::Unknown, output))
            } else if let Question::View(_) = question {
                Some(from.lists.get(&key.1).cloned().unwrap_or(Answer::Unknown))
            } else {
                from.world.answer(question)
            };
            match answer {
                Some(answer) if keeps && World::answers(question) => {
                    self.steady.insert(key.1, Found::plain(answer));
                }
                Some(answer) => drop(self.found.insert(key, Found::plain(answer))),
                None if from.plugin.is_some() => {
                    ask.push((key.1, Vec::new()));
                }
                None => drop(self.found.insert(key, Found::plain(Answer::Unknown))),
            }
        }
        self.ask(from, asker, ask, open)?;
        while !layered.is_empty() {
            let (mut ready, later): (Vec<Key>, Vec<Key>) = layered.iter().partition(|key| {
                let notes = self.layers.get(*key).into_iter().flat_map(|layer| &layer.notes);
                let mut rests = notes.map(|note| from.store.facts.notes.get(*note).question);
                rests.all(|rest| !layered.contains(&self.key(asker, rest)))
            });
            layered = later.into_iter().collect();
            if ready.is_empty() {
                ready.extend(layered.drain());
            }
            let (mut ask, mut held) = (Vec::new(), Vec::new());
            for key in ready.into_iter().filter(|key| !self.found.contains_key(key)).collect::<Vec<_>>() {
                // Asking for something below it can have dropped it.
                let Some(layer) = self.layers.get(&key) else {
                    ask.push((key.1, Vec::new()));
                    continue;
                };
                if self.rests(from, asker, layer) {
                    self.counts.kept += 1;
                    self.found.insert(key, layer.found.clone());
                    held.push(key);
                } else {
                    self.counts.dropped += 1;
                    let notes: Vec<QuestionNo> =
                        layer.notes.iter().map(|note| from.store.facts.notes.get(*note).question).collect();
                    self.layers.remove(&key);
                    self.dropped.entry(key).or_default().extend(&notes);
                    ask.push((key.1, notes));
                }
            }
            self.ask(from, asker, ask, open)?;
            self.ask_held(from, asker, held, open)?;
        }
        Ok(())
    }

    /// Asks the plug-in for what these layers answer that hold, where its tests want that ([`ASK_LAYERS`]). Another answer is
    /// an error that names the layer, unless what it rests on is another thing by now. Nothing that comes of it stays.
    fn ask_held(
        &mut self,
        from: &mut Sources,
        asker: Option<AskerNo>,
        held: Vec<Key>,
        open: &mut Set<Key>,
    ) -> Result<()> {
        let Some(file) = self.asks_layers.clone().filter(|_| from.plugin.is_some() && !held.is_empty()) else {
            return Ok(());
        };
        // The answers of before it asks: to keep what comes, each thing that it rests on can be looked at anew. Compared with
        // them later is a look by the exact clock: the file system's stands still for some milliseconds, and a look from before
        // the question would serve again.
        let mut was: Map<QuestionNo, Answer> = Map::default();
        for key in &held {
            self.layered_grounds(&from.store.facts, asker).have(key.1, |rest| {
                if World::answers(from.store.facts.questions.get(rest)) {
                    was.entry(rest).or_insert_with(|| self.answer(asker, rest).clone());
                }
                false
            });
        }
        let (found, layers) = (self.found.clone(), self.layers.clone());
        let (unlayered, dropped) = (self.unlayered.clone(), self.dropped.clone());
        let (partly, late) = (self.partly.clone(), self.late.clone());
        let (counts, has_learned) = (self.counts, self.has_learned);
        let mut asks = Vec::with_capacity(held.len());
        for key in &held {
            self.found.remove(key);
            let notes = self.layers.remove(key).into_iter().flat_map(|layer| layer.notes);
            asks.push((key.1, notes.map(|note| from.store.facts.notes.get(note).question).collect()));
        }
        self.ask(from, asker, asks, open)?;
        let now = std::mem::replace(&mut self.found, found);
        (self.layers, self.unlayered, self.dropped) = (layers, unlayered, dropped);
        (self.partly, self.late, self.counts, self.has_learned) = (partly, late, counts, has_learned);
        let (mut lines, mut first) = (String::new(), None);
        for key in held {
            let (kept, now) = (&self.layers[&key], now.get(&key));
            let question = text(from.store.facts.questions.get(key.1));
            let of = asker.map_or(String::new(), |asker| format!(", for {}", self.name(asker)));
            let is_same = now.is_some_and(|now| now.is_as(&kept.found));
            let is_moved = |rest: QuestionNo| {
                let Some(was) = was.get(&rest) else { return false };
                let rest = from.store.facts.questions.get(rest);
                from.world.anew_since(Some(SystemTime::now()), || from.world.answer_now(rest)).as_ref() != Some(was)
            };
            let is_moved = !is_same && self.layered_grounds(&from.store.facts, asker).have(key.1, is_moved);
            let how = if is_same {
                "same"
            } else if is_moved {
                "moved"
            } else {
                "other"
            };
            lines.push_str(&format!("{how} {question}{of}\n"));
            if how == "other" && first.is_none() {
                let rests = kept.notes.iter().map(|note| text(from.store.facts.question(*note))).collect::<Vec<_>>();
                let rests = if rests.is_empty() { "nothing".to_owned() } else { rests.join(", ") };
                let now = now.map_or(&Answer::Unknown, |now| &now.answer);
                let (kept, now) = (text(&kept.found.answer), text(now));
                first = Some(format!(
                    "that what it said before of {question}{of} holds and is another answer now, so it rests on more than it \
                     said: it was {kept}, and is {now}, and it rests on {rests}"
                ));
            }
        }
        let file = std::fs::OpenOptions::new().create(true).append(true).open(&file);
        file.and_then(|mut file| std::io::Write::write_all(&mut file, lines.as_bytes()))
            .map_err(|error| Error::new(format!("{ASK_LAYERS}: {error}")))?;
        let name = from.plugin.as_ref().map_or("the host", |plugin| plugin.name());
        first.map_or(Ok(()), |first| Err(Error::new(format!("{name}: {ASK_LAYERS} found {first}"))))
    }

    /// Whether a layer holds: each question on which it rests has the answer that it had.
    fn rests(&self, from: &Sources, asker: Option<AskerNo>, layer: &Layer) -> bool {
        let is_there = match &layer.found.back {
            Some(Back::File(content)) => from.store.file(content).is_some(),
            _ => true,
        };
        is_there
            && layer.notes.iter().all(|note| {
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
            let is_found = self.found.contains_key(&key) || self.steady.contains_key(&question);
            if is_found || open.contains(&key) || !seen.insert(key) {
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
            let given = self.say(from, asker, &asks)?;
            asks = self.take(from, asker, asks, given, open)?;
        }
        Ok(())
    }

    /// Takes these answers, and finds all on which they rest. Gives the questions that have to be asked again. An answer that
    /// is kept also rests on each place whose location shows in it, or in what it rests on.
    fn take(
        &mut self,
        from: &mut Sources,
        asker: Option<AskerNo>,
        asks: Vec<Ask>,
        given: Vec<Given>,
        open: &mut Set<Key>,
    ) -> Result<Vec<Ask>> {
        self.counts.asked += asks.len();
        let mut again: Vec<Ask> = Vec::new();
        // Each with whether it is a layer: "may it be kept" never is.
        let mut layers: Vec<(Key, Found, Vec<QuestionNo>, bool)> = Vec::new();
        let mut below = Vec::new();
        for ((question, mut with), given) in asks.into_iter().zip(given) {
            let key = (asker, question);
            match given {
                Given::Answer(answer) => {
                    self.partly.insert(key);
                    self.found.insert(key, Found::plain(answer));
                }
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
                    let is_complete = full.complete == Complete::Yes;
                    let is_layer =
                        is_complete && !matches!(from.store.facts.questions.get(question), Question::MayKeep(_));
                    let mut search = if is_complete { from.world.places().search() } else { Search::nothing() };
                    let mut found = found(from, question, full, &mut search)?;
                    if asker.is_some() && found.by_asker {
                        return Err(wrong(from, question, "that it depends on who asks, and it was asked for one"));
                    }
                    let mut places = search.found();
                    places.extend(from.world.places().named_by(&rests_on));
                    places.extend(from.world.in_values(&rests_on));
                    let number = |one| from.store.facts.questions.number(one);
                    let rests_on = rests_on.into_iter().chain(places.into_iter().map(Question::Place));
                    let rests_on: Vec<QuestionNo> = rests_on.map(number).collect();
                    if is_complete {
                        self.partly.remove(&key);
                        // A right that the engine has not looked at yet, it looks at after this answer came
                        for &rest in &rests_on {
                            if matches!(from.store.facts.questions.get(rest), Question::May(..))
                                && self.for_all(rest).is_none()
                                && !self.found.contains_key(&(asker, rest))
                            {
                                self.late.insert(rest);
                            }
                        }
                        found.under = Some(rests_on.iter().copied().collect());
                        below.extend(&rests_on);
                        layers.push((key, found, rests_on, is_layer));
                    } else {
                        self.partly.insert(key);
                        // A unit can be kept by it, and another one can write there after that.
                        if !rests_on.is_empty() {
                            self.unlayered.entry(key).or_default().extend(rests_on);
                        }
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
        self.keep(from, asker, layers);
        Ok(again)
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
        self.asks_now(from.world);
        match from.plugin.as_deref_mut() {
            Some(plugin) => {
                self.say_looks(from.world, plugin);
                plugin.answer(asker, questions, values)
            }
            None => Err(Error::new("there is no plug-in to ask")),
        }
    }

    /// The plug-in is asked now.
    fn asks_now(&self, world: &World) {
        let now = world.now();
        self.asked_at.set(Some(now));
        self.asked_from.set(Some(Moment::now(now)));
    }

    /// Says to the plug-in with which looks the next answers go.
    fn say_looks(&self, world: &World, plugin: &mut dyn Plugin) {
        let number = world.looks_number();
        let before = self.asked_with.replace(number);
        plugin.look(number, before.and_then(|before| world.put_since(before)));
    }

    /// Takes these answers, and keeps those as layers that rest on what is known and is the same since this attempt began.
    /// Something that changed since then may have been looked at before, and the plug-in may have read it after. So where
    /// the run keeps its looks, what the layer rests on is looked at anew if the kept look is older than the request: a
    /// layer is for the next run, and an edit after the look counts there (contract, draft 29).
    ///
    /// A plug-in may answer from what it read at the start of its process, or a host from what its load read, which can be
    /// before this attempt began ([`Plugin::reads_from`]). A layer pairs its answer with the looks of today, so it rests on
    /// what is the same since that start: an edit between the two would pair an answer from before it with a look after it,
    /// and that layer would hold in each later run.
    fn keep(
        &mut self,
        from: &mut Sources,
        asker: Option<AskerNo>,
        mut layers: Vec<(Key, Found, Vec<QuestionNo>, bool)>,
    ) {
        while asker.is_none() {
            let count = layers.len();
            layers.retain(|(key, found, rests_on, _)| {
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
        for (key, found, ..) in &layers {
            self.found.insert(*key, found.clone());
        }
        let (mut seen, mut seen_by_layers) = (Map::default(), Map::default());
        let fresh = self.asked_at.get();
        let read_from = from.plugin.as_deref().and_then(Plugin::reads_from);
        let layers_began = self.began.map(|began| read_from.map_or(began, |(then, at)| began.back_to(then, at)));
        for (key, found, rests_on, is_layer) in layers {
            let (began, seen) = if is_layer { (layers_began, &mut seen_by_layers) } else { (self.began, &mut seen) };
            let mut steady = found.answer != Answer::Unknown || found.by_asker;
            let mut notes = Vec::with_capacity(rests_on.len());
            for &rest in &rests_on {
                let answer = self.answer(asker, rest).clone();
                let since = began.map(|began| {
                    let from = &*from;
                    from.world.anew_since(fresh, || self.since(from, (asker, rest), began, seen))
                });
                steady = steady && answer != Answer::Unknown && since == Some(Since::Same);
                notes.push(from.store.facts.notes.number(Note { question: rest, answer }));
            }
            // A steady one that rests on nothing is noted too: then that is known.
            if !is_layer && steady || !steady && !rests_on.is_empty() {
                self.unlayered.entry(key).or_default().extend(rests_on);
            }
            if !steady {
                continue;
            }
            if !is_layer {
                continue;
            }
            for note in &notes {
                let note = from.store.facts.notes.get(*note);
                if let (Question::View(_), Answer::Found(digest)) =
                    (from.store.facts.questions.get(note.question), &note.answer)
                    && let Some(at) = self.asked_from.get().or(self.began)
                {
                    self.on_views.push((key, digest.clone(), at));
                }
            }
            self.layers.insert(key, Layer { found, notes });
            self.has_learned = true;
        }
    }

    /// The layers found since this was called last that rest on a list, each with the digest of the list and the moment of the question.
    /// The plug-in can have read an output in it that somebody had changed after its unit was settled, and the list says nothing of that.
    pub fn take_on_views(&mut self) -> Vec<(Key, String, Moment)> {
        std::mem::take(&mut self.on_views)
    }

    /// This answer counts in this run alone: the next one asks again.
    pub fn is_no_layer(&mut self, key: Key, facts: &Facts) {
        if let Some(layer) = self.layers.remove(&key) {
            let rests_on = layer.notes.iter().map(|note| facts.notes.get(*note).question);
            self.unlayered.entry(key).or_default().extend(rests_on);
        }
    }

    /// When the plug-in was last asked, if ever.
    pub fn asked_at(&self) -> Option<SystemTime> {
        self.asked_at.get()
    }
}

/// How an answer of the engine's own is since a moment, `then` being the answer of its look, where `is_known` says that this
/// answer was looked up at that moment and is the same now ([`World::since`]). The kernel answers a right from the mode,
/// owner and access list of what it is about, not from its times, so somebody who writes to a file leaves its rights as
/// they were: where its times moved, the right is looked at once more, and only another answer counts
/// ([`World::right_since`]). Rights are asked of each unit's record, and of what the plug-in answers about them, and this
/// is so for both, but for a right that is `late` ([`Today::late`]): the engine's look at it came after the plug-in's, so
/// its answer says nothing of what the plug-in saw, and only the times count.
fn since_of(
    from: &Sources,
    question: &Question,
    then: Option<&Answer>,
    moment: Moment,
    is_known: bool,
    is_late: bool,
) -> Since {
    match (question, then) {
        (Question::May(..), Some(then)) if !is_late => match from.world.since(question, moment, false) {
            Since::Same => Since::Same,
            _ => from.world.right_since(question, then, moment),
        },
        _ => from.world.since(question, moment, is_known && !is_late),
    }
}

fn wrong(from: &Sources, question: QuestionNo, what: &str) -> Error {
    let question = serde_json::to_string(from.store.facts.questions.get(question)).unwrap_or_default();
    let name = from.plugin.as_ref().map_or("the host", |plugin| plugin.name());
    Error::new(format!("{name}: of {question} it says {what}"))
}

/// An answer with all that came beside it, but what it rests on. `search` looks in it for places.
pub fn found(from: &mut Sources, question: QuestionNo, full: Full, search: &mut Search) -> Result<Found> {
    let back = match (full.value, full.file) {
        (Some(_), Some(_)) => return Err(wrong(from, question, "both a value and a file")),
        (Some(value), None) => Some(Back::Value(Rc::new(value))),
        (None, Some(path)) => {
            let content = from.store.put(&from.world.place(&path.to_string_lossy()), search)?;
            if !from.store.written_to().is_empty() {
                return Err(wrong(from, question, "a file that somebody still has open for writing"));
            }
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
    if let Answer::Found(text) = &answer {
        search.whole(text.as_bytes());
    }
    if let Some(Back::Value(value)) = &back {
        texts(value, &mut |text| search.whole(text.as_bytes()));
    }
    if let Some(text) = full.text {
        from.store.facts.say(question, answer.clone(), text);
    }
    Ok(Found { answer, by_asker: full.by_asker, back, under: None })
}

/// A question or an answer as a reader sees it.
fn text(what: &impl serde::Serialize) -> String {
    serde_json::to_string(what).unwrap_or_default()
}

/// Gives each text in a value, and each name.
fn texts(value: &Value, see: &mut dyn FnMut(&str)) {
    match value {
        Value::String(text) => see(text),
        Value::Array(all) => all.iter().for_each(|one| texts(one, see)),
        Value::Object(all) => all.iter().for_each(|(name, one)| {
            see(name);
            texts(one, see);
        }),
        Value::Null | Value::Bool(_) | Value::Number(_) => {}
    }
}

#[cfg(test)]
impl Today {
    /// Notes an answer that rests on these questions.
    pub fn answer_rests_on(&mut self, (asker, question): Key, on: &[QuestionNo]) {
        let found = |by_asker| Found { by_asker, under: Some(on.into()), ..Found::plain(Answer::Absent) };
        if asker.is_some() {
            self.found.insert((None, question), Found { by_asker: true, ..Found::plain(Answer::Absent) });
        }
        self.found.insert((asker, question), found(false));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::clock::TICK;
    use crate::world::Stamp;
    use std::cell::RefCell;
    use std::fs::{self, Permissions};
    use std::os::unix::fs::{PermissionsExt, symlink};
    use std::path::Path;
    use std::time::Duration;

    /// When somebody changes a file, as another process or a unit that still runs.
    #[derive(Clone, Copy, Debug, PartialEq)]
    enum When {
        /// The plug-in has the request and has not read the file yet.
        Asked,
        /// The answer for the first unit is taken, and the one for the second is there and not taken yet.
        Between,
        /// The second unit is asked about in a later request.
        Later,
    }

    /// What the engine did with the files before the request.
    #[derive(Clone, Copy, Debug, PartialEq)]
    enum Before {
        /// Nothing: the look that a later one is measured by comes after the request.
        Nothing,
        /// It looked at them and read nothing of them.
        Looked,
        /// It has the answers to what both units rest on.
        Answered,
        /// It read the files with the change and without it before the looks began, and knows what it read last by its stamp.
        Known,
    }

    /// What the answers of a test rest on, and who changes it how.
    #[derive(Clone, Copy)]
    struct Kind<'a> {
        name: &'a str,
        /// The file that the plug-in reads for both units.
        path: &'a str,
        /// What the answer for each of the two units rests on: the same, or two questions about the same file.
        on: [fn(&str) -> Question; 2],
        /// Whether the file is written once more right after the looks began, so that the change can have the same time.
        is_young: bool,
        change: &'a dyn Fn(&Path),
        take_back: &'a dyn Fn(&Path),
    }

    impl Kind<'_> {
        /// What the plug-in reads.
        fn text(&self, root: &Path) -> String {
            fs::read_to_string(root.join(self.path)).unwrap_or_else(|_| "nothing".to_owned())
        }

        fn stamp(&self, root: &Path) -> Option<Stamp> {
            fs::metadata(root.join(self.path)).ok().map(|there| Stamp::of(&there))
        }

        /// Asks for two units and then looks as a later run does, with the change and once it is taken back. Gives each kept answer
        /// that holds then, as what the plug-in read for it and what is there, and whether the change left the time as it was.
        fn asks_two(&self, root: &Path, before: Before, when: When) -> (Vec<[String; 2]>, bool) {
            let _ = fs::remove_dir_all(root);
            for (dir, text) in [("one", "1"), ("two", "2")] {
                fs::create_dir_all(root.join(dir)).unwrap();
                fs::write(root.join(dir).join("in"), text).unwrap();
            }
            symlink("one", root.join("link")).unwrap();
            let (settled, lists, mut same_time) = (HashMap::new(), Map::default(), false);
            let mut change = || {
                let before = self.stamp(root);
                (self.change)(root);
                same_time |= before == self.stamp(root);
            };
            let mut store = Store::open(&root.join("store")).unwrap();
            let world = World::new(root);
            world.share_looks();
            let mut today = Today::default();
            let units = ["A", "B"].map(|unit| today.asker(unit));
            let on = self.on.map(|on| on(self.path));
            let own = store.facts.questions.number(Question::Own("q".to_owned(), String::new()));
            let rests = on.clone().map(|question| store.facts.questions.number(question));
            if before == Before::Known {
                for change in [&self.take_back, &self.change] {
                    change(root);
                    std::thread::sleep(6 * TICK);
                    on.iter().for_each(|on| _ = world.answer(on));
                }
                let is_known = on.iter().any(|on| matches!(on, Question::File(path) if world.remembers(path)));
                assert!(is_known || !on.iter().any(|on| matches!(on, Question::File(_))), "UNKNOWN: {}", self.name);
                (self.take_back)(root);
                std::thread::sleep(6 * TICK);
            }
            let began = world.begin_looks(Moment::now(store.tick().unwrap()));
            if self.is_young {
                (self.take_back)(root);
            }
            today.begin(began, &world, &store.facts);
            let mut from = Sources { world: &world, store: &mut store, plugin: None, settled: &settled, lists: &lists };
            match before {
                Before::Nothing | Before::Known => {}
                Before::Looked => on.iter().for_each(|on| _ = world.since(on, began, false)),
                Before::Answered => today.find(&mut from, None, &rests).unwrap(),
            }
            if !self.is_young {
                std::thread::sleep(Duration::from_millis(20));
            }
            today.asked_at.set(Some(SystemTime::now()));
            if when == When::Asked {
                change();
            }
            // Both answers of a request are there before the first one is taken.
            let mut both = [self.text(root), self.text(root)];
            for (place, unit) in units.into_iter().enumerate() {
                if place == 1 && when != When::Asked {
                    change();
                }
                if place == 1 && when == When::Later {
                    today.asked_at.set(Some(SystemTime::now()));
                    both[1] = self.text(root);
                }
                let (answer, rests_on) = (Some(Answer::Found(both[place].clone())), vec![on[place].clone()]);
                let (text, value, file, complete) = (None, None, None, Complete::Yes);
                let given = vec![Given::Full(Full { answer, text, value, file, by_asker: false, rests_on, complete })];
                let again = today.take(&mut from, Some(unit), vec![(own, Vec::new())], given, &mut Set::default());
                assert!(again.unwrap().is_empty());
            }
            let mut holds = Vec::new();
            for is_changed in [true, false] {
                if !is_changed {
                    (self.take_back)(root);
                }
                let world = World::new(root);
                let from =
                    &mut Sources { world: &world, store: from.store, plugin: None, settled: &settled, lists: &lists };
                let mut later = Today::default();
                later.begin(Moment::now(SystemTime::now()), &world, &from.store.facts);
                later.find(from, None, &rests).unwrap();
                for (unit, text) in units.into_iter().zip(&both) {
                    if today.layers.get(&(Some(unit), own)).is_some_and(|layer| later.rests(from, Some(unit), layer)) {
                        holds.push([text.clone(), self.text(root)]);
                    }
                }
            }
            fs::remove_dir_all(root).unwrap();
            (holds, same_time)
        }
    }

    /// One request asks for two units, and a look from after the request serves both. What is kept of an answer for a later run says
    /// what the answer rests on, so both have to be of one state of the files: a kept answer that holds in a state that it was not
    /// given in is a wrong one. Where the two rest on the same file by two questions, the engine reads the file for each: then the
    /// look for the first one is from before the read for the second.
    #[test]
    fn a_kept_answer_holds_only_in_the_state_that_it_was_given_in() {
        let root = std::env::temp_dir().join(format!("incremental-state-{}", std::process::id()));
        let write =
            |path: &'static str, text: &'static str| move |root: &Path| fs::write(root.join(path), text).unwrap();
        let turn = |to: &'static str| {
            move |root: &Path| {
                let _ = fs::remove_file(root.join("link"));
                symlink(to, root.join("link")).unwrap();
            }
        };
        let remove = |root: &Path| _ = fs::remove_file(root.join("one/new"));
        let unlink = |root: &Path| fs::remove_file(root.join("link")).unwrap();
        let mode =
            |mode| move |root: &Path| fs::set_permissions(root.join("one/in"), Permissions::from_mode(mode)).unwrap();
        let (forbid, allow) = (mode(0o000), mode(0o644));
        let (one, two, comes, to_one, to_two) =
            (write("one/in", "1"), write("one/in", "2"), write("one/new", "2"), turn("one"), turn("two"));
        let file = |path: &str| Question::File(path.to_owned());
        let by_link = |path: &str| Question::File(path.replace("one/", "link/"));
        let tree = |_: &str| Question::Tree("one".to_owned());
        let names = |_: &str| Question::Dir("one".to_owned());
        let leads = |_: &str| Question::Link("link".to_owned());
        let may = |path: &str| Question::May(path.to_owned(), "read".to_owned());
        let old = Kind {
            name: "another content",
            path: "one/in",
            on: [file, file],
            is_young: false,
            change: &two,
            take_back: &one,
        };
        let new = Kind { name: "a file that comes", path: "one/new", change: &comes, take_back: &remove, ..old };
        let young = Kind { name: "a young file", is_young: true, ..old };
        let turned =
            Kind { name: "a link that is turned", path: "link/in", change: &to_two, take_back: &to_one, ..old };
        let kinds = [
            old,
            new,
            turned,
            Kind { name: "a link that is turned, by where it leads", on: [leads, leads], ..turned },
            Kind { name: "a link that is turned, by where it leads and a file behind it", on: [leads, file], ..turned },
            Kind { name: "a link that is turned, by a file behind it and where it leads", on: [file, leads], ..turned },
            Kind { name: "a link that goes, by where it leads", on: [leads, leads], change: &unlink, ..turned },
            Kind {
                name: "a link that goes, by a file behind it and where it leads",
                on: [file, leads],
                change: &unlink,
                ..turned
            },
            Kind { name: "a right that goes", on: [may, may], change: &forbid, take_back: &allow, ..old },
            Kind {
                name: "a right that goes, a file and the right to read it",
                on: [file, may],
                change: &forbid,
                take_back: &allow,
                ..old
            },
            Kind { name: "another content, a tree and a file in it", on: [tree, file], ..old },
            Kind { name: "another content, a file and the tree around it", on: [file, tree], ..old },
            Kind { name: "another content, a file and a link to it", on: [file, by_link], ..old },
            Kind { name: "another content, a link to a file and the file", on: [by_link, file], ..old },
            Kind { name: "a file that comes, a tree and the names in it", on: [tree, names], ..new },
            Kind { name: "a file that comes, the names in a tree and the tree", on: [names, tree], ..new },
        ];
        let mut wrong = Vec::new();
        let mut holds = |kind: &Kind, before: Before, when: When| {
            let (holds, same_time) = kind.asks_two(&root, before, when);
            let is_wrong = holds.iter().filter(|[read, there]| read != there);
            wrong.extend(
                is_wrong.map(|[read, there]| format!("{}, {before:?}, {when:?}: {read} for {there}", kind.name)),
            );
            (holds.len(), same_time)
        };
        for (before, when) in [Before::Nothing, Before::Looked, Before::Answered, Before::Known]
            .into_iter()
            .flat_map(|before| [When::Asked, When::Between, When::Later].map(|when| (before, when)))
        {
            for kind in &kinds {
                let held = holds(kind, before, when).0;
                let is_there = held > 0 || when == When::Asked;
                assert!(is_there, "UNKNOWN: no kept answer held for {}, {before:?}, {when:?}", kind.name);
            }
            if before == Before::Known {
                continue;
            }
            // Of a file that changed after the looks began nothing is kept. Its case is there once the change has the same time.
            let is_there = (0..50).any(|_| holds(&young, before, when).1);
            if !is_there {
                let at = root.with_extension("times");
                let time = |text: &str| {
                    fs::write(&at, text).unwrap();
                    Stamp::of(&fs::metadata(&at).unwrap())
                };
                let can_be_the_same = (0..1000).any(|_| time("1") == time("2"));
                fs::remove_file(&at).unwrap();
                assert!(!can_be_the_same, "UNKNOWN: no change of a young file had the time from before, {when:?}");
                println!(
                    "not checked on this kernel: each change of a file has a time of its own, {before:?}, {when:?}"
                );
            }
        }
        assert!(wrong.is_empty(), "{wrong:#?}");
    }

    /// `1` rests on `2` and that on `3`; `4` rests on `2` too; `5` rests on `6`. What was found below `1` is found below `4` too,
    /// though the look for it ended there, and what was not found below `5` is not looked for there again.
    #[test]
    fn what_was_found_below_one_question_is_found_below_another_one_too() {
        let mut today = Today::default();
        [(1, 2), (2, 3), (4, 2), (5, 6)]
            .iter()
            .for_each(|(question, on)| today.answer_rests_on((None, *question), &[*on]));
        let looked = RefCell::new(Vec::new());
        let is = |question| {
            looked.borrow_mut().push(question);
            question == 3
        };
        let mut grounds = today.grounds(None);
        let have = [1, 4, 2, 3, 5, 5, 6].map(|question| grounds.have(question, is));
        assert_eq!(have, [true, true, true, true, false, false, false]);
        let of_none = looked.borrow().iter().filter(|question| **question > 4).count();
        assert_eq!(of_none, 2, "{looked:?}");
    }

    /// `1` leads to `2` and `3`, and both to `4`; `5` leads to itself by way of `6`, and `7` to `5` and `4`. The way below each is gone
    /// once, however many lead to it. What leads to itself has the highest number that there is, and all that lead to it.
    #[test]
    fn the_highest_number_below_a_question_is_found_once_for_all_that_lead_to_it() {
        let below = |question: QuestionNo, to: &mut Vec<QuestionNo>| match question {
            1 => to.extend([2, 3]),
            2 | 3 => to.push(4),
            5 => to.push(6),
            6 => to.push(5),
            7 => to.extend([5, 4]),
            _ => {}
        };
        let asked = RefCell::new(Vec::new());
        let own = |question: QuestionNo| {
            asked.borrow_mut().push(question);
            [0, 10, 20, 30, 40, 1, 1, 1, 80][question as usize]
        };
        let mut known = Map::default();
        let all = [4, 1, 2, 3, 8, 7, 5, 6, 1].map(|question| highest(question, &mut known, own, below));
        let most = usize::MAX;
        assert_eq!(all, [40, 40, 40, 40, 80, most, most, most, 40]);
        asked.borrow_mut().sort_unstable();
        assert_eq!(*asked.borrow(), [1, 2, 3, 4, 5, 6, 7, 8]);
    }
}
