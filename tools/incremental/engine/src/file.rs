//! The files that the engine writes for itself: records, layers and stamps.
//!
//! The first line has the format and the SHA-256 of all that follows. Then come numbers, seven bits to a byte with the
//! lowest first, and texts, each after its length. A file with anything wrong in it is refused whole.

use crate::ability::ABILITIES;
use crate::facts::{Facts, Map, Note, NoteNo, Notes, QuestionNo};
use crate::hidden::{is_hidden, name_of};
use crate::message::{Answer, Complete, Ended, Group, Kept, Observer, Question};
use crate::place::{Below, ROOT};
use crate::reason::{Gap, Missing};
use crate::store::{Had, Maker, Record, Sees, UsedBefore};
use crate::today::{Back, Found, Key, Layer};
use crate::views::{Digest, Item, Pair, ViewNo, Views, Written, WrittenItem};
use crate::world::{Known, ReadOnce, Stamp, Stamps, digest};
use crate::{Error, On, Result};
use std::cell::OnceCell;
use std::collections::{BTreeMap, HashMap};
use std::ffi::OsString;
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::path::{Path, PathBuf};
use std::rc::Rc;

// Two lines of this engine came together at version 8, so each older one has only a part of it:
// - Version 7 has nothing where a record says after its outputs what it saw through a view (`Record::sees`), and it knows no
//   `Question::View`: there 21 is `Question::OnPath` and 22 is `Question::May`, which are 22 and 23 now. It is read
//   ([`Form::Before`]).
// - Version 6 has the views and these numbers. It has nothing of the answers that a record keeps from older runs
//   (`Record::carried`), whose list is there where bit 1 of the byte before it is set, and none of its outputs is a link by
//   its content. It is not read.
// What a record may miss stands in it as 1 and the words, or as 2 and the JSON of [`Missing`]. The words alone are from version 7,
// or from an engine of version 8 before the reasons had kinds.
// Of the layers, version 6 is the one beside records 7, and version 5 the one beside records 6. They only save time, so no older
// one is read.
/// An engine that reads neither this form nor the one before it leaves such a file alone: it refuses it whole, as one of another
/// version. With "older" above 0 it then has to say that a record is missing, as the unit may have run since (`Store::unread`,
/// `Engine::lost`; the scene is `a_unit_with_older_runs_runs_once_where_a_file_of_another_form_can_have_its_last_run` in
/// tests/carried.rs). Engines without that, all before the commit that added this comment and 0850250f605 among them, keep the
/// unit on an older record instead, for good. So whoever raises this form, or [`SHARED`], writes in the commit's text: who goes
/// back to such an engine gives it an empty store.
const RECORDS: &str = "incremental records 8";
/// The version before. An engine reads the records of that too, so that nothing runs because the engine is a newer one.
///
/// Whoever raises the version says at [`Form::Before`] what each question of the one before meant. One whose meaning is another
/// now, or that nobody asks any more, gets the answer [`Answer::Unknown`], and its unit runs.
const BEFORE: &str = "incremental records 7";
const VIEWS: &str = "incremental views 3";
const KEEPS: &str = "incremental keeps 1";
const REFUSED: &str = "incremental refused 1";
const DIFFERS: &str = "incremental differs 3";
const LAYERS: &str = "incremental layers 7";
const STAMPS: &str = "incremental stamps 5";
const SOUND: &str = "incremental sound 1";
const LEFT: &str = "incremental left 1";

/// The version of this engine's rules, which each file of records names. It goes up when a fault is repaired that let a wrong
/// record in, or that made one look better than it was.
pub const SHARED: u64 = 1;

/// The versions whose records this one takes. A file of any other is refused.
const GOOD: [u64; 1] = [SHARED];

/// Which version wrote a file of records that this one reads.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Form {
    /// [`RECORDS`].
    This,
    /// [`BEFORE`].
    Before,
}

/// Whether the version before wrote this file of records.
fn is_of_before(bytes: &[u8]) -> bool {
    bytes.strip_prefix(BEFORE.as_bytes()).is_some_and(|rest| rest.starts_with(b" "))
}

/// Bytes in the making.
#[derive(Default)]
struct Writer(Vec<u8>);

impl Writer {
    fn number(&mut self, mut number: u64) {
        while number >= 0x80 {
            self.0.push(number as u8 | 0x80);
            number >>= 7;
        }
        self.0.push(number as u8);
    }

    fn count(&mut self, count: usize) {
        self.number(count as u64);
    }

    /// How far it is from one number to the next, which is small in a list that is nearly in order.
    fn step(&mut self, step: i64) {
        self.number((step << 1 ^ step >> 63).cast_unsigned());
    }

    fn bytes(&mut self, bytes: &[u8]) {
        self.count(bytes.len());
        self.0.extend_from_slice(bytes);
    }

    fn complete(&mut self, complete: &Complete) {
        let missing = match complete {
            Complete::Yes => return self.0.push(0),
            Complete::No(missing) => serde_json::to_vec(missing),
            // A finished record says one or the other (`Engine::record`); this says what that one place says.
            Complete::Unsaid => serde_json::to_vec(&Missing::unsaid()),
        };
        self.0.push(2);
        self.bytes(&missing.expect("a reason has only texts and questions"));
    }

    fn text(&mut self, text: &str) {
        self.bytes(text.as_bytes());
    }

    fn maybe<T>(&mut self, value: Option<T>, write: impl FnOnce(&mut Self, T)) {
        self.0.push(u8::from(value.is_some()));
        if let Some(value) = value {
            write(self, value);
        }
    }

    fn answer(&mut self, answer: &Answer) {
        match answer {
            Answer::Unknown => self.0.push(0),
            Answer::Absent => self.0.push(1),
            Answer::Found(text) => {
                self.0.push(2);
                self.text(text);
            }
        }
    }

    fn question(&mut self, question: &Question) {
        if let Question::DirWithout(path, names) | Question::OthersIn(path, names) = question {
            self.0.push(if matches!(question, Question::DirWithout(..)) { 12 } else { 16 });
            self.text(path);
            self.count(names.len());
            return names.iter().for_each(|name| self.text(name));
        }
        let (kind, texts): (u8, [&str; 2]) = match question {
            Question::DirWithout(..) | Question::OthersIn(..) => return,
            Question::Link(path) => (11, [path, ""]),
            Question::File(path) => (0, [path, ""]),
            Question::Dir(path) => (1, [path, ""]),
            Question::Tree(path) => (2, [path, ""]),
            Question::Variable(name) => (3, [name, ""]),
            Question::Program(name) => (4, [name, ""]),
            Question::Output(unit, name) => (5, [unit, name]),
            Question::Units(None) => (6, ["", ""]),
            Question::Units(Some(unit)) => (7, [unit, ""]),
            Question::Asks(unit) => (8, [unit, ""]),
            Question::MayKeep(unit) => (9, [unit, ""]),
            Question::Own(kind, of) => (10, [kind, of]),
            // 13 stays reserved: it was `{"made": null}`, which no plug-in names any more ([`Reader::question`]).
            Question::Host(name) => (14, [name, ""]),
            Question::Accepted(what) => (15, [what, ""]),
            Question::Variables(()) => (17, ["", ""]),
            Question::Arguments(()) => (18, ["", ""]),
            Question::Place(name) => (19, [name, ""]),
            // 20 stays reserved: it was `{"load": …}`, which no engine asks any more ([`Reader::question`]).
            Question::View(name) => (21, [name, ""]),
            Question::OnPath(name) => (22, [name, ""]),
            Question::May(path, what) => (23, [path, what]),
        };
        self.0.push(kind);
        texts.into_iter().for_each(|text| self.text(text));
    }

    fn maker(&mut self, maker: &Maker) {
        self.text(&maker.plugin);
        self.text(&maker.version);
        self.count(maker.by.len());
        for (name, text) in &maker.by {
            self.text(name);
            self.text(text);
        }
    }

    fn outputs(&mut self, outputs: &BTreeMap<String, Kept>) {
        self.count(outputs.len());
        for (name, kept) in outputs {
            self.text(name);
            let (path, content) = match kept {
                Kept::Path(path, content) => (Some(path), content),
                Kept::Text(text) => (None, text),
            };
            self.maybe(path, |to, path| to.text(&written(path)));
            self.text(content);
        }
    }

    /// Eight bytes to a number, for numbers that have no order and use them all.
    fn words(&mut self, words: &[u64]) {
        self.count(words.len());
        words.iter().for_each(|word| self.0.extend(word.to_le_bytes()));
    }

