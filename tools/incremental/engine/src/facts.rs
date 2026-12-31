//! Questions and notes by their numbers, because one of them can count for a hundred thousand units.

use crate::message::{Answer, Question};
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

/// Each value once, with its number.
pub struct Numbers<T> {
    by_value: Map<Rc<T>, u32>,
    all: Vec<Rc<T>>,
}

impl<T> Default for Numbers<T> {
    fn default() -> Self {
        Self { by_value: Map::default(), all: Vec::new() }
    }
}

impl<T: Hash + Eq> Numbers<T> {
    /// Makes room for so many more.
    pub fn reserve(&mut self, count: usize) {
        self.by_value.reserve(count);
        self.all.reserve(count);
    }

    /// The number of this value.
    pub fn number(&mut self, value: T) -> u32 {
        step();
        if let Some(number) = self.by_value.get(&value) {
            return *number;
        }
        let number = u32::try_from(self.all.len()).expect("fewer than 2^32 values");
        let value = Rc::new(value);
        self.all.push(value.clone());
        self.by_value.insert(value, number);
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
        step();
        self.by_value.get(value).copied()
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
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct Note {
    /// The question.
    pub question: QuestionNo,
    /// The answer, for the unit whose note it is.
    pub answer: Answer,
    /// Where the answer depends on who asks: the answer for all at that time.
    pub for_all: Option<Answer>,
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
