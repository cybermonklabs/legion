//! What units see and use in part ([`Unit::sees`]): whether a record holds although something that its unit sees is another
//! one now.
//!
//! A record has the list that its run saw, and the keys that the run used. Where today's list is another one, the plug-in
//! says once for each two answers under which keys they give something else, and the record holds if its run used none of
//! them. `Incremental/Seen.lean` proves that this keeps nothing wrongly where the plug-in names every such key.
//!
//! Only a run writes a record. That a record also holds at another list is a note beside it, for one version of the plug-in
//! and of the engine. It says what a comparison gave, a later comparison can start from it, and it can go at any time. A
//! record that does not hold from there is compared with the list of its own run too: without the note that is all there is.

use super::{Candidate, Engine, Look};
use crate::Error;
use crate::Result;
use crate::facts::{Map, Note, NoteNo, QuestionNo, Set};
use crate::file::{Differs, Keeps, Refusals};
use crate::message::{Answer, Complete, Group, Kept, Question, Seen, Side, Two, Unit, Used, Why};
use crate::profile::{Class, Span};
use crate::reason::{Excluded, Gap, Missing, NotUsed};
use crate::store::{Record, Sees, UsedBefore};
use crate::today::{Key, highest};
use crate::views::{self, Item, Keys, Pair, SetNo, ViewNo, Views};
use crate::world::{Moment, Since, World};
use std::collections::{HashMap, HashSet};
use std::path::PathBuf;
use std::rc::Rc;

/// So many numbers at most are kept in the file of what the plug-in said of two answers.
const KEPT_WORDS: usize = 1 << 22;

/// An entry of a list as a plug-in gives it.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Entry {
    /// With the answer that it has.
    Note(NoteNo),
    /// An output of a unit, whose answer is the same once the unit is settled.
    Output(QuestionNo),
    /// Any other question, whose answer is found at each decision.
    Loose(QuestionNo),
    /// All of another list.
    List(QuestionNo),
}

/// A list with today's answers.
#[derive(Clone, Copy)]
struct Found {
    view: ViewNo,
    /// Whether it has a loose question.
    is_loose: bool,
    epoch: u64,
    turn: u64,
}

/// Why a record does not hold by what its unit sees.
#[derive(Clone, Debug)]
pub(super) enum Fault {
    /// Something of the kind that no later look can make good.
    Without(String),
    /// Two answers give something else under a key that was used, or under any where there is no key.
    Differs(Pair, Option<(u64, u64)>),
}

/// The lists that the engine has met, and what it knows of them.
#[derive(Default)]
pub(super) struct Lists {
    views: Views,
    named: Map<QuestionNo, Rc<[Entry]>>,
    /// Those that got other entries since the run began.
    changed: Set<QuestionNo>,
    of_unit: HashMap<String, Rc<[Entry]>>,
    /// Today's answers for each list with a name, and for each question that lets a list have none.
    found: Map<QuestionNo, Option<Found>>,
    /// Goes up when an answer or a list changed that was found before.
    epoch: u64,
    /// Whether any list has a loose question.
    has_loose: bool,
    /// The digest of each list that the units name which are decided now, as an answer on which others can rest.
    answers: Map<QuestionNo, Answer>,
    /// The first question without an answer in the list that was looked for last.
    unanswered: Option<QuestionNo>,
    /// The digests of the lists that the store has, once it was read.
    stored: Option<HashSet<views::Digest>>,
    /// Those that a record names and that were looked for in vain ([`Engine::take_seen`]).
    lost: HashSet<views::Digest>,
    keeps: Option<Keeps>,
    has_new_keeps: bool,
    refused: Option<Refusals>,
    has_new_refused: bool,
    /// What the plug-in said of each two answers. `None` is that it does not know.
    said: Map<Pair, Option<Rc<Vec<Group>>>>,
    /// Those of them that were used in this run, and whether one is new.
    used: Set<Pair>,
    has_read_said: bool,
    has_new_said: bool,
    /// What the looks of this turn found of each record.
    faults: Map<*const Record, Option<Fault>>,
    /// How many times a record was compared with a list.
    pub(super) results_compared: usize,
    /// The units that ran and are not written yet, each with when it was decided and what it saw.
    ran: Vec<(String, Moment, ViewNo)>,
    /// Whether each record is compared with the list of its own run alone.
    from_runs: bool,
}

/// What a unit sees now.
#[derive(Clone, Debug, Default)]
pub(super) struct Sight {
    /// `None` where it sees nothing in part, and `Some(None)` where nobody knows what.
    pub view: Option<Option<ViewNo>>,
    /// Those of its questions whose answers can change while units run. Others get them by [`Sight::notes_now`].
    loose: Vec<NoteNo>,
}

impl Sight {
    /// All the notes on which a unit rests as it is asked today: these, which a record of it has or which are known before it
    /// runs, and those of what it sees in part now whose answers can change while units run. No record has the latter among its
    /// questions. Each with whether it is one of these: then it has the answer of now, which is the same for every asker.
    ///
    /// What the run of a record saw has the list of then in place of that one: [`Views::any_then`].
    pub fn notes_now<'n>(
        &'n self,
        notes: impl IntoIterator<Item = &'n NoteNo>,
    ) -> impl Iterator<Item = (NoteNo, bool)> {
        notes.into_iter().map(|note| (*note, false)).chain(self.loose.iter().map(|note| (*note, true)))
    }
}