    fn finish(self, format: &str) -> (String, Vec<u8>) {
        let name = digest(&self.0);
        let first = format!("{format} {name}\n");
        (name, [first.into_bytes(), self.0].concat())
    }
}

/// A question with its answer as bytes, by which a list with it has its digest.
pub fn note(question: &Question, answer: &Answer) -> Vec<u8> {
    let mut to = Writer::default();
    to.question(question);
    to.answer(answer);
    to.0
}

/// The other way of [`Writer::step`].
fn step(number: u64) -> i64 {
    (number >> 1).cast_signed() ^ -(number & 1).cast_signed()
}

/// The path of an output as it is written: below another place than the root after the name of the place and a NUL, which no
/// path and no name of a place holds. A record of an engine that knew no places reads as one with all below the root.
fn written(below: &Below) -> String {
    if below.place == ROOT { below.path.clone() } else { format!("{}\0{}", below.place, below.path) }
}

/// The other way of [`written`].
fn read(written: &str) -> Below {
    match written.split_once('\0') {
        Some((place, path)) => Below { place: place.to_owned(), path: path.to_owned() },
        None => Below::from(written),
    }
}

/// Bytes that are not read yet. Each method gives `None` where they are not what it reads.
struct Reader<'a>(&'a [u8]);

impl<'a> Reader<'a> {
    fn open(format: &str, name: Option<&str>, bytes: &'a [u8]) -> Result<Self> {
        let end = bytes.iter().position(|byte| *byte == b'\n').ok_or_else(|| Error::new("it has no first line"))?;
        let body = &bytes[end + 1..];
        let first = std::str::from_utf8(&bytes[..end]).on("its first line")?;
        let named = first.strip_prefix(format).and_then(|rest| rest.strip_prefix(' '));
        let named = named.ok_or_else(|| Error::new(format!("its first line is not {format:?} and a digest")))?;
        if named != digest(body) || name.is_some_and(|name| name != named) {
            return Err(Error::new("its content is not what its name says"));
        }
        Ok(Self(body))
    }

    fn byte(&mut self) -> Option<u8> {
        let (byte, rest) = self.0.split_first()?;
        self.0 = rest;
        Some(*byte)
    }

    /// The first and the second bit of a byte that has no other.
    fn two_bits(&mut self) -> Option<(bool, bool)> {
        let byte = self.byte().filter(|byte| *byte < 4)?;
        Some((byte & 1 != 0, byte & 2 != 0))
    }

    fn number(&mut self) -> Option<u64> {
        let mut number = 0;
        for shift in (0..64).step_by(7) {
            let byte = self.byte()?;
            let part = u64::from(byte & 0x7f);
            if part << shift >> shift != part {
                return None;
            }
            number |= part << shift;
            if byte < 0x80 {
                return Some(number);
            }
        }
        None
    }

    fn bytes(&mut self) -> Option<&'a [u8]> {
        let size = usize::try_from(self.number()?).ok()?;
        let (bytes, rest) = self.0.split_at_checked(size)?;
        self.0 = rest;
        Some(bytes)
    }

    fn digest(&mut self) -> Option<Digest> {
        let (digest, rest) = self.0.split_first_chunk()?;
        self.0 = rest;
        Some(*digest)
    }

    fn words(&mut self) -> Option<Vec<u64>> {
        let size = self.count()?.checked_mul(8)?;
        let (words, rest) = self.0.split_at_checked(size)?;
        self.0 = rest;
        Some(words.as_chunks().0.iter().map(|word| u64::from_le_bytes(*word)).collect())
    }

    fn text(&mut self) -> Option<&'a str> {
        std::str::from_utf8(self.bytes()?).ok()
    }

    fn string(&mut self) -> Option<String> {
        self.text().map(str::to_owned)
    }

    fn complete(&mut self) -> Option<Complete> {
        Some(match self.byte()? {
            0 => Complete::Yes,
            1 => Complete::No(Missing::new(Gap::Other, self.text()?)),
            2 => Complete::No(serde_json::from_slice(self.bytes()?).ok()?),
            _ => return None,
        })
    }

    fn maybe<T>(&mut self, read: impl FnOnce(&mut Self) -> Option<T>) -> Option<Option<T>> {
        match self.byte()? {
            0 => Some(None),
            1 => Some(Some(read(self)?)),
            _ => None,
        }
    }

    /// The number that comes next, which counts what comes after it. One that is larger than what is left cannot be right.
    fn ahead(&self) -> Option<usize> {
        Reader(self.0).count()
    }

    fn count(&mut self) -> Option<usize> {
        usize::try_from(self.number()?).ok().filter(|count| *count <= self.0.len())
    }

    /// As many as a number says.
    fn all<T>(&mut self, mut read: impl FnMut(&mut Self) -> Option<T>) -> Option<Vec<T>> {
        let count = self.count()?;
        let mut all = Vec::with_capacity(count);
        for _ in 0..count {
            all.push(read(self)?);
        }
        Some(all)
    }

    /// A list of notes. Most steps have one byte or two.
    fn list(&mut self, notes: &[NoteNo]) -> Option<Notes> {
        let count = self.count()?;
        let mut place: i64 = 0;
        let mut whole = true;
        let mut next = || {
            let step = match self.0 {
                [one, rest @ ..] if *one < 0x80 => {
                    self.0 = rest;
                    step(u64::from(*one))
                }
                [one, two, rest @ ..] if *two < 0x80 => {
                    self.0 = rest;
                    step(u64::from(one & 0x7f) | u64::from(*two) << 7)
                }
                _ => step(self.number()?),
            };
            place = i64::checked_add(place, step)?;
            notes.get(usize::try_from(place).ok()?).copied()
        };
        let list = (0..count).map(|_| {
            let note = if whole { next() } else { None };
            whole = note.is_some();
            note.unwrap_or_default()
        });
        let list = list.collect();
        whole.then_some(list)
    }

    /// Goes past as many as a number says.
    fn pass<T>(&mut self, mut read: impl FnMut(&mut Self) -> Option<T>) -> Option<()> {
        for _ in 0..self.count()? {
            read(self)?;
        }
        Some(())
    }

    fn pass_question(&mut self) -> Option<()> {
        let kind = self.byte()?;
        self.bytes()?;
        if matches!(kind, 12 | 16) { self.pass(Self::bytes) } else { self.bytes().map(|_| ()) }
    }

    fn pass_answer(&mut self) -> Option<()> {
        match self.byte()? {
            0 | 1 => Some(()),
            2 => self.bytes().map(|_| ()),
            _ => None,
        }
    }

    fn outputs(&mut self) -> Option<BTreeMap<String, Kept>> {
        let outputs = self.all(|from| {
            let (name, path, content) = (from.string()?, from.maybe(Reader::string)?, from.string()?);
            Some((name, path.map_or(Kept::Text(content.clone()), |path| Kept::Path(read(&path), content))))
        })?;
        Some(outputs.into_iter().collect())
    }

    fn one_of<T: Clone>(&mut self, all: &[T]) -> Option<T> {
        all.get(usize::try_from(self.number()?).ok()?).cloned()
    }

    fn answer(&mut self) -> Option<Answer> {
        match self.byte()? {
            0 => Some(Answer::Unknown),
            1 => Some(Answer::Absent),
            2 => Some(Answer::Found(self.string()?)),
            _ => None,
        }
    }

    /// The number of the question that comes next.
    fn question_no(&mut self, facts: &mut Facts, form: Form) -> Option<QuestionNo> {
        self.question(form).map(|one| facts.questions.number(one))
    }

    /// The number of the note with this question whose answers come next. The answer for all that an older engine wrote beside
    /// the answer counts for nothing.
    fn note_no(&mut self, facts: &mut Facts, question: QuestionNo) -> Option<NoteNo> {
        let (answer, _) = (self.answer()?, self.maybe(Reader::answer)?);
        Some(facts.notes.number(Note { question, answer }))
    }

    fn question(&mut self, form: Form) -> Option<Question> {
        let kind = match (form, self.byte()?) {
            // It had no `Question::View`, and those after it had a number less.
            (Form::Before, kind @ 21..) => kind.checked_add(1)?,
            (_, kind) => kind,
        };
        let first = self.string()?;
        if kind == 12 || kind == 16 {
            let names = self.all(Reader::string)?;
            return Some(if kind == 12 {
                Question::DirWithout(first, names)
            } else {
                Question::OthersIn(first, names)
            });
        }
        let second = self.string()?;
        let two = matches!(kind, 5 | 10 | 23);
        if !two && !second.is_empty() {
            return None;
        }
        Some(match kind {
            0 => Question::File(first),
            1 => Question::Dir(first),
            2 => Question::Tree(first),
            3 => Question::Variable(first),
            4 => Question::Program(first),
            5 => Question::Output(first, second),
            6 if first.is_empty() => Question::Units(None),
            7 => Question::Units(Some(first)),
            8 => Question::Asks(first),
            9 => Question::MayKeep(first),
            10 => Question::Own(first, second),
            11 => Question::Link(first),
            // A note of one of these never holds: the engine answers this with `false`, which no note of the old question has.
            13 | 20 => Question::Accepted(format!("question {kind} of an older engine")),
            14 => Question::Host(first),
            15 => Question::Accepted(first),
            17 if first.is_empty() => Question::Variables(()),
            18 if first.is_empty() => Question::Arguments(()),
            19 => Question::Place(first),
            21 => Question::View(first),
            22 => Question::OnPath(first),
            23 => Question::May(first, second),
            _ => return None,
        })
    }

    fn maker(&mut self) -> Option<Maker> {
        let (plugin, version) = (self.string()?, self.string()?);
        let by = self.all(|from| Some((from.string()?, from.string()?)))?;
        let count = by.len();
        let by: BTreeMap<_, _> = by.into_iter().collect();
        (by.len() == count).then_some(Maker { plugin, version, by })
    }
}

