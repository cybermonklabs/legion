//! The files that the engine writes for itself: records, layers and stamps.
//!
//! The first line has the format and the SHA-256 of all that follows. Then come numbers, seven bits to a byte with the
//! lowest first, and texts, each after its length. A file with anything wrong in it is refused whole.

use crate::facts::{AnswerParts, Facts, Map, Note, NoteNo, NoteParts, Notes, QuestionNo};
use crate::hidden::{is_hidden, name_of};
use crate::message::{Answer, Complete, Ended, Group, Kept, Observer, Question, QuestionParts};
use crate::place::{Below, ROOT};
use crate::reason::{Gap, Missing};
use crate::store::{Maker, Record, Sees};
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
const DIFFERS: &str = "incremental differs 3";
const LAYERS: &str = "incremental layers 7";
const STAMPS: &str = "incremental stamps 3";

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
        let Some((kind, first, second)) = question.parts() else { return };
        self.0.push(kind);
        self.bytes(first);
        self.bytes(second);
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
            let (name, path, content) = (from.string()?, from.maybe(Reader::text)?, from.string()?);
            Some((name, if let Some(path) = path { Kept::Path(read(path), content) } else { Kept::Text(content) }))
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

    /// What this reads, or nothing where that is `None`: then the same bytes come next as before.
    fn if_known<T>(&mut self, read: impl FnOnce(&mut Self) -> Option<T>) -> Option<T> {
        let mut from = Reader(self.0);
        let known = read(&mut from)?;
        *self = from;
        Some(known)
    }

    /// The parts of the question that comes next ([`Question::parts`]). No question has those that are read of one with a list. `None`
    /// for what the version before wrote, as that has other numbers for some kinds.
    fn question_parts(&mut self, form: Form) -> Option<QuestionParts<'a>> {
        let kind = self.byte().filter(|_| form == Form::This)?;
        Some((kind, self.bytes()?, self.bytes()?))
    }

    fn answer_parts(&mut self) -> Option<AnswerParts<'a>> {
        let kind = self.byte()?;
        Some((kind, if kind == 2 { self.bytes()? } else { &[] }))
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
            13 if first.is_empty() => Question::Made(()),
            14 => Question::Host(first),
            15 => Question::Accepted(first),
            17 if first.is_empty() => Question::Variables(()),
            18 if first.is_empty() => Question::Arguments(()),
            19 => Question::Place(first),
            20 => Question::Load(first),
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
            to.maybe(note.for_all.as_ref(), Writer::answer);
        }
    }

    fn read(from: &mut Reader, facts: &mut Facts, form: Form) -> Option<(Vec<QuestionNo>, Vec<NoteNo>)> {
        facts.questions.reserve(from.ahead()?);
        // Most of what a file has is in others too. So it is looked for by its bytes first, and becomes texts only where it is new.
        let questions = from.all(|from| {
            let known = from.if_known(|from| facts.known_question(from.question_parts(form)?));
            known.or_else(|| from.question(form).map(|one| facts.questions.number(one)))
        })?;
        facts.notes.reserve(from.ahead()?);
        let notes = from.all(|from| {
            let question = from.one_of(&questions)?;
            let known = from.if_known(|from| {
                let (answer, for_all) = (from.answer_parts()?, from.maybe(Reader::answer_parts)?);
                facts.known_note(&NoteParts { question, answer, for_all })
            });
            known.or_else(|| {
                let note = Note { question, answer: from.answer()?, for_all: from.maybe(Reader::answer)? };
                Some(facts.notes.number(note))
            })
        })?;
        Some((questions, notes))
    }
}