/// A unit whose records are compared, the newest first.
struct Case {
    /// The records that are left, the next one last.
    later: Vec<Rc<Record>>,
    record: Rc<Record>,
    now: ViewNo,
    /// The lists from which the record is compared, the next one last.
    from: Vec<ViewNo>,
    changes: SetNo,
    sees: Option<ViewNo>,
    /// Whether a record that holds by this can still fail by what its asker is told.
    goes_on: bool,
    /// The lists of now and of the keep by which a refusal of the record is noted ([`Refusals`]), where all that it names were
    /// found.
    refusal: Option<(views::Digest, Option<views::Digest>)>,
}

/// Whether an answer about a file or an output is that of a content, and not why there is none.
fn has_digest(answer: &str) -> bool {
    let digest = crate::world::kind_of(answer).1;
    digest.len() == 64 && digest.bytes().all(|byte| byte.is_ascii_hexdigit())
}

impl Lists {
    /// The digest of each list that the units name which are decided now.
    pub fn answers(&self) -> &Map<QuestionNo, Answer> {
        &self.answers
    }

    /// Notes that a run begins.
    pub fn begin_run(&mut self) {
        self.changed.clear();
    }

    /// The highest number that `of_output` gives for an output in the list with this name, also in a list in it ([`highest`]).
    /// A list has the highest number there is where nobody gave it, where it got other entries in this run, and where an entry of
    /// it can have another answer at each decision.
    pub fn highest(
        &self,
        name: QuestionNo,
        known: &mut Map<QuestionNo, usize>,
        of_output: impl Fn(QuestionNo) -> usize,
        is_list: impl Fn(QuestionNo) -> bool,
    ) -> usize {
        let own = |one| {
            if !is_list(one) {
                return of_output(one);
            }
            let is_loose = |list: &Rc<[Entry]>| list.iter().any(|entry| matches!(entry, Entry::Loose(_)));
            let is_as_it_was = !self.changed.contains(&one) && self.named.get(&one).is_some_and(|list| !is_loose(list));
            if is_as_it_was { 0 } else { usize::MAX }
        };
        highest(name, known, own, |one, below| {
            let entries = self.named.get(&one).into_iter().flat_map(|list| list.iter());
            below.extend(entries.filter_map(|entry| match entry {
                Entry::Output(one) | Entry::List(one) => Some(*one),
                Entry::Note(_) | Entry::Loose(_) => None,
            }));
        })
    }

    /// Those that were met or taken in.
    pub fn views(&self) -> &Views {
        &self.views
    }

    /// How many lists were taken in from the store.
    pub fn taken_in(&self) -> usize {
        self.views.taken_in
    }

    /// Whether the list with this name has an output of which this holds, also in a list in it.
    pub fn has(&self, name: QuestionNo, is: impl Fn(QuestionNo) -> bool) -> bool {
        let (mut next, mut seen) = (vec![name], Set::default());
        while let Some(name) = next.pop() {
            for entry in self.named.get(&name).into_iter().flat_map(|list| list.iter()) {
                match entry {
                    Entry::Output(output) if is(*output) => return true,
                    Entry::List(list) if seen.insert(*list) => next.push(*list),
                    _ => {}
                }
            }
        }
        false
    }

    /// What a run saw of this list of which nobody says what it used: all of it.
    pub fn all_of(&self, view: ViewNo) -> Sees {
        Sees { view: self.views.digest(view), keys: None, list: true, carried: Vec::new() }
    }

    /// Says that a unit made something else than it had made before in this engine.
    pub fn made_another(&mut self) {
        self.epoch += 1;
    }

    /// Forgets what was found of each record, before the first look of a turn.
    pub(super) fn forget_faults(&mut self) {
        self.faults.clear();
    }

    /// What the last look found of this record, which was looked at only where all its notes hold.
    pub fn fault(&self, record: &Record, sight: &Sight) -> Option<Fault> {
        if sight.view.is_none() && record.sees.is_none() {
            return None;
        }
        let nobody = || Some(Fault::Without("nobody compared what it saw".to_owned()));
        self.faults.get(&std::ptr::from_ref(record)).cloned().unwrap_or_else(nobody)
    }
}