/// The questions, notes and texts of one file, with their places in it.
struct Table<'a> {
    facts: &'a Facts,
    questions: Vec<QuestionNo>,
    question_at: Vec<u32>,
    notes: Vec<NoteNo>,
    note_at: Vec<u32>,
}

/// The place of what has no place yet.
const NONE: u32 = u32::MAX;

impl<'a> Table<'a> {
    /// A table with these notes, which are in it in the order of their numbers. Then a list of notes that were made one
    /// after the other has small steps.
    fn new(facts: &'a Facts, notes: impl Iterator<Item = NoteNo>) -> Self {
        let (question_at, note_at) = (vec![NONE; facts.questions.len()], vec![NONE; facts.notes.len()]);
        let mut table = Self { facts, questions: Vec::new(), question_at, notes: Vec::new(), note_at };
        for note in notes {
            table.note_at[note as usize] = 0;
        }
        for (note, place) in (0..).zip(&mut table.note_at).filter(|(_, place)| **place != NONE) {
            *place = table.notes.len() as u32;
            table.notes.push(note);
        }
        for place in 0..table.notes.len() {
            let Note { question, answer, .. } = facts.notes.get(table.notes[place]);
            let is_secret = name_of(facts.questions.get(*question)).is_some();
            debug_assert!(!is_secret || is_hidden(answer), "the value of a variable goes into the store");
            table.question(*question);
        }
        table
    }

    fn question(&mut self, question: QuestionNo) -> usize {
        let place = &mut self.question_at[question as usize];
        if *place == NONE {
            *place = self.questions.len() as u32;
            self.questions.push(question);
        }
        *place as usize
    }

    fn note(&self, note: NoteNo) -> usize {
        self.note_at[note as usize] as usize
    }

    fn write(&mut self, to: &mut Writer) {
        to.count(self.questions.len());
        for question in &self.questions {
            to.question(self.facts.questions.get(*question));
        }
        to.count(self.notes.len());
        for note in &self.notes {
            let note = self.facts.notes.get(*note);
            to.count(self.question_at[note.question as usize] as usize);
            to.answer(&note.answer);
            to.0.push(0); // no answer for all (`Reader::note_no`)
        }
    }

    fn read(from: &mut Reader, facts: &mut Facts, form: Form) -> Option<(Vec<QuestionNo>, Vec<NoteNo>)> {
        facts.questions.reserve(from.ahead()?);
        let questions = from.all(|from| from.question_no(facts, form))?;
        facts.notes.reserve(from.ahead()?);
        let notes = from.all(|from| {
            let question = from.one_of(&questions)?;
            from.note_no(facts, question)
        })?;
        Some((questions, notes))
    }
}

/// These records as a file, with its name.
pub fn write_records(facts: &Facts, maker: &Maker, at_ms: u64, records: &[Record]) -> (String, Vec<u8>) {
    let all = records.iter().flat_map(|record| record.notes.iter().flat_map(|list| list.iter()));
    let mut table = Table::new(facts, all.copied());
    let mut lists: Vec<&Notes> = Vec::new();
    let mut list_at: HashMap<*const NoteNo, usize> = HashMap::new();
    let mut rest = Writer::default();
    rest.count(records.len());
    for record in records {
        rest.text(&record.unit);
        rest.maybe(record.of.as_deref(), Writer::text);
        rest.0.push(0); // no standpoint (`Of::record`)
        rest.number(record.under);
        rest.number(record.took_ms);
        rest.0.push(u8::from(record.ended != Ended::Done) | u8::from(!record.carried.is_empty()) << 1);
        if !record.carried.is_empty() {
            rest.count(record.carried.len());
            record.carried.iter().for_each(|runs| rest.count(*runs));
        }
        rest.complete(&record.complete);
        rest.0.push(match record.observed_by {
            None => 0,
            Some(Observer::Engine) => 1,
            Some(Observer::PlugIn) => 2,
            Some(Observer::User) => 3,
        });
        rest.outputs(&record.outputs);
        rest.maybe(record.sees.as_ref(), |to, sees| {
            to.0.extend(sees.view);
            to.maybe(sees.keys.as_deref(), Writer::text);
            to.0.push(u8::from(sees.list) | u8::from(!sees.carried.is_empty()) << 1);
            if !sees.carried.is_empty() {
                to.count(sees.carried.len());
                for before in &sees.carried {
                    to.count(before.runs);
                    to.maybe(before.keys.as_deref(), Writer::text);
                    to.0.push(u8::from(before.list) | u8::from(before.is_within) << 1);
                }
            }
        });
        rest.count(record.notes.len());
        for list in &record.notes {
            rest.count(*list_at.entry(list.as_ptr()).or_insert_with(|| {
                lists.push(list);
                lists.len() - 1
            }));
        }
    }
    let mut all_lists = Writer::default();
    all_lists.count(lists.len());
    for list in lists {
        all_lists.count(list.len());
        let mut before = 0;
        for note in list.iter() {
            let place = table.note(*note) as i64;
            all_lists.step(place - before);
            before = place;
        }
    }
    let mut to = Writer::default();
    to.number(SHARED);
    to.maker(maker);
    to.number(at_ms);
    table.write(&mut to);
    to.0.extend_from_slice(&all_lists.0);
    to.0.extend_from_slice(&rest.0);
    to.finish(RECORDS)
}

/// A file of records that is what was written under its name. Its questions and notes are only bytes until
/// [`Unread::records`] takes them in, which is most of the work of reading it.
pub struct Unread {
    /// Its name.
    pub name: String,
    /// Who made its records.
    pub maker: Maker,
    /// When they were written, as [`Record::at_ms`] says of each.
    pub at_ms: u64,
    form: Form,
    bytes: Vec<u8>,
    /// Where in the bytes it says who made it.
    at: usize,
    /// Where the outputs of each record begin in the bytes, by unit.
    made: OnceCell<HashMap<String, Vec<usize>>>,
    /// What [`Unread::all_outputs`] read.
    outputs: OnceCell<Vec<(String, BTreeMap<String, Kept>)>>,
}

/// Why a file of records is not used.
pub struct Refused {
    /// The reason.
    pub why: Error,
    /// Whether it is another thing than what was written under its name, by whichever version.
    pub is_damaged: bool,
}

impl Unread {
    /// Checks a file of records with this name.
    pub fn new(name: String, bytes: Vec<u8>) -> std::result::Result<Self, Refused> {
        match made_by(&name, &bytes) {
            Ok((maker, at_ms, form, at)) => {
                Ok(Self { name, maker, at_ms, form, bytes, at, made: OnceCell::new(), outputs: OnceCell::new() })
            }
            Err(why) => Err(Refused { why, is_damaged: !is_whole(&name, &bytes) }),
        }
    }

