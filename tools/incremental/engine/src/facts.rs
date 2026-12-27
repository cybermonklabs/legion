//! Questions and notes by their numbers, because one of them can count for a hundred thousand units.

use crate::message::{Answer, Question};
use std::collections::HashMap;
use std::hash::Hash;
use std::rc::Rc;

/// The number of a question in [`Facts`].
pub type QuestionNo = u32;

/// The number of a note in [`Facts`].
pub type NoteNo = u32;

/// Notes that count together, in the order in which they are compared. Records share them.
pub type Notes = Rc<[NoteNo]>;

/// Each value once, with its number.
pub struct Numbers<T> {
    by_value: HashMap<Rc<T>, u32>,
    all: Vec<Rc<T>>,
}

impl<T> Default for Numbers<T> {
    fn default() -> Self {
        Self { by_value: HashMap::new(), all: Vec::new() }
    }
}

impl<T: Hash + Eq> Numbers<T> {
    /// The number of this value.
    pub fn number(&mut self, value: T) -> u32 {
        if let Some(number) = self.by_value.get(&value) {
            return *number;
        }
        let number = u32::try_from(self.all.len()).expect("fewer than 2^32 values");
        let value = Rc::new(value);
        self.all.push(value.clone());
        self.by_value.insert(value, number);
        number
    }

    /// The value with this number.
    pub fn get(&self, number: u32) -> &T {
        &self.all[number as usize]
    }

    /// The value with this number, to keep.
    pub fn share(&self, number: u32) -> Rc<T> {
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
    texts: HashMap<(QuestionNo, Answer), String>,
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
