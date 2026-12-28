//! Fact sets: what a run of the whole project rested on, for a run without the plug-in (`run --if-unchanged`).
//!
//! A run of the whole project in which every unit has a result leaves the answers of all questions on which its units rest
//! that the engine answers itself. An answer of the plug-in counts through what it said that it rests on, where it said in
//! that run that this is all, and the engine looked at it in that run; with any other answer of the plug-in no set is left,
//! and the run says which answer of which unit that is. A later run without the plug-in keeps every unit where each of
//! those facts has the same answer, the settings are the same, and nothing was withdrawn since. An output that is not in
//! its place, or has other bytes there, is put back from the store, only with the bytes of its record. Since that is a
//! write, every fact is then looked at anew.

use crate::Result;
use crate::decide::holds;
use crate::drive::End;
use crate::facts::{Map, NoteNo, QuestionNo};
use crate::message::{Answer, Kept, Observer, Question, Why};
use crate::place::{Below, ROOT};
use crate::store::{Maker, Store, Withdrawn};
use crate::world::World;
use std::collections::BTreeMap;

/// How many sets the store keeps for one version of one plug-in: those of the last runs, the newest first. An edit that is
/// undone finds the set from before it.
pub const KEPT_SETS: usize = 5;

/// What the client gave the run beside the plug-in, by name, such as the facts of `--fact`. Each counts as a fact.
pub type Settings = BTreeMap<String, String>;

/// A unit as a set has it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct SetUnit {
    /// Its name.
    pub unit: String,
    /// The record of its run ([`crate::store::Record::first`]).
    pub record: String,
    /// Who vouches that nothing is missing from that record.
    pub observed_by: Observer,
    /// Its outputs, as that record has them.
    pub outputs: BTreeMap<String, Kept>,
    /// The texts of `--by` with which that record was made.
    pub by: BTreeMap<String, String>,
}

/// What a run of the whole project rested on.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct FactSet {
    /// The plug-in, with its version.
    pub maker: Maker,
    /// When the run ended, in milliseconds since 1970.
    pub at_ms: u64,
    /// The withdrawal number then.
    pub withdrawn: u64,
    /// The settings of the run.
    pub settings: Settings,
    /// The facts, each a question that the engine answers with the answer then, in the order of their numbers.
    pub facts: Vec<NoteNo>,
    /// Every unit.
    pub units: Vec<SetUnit>,
    /// For each unit that makes others, the text that the plug-in gave beside the answer to which units those are.
    pub lines: Vec<(String, String)>,
}

impl FactSet {
    /// Whether the other one says the same, whenever it was made.
    pub fn is_as(&self, other: &Self) -> bool {
        (&self.maker.plugin, &self.maker.version, self.withdrawn, &self.settings, &self.facts, &self.units, &self.lines)
            == (
                &other.maker.plugin,
                &other.maker.version,
                other.withdrawn,
                &other.settings,
                &other.facts,
                &other.units,
                &other.lines,
            )
    }
}

/// What a run leaves for a run without the plug-in.
#[derive(Clone, Debug)]
pub enum Left {
    /// A set.
    Set(FactSet),
    /// Why there is none: for each unit, or list of units, the first answer for which this is not known.
    Reasons(Vec<String>),
    /// A unit has no result, so there is none.
    Nothing,
}

/// What a run without the plug-in did.
#[derive(Clone, Debug)]
pub struct Done {
    /// How each unit ended: kept, or restored where an output was put back.
    pub ends: BTreeMap<String, End>,
    /// As [`FactSet::lines`].
    pub lines: Vec<(String, String)>,
    /// For each unit, the texts of `--by` with which the record that it was kept on was made.
    pub by: BTreeMap<String, BTreeMap<String, String>>,
}

/// Keeps every unit where a set of this version of this plug-in holds, the newest first, and puts back what is missing of
/// its outputs. Gives why the newest set does not hold where none does, or [`Why::NoRecord`] where there is none.
pub fn unchanged(
    world: &World,
    store: &mut Store,
    maker: &Maker,
    settings: &Settings,
) -> Result<std::result::Result<Done, Why>> {
    let sets = store.sets(maker)?;
    if sets.is_empty() {
        return Ok(Err(Why::NoRecord));
    }
    // What an engine that was killed while it put an output back left beside it goes.
    store.clean(world.root())?;
    world.remember(store.stamps()?);
    let withdrawn = store.withdrawn()?;
    let mut looks = Looks::default();
    let mut first = None;
    let mut done = None;
    for set in &sets {
        match holds_now(world, store, set, settings, &withdrawn, &mut looks)? {
            Ok(held) => {
                set.units.iter().for_each(|unit| store.uses_id(&unit.record));
                done = Some(held);
                break;
            }
            Err(why) => drop(first.get_or_insert(why)),
        }
    }
    if world.learned() {
        store.keep_stamps(&world.seen())?;
    }
    let Some(done) = done else {
        return Ok(Err(first.unwrap_or(Why::NoRecord)));
    };
    store.keep_uses()?;
    Ok(Ok(done))
}