    /// Its records.
    pub fn records(&self, facts: &mut Facts) -> Result<Vec<Record>> {
        let mut from = Reader(&self.bytes[self.at..]);
        let records = records(&mut from, facts, &self.name, self.form).filter(|_| from.0.is_empty());
        let records = records.ok_or_else(|| Error::new("it is not written as this version says"))?;
        debug_assert!(self.says_the_same(&records), "{} has other outputs than it says at a glance", self.name);
        Ok(records)
    }

    /// Takes in its questions and notes, and checks each of its records as [`Unread::records`] does, without reading one: each is
    /// read where somebody looks at it ([`Shared::record`]), from the bytes of the file, which it keeps. A file that this refuses,
    /// that one refuses too.
    pub fn glance(self, facts: &mut Facts) -> Result<(Rc<Shared>, Vec<Glanced>)> {
        let Self { name, form, bytes, at, .. } = self;
        let glanced = glance(name, bytes, at, facts, form);
        glanced.ok_or_else(|| Error::new("it is not written as this version says"))
    }

    /// Whether [`Unread::find_made`] found the units and the outputs of these records, which are all that it has.
    fn says_the_same(&self, records: &[Record]) -> bool {
        let count: usize = self.made().values().map(Vec::len).sum();
        count == records.len() && records.iter().all(|record| self.outputs(&record.unit).contains(&record.outputs))
    }

    /// Whether the version before wrote it.
    pub fn is_of_before(&self) -> bool {
        self.form == Form::Before
    }

    /// The units of its records.
    pub fn units(&self) -> impl Iterator<Item = &String> {
        self.made().keys()
    }

    /// Whether it has a record of this unit.
    pub fn has(&self, unit: &str) -> bool {
        self.made().contains_key(unit)
    }

    /// The outputs of its records of this unit.
    pub fn outputs(&self, unit: &str) -> Vec<BTreeMap<String, Kept>> {
        let places = self.made().get(unit).into_iter().flatten();
        places.filter_map(|at| Reader(self.bytes.get(*at..)?).outputs()).collect()
    }

    /// The outputs of all its records, each with its unit. They are read once, as this can be asked round after round.
    pub fn all_outputs(&self) -> &[(String, BTreeMap<String, Kept>)] {
        let read =
            || self.units().flat_map(|unit| self.outputs(unit).into_iter().map(|one| (unit.clone(), one))).collect();
        self.outputs.get_or_init(read)
    }

    /// One that is not written as this version says has none here, and is refused where its records are taken in.
    fn made(&self) -> &HashMap<String, Vec<usize>> {
        self.made.get_or_init(|| self.find_made().unwrap_or_default())
    }

    /// Goes past all that [`records`] reads, and stops only at the unit and the outputs of each.
    fn find_made(&self) -> Option<HashMap<String, Vec<usize>>> {
        let mut from = Reader(&self.bytes[self.at..]);
        from.maker()?;
        from.number()?;
        from.pass(Reader::pass_question)?;
        from.pass(|from| {
            from.number()?;
            from.pass_answer()?;
            from.maybe(Reader::pass_answer)
        })?;
        from.pass(|from| from.pass(Reader::number))?;
        let mut made: HashMap<String, Vec<usize>> = HashMap::new();
        from.pass(|from| {
            let unit = from.string()?;
            from.maybe(Reader::bytes)?;
            from.maybe(Reader::number)?;
            from.number()?;
            from.number()?;
            if from.byte()? >= 2 {
                from.pass(Reader::number)?;
            }
            if from.byte()? != 0 {
                from.bytes()?;
            }
            from.byte()?;
            made.entry(unit).or_default().push(self.bytes.len() - from.0.len());
            from.pass(|from| {
                from.bytes()?;
                from.maybe(Reader::bytes)?;
                from.bytes()
            })?;
            if self.form == Form::This {
                from.maybe(|from| {
                    from.digest()?;
                    from.maybe(Reader::bytes)?;
                    from.byte()
                })?;
            }
            from.pass(Reader::number)
        })?;
        from.0.is_empty().then_some(made)
    }
}

/// Whether a file has what was written under this name, by whichever version.
fn is_whole(name: &str, bytes: &[u8]) -> bool {
    let end = bytes.iter().position(|byte| *byte == b'\n');
    end.is_some_and(|end| digest(&bytes[end + 1..]) == name)
}

/// Who made the records of a file with this name and when, once the file was found to be whole and of a version that this one
/// reads. Also which of these it is, and where in the bytes it says who.
fn made_by(name: &str, bytes: &[u8]) -> Result<(Maker, u64, Form, usize)> {
    let form = if is_of_before(bytes) { Form::Before } else { Form::This };
    let mut from = Reader::open(if form == Form::Before { BEFORE } else { RECORDS }, Some(name), bytes)?;
    // The version before says nothing of the rules. They were the same: `SHARED` did not go up since.
    let shared = if form == Form::Before { None } else { from.number() };
    let shared = shared.filter(|shared| !GOOD.contains(shared));
    if let Some(shared) = shared {
        return Err(Error::new(format!("version {shared} of the engine's rules made it, and this is {SHARED}")));
    }
    let at = bytes.len() - from.0.len();
    let made = from.maker().and_then(|maker| Some((maker, from.number()?)));
    let (maker, at_ms) = made.ok_or_else(|| Error::new("it is not written as this version says"))?;
    Ok((maker, at_ms, form, at))
}

fn records(from: &mut Reader, facts: &mut Facts, name: &str, form: Form) -> Option<Vec<Record>> {
    let (maker, at_ms) = (Rc::new(from.maker()?), from.number()?);
    let (_, notes) = Table::read(from, facts, form)?;
    let lists = from.all(|from| from.list(&notes))?;
    let of_file = Of { name, maker: &maker, at_ms, form, notes: &notes, lists: &lists };
    let mut place = 0;
    from.all(|from| {
        let record = of_file.record(from, place)?;
        place += 1;
        begins_with_its_unit(&record.notes[0], &record.unit, facts).then_some(record)
    })
}

/// What the records of one file have in common, as one of them is read.
struct Of<'a> {
    name: &'a str,
    maker: &'a Rc<Maker>,
    at_ms: u64,
    form: Form,
    notes: &'a [NoteNo],
    lists: &'a [Notes],
}

impl Of<'_> {
    /// The record that begins here, with this place in its file. Whether its first list begins with its unit is left to the caller
    /// ([`begins_with_its_unit`]).
    fn record(&self, from: &mut Reader, place: usize) -> Option<Record> {
        // An older engine wrote the standpoint of the asker here, which counts for nothing.
        let (unit, of, _) = (from.string()?, from.maybe(Reader::string)?, from.maybe(|from| from.one_of(self.notes))?);
        let (under, took_ms) = (from.number()?, from.number()?);
        let (ended, carries) = match from.byte()? {
            0 => (Ended::Done, false),
            1 => (Ended::Failed, false),
            2 => (Ended::Done, true),
            3 => (Ended::Failed, true),
            _ => return None,
        };
        let carried = if carries { from.all(|from| usize::try_from(from.number()?).ok())? } else { Vec::new() };
        let complete = from.complete()?;
        let observed_by = match from.byte()? {
            0 => None,
            1 => Some(Observer::Engine),
            2 => Some(Observer::PlugIn),
            3 => Some(Observer::User),
            _ => return None,
        };
        let outputs = from.outputs()?;
        let sees = |from: &mut Reader| {
            let (view, keys) = (from.digest()?, from.maybe(Reader::string)?);
            let (list, carries) = from.two_bits()?;
            let before = |from: &mut Reader| {
                let (runs, keys) = (usize::try_from(from.number()?).ok()?, from.maybe(Reader::string)?);
                let (list, is_within) = from.two_bits()?;
                Some(UsedBefore { runs, keys, list, is_within })
            };
            Some(Sees { view, keys, list, carried: if carries { from.all(before)? } else { Vec::new() } })
        };
        let sees = if self.form == Form::Before { None } else { from.maybe(sees)? };
        let notes = from.all(|from| from.one_of(self.lists))?;
        if carried.len() >= notes.len() {
            return None;
        }
        Some(Record {
            id: format!("{}:{place}", self.name),
            of,
            unit,
            maker: self.maker.clone(),
            at_ms: self.at_ms,
            under,
            took_ms,
            ended,
            complete,
            observed_by,
            outputs,
            notes,
            sees,
            carried,
        })
    }

    /// Goes past the record that begins here, as [`Of::record`] reads it, and checks all that that one checks and that its first
    /// list begins with its unit. `start` is the length of the bytes from where the offsets count.
    fn glance(&self, from: &mut Reader, start: usize, facts: &Facts, place: usize) -> Option<Glanced> {
        let at = start - from.0.len();
        let (unit, of) = (from.string()?, from.maybe(Reader::string)?);
        from.maybe(|from| from.one_of(self.notes))?;
        from.number()?;
        from.number()?;
        let (done, carries) = match from.byte()? {
            0 => (true, false),
            1 => (false, false),
            2 => (true, true),
            3 => (false, true),
            _ => return None,
        };
        let mut carried = 0;
        if carries {
            carried = from.count()?;
            for _ in 0..carried {
                usize::try_from(from.number()?).ok()?;
            }
        }
        from.complete()?;
        if from.byte()? > 3 {
            return None;
        }
        let outputs = start - from.0.len();
        // A file that this engine wrote has the outputs of each record in the order of their names, each name once. Where one is not
        // so, its outputs at a glance are not in the order in which the record has them once it is read, and it is read at once.
        let (mut last, mut at_once) = (None, false);
        from.pass(|from| {
            let name = from.text()?;
            at_once |= last.is_some_and(|last| last >= name);
            last = Some(name);
            from.maybe(Reader::text)?;
            from.text()
        })?;
        if self.form == Form::This {
            from.maybe(|from| {
                from.digest()?;
                from.maybe(Reader::text)?;
                if from.two_bits()?.1 {
                    from.pass(|from| {
                        from.number()?;
                        from.maybe(Reader::text)?;
                        from.two_bits()
                    })?;
                }
                Some(())
            })?;
        }
        let lists = start - from.0.len();
        let count = from.count()?;
        let mut first = None;
        for _ in 0..count {
            let list = self.lists.get(usize::try_from(from.number()?).ok()?)?;
            first.get_or_insert(list);
        }
        if carried >= count || !begins_with_its_unit(first?, &unit, facts) {
            return None;
        }
        Some(Glanced { unit, of, at_once, glance: Glance { place, at, outputs, lists, done } })
    }
}