impl Engine<'_> {
    /// Compares each record with the list of its own run alone, whatever was found of it since then. That shows a fault in
    /// what the plug-in says of two answers which a chain of comparisons can hide.
    pub fn compare_with_runs(&mut self) {
        self.lists.from_runs = true;
    }

    /// Takes the lists of these units.
    pub(super) fn take_lists<'u>(&mut self, units: impl Iterator<Item = &'u Unit>) -> Result<()> {
        let mut said: Map<QuestionNo, &str> = Map::default();
        for unit in units {
            match &unit.sees {
                Some(sees) => {
                    let entries = self.entries(sees)?;
                    if self.lists.of_unit.get(&unit.unit) != Some(&entries) {
                        self.lists.of_unit.insert(unit.unit.clone(), entries);
                    }
                }
                None => drop(self.lists.of_unit.remove(&unit.unit)),
            }
            for (name, list) in &unit.views {
                let question = self.number(Question::View(name.clone()));
                let entries = self.entries(list)?;
                let before = self.lists.named.insert(question, entries.clone());
                let is_other = before.is_some_and(|before| before != entries);
                if let Some(other) = said.insert(question, &unit.unit).filter(|_| is_other) {
                    return Err(Error::new(format!("{other} and {} give two lists the name {name}", unit.unit)));
                }
                if is_other {
                    self.lists.epoch += 1;
                    self.lists.changed.insert(question);
                }
            }
        }
        Ok(())
    }

    fn entries(&mut self, list: &[Seen]) -> Result<Rc<[Entry]>> {
        let entry = |seen: &Seen| match seen {
            Seen::Got(question, answer) => {
                let answer = self.world.hide(question, answer.clone())?;
                let question = self.store.facts.questions.number_of(question);
                Ok(Entry::Note(self.store.facts.notes.number(Note { question, answer })))
            }
            Seen::Asked(question) => {
                let number = self.store.facts.questions.number_of(question);
                Ok(match question {
                    Question::View(_) => Entry::List(number),
                    Question::Output(..) => Entry::Output(number),
                    _ => {
                        self.lists.has_loose = true;
                        Entry::Loose(number)
                    }
                })
            }
        };
        list.iter().map(entry).collect()
    }

    /// What each of these units sees today. All that they need is settled.
    pub(super) fn sights(&mut self, units: &[&Unit]) -> Result<Vec<Sight>> {
        self.take_lists(units.iter().copied())?;
        self.lists.answers = Map::default();
        let lists: Vec<Option<Rc<[Entry]>>> =
            units.iter().map(|unit| self.lists.of_unit.get(&unit.unit).cloned()).collect();
        let mut loose: Set<NoteNo> = Set::default();
        if self.lists.has_loose {
            let (mut open, mut seen) = (lists.iter().flatten().cloned().collect::<Vec<_>>(), Set::default());
            let mut questions = Set::default();
            while let Some(list) = open.pop() {
                for entry in list.iter() {
                    match entry {
                        Entry::Loose(question) => drop(questions.insert(*question)),
                        Entry::List(name) if seen.insert(*name) => open.extend(self.lists.named.get(name).cloned()),
                        _ => {}
                    }
                }
            }
            let mut questions: Vec<QuestionNo> = questions.into_iter().collect();
            questions.sort_unstable();
            self.find(None, &questions)?;
            for question in questions {
                let answer = self.answer(None, question).clone();
                if answer != Answer::Unknown {
                    loose.insert(self.store.facts.notes.number(Note { question, answer }));
                }
            }
        }
        let mut sights = Vec::with_capacity(lists.len());
        for list in lists {
            let Some(list) = list else {
                sights.push(Sight::default());
                continue;
            };
            self.lists.unanswered = None;
            let found = self.list(&list);
            let mut its = Vec::new();
            if let Some((view, true)) = found {
                its = self.lists.views.flat(&self.store.facts, view);
                // An entry that has its answer with it keeps that, and nobody asks the plug-in for it. What another unit made is
                // looked at by itself.
                its.retain(|note| loose.contains(note));
            }
            sights.push(Sight { view: Some(found.map(|(view, _)| view)), loose: its });
        }
        Ok(sights)
    }

    /// Finds the lists of these units again, for what rests on them.
    pub(super) fn find_lists(&mut self, units: &[&str]) {
        self.lists.answers = Map::default();
        for unit in units {
            if let Some(list) = self.lists.of_unit.get(*unit).cloned() {
                self.list(&list);
            }
        }
    }

    /// A list with today's answers, and whether it has a loose question. `None` where an answer is not known.
    fn list(&mut self, entries: &[Entry]) -> Option<(ViewNo, bool)> {
        let mut items = Vec::with_capacity(entries.len());
        let mut is_loose = false;
        for entry in entries {
            let question = match entry {
                Entry::Note(note) => {
                    let given = self.store.facts.notes.get(*note);
                    if given.answer == Answer::Unknown {
                        self.lists.unanswered.get_or_insert(given.question);
                        return None;
                    }
                    items.push(Item::Note(*note));
                    continue;
                }
                Entry::List(name) => {
                    let found = self.named(*name)?;
                    is_loose |= found.is_loose;
                    items.push(Item::View(found.view));
                    continue;
                }
                Entry::Output(question) | Entry::Loose(question) => *question,
            };
            let answer = if let Question::Output(unit, name) = self.store.facts.questions.get(question) {
                self.settled.get(unit).and_then(|one| one.outputs.get(name)).map(crate::store::output)
            } else {
                is_loose = true;
                Some(self.answer(None, question).clone())
            };
            let Some(answer) = answer.filter(|answer| *answer != Answer::Unknown) else {
                self.lists.unanswered.get_or_insert(question);
                return None;
            };
            items.push(Item::Note(self.store.facts.notes.number(Note { question, answer })));
        }
        Some((self.lists.views.number(&self.store.facts, items), is_loose))
    }

    fn answer_for(&mut self, name: QuestionNo, view: ViewNo) {
        let hex = || self.lists.views.digest(view).iter().map(|byte| format!("{byte:02x}")).collect();
        self.lists.answers.entry(name).or_insert_with(|| Answer::Found(hex()));
    }

    /// The list with this name, found once for all that name it.
    fn named(&mut self, name: QuestionNo) -> Option<Found> {
        let (epoch, turn) = (self.lists.epoch, self.turn);
        if let Some(found) = self.lists.found.get(&name) {
            // One that is being found names itself.
            let found = (*found)?;
            if found.epoch == epoch && (!found.is_loose || found.turn == turn) {
                self.answer_for(name, found.view);
                return Some(found);
            }
        }
        let Some(entries) = self.lists.named.get(&name).cloned() else {
            self.lists.unanswered.get_or_insert(name);
            return None;
        };
        self.lists.found.insert(name, None);
        let found = self.list(&entries).map(|(view, is_loose)| Found { view, is_loose, epoch, turn });
        match found {
            Some(one) => {
                self.lists.found.insert(name, found);
                self.answer_for(name, one.view);
            }
            None => {
                self.lists.unanswered.get_or_insert(name);
                self.lists.found.remove(&name);
            }
        }
        found
    }

    /// Finds of each record whose notes hold whether it holds by what its unit sees, where this turn did not find it yet. The
    /// plug-in is asked once for all.
    pub(super) fn look_at_views(&mut self, candidates: &[Candidate], looks: &Map<*const NoteNo, Look>) -> Result<()> {
        let mut open = Vec::new();
        for candidate in candidates {
            let look = |record: &Record| {
                let looks =
                    record.notes.iter().map(|list| looks.get(&list.as_ptr()).filter(|look| look.fails.is_none()));
                looks.collect::<Option<Vec<_>>>()
            };
            let records = candidate.looked_at().filter_map(|record| Some((record, look(record)?)));
            let (mut later, mut goes_on) = (Vec::new(), false);
            for (record, looks) in records {
                goes_on |= looks.iter().any(|look| !look.depends.is_empty());
                later.push(record.clone());
            }
            later.reverse();
            if candidate.sight.view.is_none() && later.iter().all(|record| record.sees.is_none()) {
                continue;
            }
            open.extend(self.next_case(later, candidate.sight.view, goes_on)?);
        }
        while !open.is_empty() {
            let mut ask: Vec<Pair> = Vec::new();
            for case in &mut open {
                let from = case.from.pop().expect("a case has a list to compare from");
                case.changes = self.lists.views.changes(&self.store.facts, from, case.now);
                self.lists.results_compared += 1;
                let changes = self.lists.views.set(case.changes);
                let in_part = |sees: &&Sees| !sees.uses_all() && !(sees.uses_list() && changes.list);
                let sees = case.record.sees.as_ref().filter(in_part);
                if sees.is_some() {
                    ask.extend(changes.pairs.iter().map(|pair| self.lists.views.pair(*pair)));
                    ask.extend(changes.moved.iter().map(|(note, _)| (None, Some(*note))));
                }
            }
            self.ask_where(ask)?;
            let mut faults: Vec<_> = open.iter().map(|case| self.fault_of(&case.record, case.changes)).collect();
            self.ask_where(
                faults.iter_mut().filter_map(|fault| fault.as_mut().err()).flat_map(std::mem::take).collect(),
            )?;
            let mut next = Vec::new();
            for (mut case, fault) in open.into_iter().zip(faults) {
                let fault = match fault {
                    Ok(fault) => fault,
                    // Now all of it is known.
                    Err(_) => {
                        self.fault_of(&case.record, case.changes).map_err(|_| Error::new("an answer is missing"))?
                    }
                };
                // The same lists refuse a record again for a key that its run used, or for the list itself where the run used
                // that, as what the plug-in said of two answers stays. What rests on an answer that it did not know may not.
                let uses_list = case.record.sees.as_ref().is_some_and(Sees::uses_list);
                let is_sure = match &fault {
                    Some(Fault::Differs(_, key)) => {
                        key.is_some() || uses_list && self.lists.views.set(case.changes).list
                    }
                    _ => false,
                };
                if !is_sure {
                    case.refusal = None;
                }
                match fault {
                    Some(_) if !case.from.is_empty() => {
                        next.push(case);
                        continue;
                    }
                    // So the runs after this one try the others first ([`Engine::refused_before`]).
                    Some(_) => {
                        if let Some(refusal) = case.refusal {
                            self.refused()?.insert(case.record.first().to_owned(), refusal);
                            self.lists.has_new_refused = true;
                        }
                    }
                    None => {
                        let view = self.lists.views.digest(case.now);
                        if !self.lists.from_runs {
                            self.keeps()?.insert(case.record.first().to_owned(), view);
                            self.lists.has_new_keeps = true;
                        }
                    }
                }
                let holds = fault.is_none();
                self.lists.faults.insert(Rc::as_ptr(&case.record), fault);
                if !holds || case.goes_on {
                    let later = std::mem::take(&mut case.later);
                    next.extend(self.next_case(later, case.sees.map(Some), case.goes_on)?);
                }
            }
            open = next;
        }
        Ok(())
    }

    /// Goes to the next record that has to be compared, and notes what is known of those before it.
    fn next_case(
        &mut self,
        mut later: Vec<Rc<Record>>,
        sight: Option<Option<ViewNo>>,
        goes_on: bool,
    ) -> Result<Option<Case>> {
        let nothing = self.lists.views.number(&self.store.facts, Vec::new());
        while let Some(record) = later.pop() {
            if let Some(fault) = self.lists.faults.get(&Rc::as_ptr(&record)) {
                if fault.is_none() && !goes_on {
                    break;
                }
                continue;
            }
            let fault = match (&record.sees, sight) {
                (None, None) => None,
                (_, Some(None)) => {
                    let question = self.lists.unanswered.map(|question| self.text(question)).unwrap_or_default();
                    Some(Fault::Without(format!("nobody knows what it sees now: {question} has no answer")))
                }
                (sees, now) => {
                    let now = now.flatten().unwrap_or(nothing);
                    let digest = self.lists.views.digest(now);
                    let kept = if self.lists.from_runs { None } else { self.keeps()?.get(record.first()).copied() };
                    if sees.as_ref().is_some_and(|sees| sees.view == digest) || kept == Some(digest) {
                        None
                    } else {
                        self.read_lists()?;
                        let run = match sees {
                            Some(sees) => self.lists.views.find(&mut self.store.facts, &sees.view),
                            None => Some(nothing),
                        };
                        let refusal = (digest, kept);
                        let kept = kept.and_then(|digest| self.lists.views.find(&mut self.store.facts, &digest));
                        let is_whole = run.is_some() && kept.is_some() == refusal.1.is_some() && !self.lists.from_runs;
                        let refusal = is_whole.then_some(refusal);
                        let from: Vec<ViewNo> = run.into_iter().chain(kept).collect();
                        if !from.is_empty() {
                            let sees = sight.flatten();
                            return Ok(Some(Case { later, record, now, from, changes: 0, sees, goes_on, refusal }));
                        }
                        Some(Fault::Without("the store does not have the list of what it saw".to_owned()))
                    }
                }
            };
            let holds = fault.is_none();
            self.lists.faults.insert(Rc::as_ptr(&record), fault);
            if holds && !goes_on {
                break;
            }
        }
        Ok(None)
    }

    /// Whether the run of this record used something of these changes, or what has to be asked of the plug-in to say that.
    fn fault_of(&self, record: &Record, changes: SetNo) -> std::result::Result<Option<Fault>, Vec<Pair>> {
        let changes = self.lists.views.set(changes);
        let pairs: Vec<Pair> = changes.pairs.iter().map(|pair| self.lists.views.pair(*pair)).collect();
        let moved = || changes.moved.iter().map(|(note, passed)| ((None, Some(*note)), *passed));
        let Some(first) = pairs.first().copied().or_else(|| Some(moved().next()?.0)) else { return Ok(None) };
        let all = Ok(Some(Fault::Differs(first, None)));
        let Some(sees) = record.sees.as_ref().filter(|sees| !sees.uses_all()) else { return all };
        if sees.uses_list() && changes.list {
            let is_of_list = |(then, now): &Pair| then.is_none() || now.is_none();
            let of_list = pairs.iter().copied().chain(moved().map(|(pair, _)| pair)).find(is_of_list);
            return Ok(Some(Fault::Differs(of_list.unwrap_or(first), None)));
        }
        let of_moved = moved().map(|(pair, _)| pair);
        let mut said = HashMap::with_capacity(pairs.len() + changes.moved.len());
        for pair in pairs.iter().copied().chain(of_moved) {
            match self.lists.said.get(&pair) {
                Some(Some(groups)) => drop(said.insert(pair, groups)),
                _ => return Ok(Some(Fault::Differs(pair, None))),
            }
        }
        if said.values().all(|groups| groups.is_empty()) {
            return Ok(None);
        }
        let Some(keys) = self.keys_of(sees) else { return all };
        let used = |pair: &Pair| Some(Fault::Differs(*pair, Some(keys.first_of(said[pair])?)));
        if let Some(fault) = pairs.iter().find_map(used) {
            return Ok(Some(fault));
        }
        // One question of a tool can read what stands under several keys with one name, so the kinds of the two may differ.
        let mut unknown = Vec::new();
        for (pair, passed) in moved() {
            let names = keys.names_of(said[&pair]);
            if names.is_empty() {
                continue;
            }
            for passed in self.lists.views.passed(passed) {
                let other = (None, Some(*passed));
                match self.lists.said.get(&other) {
                    None => unknown.push(other),
                    Some(None) => return Ok(Some(Fault::Differs(other, None))),
                    Some(Some(groups)) => {
                        if let Some(key) = keys.first_with(groups, &names) {
                            return Ok(Some(Fault::Differs(pair, Some(key))));
                        }
                    }
                }
            }
        }
        if unknown.is_empty() { Ok(None) } else { Err(unknown) }
    }

    /// Asks the plug-in of each of these two answers where they differ, where that is not known.
    fn ask_where(&mut self, mut pairs: Vec<Pair>) -> Result<()> {
        pairs.sort_unstable();
        pairs.dedup();
        if pairs.is_empty() {
            return Ok(());
        }
        if !std::mem::replace(&mut self.lists.has_read_said, true) {
            let said = self.store.differs(&self.maker)?;
            self.lists.said.extend(said.into_iter().map(|(pair, groups)| (pair, Some(groups))));
        }
        self.lists.used.extend(&pairs);
        pairs.retain(|pair| !matches!(self.lists.said.get(pair), Some(Some(_))));
        if pairs.is_empty() {
            return Ok(());
        }
        let mut two = Vec::with_capacity(pairs.len());
        for (then, now) in &pairs {
            let of = then.or(*now).expect("a pair has an answer");
            let question = self.store.facts.question(of).clone();
            two.push(Two {
                then: self.side(&question, *then, false)?,
                now: self.side(&question, *now, true)?,
                question,
            });
        }
        let said = match self.plugin.as_deref_mut() {
            Some(plugin) => plugin.differs(two)?,
            None => vec![None; pairs.len()],
        };
        if said.len() != pairs.len() {
            let what =
                format!("the plug-in said of {} answers where they differ, and {} were asked", said.len(), pairs.len());
            return Err(Error::new(what));
        }
        for (pair, said) in pairs.into_iter().zip(said) {
            self.lists.has_new_said |= said.is_some();
            let said = said.map(|mut groups| {
                views::sort(&mut groups);
                Rc::new(groups)
            });
            self.lists.said.insert(pair, said);
        }
        Ok(())
    }

    /// One of two answers, with the file of its content where the store has it, or where it is a file of the project as it is
    /// now.
    fn side(&self, question: &Question, note: Option<NoteNo>, is_now: bool) -> Result<Side> {
        let answer = views::answer(&self.store.facts, note);
        let mut file: Option<PathBuf> = None;
        if let (Question::Output(..) | Question::File(_), Answer::Found(content)) = (question, &answer)
            && has_digest(content)
        {
            if is_now {
                self.keep_file(question, content)?;
            }
            file = self.store.file(content);
        }
        Ok(Side { answer, file })
    }

    /// Keeps the content of a file of the project that a unit sees in part, so that the plug-in can compare it later. A path
    /// that leads to no file, or to one that may not be read, has none.
    fn keep_file(&self, question: &Question, content: &str) -> Result<()> {
        if let Question::File(path) = question
            && has_digest(content)
            && self.store.file(content).is_none()
        {
            self.store.put(&self.world.place(path), &mut crate::place::Search::nothing())?;
            // The store has this copy by what is in it. Whether somebody had the file open for writing says nothing of the
            // next output that is kept, which is who would ask.
            self.store.written_to();
        }
        Ok(())
    }

    fn keeps(&mut self) -> Result<&mut Keeps> {
        if self.lists.keeps.is_none() {
            self.lists.keeps = Some(self.store.keeps(&self.maker)?);
        }
        Ok(self.lists.keeps.as_mut().expect("they were read"))
    }

    fn refused(&mut self) -> Result<&mut Refusals> {
        if self.lists.refused.is_none() {
            self.lists.refused = Some(self.store.refused(&self.maker)?);
        }
        Ok(self.lists.refused.as_mut().expect("they were read"))
    }

    /// Of these units, the records that were found last not to hold by the list that the unit sees now, compared from the same
    /// lists as now ([`Refusals`]): by the place of the unit and of the record. They are refused again ([`Engine::pick`]).
    pub(super) fn refused_before(&mut self, candidates: &[Candidate]) -> Result<Set<(usize, usize)>> {
        let mut found = Set::default();
        if self.lists.from_runs {
            return Ok(found);
        }
        for (no, candidate) in candidates.iter().enumerate() {
            let Some(Some(now)) = candidate.sight.view else { continue };
            let now = self.lists.views.digest(now);
            for (place, (record, excluded)) in candidate.records.iter().enumerate() {
                let Some(sees) = record.sees.as_ref().filter(|_| excluded.is_none()) else { continue };
                // One whose run saw the list of now, or that held by it too, holds by the lists, and a pick goes no
                // further. So where nothing changed no note is read.
                if sees.view == now {
                    break;
                }
                let kept = self.keeps()?.get(record.first()).copied();
                if kept == Some(now) {
                    break;
                }
                if self.refused()?.get(record.first()) == Some(&(now, kept)) {
                    found.insert((no, place));
                }
            }
        }
        Ok(found)
    }

    /// Takes in the list that the unit of each of these records saw, where that says whether an ability concerns the record
    /// which it was made without ([`Engine::is_unseen`]).
    pub(super) fn take_seen<'r>(&mut self, records: impl Iterator<Item = &'r Rc<Record>>) -> Result<()> {
        let unseen = records.filter(|record| self.is_unseen(record));
        let lists: Vec<views::Digest> = unseen.filter_map(|record| Some(record.sees.as_ref()?.view)).collect();
        if lists.is_empty() {
            return Ok(());
        }
        self.read_lists()?;
        for list in lists {
            if self.lists.views.find(&mut self.store.facts, &list).is_none() {
                self.lists.lost.insert(list);
            }
        }
        Ok(())
    }

    /// Whether an ability that this record was made without can concern it by the list that its unit saw, and nobody looked for
    /// that list yet.
    fn is_unseen(&self, record: &Record) -> bool {
        let is_open = |sees: &Sees| self.lists.views.met(&sees.view).is_none() && !self.lists.lost.contains(&sees.view);
        record.sees.as_ref().is_some_and(is_open) && self.abilities.asks_list(record)
    }

    fn read_lists(&mut self) -> Result<()> {
        if self.lists.stored.is_none() {
            let _span = Span::new(Class::Records);
            self.lists.stored = Some(self.store.views(&mut self.lists.views)?);
        }
        Ok(())
    }

    /// Says why a unit runs that has this fault.
    pub(super) fn why(&self, fault: Fault) -> Why {
        match fault {
            Fault::Without(why) => Why::Excluded(Excluded::new(NotUsed::View, why)),
            Fault::Differs((then, now), key) => {
                let facts = &self.store.facts;
                let question = then.or(now).map(|note| facts.question(note).clone()).expect("a pair has an answer");
                Why::Used { question, then: views::answer(facts, then), now: views::answer(facts, now), key }
            }
        }
    }

    /// What the record of a unit says that its run saw and used of that, and what the runs before it used.
    pub(super) fn saw(
        &mut self,
        unit: &str,
        view: ViewNo,
        at: Moment,
        used: Option<Used>,
        before: Vec<UsedBefore>,
    ) -> Result<Sees> {
        self.lists.ran.push((unit.to_owned(), at, view));
        let Some(Used { keys: mut groups, list }) = used else { return Ok(self.lists.all_of(view)) };
        views::sort(&mut groups);
        let name = Some(self.store.put_keys(&groups)?);
        let mut carried: Vec<UsedBefore> =
            before.into_iter().filter(|one| one.keys != name || one.list && !list).collect();
        if !carried.is_empty() {
            let own = Keys::new(groups);
            for one in carried.iter_mut().filter(|one| !one.is_within) {
                // Where the store does not have them any more, they stay as they are, and count as all.
                let keys = one.keys.as_ref().and_then(|keys| self.store.keys(keys));
                one.is_within = keys.is_some_and(|keys| own.have_all(&keys));
            }
        }
        Ok(Sees { view: self.lists.views.digest(view), keys: name, list, carried })
    }

    /// What these runs used of what their unit sees, each with how many runs before the next one that was, as far as the unit
    /// rests on them. The same keys stand there once, with the last run that used them.
    pub(super) fn used_before(last: &[(usize, &Rc<Record>)], runs: usize) -> Vec<UsedBefore> {
        let mut all: Vec<UsedBefore> = Vec::new();
        for (later, sees) in last.iter().filter_map(|(later, record)| Some((*later, record.sees.as_ref()?))) {
            let itself = UsedBefore { runs: 0, keys: sees.keys.clone(), list: sees.list, is_within: false };
            let used = std::iter::once(itself).chain(sees.carried.iter().cloned());
            all.extend(used.map(|one| UsedBefore { runs: one.runs.saturating_add(later + 1), ..one }));
        }
        all.retain(|one| one.runs <= runs);
        // Of two with the same number nobody knows which was later, so the keys have to be read if one of them says so.
        all.sort_by_key(|one| (one.runs, one.is_within));
        let mut met = HashSet::new();
        all.retain(|one| met.insert((one.keys.clone(), one.list)));
        all
    }

    /// Whether the unit of a record that says this rests on all that this run used. The names say it mostly. Where they do not, as
    /// after a step back to an earlier state, the keys are compared.
    pub(super) fn has_used(&self, sees: &Sees, used: &UsedBefore) -> bool {
        if sees.names(used) {
            return true;
        }
        if used.list && !sees.uses_list() {
            return false;
        }
        let keys = used.keys.as_ref().and_then(|keys| self.store.keys(keys));
        keys.is_some_and(|keys| self.keys_of(sees).is_none_or(|all| all.have_all(&keys)))
    }

    /// The keys on which the unit of a record that says this rests, or `None` where the store does not have all of them.
    fn keys_of(&self, sees: &Sees) -> Option<Keys> {
        let groups: Option<Vec<Vec<Group>>> = sees.objects().map(|name| self.store.keys(name)).collect();
        Some(Keys::new(groups?.concat()))
    }

    /// Before these records are written: looks at each output once that the units saw, for all of them, and says of each record
    /// whether one of them changed since the unit was decided. Then nobody knows which of the two the run saw. Keeps the lists
    /// that the records name.
    ///
    /// The same look serves the answers of the plug-in that rest on a list: where an output in it changed since the question, nobody
    /// knows which of the two the plug-in read, and the list is the same in the next run, which puts the output back. So such an
    /// answer is no layer for that run.
    pub(super) fn look_at_seen(&mut self, records: &mut [Record]) -> Result<()> {
        let ran = std::mem::take(&mut self.lists.ran);
        let layers = self.today.take_on_views();
        if ran.is_empty() && layers.is_empty() {
            return Ok(());
        }
        let now = self.now()?;
        // One look at each directory on the way serves all.
        let shares = self.world.shares_looks();
        self.moved();
        self.world.share_looks();
        self.world.begin_looks(now);
        // An answer about a unit mostly rests on the list that the unit sees, so each list is gone through once for both.
        let mut views: Map<ViewNo, Moment> = Map::default();
        let mut sees = |view: ViewNo, at: Moment| {
            views.entry(view).and_modify(|first| *first = (*first).min(at)).or_insert(at);
        };
        let seen: HashMap<String, (Moment, ViewNo)> = ran
            .into_iter()
            .map(|(unit, at, view)| (unit, (at, view)))
            .inspect(|(_, (at, view))| sees(*view, *at))
            .collect();
        let of_digest = |digest: &str| self.lists.views.met(&views::from_hex(digest)?);
        let layers: Vec<(Key, Option<ViewNo>, Moment)> =
            layers.into_iter().map(|(key, digest, at)| (key, of_digest(&digest), at)).collect();
        layers.iter().filter_map(|(_, view, at)| Some(((*view)?, *at))).for_each(|(view, at)| sees(view, at));
        let mut first: Map<NoteNo, Moment> = Map::default();
        let mut flat: Map<ViewNo, Vec<NoteNo>> = Map::default();
        for (view, at) in views {
            let notes = self.lists.views.flat(&self.store.facts, view);
            for note in &notes {
                first.entry(*note).and_modify(|first| *first = (*first).min(at)).or_insert(at);
            }
            flat.insert(view, notes);
        }
        let changed = first.iter().filter(|(note, at)| self.moved_since(**note, **at)).map(|(note, _)| *note);
        let changed: Set<NoteNo> = changed.collect();
        let other_in = |view: ViewNo, at: Moment| {
            let is_other = |note: &&NoteNo| changed.contains(note) && self.moved_since(**note, at);
            if changed.is_empty() { None } else { flat[&view].iter().find(is_other) }
        };
        let mut kept = Vec::with_capacity(records.len());
        for record in records.iter_mut().filter(|record| record.sees.is_some()) {
            let Some((at, view)) = seen.get(&record.unit) else { continue };
            kept.push(*view);
            if record.complete == Complete::Yes
                && let Some(note) = other_in(*view, *at)
            {
                let question = self.store.facts.notes.get(*note).question;
                record.complete = Complete::No(self.changed_while_it_ran(question));
            }
        }
        // A list that the engine does not have any more is one of which nobody can say anything.
        let is_lost =
            |(_, view, at): &(Key, Option<ViewNo>, Moment)| view.is_none_or(|view| other_in(view, *at).is_some());
        let lost: Vec<Key> = layers.iter().filter(|layer| is_lost(layer)).map(|(key, ..)| *key).collect();
        lost.into_iter().for_each(|key| self.today.is_no_layer(key, &self.store.facts));
        self.moved();
        if !shares {
            self.world.stop_sharing_looks();
        }
        // Those of a file of the project, by which the plug-in can say later where two of them differ.
        if self.lists.has_loose {
            let saw: Set<NoteNo> = seen.values().flat_map(|(_, view)| &flat[view]).copied().collect();
            for note in &saw {
                let note = self.store.facts.notes.get(*note);
                if let Answer::Found(content) = &note.answer {
                    self.keep_file(self.store.facts.questions.get(note.question), content)?;
                }
            }
        }
        self.keep_lists(kept)
    }

    /// Whether an output that a unit saw is another one now, or was changed since this moment. By saying what it used, a run
    /// says that it saw these outputs. So a directory on the way that got other files in the meantime, where only its own
    /// time could show that it was another directory for a while, is no reason to doubt that.
    fn moved_since(&self, note: NoteNo, at: Moment) -> bool {
        let note = self.store.facts.notes.get(note);
        let Question::Output(unit, name) = self.store.facts.questions.get(note.question) else { return false };
        match self.settled.get(unit).and_then(|one| one.outputs.get(name)) {
            Some(kept) if crate::store::output(kept) != note.answer => true,
            Some(Kept::Text(_)) => false,
            Some(Kept::Path(path, content)) => {
                let question = self.world.question(path, content);
                self.world.answer(&question).as_ref() != Some(&note.answer)
                    || self.world.since(&question, at, true) == Since::Changed
            }
            None => true,
        }
    }

    /// Why nobody knows what a run got for a question that its unit sees and whose answer can change while units run.
    pub(super) fn doubt_of_loose(
        &self,
        held: &super::Held,
        changed: Option<&Map<crate::today::Key, Since>>,
    ) -> Option<Missing> {
        held.sight.loose.iter().find_map(|note| {
            let question = self.store.facts.notes.get(*note).question;
            let is_steady = if World::answers(self.store.facts.questions.get(question)) {
                self.doubt(held, *note, true, None).is_none()
            } else {
                changed.is_some_and(|changed| !changed.contains_key(&(None, question)))
            };
            (!is_steady).then(|| {
                let why = format!("{} may have changed while it ran", self.text(question));
                Missing::new(Gap::Unsure { question: self.question(question) }, why)
            })
        })
    }

    /// Writes these lists with all that they name and that the store does not have.
    fn keep_lists(&mut self, views: Vec<ViewNo>) -> Result<()> {
        if views.is_empty() {
            return Ok(());
        }
        self.read_lists()?;
        let mut new = self.lists.views.below(views);
        let stored = self.lists.stored.as_mut().expect("it was read");
        new.retain(|view| !stored.contains(&self.lists.views.digest(*view)));
        if !new.is_empty() {
            self.store.keep_views(&self.lists.views, &new)?;
            stored.extend(new.into_iter().map(|view| self.lists.views.digest(view)));
        }
        Ok(())
    }

    /// Writes what was found in this run of records and of two answers.
    pub(super) fn close_lists(&mut self) -> Result<()> {
        if std::mem::take(&mut self.lists.has_new_keeps)
            && let Some(mut keeps) = self.lists.keeps.take()
        {
            let known = self.store.names();
            keeps.retain(|record, _| known.contains(record.as_str()));
            self.read_lists()?;
            let Lists { views, stored, .. } = &mut self.lists;
            let stored = stored.as_ref().expect("it was read");
            // One that this run did not meet and that the store has is kept already, with all that it names.
            let find = |digest: &views::Digest| match views.met(digest) {
                None if stored.contains(digest) => None,
                None => views.find(&mut self.store.facts, digest),
                met => met,
            };
            let views = keeps.values().filter_map(find).collect();
            self.keep_lists(views)?;
            self.store.keep_keeps(&self.maker, &keeps)?;
            self.lists.keeps = Some(keeps);
        }
        if std::mem::take(&mut self.lists.has_new_refused)
            && let Some(mut refused) = self.lists.refused.take()
        {
            let known = self.store.names();
            refused.retain(|record, _| known.contains(record.as_str()));
            self.store.keep_refused(&self.maker, &refused)?;
            self.lists.refused = Some(refused);
        }
        if std::mem::take(&mut self.lists.has_new_said) {
            let mut said: Differs =
                self.lists.said.iter().filter_map(|(pair, groups)| Some((*pair, groups.clone()?))).collect();
            // Those that this run used stay first.
            said.sort_unstable_by_key(|(pair, _)| (!self.lists.used.contains(pair), *pair));
            let mut words = 0;
            said.retain(|(_, groups)| {
                words += groups.iter().map(|(kinds, names)| 4 + kinds.len() + names.len()).sum::<usize>() + 4;
                words <= KEPT_WORDS
            });
            self.store.keep_differs(&self.maker, &said)?;
        }
        Ok(())
    }
}