/// Answers that were looked at for one set and serve the next one, until something is written.
#[derive(Default)]
struct Looks(Map<QuestionNo, Answer>);

impl Looks {
    fn answer(&mut self, world: &World, store: &Store, question: QuestionNo) -> Answer {
        let looked = self
            .0
            .entry(question)
            .or_insert_with(|| world.answer(store.facts.questions.get(question)).unwrap_or(Answer::Unknown));
        looked.clone()
    }
}

/// An output of a set that is not in its place.
struct Missing<'s> {
    unit: &'s str,
    name: &'s str,
    below: &'s Below,
    content: &'s str,
}

/// Whether this set holds now, and if so, its units kept, with what was missing of their outputs put back.
fn holds_now(
    world: &World,
    store: &Store,
    set: &FactSet,
    settings: &Settings,
    withdrawn: &Withdrawn,
    looks: &mut Looks,
) -> Result<std::result::Result<Done, Why>> {
    let excluded = |why: String| Ok(Err(Why::Excluded(why)));
    if set.settings != *settings {
        let names = set.settings.keys().chain(settings.keys());
        let mut other = names.filter(|name| set.settings.get(*name) != settings.get(*name));
        let name = other.next().cloned().unwrap_or_default();
        return excluded(format!("the run that made the set had another setting {name:?}"));
    }
    if withdrawn.number != set.withdrawn {
        return excluded("something was withdrawn since the set was made".to_owned());
    }
    if let Some(why) = set.units.iter().find_map(|unit| withdrawn.forbids(&unit.record)) {
        return excluded(why);
    }
    let mut missing = Vec::new();
    for unit in &set.units {
        for (name, kept) in &unit.outputs {
            let Kept::Path(below, content) = kept else {
                continue;
            };
            if below.place != ROOT {
                return excluded(format!(
                    "the output {name} of {} is in a place that only the plug-in knows",
                    unit.unit
                ));
            }
            if !world.has(below, content) {
                missing.push(Missing { unit: &unit.unit, name, below, content });
            }
        }
    }
    // A fact at a path that is put back is looked at once that is done.
    let paths: Vec<&str> = missing.iter().map(|one| one.below.path.as_str()).collect();
    if let Some(changed) = first_change(world, store, set, looks, &paths) {
        return Ok(Err(changed));
    }
    if missing.is_empty() {
        return Ok(Ok(done(set, &[])));
    }
    for one in &missing {
        let at = world.place(&one.below.path);
        if !store.restore(one.content, &at)? {
            return Ok(Err(Why::OutputLost(format!("{} of {}", one.name, one.unit))));
        }
    }
    // What was written is looked at anew, and so is all else.
    *looks = Looks::default();
    if let Some(changed) = first_change(world, store, set, looks, &[]) {
        return Ok(Err(changed));
    }
    if let Some(one) = missing.iter().find(|one| !world.has(one.below, one.content)) {
        return Ok(Err(Why::OutputLost(format!("{} of {}", one.name, one.unit))));
    }
    let restored: Vec<&str> = missing.iter().map(|one| one.unit).collect();
    Ok(Ok(done(set, &restored)))
}

/// The first fact of the set that has another answer now, leaving out each at a path that is above or below one of these
/// paths, or one of them.
fn first_change(world: &World, store: &Store, set: &FactSet, looks: &mut Looks, paths: &[&str]) -> Option<Why> {
    for note in &set.facts {
        let note = store.facts.notes.get(*note);
        let now = looks.answer(world, store, note.question);
        if holds(&note.answer, &now) {
            continue;
        }
        let question = store.facts.questions.get(note.question);
        if !paths.is_empty() && is_near(question, paths) {
            continue;
        }
        let (then, then_text, now_text) = (note.answer.clone(), None, None);
        return Some(Why::Changed { question: question.clone(), then, now, then_text, now_text });
    }
    None
}

/// Whether a question asks about one of these paths, or what is above or below one.
fn is_near(question: &Question, paths: &[&str]) -> bool {
    let at = match question {
        Question::File(path)
        | Question::Link(path)
        | Question::Dir(path)
        | Question::DirWithout(path, _)
        | Question::OthersIn(path, _)
        | Question::Tree(path) => path.as_str(),
        _ => return false,
    };
    let is_below = |path: &str, above: &str| {
        above.is_empty() || path.strip_prefix(above).is_some_and(|rest| rest.is_empty() || rest.starts_with('/'))
    };
    paths.iter().any(|path| is_below(path, at) || is_below(at, path))
}

fn done(set: &FactSet, restored: &[&str]) -> Done {
    let ends = set.units.iter().map(|unit| {
        let end = if restored.contains(&unit.unit.as_str()) {
            End::Restored(unit.observed_by)
        } else {
            End::Kept(unit.observed_by)
        };
        (unit.unit.clone(), end)
    });
    let by = set.units.iter().map(|unit| (unit.unit.clone(), unit.by.clone())).collect();
    Done { ends: ends.collect(), lines: set.lines.clone(), by }
}