/// Whether a list begins with the questions whether this unit may be kept and what it asks, as the first list of each record does.
fn begins_with_its_unit(first: &Notes, unit: &str, facts: &Facts) -> bool {
    let mut first = first.iter().map(|note| facts.question(*note));
    matches!(first.next(), Some(Question::MayKeep(one)) if one == unit)
        && matches!(first.next(), Some(Question::Asks(one)) if one == unit)
}

/// What the records of a file share, once its questions and notes are taken in: who made them, when, the lists of the file, and
/// the bytes of the records. Each record is read from these where it is looked at first ([`Shared::record`]): most of the work of
/// a file is in its records, and a decision looks at the newest of each unit alone.
pub struct Shared {
    /// The name of the file.
    pub name: String,
    maker: Rc<Maker>,
    /// When its records were written.
    pub at_ms: u64,
    form: Form,
    notes: Vec<NoteNo>,
    lists: Vec<Notes>,
    /// The bytes of the file, where each record is read from.
    bytes: Vec<u8>,
}

/// Where a record lies in its file ([`Shared`]), with what is known of it before it is read.
#[derive(Clone, Copy, Debug)]
pub struct Glance {
    /// Its place among the records of the file.
    pub place: usize,
    at: usize,
    /// Where its outputs begin.
    outputs: usize,
    /// Where the places of its lists begin.
    lists: usize,
    /// Whether the unit ended well.
    pub done: bool,
}

/// A record that was gone past and checked as it is read ([`Unread::glance`]): its unit, the record whose run it states anew where
/// it does, and where it lies.
pub struct Glanced {
    /// Its unit.
    pub unit: String,
    /// [`Record::of`].
    pub of: Option<String>,
    /// Whether it has to be read at once: its file has its outputs otherwise than [`Shared::outputs_of`] can give them as the
    /// record has them.
    pub at_once: bool,
    /// Where it lies.
    pub glance: Glance,
}

impl Shared {
    /// The record that lies there. `None` only where it is not written as [`Unread::glance`] found it, which nothing can make so
    /// but a fault of this engine.
    pub fn record(&self, glance: &Glance) -> Option<Record> {
        let of = Of {
            name: &self.name,
            maker: &self.maker,
            at_ms: self.at_ms,
            form: self.form,
            notes: &self.notes,
            lists: &self.lists,
        };
        of.record(&mut Reader(self.bytes.get(glance.at..)?), glance.place)
    }

    /// Who made its records, as each of them says once it is read.
    pub fn maker(&self) -> &Rc<Maker> {
        &self.maker
    }

    /// The lists of the record that lies there, as [`Record::notes`] has them once it is read: the same ones.
    pub fn lists_of(&self, glance: &Glance) -> impl Iterator<Item = &Notes> {
        let mut from = Reader(self.bytes.get(glance.lists..).unwrap_or_default());
        let count = from.count().unwrap_or_default();
        (0..count).map_while(move |_| self.lists.get(usize::try_from(from.number()?).ok()?))
    }

    /// The outputs of the record that lies there in the order of their names, as [`Record::outputs`] has them once it is read
    /// where [`Glanced::at_once`] is not so: the place and the path below it where it is at a path ([`parts`]), and the content.
    pub fn outputs_of(&self, glance: &Glance) -> impl Iterator<Item = (Option<(&str, &str)>, &str)> {
        let mut from = Reader(self.bytes.get(glance.outputs..).unwrap_or_default());
        let count = from.count().unwrap_or_default();
        (0..count).map_while(move |_| {
            from.text()?;
            let path = from.maybe(Reader::text)?;
            Some((path.map(parts), from.text()?))
        })
    }
}

/// The place and the path below it of the text of a path in a file, as [`read`] makes them, which a [`Below`] of them has.
pub fn parts(written: &str) -> (&str, &str) {
    written.split_once('\0').unwrap_or((ROOT, written))
}

/// The text of the path of an output in a file ([`parts`]).
#[cfg(test)]
pub(crate) fn written_below(below: &Below) -> std::borrow::Cow<'_, str> {
    if below.place == ROOT { below.path.as_str().into() } else { written(below).into() }
}

/// Takes in the questions and notes of a file whose maker is said at `at`, and goes past its records ([`Of::glance`]). Where each
/// record lies counts from the start of the bytes, which are kept as they are.
fn glance(
    name: String,
    bytes: Vec<u8>,
    at: usize,
    facts: &mut Facts,
    form: Form,
) -> Option<(Rc<Shared>, Vec<Glanced>)> {
    let (maker, at_ms, notes, lists, glanced) = {
        let mut from = Reader(bytes.get(at..)?);
        let (maker, at_ms) = (Rc::new(from.maker()?), from.number()?);
        let (_, notes) = Table::read(&mut from, facts, form)?;
        let lists = from.all(|from| from.list(&notes))?;
        let of_file = Of { name: &name, maker: &maker, at_ms, form, notes: &notes, lists: &lists };
        let count = from.count()?;
        let mut glanced = Vec::with_capacity(count);
        for place in 0..count {
            glanced.push(of_file.glance(&mut from, bytes.len(), facts, place)?);
        }
        if !from.0.is_empty() {
            return None;
        }
        (maker, at_ms, notes, lists, glanced)
    };
    Some((Rc::new(Shared { name, maker, at_ms, form, notes, lists, bytes }), glanced))
}

/// These lists as a file, with its name. Each comes after those that it names here, and names any other by its digest.
pub fn write_views(facts: &Facts, views: &Views, which: &[ViewNo]) -> (String, Vec<u8>) {
    let notes = which.iter().flat_map(|view| views.items(*view)).filter_map(|item| match item {
        Item::Note(note) => Some(*note),
        Item::View(_) => None,
    });
    let mut table = Table::new(facts, notes);
    let mut place_of: Map<ViewNo, usize> = Map::default();
    let mut rest = Writer::default();
    rest.count(which.len());
    for (place, view) in which.iter().enumerate() {
        rest.0.extend(views.digest(*view));
        let items = views.items(*view);
        rest.count(items.len());
        for item in items {
            match item {
                Item::Note(note) => {
                    rest.0.push(0);
                    rest.count(table.note(*note));
                }
                Item::View(view) => match place_of.get(view) {
                    Some(place) => {
                        rest.0.push(1);
                        rest.count(*place);
                    }
                    None => {
                        rest.0.push(2);
                        rest.0.extend(views.digest(*view));
                    }
                },
            }
        }
        place_of.insert(*view, place);
    }
    let mut to = Writer::default();
    table.write(&mut to);
    to.0.extend_from_slice(&rest.0);
    to.finish(VIEWS)
}

