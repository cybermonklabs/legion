//! What a version of a plug-in can hear and check. A record says with which of these it was made. So a repair of something that an
//! earlier version could miss starts only the units that it can have missed it of, and each of them once.

use crate::facts::{Facts, QuestionNo};
use crate::message::{Answer, Observer, Question};
use crate::store::{Maker, Record};
use crate::{Error, Result};
use serde::{Deserialize, Serialize};
use std::cell::RefCell;
use std::collections::HashMap;
use std::io;
use std::rc::Rc;

/// The name in [`Maker::by`] under which a record has the names of the abilities.
pub const ABILITIES: &str = "abilities";

/// Something that a plug-in hears or checks, with what records its units for it, and that an earlier version of it did not. A record
/// that was made without it is not used where the unit is one of those that this concerns.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Ability {
    /// Its name, without a space. It stays the same for as long as records are kept.
    pub name: String,
    /// What a version without it could do wrong, for a reader: `an earlier version could miss …`.
    pub lacks: String,
    /// Which records it concerns: those with a question that one of these fits.
    pub concerns: Vec<Sign>,
    /// Where this is there, it concerns only the records of runs that this one observed. The engine says it for what its recorder hears,
    /// which is so for the units of every plug-in.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub observed_by: Option<Observer>,
}

/// Fits a question of a record with its answer. An empty text fits everything, so a sign of empty texts fits each record.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields, default)]
pub struct Sign {
    /// How the question begins, as JSON: `{"own":["opens",`.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub asked: String,
    /// What the question has somewhere, as JSON.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub has: String,
    /// How the answer begins. An answer that is no text fits only where this is empty.
    #[serde(skip_serializing_if = "String::is_empty")]
    pub answered: String,
}

impl Sign {
    fn fits(&self, question: &Question) -> bool {
        let mut begins = Begins { left: self.asked.as_bytes() };
        // It ends with an error as soon as it is known.
        let _ = serde_json::to_writer(&mut begins, question);
        begins.left.is_empty()
            && (self.has.is_empty() || serde_json::to_string(question).is_ok_and(|text| text.contains(&self.has)))
    }

    fn fits_answer(&self, answer: &Answer) -> bool {
        self.answered.is_empty() || matches!(answer, Answer::Found(text) if text.starts_with(&self.answered))
    }
}

/// Compares what is written with a beginning, and keeps nothing. It takes no more than it needs.
struct Begins<'a> {
    left: &'a [u8],
}

impl io::Write for Begins<'_> {
    fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
        let count = bytes.len().min(self.left.len());
        if self.left.is_empty() || bytes[..count] != self.left[..count] {
            return Err(io::ErrorKind::Other.into());
        }
        self.left = &self.left[count..];
        Ok(bytes.len())
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

/// A maker, with the places of the abilities that it lacks.
type Lacks = (Rc<Maker>, Rc<[usize]>);

/// A sign of an ability, with which questions it fits, by their numbers, as far as they were compared.
struct Known {
    of: usize,
    sign: Sign,
    fits: Vec<Option<bool>>,
}

/// The abilities of the plug-in of now.
#[derive(Default)]
pub struct Abilities {
    all: Vec<Ability>,
    /// Their names, as a record has them.
    names: String,
    /// The makers of records that were asked about, each with the abilities that it lacks. One maker is of a whole file of records.
    lacks: RefCell<HashMap<*const Maker, Lacks>>,
    signs: RefCell<Vec<Known>>,
}

impl Abilities {
    /// These, which the plug-in names, and those of the recorder, each as its name and what an earlier recorder could miss. No record says
    /// what a recorder missed, so each of those concerns every run that the engine observed.
    pub fn new(mut all: Vec<Ability>, of_recorder: &[(&str, &str)]) -> Result<Self> {
        all.extend(of_recorder.iter().map(|(name, lacks)| Ability {
            name: (*name).to_owned(),
            lacks: (*lacks).to_owned(),
            concerns: vec![Sign::default()],
            observed_by: Some(Observer::Engine),
        }));
        all.sort_by(|one, other| one.name.cmp(&other.name));
        if let Some(two) = all.windows(2).find(|two| two[0].name == two[1].name) {
            return Err(Error::new(format!("the ability {} is named twice", two[0].name)));
        }
        if let Some(one) = all.iter().find(|one| one.name.is_empty() || one.name.contains(char::is_whitespace)) {
            return Err(Error::new(format!("{:?} is no name of an ability: it is empty or has a space", one.name)));
        }
        let names = all.iter().map(|one| one.name.as_str()).collect::<Vec<_>>().join(" ");
        let signs = all.iter().enumerate();
        let signs = signs.flat_map(|(of, one)| one.concerns.iter().map(move |sign| (of, sign.clone())));
        let signs = signs.map(|(of, sign)| Known { of, sign, fits: Vec::new() }).collect();
        Ok(Self { all, names, lacks: RefCell::default(), signs: RefCell::new(signs) })
    }

