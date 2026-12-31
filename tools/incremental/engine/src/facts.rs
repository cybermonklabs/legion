//! Questions and notes by their numbers, because one of them can count for a hundred thousand units.

use crate::message::{Answer, Question, QuestionParts};
use std::cell::Cell;
use std::collections::{HashMap, HashSet};
use std::hash::{BuildHasherDefault, Hash, Hasher};
use std::rc::Rc;

/// A map for millions of keys that nobody chooses in order to make it slow.
pub type Map<K, V> = HashMap<K, V, BuildHasherDefault<Mix>>;

/// A set of such keys.
pub type Set<K> = HashSet<K, BuildHasherDefault<Mix>>;

/// Mixes eight bytes at a time.
#[derive(Default)]
pub struct Mix(u64);

impl Mix {
    fn mix(&mut self, word: u64) {
        self.0 = (self.0.rotate_left(5) ^ word).wrapping_mul(0x9e37_79b9_7f4a_7c15);
    }
}

impl Hasher for Mix {
    fn write(&mut self, bytes: &[u8]) {
        let (words, rest) = bytes.as_chunks::<8>();
        words.iter().for_each(|word| self.mix(u64::from_le_bytes(*word)));
        if !rest.is_empty() {
            let mut word = [0; 8];
            word[..rest.len()].copy_from_slice(rest);
            self.mix(u64::from_le_bytes(word));
        }
    }

    fn write_u8(&mut self, number: u8) {
        self.mix(number.into());
    }

    fn write_u32(&mut self, number: u32) {
        self.mix(number.into());
    }

    fn write_u64(&mut self, number: u64) {
        self.mix(number);
    }

    fn write_usize(&mut self, number: usize) {
        self.mix(number as u64);
    }

    fn finish(&self) -> u64 {
        self.0.rotate_left(26)
    }
}

thread_local! {
    static STEPS: Cell<u64> = const { Cell::new(0) };
}

/// Notes that this thread looked something up, in a build that checks itself. A program that people use does not count.
pub(crate) fn step() {
    if cfg!(debug_assertions) {
        STEPS.set(STEPS.get() + 1);
    }
}

/// How many values, questions, answers and notes this thread looked up. That grows with the work of the engine whatever else
/// the machine does, which a time does not. It stays 0 in a build that does not check itself.
pub fn steps() -> u64 {
    STEPS.get()
}

/// The number of a question in [`Facts`].
pub type QuestionNo = u32;

/// The number of a note in [`Facts`].
pub type NoteNo = u32;

/// Notes that count together, in the order in which they are compared. Records share them.
pub type Notes = Rc<[NoteNo]>;

/// The hash by which [`Numbers`] finds a value.
fn hash_of<T: Hash>(value: &T) -> u64 {
    let mut mix = Mix::default();
    value.hash(&mut mix);
    mix.finish()
}

/// Each value once, with its number.
pub struct Numbers<T> {
    /// By the hash of a value, the last one that has it.
    by_hash: Map<u64, u32>,
    /// For each value the one before it with the same hash, or [`NONE`]. Hardly ever is there one.
    before: Vec<u32>,
    all: Vec<Rc<T>>,
}

/// No number of a value.
const NONE: u32 = u32::MAX;

impl<T> Default for Numbers<T> {
    fn default() -> Self {
        Self { by_hash: Map::default(), before: Vec::new(), all: Vec::new() }
    }
}

impl<T: Hash + Eq> Numbers<T> {
    /// Makes room for so many more.
    pub fn reserve(&mut self, count: usize) {
        self.by_hash.reserve(count);
        self.before.reserve(count);
        self.all.reserve(count);
    }

    /// The number of this value.
    pub fn number(&mut self, value: T) -> u32 {
        let hash = hash_of(&value);
        if let Some(number) = self.find_by(hash, |one| *one == value) {
            return number;
        }
        let number =
            u32::try_from(self.all.len()).ok().filter(|number| *number != NONE).expect("fewer than 2^32 values");
        self.all.push(Rc::new(value));
        self.before.push(self.by_hash.insert(hash, number).unwrap_or(NONE));
        number
    }

    /// The same without a copy of the value where it has a number already.
    pub fn number_of(&mut self, value: &T) -> u32
    where
        T: Clone,
    {
        self.find(value).unwrap_or_else(|| self.number(value.clone()))
    }

    /// The number of this value, where it has one.
    pub fn find(&self, value: &T) -> Option<u32> {
        self.find_by(hash_of(value), |one| one == value)
    }