/// Reads a file of lists with this name.
pub fn read_views(facts: &mut Facts, name: &str, bytes: &[u8]) -> Result<Vec<Written>> {
    let mut from = Reader::open(VIEWS, Some(name), bytes)?;
    let mut read = || {
        let (_, notes) = Table::read(&mut from, facts, Form::This)?;
        let mut digests: Vec<Digest> = Vec::new();
        let all = from.all(|from| {
            let digest = from.digest()?;
            let items = from.all(|from| {
                Some(match from.byte()? {
                    0 => WrittenItem::Note(from.one_of(&notes)?),
                    1 => WrittenItem::View(from.one_of(&digests)?),
                    2 => WrittenItem::View(from.digest()?),
                    _ => return None,
                })
            })?;
            digests.push(digest);
            Some(Written { digest, items })
        })?;
        from.0.is_empty().then_some(all)
    };
    read().ok_or_else(|| Error::new("it is not written as this version says"))
}

/// A file of lists that is what was written under its name, and written as this version says ([`read_views`]). What it has is only
/// bytes until a list of it is asked for: a store has the lists of all results, and a run needs few of them.
pub struct UnreadViews {
    bytes: Vec<u8>,
    /// Where each question begins in the bytes, and the number of each that was read.
    questions: Vec<(usize, Option<QuestionNo>)>,
    /// The same of each note.
    notes: Vec<(usize, Option<NoteNo>)>,
    /// Each list, and where its entries begin.
    lists: Vec<(Digest, usize)>,
}

/// What [`UnreadViews::items`] reads was read once by [`UnreadViews::new`].
const CHECKED: &str = "the file was checked";

impl UnreadViews {
    /// Checks a file of lists with this name, all of it: it is refused for the same reasons as by [`read_views`].
    pub fn new(name: &str, bytes: Vec<u8>) -> Result<Self> {
        let mut from = Reader::open(VIEWS, Some(name), &bytes)?;
        let at = |from: &Reader| bytes.len() - from.0.len();
        let mut read = || {
            let questions = from.all(|from| {
                let at = at(from);
                from.question(Form::This).map(|_| (at, None))
            })?;
            let notes = from.all(|from| {
                let at = at(from);
                from.one_of(&questions)?;
                from.answer()?;
                from.maybe(Reader::answer)?;
                Some((at, None))
            })?;
            let mut before = 0;
            let lists = from.all(|from| {
                let list = (from.digest()?, at(from));
                from.pass(|from| match from.byte()? {
                    0 => from.one_of(&notes).map(|_| ()),
                    1 => (from.number()? < before).then_some(()),
                    2 => from.digest().map(|_| ()),
                    _ => None,
                })?;
                before += 1;
                Some(list)
            })?;
            from.0.is_empty().then_some((questions, notes, lists))
        };
        let (questions, notes, lists) = read().ok_or_else(|| Error::new("it is not written as this version says"))?;
        Ok(Self { bytes, questions, notes, lists })
    }

    /// The digest of each list in it.
    pub fn digests(&self) -> impl Iterator<Item = &Digest> {
        self.lists.iter().map(|(digest, _)| digest)
    }

    /// What is in the list at this place among [`UnreadViews::digests`]. Of the questions and notes of the file only those of this
    /// list are taken in.
    pub fn items(&mut self, facts: &mut Facts, list: usize) -> Vec<WrittenItem> {
        let Self { bytes, questions, notes, lists } = self;
        let mut from = Reader(&bytes[lists[list].1..]);
        let place = |from: &mut Reader| from.number().and_then(|place| usize::try_from(place).ok()).expect(CHECKED);
        let mut note = |at: usize| {
            let (begins, known) = notes[at];
            if let Some(known) = known {
                return known;
            }
            let mut from = Reader(&bytes[begins..]);
            let (begins, question) = &mut questions[place(&mut from)];
            let read = || Reader(&bytes[*begins..]).question_no(facts, Form::This).expect(CHECKED);
            let question = *question.get_or_insert_with(read);
            let read = from.note_no(facts, question).expect(CHECKED);
            notes[at].1 = Some(read);
            read
        };
        let items = from.all(|from| {
            Some(match from.byte()? {
                0 => WrittenItem::Note(note(place(from))),
                1 => WrittenItem::View(lists[place(from)].0),
                _ => WrittenItem::View(from.digest()?),
            })
        });
        items.expect(CHECKED)
    }
}

/// The start of a file that counts for one version of a plug-in and of the engine alone.
fn only_for(maker: &Maker) -> Writer {
    let mut to = Writer::default();
    to.number(SHARED);
    to.maker(&Maker { by: BTreeMap::new(), ..maker.clone() });
    to
}

/// Whether a file starts as [`only_for`] writes it.
fn is_only_for(from: &mut Reader, maker: &Maker) -> Option<bool> {
    let (shared, of) = (from.number()?, from.maker()?);
    Some(shared == SHARED && (&of.plugin, &of.version) == (&maker.plugin, &maker.version))
}

/// For records of runs, by their names, the list at which each was found to hold too.
pub type Keeps = HashMap<String, Digest>;

/// These as a file.
pub fn write_keeps(maker: &Maker, keeps: &Keeps) -> Vec<u8> {
    write_of_records(maker, KEEPS, keeps, |to, view| to.0.extend(view))
}

/// Reads a file of [`write_keeps`]. That of another version is as none.
pub fn read_keeps(maker: &Maker, bytes: &[u8]) -> Result<Keeps> {
    read_of_records(maker, KEEPS, bytes, |from| from.digest())
}

/// For records of runs, by their names, the list at which each was found last not to hold, and the one of [`Keeps`] that it was
/// compared from then, where it had one.
pub type Refusals = HashMap<String, (Digest, Option<Digest>)>;

/// These as a file.
pub fn write_refused(maker: &Maker, refused: &Refusals) -> Vec<u8> {
    write_of_records(maker, REFUSED, refused, |to: &mut Writer, (now, kept): &(Digest, Option<Digest>)| {
        to.0.extend(now);
        to.maybe(kept.as_ref(), |to, kept| to.0.extend(kept));
    })
}

/// Reads a file of [`write_refused`]. That of another version is as none.
pub fn read_refused(maker: &Maker, bytes: &[u8]) -> Result<Refusals> {
    read_of_records(maker, REFUSED, bytes, |from| Some((from.digest()?, from.maybe(|from| from.digest())?)))
}

/// Something of each of these records, by their names, as a file of this format.
fn write_of_records<T>(
    maker: &Maker,
    format: &str,
    all: &HashMap<String, T>,
    mut write: impl FnMut(&mut Writer, &T),
) -> Vec<u8> {
    let mut order: Vec<_> = all.iter().collect();
    order.sort_unstable_by_key(|(record, _)| *record);
    let mut to = only_for(maker);
    to.count(order.len());
    let mut before = "";
    for (record, value) in order {
        // Records of one file have one start, and stand together.
        let same = record.bytes().zip(before.bytes()).take_while(|(one, other)| one == other).count();
        let same = (0..=same).rev().find(|at| record.is_char_boundary(*at)).unwrap_or_default();
        to.count(same);
        to.text(&record[same..]);
        write(&mut to, value);
        before = record;
    }
    to.finish(format).1
}

/// Reads a file of [`write_of_records`]. That of another version is as none.
fn read_of_records<'a, T>(
    maker: &Maker,
    format: &str,
    bytes: &'a [u8],
    mut read: impl FnMut(&mut Reader<'a>) -> Option<T>,
) -> Result<HashMap<String, T>> {
    let mut from = Reader::open(format, None, bytes)?;
    let mut read_all = || {
        if !is_only_for(&mut from, maker)? {
            return Some(HashMap::new());
        }
        let mut before = String::new();
        let all = from.all(|from| {
            let same = usize::try_from(from.number()?).ok()?;
            before = format!("{}{}", before.get(..same)?, from.text()?);
            Some((before.clone(), read(from)?))
        })?;
        from.0.is_empty().then(|| all.into_iter().collect())
    };
    read_all().ok_or_else(|| Error::new("it is not written as this version says"))
}

/// The digests of all lists that a file of [`write_keeps`] names, whatever version it is for.
pub fn views_of_keeps(bytes: &[u8]) -> Result<Vec<Digest>> {
    let mut from = Reader::open(KEEPS, None, bytes)?;
    let mut read = || {
        from.number()?;
        from.maker()?;
        from.all(|from| {
            from.number()?;
            from.text()?;
            from.digest()
        })
    };
    read().ok_or_else(|| Error::new("it is not written as this version says"))
}