    /// Notes them in the maker of the records that are written from now on.
    pub fn note(&self, maker: &mut Maker) {
        maker.by.remove(ABILITIES);
        if !self.names.is_empty() {
            maker.by.insert(ABILITIES.to_owned(), self.names.clone());
        }
    }

    /// Their names, as a record has them.
    pub fn names(&self) -> &str {
        &self.names
    }

    /// The first ability that this record concerns and that it was made without.
    pub fn lacked(&self, record: &Record, facts: &Facts) -> Option<&Ability> {
        if self.all.is_empty() {
            return None;
        }
        let lacks = self.lacks(&record.maker);
        lacks.iter().find(|of| self.concerns(**of, record, facts)).map(|of| &self.all[*of])
    }

    /// Whether this says what a version without one of them could do wrong.
    pub fn is_of_one(&self, lacks: &str) -> bool {
        self.all.iter().any(|one| one.lacks == lacks)
    }

    /// The places of the abilities that this maker lacks.
    fn lacks(&self, maker: &Rc<Maker>) -> Rc<[usize]> {
        let mut known = self.lacks.borrow_mut();
        let (_, lacks) = known.entry(Rc::as_ptr(maker)).or_insert_with(|| {
            let had = maker.by.get(ABILITIES).map_or("", String::as_str);
            let has = |one: &Ability| had.split(' ').any(|name| name == one.name);
            let lacks = self.all.iter().enumerate().filter(|(_, one)| !has(one)).map(|(of, _)| of);
            (maker.clone(), lacks.collect())
        });
        lacks.clone()
    }

    fn concerns(&self, of: usize, record: &Record, facts: &Facts) -> bool {
        let Ability { concerns, observed_by, .. } = &self.all[of];
        if observed_by.is_some() && *observed_by != record.observed_by {
            return false;
        }
        // So it is without a look at any question, also of a record that has none.
        if concerns.contains(&Sign::default()) {
            return true;
        }
        let mut signs = self.signs.borrow_mut();
        signs.iter_mut().filter(|known| known.of == of).any(|Known { sign, fits, .. }| {
            let mut does_fit = |number: QuestionNo| {
                let place = number as usize;
                if fits.len() <= place {
                    fits.resize(place + 1, None);
                }
                *fits[place].get_or_insert_with(|| sign.fits(facts.questions.get(number)))
            };
            let notes = record.notes.iter().flat_map(|list| list.iter()).map(|note| facts.notes.get(*note));
            notes.into_iter().any(|note| does_fit(note.question) && sign.fits_answer(&note.answer))
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn what_the_recorder_hears_stands_beside_what_the_plug_in_names() {
        let own = Ability {
            name: "reads-twice".to_owned(),
            lacks: "an earlier version could miss it".to_owned(),
            concerns: Vec::new(),
            observed_by: None,
        };
        let abilities =
            Abilities::new(vec![own.clone()], &[("hears-more", "an earlier recorder could miss it")]).unwrap();
        let mut maker = Maker::default();
        abilities.note(&mut maker);
        assert_eq!(maker.by[ABILITIES], "hears-more reads-twice");
        assert_eq!(abilities.all[1], own);
        let Ability { concerns, observed_by, lacks, .. } = &abilities.all[0];
        assert_eq!((&concerns[..], *observed_by), (&[Sign::default()][..], Some(Observer::Engine)));
        assert!(abilities.is_of_one(lacks));
        assert!(Abilities::new(vec![own], &[("reads-twice", "another one")]).is_err(), "one name for two");
    }
}