/// These records as a file, with its name.
pub fn write_records(facts: &Facts, maker: &Maker, at_ms: u64, records: &[Record]) -> (String, Vec<u8>) {
    let all =
        records.iter().flat_map(|record| record.notes.iter().flat_map(|list| list.iter()).chain(&record.standpoint));
    let mut table = Table::new(facts, all.copied());
    let mut lists: Vec<&Notes> = Vec::new();
    let mut list_at: HashMap<*const NoteNo, usize> = HashMap::new();
    let mut rest = Writer::default();
    rest.count(records.len());
    for record in records {
        rest.text(&record.unit);
        rest.maybe(record.of.as_deref(), Writer::text);
        rest.maybe(record.standpoint, |to, note| to.count(table.note(note)));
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
        rest.count(record.outputs.len());
        for (name, kept) in &record.outputs {
            rest.text(name);
            let (path, content) = match kept {
                Kept::Path(path, content) => (Some(path), content),
                Kept::Text(text) => (None, text),
            };
            rest.maybe(path, |to, path| to.text(&written(path)));
            rest.text(content);
        }
        rest.maybe(record.sees.as_ref(), |to, sees| {
            to.0.extend(sees.view);
            to.maybe(sees.keys.as_deref(), Writer::text);
            to.0.push(u8::from(sees.list));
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
    let mut place = 0;
    from.all(|from| {
        let id = format!("{name}:{place}");
        place += 1;
        let (unit, of) = (from.string()?, from.maybe(Reader::string)?);
        let standpoint = from.maybe(|from| from.one_of(&notes))?;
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
            let list = match from.byte()? {
                0 => false,
                1 => true,
                _ => return None,
            };
            Some(Sees { view, keys, list })
        };
        let sees = if form == Form::Before { None } else { from.maybe(sees)? };
        let notes = from.all(|from| from.one_of(&lists))?;
        if carried.len() >= notes.len() {
            return None;
        }
        let mut first = notes.first()?.iter().map(|note| facts.question(*note));
        if first.next() != Some(&Question::MayKeep(unit.clone())) || first.next() != Some(&Question::Asks(unit.clone()))
        {
            return None;
        }
        let maker = maker.clone();
        Some(Record {
            id,
            of,
            unit,
            maker,
            at_ms,
            standpoint,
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
    })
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
    let mut order: Vec<_> = keeps.iter().collect();
    order.sort_unstable();
    let mut to = only_for(maker);
    to.count(order.len());
    let mut before = "";
    for (record, view) in order {
        // Records of one file have one start, and stand together.
        let same = record.bytes().zip(before.bytes()).take_while(|(one, other)| one == other).count();
        let same = (0..=same).rev().find(|at| record.is_char_boundary(*at)).unwrap_or_default();
        to.count(same);
        to.text(&record[same..]);
        to.0.extend(view);
        before = record;
    }
    to.finish(KEEPS).1
}

/// Reads a file of [`write_keeps`]. That of another version is as none.
pub fn read_keeps(maker: &Maker, bytes: &[u8]) -> Result<Keeps> {
    let mut from = Reader::open(KEEPS, None, bytes)?;
    let mut read = || {
        if !is_only_for(&mut from, maker)? {
            return Some(Keeps::new());
        }
        let mut before = String::new();
        let all = from.all(|from| {
            let same = usize::try_from(from.number()?).ok()?;
            before = format!("{}{}", before.get(..same)?, from.text()?);
            Some((before.clone(), from.digest()?))
        })?;
        from.0.is_empty().then(|| all.into_iter().collect())
    };
    read().ok_or_else(|| Error::new("it is not written as this version says"))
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

/// These layers as a file.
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
    to.maker(&Maker { by: BTreeMap::new(), ..maker.clone() });
    table.write(&mut to);
    to.0.extend_from_slice(&rest.0);
    to.finish(LAYERS).1
}

/// Reads a file of layers. Those of another plug-in, or of another version of it, are none.
pub fn read_layers(
    facts: &mut Facts,
    maker: &Maker,
    asker_no: impl FnMut(String) -> u32,
    bytes: &[u8],
) -> Result<Map<Key, Layer>> {
    let mut from = Reader::open(LAYERS, None, bytes)?;
    let wrong = || Error::new("it is not written as this version says");
    let of = from.maker().ok_or_else(wrong)?;
    if (&of.plugin, &of.version) != (&maker.plugin, &maker.version) {
        return Ok(Map::default());
    }
    layers(&mut from, facts, asker_no).filter(|_| from.0.is_empty()).ok_or_else(wrong)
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

/// These stamps as a file.
pub fn write_stamps(stamps: &Stamps) -> Vec<u8> {
    let mut to = Writer::default();
    to.text(&stamps.whose);
    to.count(stamps.files.len());
    // They come in no order: a reader puts them into a map again, and to sort many paths takes longer than all the rest.
    for (path, Known { stamp, content, may }) in &stamps.files {
        write_stamp(&mut to, path, stamp);
        to.maybe(content.as_ref(), |to, content| to.text(content));
        to.0.push(*may);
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
    for number in [stamp.file.0, stamp.file.1, stamp.size, u64::from(stamp.mode)] {
        to.number(number);
    }
    for number in [stamp.changed.0, stamp.changed.1, stamp.modified.0, stamp.modified.1] {
        to.number(number.cast_unsigned());
    }
}

/// Reads a file of stamps.
pub fn read_stamps(bytes: &[u8]) -> Result<Stamps> {
    let mut from = Reader::open(STAMPS, None, bytes)?;
    let whose = from.string();
    let files = from.all(|from| {
        let (path, stamp) = read_stamp(from)?;
        Some((path, Known { stamp, content: from.maybe(Reader::string)?, may: from.byte()? }))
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
    let file = (from.number()?, from.number()?);
    let (size, mode) = (from.number()?, u32::try_from(from.number()?).ok()?);
    let mut time = || Some((from.number()?.cast_signed(), from.number()?.cast_signed()));
    let (changed, modified) = (time()?, time()?);
    Some((path, Stamp { file, size, mode, changed, modified }))
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Some of each kind, among them such as differ from another one in their kind alone, or in where a text ends.
    fn questions() -> Vec<Question> {
        let texts = ["", "a", "b", "ab"].map(str::to_owned);
        let of_one: [fn(String) -> Question; 14] = [
            Question::File,
            Question::Link,
            Question::Dir,
            Question::Tree,
            Question::Variable,
            Question::Host,
            Question::Accepted,
            Question::Program,
            Question::OnPath,
            Question::Place,
            Question::Asks,
            Question::MayKeep,
            Question::Load,
            Question::View,
        ];
        let of_two: [fn(String, String) -> Question; 3] = [Question::May, Question::Output, Question::Own];
        let of_list: [fn(String, Vec<String>) -> Question; 2] = [Question::DirWithout, Question::OthersIn];
        let mut all = vec![Question::Variables(()), Question::Arguments(()), Question::Made(()), Question::Units(None)];
        for text in &texts {
            all.push(Question::Units(Some(text.clone())));
            all.extend(of_one.map(|of| of(text.clone())));
            for other in &texts {
                all.extend(of_two.map(|of| of(text.clone(), other.clone())));
                all.extend(of_list.map(|of| of(text.clone(), vec![other.clone()])));
            }
            all.extend(of_list.map(|of| of(text.clone(), Vec::new())));
            all.extend(of_list.map(|of| of(text.clone(), texts[1..].to_vec())));
        }
        all
    }

    /// Each of these questions with each answer, and with each answer for all.
    fn notes(facts: &mut Facts, questions: &[Question]) -> Vec<NoteNo> {
        let found = ["", "a", "ab"].map(|text| Answer::Found(text.to_owned()));
        let answers: Vec<Answer> = [Answer::Unknown, Answer::Absent].into_iter().chain(found).collect();
        let mut all = Vec::new();
        for question in questions {
            // What a variable says goes into no file.
            let may = |answer: &&Answer| name_of(question).is_none() || is_hidden(answer);
            let answers: Vec<&Answer> = answers.iter().filter(may).collect();
            let question = facts.questions.number_of(question);
            for answer in &answers {
                for for_all in std::iter::once(None).chain(answers.iter().copied().cloned().map(Some)) {
                    all.push(facts.notes.number(Note { question, answer: Answer::clone(answer), for_all }));
                }
            }
        }
        all
    }

    /// What a file has is the same question and the same note whether nobody met it before, all of it was met, or some of it, in
    /// another order. What was met gets no second number.
    #[test]
    fn what_a_file_has_gets_the_number_that_it_has_already() {
        let mut from = Facts::default();
        let all = questions();
        let of_from = notes(&mut from, &all);
        assert!(
            from.questions.len() == all.len() && from.notes.len() == of_from.len() && of_from.len() > all.len() * 25
        );
        let mut to = Writer::default();
        Table::new(&from, of_from.iter().copied()).write(&mut to);
        for known in [0, 1, all.len() / 2, all.len()] {
            let mut facts = Facts::default();
            let some: Vec<Question> = all.iter().rev().take(known).cloned().collect();
            notes(&mut facts, &some);
            for round in 0..2 {
                let (questions, notes) = Table::read(&mut Reader(&to.0), &mut facts, Form::This).unwrap();
                assert_eq!((facts.questions.len(), facts.notes.len()), (all.len(), of_from.len()), "{known} {round}");
                let is = questions.iter().map(|question| facts.questions.get(*question));
                assert!(is.eq(all.iter()), "{known} {round}");
                let is = |(one, other): (&NoteNo, &NoteNo)| {
                    let (one, other) = (facts.notes.get(*one), from.notes.get(*other));
                    let of = (facts.questions.get(one.question), from.questions.get(other.question));
                    of.0 == of.1 && one.answer == other.answer && one.for_all == other.for_all
                };
                assert!(notes.len() == of_from.len() && notes.iter().zip(&of_from).all(is), "{known} {round}");
            }
        }
    }

    /// The version before gave another number to some kinds. What it wrote is none of the questions of now by its bytes.
    #[test]
    fn a_question_of_the_version_before_is_not_found_by_its_bytes() {
        let mut facts = Facts::default();
        let view = facts.questions.number(Question::View("a".to_owned()));
        let mut to = Writer::default();
        to.count(1);
        to.question(&Question::View("a".to_owned()));
        to.count(0);
        let read = |facts: &mut Facts, form| Table::read(&mut Reader(&to.0), facts, form).unwrap().0[0];
        assert_eq!(read(&mut facts, Form::This), view);
        let before = read(&mut facts, Form::Before);
        assert_eq!(*facts.questions.get(before), Question::OnPath("a".to_owned()));
    }
}