/// Under which keys two answers to one question give something else, by the plug-in.
pub type Differs = Vec<(Pair, Rc<Vec<Group>>)>;

/// These as a file.
pub fn write_differs(facts: &Facts, maker: &Maker, differs: &Differs) -> Vec<u8> {
    let mut table = Table::new(facts, differs.iter().flat_map(|((then, now), _)| [*then, *now]).flatten());
    let mut to = only_for(maker);
    table.write(&mut to);
    to.count(differs.len());
    for ((then, now), groups) in differs {
        for side in [then, now] {
            to.maybe(*side, |to, note| to.count(table.note(note)));
        }
        to.count(groups.len());
        for (kinds, names) in groups.iter() {
            to.words(kinds);
            to.words(names);
        }
    }
    to.finish(DIFFERS).1
}

/// Reads a file of [`write_differs`]. That of another version is as none.
pub fn read_differs(facts: &mut Facts, maker: &Maker, bytes: &[u8]) -> Result<Differs> {
    let mut from = Reader::open(DIFFERS, None, bytes)?;
    let mut read = || {
        if !is_only_for(&mut from, maker)? {
            return Some(Differs::new());
        }
        let (_, notes) = Table::read(&mut from, facts, Form::This)?;
        let all = from.all(|from| {
            let mut side = || from.maybe(|from| from.one_of(&notes));
            let pair = (side()?, side()?);
            let groups = from.all(|from| Some((from.words()?, from.words()?)))?;
            Some((pair, Rc::new(groups)))
        })?;
        from.0.is_empty().then_some(all)
    };
    read().ok_or_else(|| Error::new("it is not written as this version says"))
}

/// These layers as a file, with the abilities of who gave them ([`ABILITIES`]) and nothing else of what the caller says of itself.
pub fn write_layers(facts: &Facts, maker: &Maker, askers: &[Rc<String>], layers: &Map<Key, Layer>) -> Vec<u8> {
    let mut table = Table::new(facts, layers.values().flat_map(|layer| layer.notes.iter().copied()));
    let mut rest = Writer::default();
    let mut order: Vec<(&Key, &Layer)> = layers.iter().collect();
    order.sort_by_key(|(key, _)| **key);
    rest.count(order.len());
    for ((asker, question), Layer { found, notes }) in order {
        rest.maybe(asker.map(|asker| &askers[asker as usize]), |to, asker| to.text(asker));
        rest.count(table.question(*question));
        rest.answer(&found.answer);
        rest.0.push(u8::from(found.by_asker));
        rest.maybe(found.back.as_ref(), |to, back| match back {
            Back::Value(value) => {
                to.0.push(0);
                to.text(&value.to_string());
            }
            Back::File(content) => {
                to.0.push(1);
                to.text(content);
            }
        });
        rest.count(notes.len());
        notes.iter().for_each(|note| rest.count(table.note(*note)));
    }
    let mut to = Writer::default();
    let mut maker = maker.clone();
    maker.by.retain(|name, _| name == ABILITIES);
    to.maker(&maker);
    table.write(&mut to);
    to.0.extend_from_slice(&rest.0);
    to.finish(LAYERS).1
}

/// Reads a file of layers, with the abilities of who gave them. Those of another plug-in, or of another version of it, are none.
pub fn read_layers(
    facts: &mut Facts,
    maker: &Maker,
    asker_no: impl FnMut(String) -> u32,
    bytes: &[u8],
) -> Result<(String, Map<Key, Layer>)> {
    let mut from = Reader::open(LAYERS, None, bytes)?;
    let wrong = || Error::new("it is not written as this version says");
    let mut of = from.maker().ok_or_else(wrong)?;
    if (&of.plugin, &of.version) != (&maker.plugin, &maker.version) {
        return Ok(Default::default());
    }
    let layers = layers(&mut from, facts, asker_no).filter(|_| from.0.is_empty()).ok_or_else(wrong)?;
    Ok((of.by.remove(ABILITIES).unwrap_or_default(), layers))
}

/// The contents of all files that a file of layers names as values, whatever plug-in made it.
pub fn values_of_layers(facts: &mut Facts, bytes: &[u8]) -> Result<Vec<String>> {
    let mut from = Reader::open(LAYERS, None, bytes)?;
    let mut askers = 0;
    let asker_no = |_| {
        askers += 1;
        askers
    };
    let layers = from.maker().and_then(|_| layers(&mut from, facts, asker_no)).filter(|_| from.0.is_empty());
    let layers = layers.ok_or_else(|| Error::new("it is not written as this version says"))?;
    let files = layers.into_values().filter_map(|layer| match layer.found.back {
        Some(Back::File(content)) => Some(content),
        _ => None,
    });
    Ok(files.collect())
}

fn layers(from: &mut Reader, facts: &mut Facts, mut asker_no: impl FnMut(String) -> u32) -> Option<Map<Key, Layer>> {
    let (questions, notes) = Table::read(from, facts, Form::This)?;
    let layers = from.all(|from| {
        let asker = from.maybe(Reader::string)?.map(&mut asker_no);
        let question = from.one_of(&questions)?;
        let answer = from.answer()?;
        let by_asker = match from.byte()? {
            0 => false,
            1 => true,
            _ => return None,
        };
        let back = from.maybe(|from| {
            Some(match from.byte()? {
                0 => Back::Value(Rc::new(serde_json::from_str(from.text()?).ok()?)),
                1 => Back::File(from.string()?),
                _ => return None,
            })
        })?;
        let notes = from.all(|from| from.one_of(&notes))?;
        let under = Some(notes.iter().map(|note| facts.notes.get(*note).question).collect());
        Some(((asker, question), Layer { found: Found { answer, by_asker, back, under }, notes }))
    })?;
    Some(layers.into_iter().collect())
}

/// What stays of results whose records are gone, by unit, as a file.
pub fn write_left(left: &BTreeMap<String, Vec<Had>>) -> Vec<u8> {
    let mut makers: Vec<&Maker> = Vec::new();
    let mut place_of: HashMap<&Maker, usize> = HashMap::new();
    for maker in left.values().flatten().filter_map(|had| had.maker.as_deref()) {
        place_of.entry(maker).or_insert_with(|| {
            makers.push(maker);
            makers.len() - 1
        });
    }
    let mut to = Writer::default();
    to.count(makers.len());
    makers.iter().for_each(|maker| to.maker(maker));
    to.count(left.len());
    for (unit, all) in left {
        to.text(unit);
        to.count(all.len());
        for had in all {
            to.maybe(had.maker.as_deref(), |to, maker| to.count(place_of[maker]));
            to.number(had.at_ms);
            to.maybe(had.outputs.as_ref(), |to, outputs| to.outputs(outputs));
        }
    }
    to.finish(LEFT).1
}

/// Reads a file of [`write_left`].
pub fn read_left(bytes: &[u8]) -> Result<HashMap<String, Vec<Had>>> {
    let mut from = Reader::open(LEFT, None, bytes)?;
    let mut read = || {
        let makers = from.all(|from| from.maker().map(Rc::new))?;
        let all = from.all(|from| {
            let unit = from.string()?;
            let had = |from: &mut Reader| {
                Some(Had {
                    maker: from.maybe(|from| from.one_of(&makers))?,
                    at_ms: from.number()?,
                    outputs: from.maybe(Reader::outputs)?,
                })
            };
            Some((unit, from.all(had)?))
        })?;
        from.0.is_empty().then(|| all.into_iter().collect())
    };
    read().ok_or_else(|| Error::new("it is not written as this version says"))
}

/// These stamps as a file of this user ([`crate::world::user`]).
pub fn write_stamps(stamps: &Stamps, user: &str) -> Vec<u8> {
    let mut to = Writer::default();
    to.text(user);
    to.text(&stamps.whose);
    to.count(stamps.files.len());
    // They come in no order: a reader puts them into a map again, and to sort many paths takes longer than all the rest.
    for (path, Known { stamp, content, may, links }) in &stamps.files {
        write_stamp(&mut to, path, stamp);
        to.maybe(content.as_ref(), |to, content| to.text(content));
        to.0.push(*may);
        to.number(*links);
    }
    to.count(stamps.once.len());
    for (path, ReadOnce { stamp, content, at }) in &stamps.once {
        write_stamp(&mut to, path, stamp);
        to.text(content);
        to.number(*at);
    }
    to.finish(STAMPS).1
}