    /// The number of the value with this hash that `is` it, where it has one: for whoever has it in another form, with the hash
    /// that the value has too.
    pub fn find_by(&self, hash: u64, is: impl Fn(&T) -> bool) -> Option<u32> {
        step();
        let first = self.by_hash.get(&hash).copied().filter(|number| *number != NONE);
        let mut all =
            std::iter::successors(first, |number| Some(self.before[*number as usize]).filter(|number| *number != NONE));
        all.find(|number| is(&self.all[*number as usize]))
    }

    /// The value with this number.
    pub fn get(&self, number: u32) -> &T {
        step();
        &self.all[number as usize]
    }

    /// The value with this number, to keep.
    pub fn share(&self, number: u32) -> Rc<T> {
        step();
        self.all[number as usize].clone()
    }

    /// All values, by their numbers.
    pub fn all(&self) -> &[Rc<T>] {
        &self.all
    }

    /// How many there are.
    pub fn len(&self) -> usize {
        self.all.len()
    }

    /// Whether there is none.
    pub fn is_empty(&self) -> bool {
        self.all.is_empty()
    }
}

/// A question with the answer that somebody found.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Note {
    /// The question.
    pub question: QuestionNo,
    /// The answer, for the unit whose note it is.
    pub answer: Answer,
    /// Where the answer depends on who asks: the answer for all at that time.
    pub for_all: Option<Answer>,
}

/// By the same parts as [`NoteParts`] has them from a file.
impl Hash for Note {
    fn hash<H: Hasher>(&self, to: &mut H) {
        self.parts().hash(to);
    }
}

impl Note {
    fn parts(&self) -> NoteParts<'_> {
        NoteParts {
            question: self.question,
            answer: parts_of(&self.answer),
            for_all: self.for_all.as_ref().map(parts_of),
        }
    }
}

/// An answer as a file has it: a number for its kind, and its text.
pub type AnswerParts<'a> = (u8, &'a [u8]);

/// These of an answer.
pub fn parts_of(answer: &Answer) -> AnswerParts<'_> {
    match answer {
        Answer::Unknown => (0, &[]),
        Answer::Absent => (1, &[]),
        Answer::Found(text) => (2, text.as_bytes()),
    }
}

/// A note of which only the bytes are there.
#[derive(PartialEq, Eq, Hash)]
pub struct NoteParts<'a> {
    /// [`Note::question`].
    pub question: QuestionNo,
    /// [`Note::answer`].
    pub answer: AnswerParts<'a>,
    /// [`Note::for_all`].
    pub for_all: Option<AnswerParts<'a>>,
}

/// All questions and notes that the engine has met.
#[derive(Default)]
pub struct Facts {
    /// The questions.
    pub questions: Numbers<Question>,
    /// The notes.
    pub notes: Numbers<Note>,
    texts: Map<(QuestionNo, Answer), String>,
}

impl Facts {
    /// The number of a note.
    pub fn note(&mut self, question: Question, answer: Answer) -> NoteNo {
        let question = self.questions.number(question);
        self.notes.number(Note { question, answer, for_all: None })
    }

    /// The number of the question with these parts ([`Question::parts`]), where it has one.
    pub fn known_question(&self, parts: QuestionParts) -> Option<QuestionNo> {
        self.questions.find_by(hash_of(&parts), |one| one.parts() == Some(parts))
    }

    /// The number of the note with these parts, where it has one.
    pub fn known_note(&self, parts: &NoteParts) -> Option<NoteNo> {
        self.notes.find_by(hash_of(parts), |one| one.parts() == *parts)
    }

    /// The question of a note.
    pub fn question(&self, note: NoteNo) -> &Question {
        self.questions.get(self.notes.get(note).question)
    }

    /// Takes the text that a reader sees beside this answer.
    pub fn say(&mut self, question: QuestionNo, answer: Answer, text: String) {
        self.texts.insert((question, answer), text);
    }

    /// The text that a reader sees beside this answer.
    pub fn text(&self, question: QuestionNo, answer: &Answer) -> Option<&String> {
        self.texts.get(&(question, answer.clone()))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// All of these have the same hash.
    #[derive(Clone, Debug, PartialEq, Eq)]
    struct Alike(u32);

    impl Hash for Alike {
        fn hash<H: Hasher>(&self, to: &mut H) {
            to.write_u8(1);
        }
    }

    #[test]
    fn values_with_the_same_hash_have_numbers_of_their_own() {
        let mut numbers = Numbers::default();
        for round in 0..2 {
            for value in 0..5 {
                assert_eq!(numbers.find(&Alike(value)), (round > 0).then_some(value));
                assert_eq!(numbers.number(Alike(value)), value);
                assert_eq!(numbers.number_of(&Alike(value)), value);
            }
        }
        assert_eq!((numbers.find(&Alike(5)), numbers.len()), (None, 5));
        assert!((0..5).all(|value| *numbers.get(value) == Alike(value)));
    }
}