fn write_stamp(to: &mut Writer, path: &Path, stamp: &Stamp) {
    to.bytes(path.as_os_str().as_bytes());
    write_numbers(to, stamp);
}

fn write_numbers(to: &mut Writer, stamp: &Stamp) {
    for number in [stamp.file.0, stamp.file.1, stamp.size, u64::from(stamp.mode)] {
        to.number(number);
    }
    for number in [stamp.changed.0, stamp.changed.1, stamp.modified.0, stamp.modified.1] {
        to.number(number.cast_unsigned());
    }
}

/// Reads a file of stamps. Only this version is read: two older layouts had one name, so a file of any older version is
/// refused, and the store takes it as none (each file is read once more). So it does with what another user found: a digest says
/// that somebody could read the file, its stamp is the same for each user, and this one may not be let to read it.
pub fn read_stamps(bytes: &[u8], user: &str) -> Result<Stamps> {
    let mut from = Reader::open(STAMPS, None, bytes)?;
    let of = from.string();
    if of.as_ref().is_some_and(|of| of.is_empty() || of != user) {
        return Ok(Stamps::default());
    }
    let whose = of.and_then(|_| from.string());
    let files = from.all(|from| {
        let (path, stamp) = read_stamp(from)?;
        let (content, may, links) = (from.maybe(Reader::string)?, from.byte()?, from.number()?);
        Some((path, Known { stamp, content, may, links }))
    });
    let once = from.all(|from| {
        let (path, stamp) = read_stamp(from)?;
        Some((path, ReadOnce { stamp, content: from.string()?, at: from.number()? }))
    });
    let stamps = whose.zip(files).zip(once).filter(|_| from.0.is_empty());
    let ((whose, files), once) = stamps.ok_or_else(|| Error::new("it is not written as this version says"))?;
    Ok(Stamps { files: files.into_iter().collect(), whose, once: once.into_iter().collect() })
}

fn read_stamp(from: &mut Reader) -> Option<(PathBuf, Stamp)> {
    let path = PathBuf::from(OsString::from_vec(from.bytes()?.to_vec()));
    Some((path, read_numbers(from)?))
}

fn read_numbers(from: &mut Reader) -> Option<Stamp> {
    let file = (from.number()?, from.number()?);
    let (size, mode) = (from.number()?, u32::try_from(from.number()?).ok()?);
    let mut time = || Some((from.number()?.cast_signed(), from.number()?.cast_signed()));
    let (changed, modified) = (time()?, time()?);
    Some(Stamp { file, size, mode, changed, modified })
}

/// One part of the file `sound`: objects that were found to have the bytes of their digest, each with the stamp that it had then.
pub fn write_sound<'f>(found: impl IntoIterator<Item = (&'f Digest, &'f Stamp)>) -> Vec<u8> {
    let mut to = Writer::default();
    for (object, stamp) in found {
        to.0.extend(object);
        write_numbers(&mut to, stamp);
    }
    let first = format!("{SOUND} {} {}\n", digest(&to.0), to.0.len());
    [first.into_bytes(), to.0].concat()
}

/// What the parts of the file `sound` say, the last one that names an object. With it, whether the file is better written anew: most
/// of it is said again later, or a part is not as it was written, as where a process was killed, and nothing after it is read.
pub fn read_sound(mut bytes: &[u8]) -> (HashMap<Digest, Stamp>, bool) {
    let (mut found, mut count) = (HashMap::new(), 0);
    while !bytes.is_empty() {
        let Some(part) = read_part(&mut bytes) else { return (found, true) };
        count += part.len();
        found.extend(part);
    }
    let is_mostly_old = count > 2 * found.len() + 1000;
    (found, is_mostly_old)
}

/// Takes the first part off these.
fn read_part(bytes: &mut &[u8]) -> Option<Vec<(Digest, Stamp)>> {
    let end = bytes.iter().position(|byte| *byte == b'\n')?;
    let first = std::str::from_utf8(&bytes[..end]).ok()?;
    let (name, size) = first.strip_prefix(SOUND)?.strip_prefix(' ')?.split_once(' ')?;
    let (body, rest) = bytes[end + 1..].split_at_checked(size.parse().ok()?)?;
    if name != digest(body) {
        return None;
    }
    let (mut from, mut all) = (Reader(body), Vec::new());
    while !from.0.is_empty() {
        all.push((from.digest()?, read_numbers(&mut from)?));
    }
    *bytes = rest;
    Some(all)
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Stamps in one of the older layouts: "2" (files), "3" with the files read once, "3" with the links of each file.
    fn write_older(stamps: &Stamps, version: &str, with_once: bool, with_links: bool) -> Vec<u8> {
        let mut to = Writer::default();
        to.text(&stamps.whose);
        to.count(stamps.files.len());
        for (path, Known { stamp, content, may, links }) in &stamps.files {
            write_stamp(&mut to, path, stamp);
            to.maybe(content.as_ref(), |to, content| to.text(content));
            to.0.push(*may);
            if with_links {
                to.number(*links);
            }
        }
        if with_once {
            to.count(stamps.once.len());
            for (path, ReadOnce { stamp, content, at }) in &stamps.once {
                write_stamp(&mut to, path, stamp);
                to.text(content);
                to.number(*at);
            }
        }
        to.finish(version).1
    }

    /// A process can be killed while it adds a part. What is before that one counts, and nothing after it.
    #[test]
    fn of_a_file_of_sound_objects_the_last_word_on_each_counts_up_to_a_part_that_is_damaged() {
        let stamp = |size| Stamp { file: (1, 2), size, mode: 0o100_444, changed: (-4, 5), modified: (6, 7) };
        let part = |of: &[(u8, u64)]| {
            let all: Vec<_> = of.iter().map(|(object, size)| ([*object; 32], stamp(*size))).collect();
            write_sound(all.iter().map(|(object, stamp)| (object, stamp)))
        };
        let (first, second) = (part(&[(1, 10), (2, 20)]), part(&[(2, 21), (3, 30)]));
        let all = |of: &[(u8, u64)]| of.iter().map(|(object, size)| ([*object; 32], stamp(*size))).collect();
        let whole = [first.clone(), second.clone()].concat();
        assert_eq!(read_sound(&whole), (all(&[(1, 10), (2, 21), (3, 30)]), false));
        assert_eq!(read_sound(&[]), (all(&[]), false));
        for end in first.len() + 1..whole.len() {
            assert_eq!(read_sound(&whole[..end]), (all(&[(1, 10), (2, 20)]), true), "cut at {end}");
        }
        for at in 0..first.len() {
            let mut damaged = whole.clone();
            damaged[at] ^= 1;
            assert_eq!(read_sound(&damaged), (all(&[]), true), "another byte at {at}");
        }
        let often: Vec<u8> = (0..1003).flat_map(|size| part(&[(1, size)])).collect();
        assert_eq!(read_sound(&often), (all(&[(1, 1002)]), true), "most of it is said again later");
    }

    #[test]
    fn stamps_of_an_older_version_are_refused_whatever_their_layout() {
        let stamp = Stamp { file: (1, 2), size: 3, mode: 0o100_444, changed: (4, 5), modified: (6, 7) };
        let known = Known { stamp, content: Some("file 00".to_owned()), may: 1, links: 9 };
        let once = ReadOnce { stamp, content: "file 01".to_owned(), at: 8 };
        let stamps = Stamps {
            files: [(PathBuf::from("/a"), known)].into(),
            whose: "me".to_owned(),
            once: [(PathBuf::from("/b"), once)].into(),
        };
        let older = [
            ("incremental stamps 2", false, false),
            ("incremental stamps 3", true, false),
            ("incremental stamps 3", false, true),
            ("incremental stamps 4", true, true),
        ];
        for (version, with_once, with_links) in older {
            let bytes = write_older(&stamps, version, with_once, with_links);
            assert!(read_stamps(&bytes, "me").is_err(), "{version}, once {with_once}, links {with_links} was read");
        }
        assert_eq!(read_stamps(&write_stamps(&stamps, "me"), "me").unwrap(), stamps);
        for (of, user) in [("me", "another"), ("me", ""), ("", "me"), ("", "")] {
            let read = read_stamps(&write_stamps(&stamps, of), user).unwrap();
            assert_eq!(read, Stamps::default(), "what {of:?} found, for {user:?}");
        }
    }
}
