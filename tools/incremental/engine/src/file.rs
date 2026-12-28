//! The files that the engine writes for itself: records and layers.
//!
//! The first line has the format and the SHA-256 of all that follows. Then come numbers, seven bits to a byte with the
//! lowest first, and texts, each after its length. A file with anything wrong in it is refused whole.

use crate::facts::{Facts, Map, Note, NoteNo, Notes, QuestionNo};
use crate::message::{Answer, Complete, Ended, Kept, Observer, Question};
use crate::place::{Below, ROOT};
use crate::store::{Maker, Record, Unused};
use crate::today::{Back, Found, Key, Layer};
use crate::world::{Stamp, Stamps, digest};
use crate::{Error, On, Result};
use std::collections::{BTreeMap, HashMap};
use std::ffi::OsString;
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::path::PathBuf;
use std::rc::Rc;

const RECORDS: &str = "incremental records 2";
const LAYERS: &str = "incremental layers 2";
const STAMPS: &str = "incremental stamps 1";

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
            Question::Made(()) => (13, ["", ""]),
            Question::Host(name) => (14, [name, ""]),
            Question::Accepted(what) => (15, [what, ""]),
            Question::Variables(()) => (17, ["", ""]),
            Question::Arguments(()) => (18, ["", ""]),
            Question::Place(name) => (19, [name, ""]),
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

    fn finish(self, format: &str) -> (String, Vec<u8>) {
        let name = digest(&self.0);
        let first = format!("{format} {name}\n");
        (name, [first.into_bytes(), self.0].concat())
    }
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

    fn text(&mut self) -> Option<&'a str> {
        std::str::from_utf8(self.bytes()?).ok()
    }

    fn string(&mut self) -> Option<String> {
        self.text().map(str::to_owned)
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

    fn question(&mut self) -> Option<Question> {
        let (kind, first) = (self.byte()?, self.string()?);
        if kind == 12 || kind == 16 {
            let names = self.all(Reader::string)?;
            return Some(if kind == 12 {
                Question::DirWithout(first, names)
            } else {
                Question::OthersIn(first, names)
            });
        }
        let second = self.string()?;
        let two = matches!(kind, 5 | 10);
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
            table.question(facts.notes.get(table.notes[place]).question);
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
        let mut texts = Vec::new();
        for (place, note) in self.notes.iter().enumerate() {
            let note = self.facts.notes.get(*note);
            to.count(self.question_at[note.question as usize] as usize);
            to.answer(&note.answer);
            to.maybe(note.for_all.as_ref(), Writer::answer);
            texts.extend(self.facts.text(note.question, &note.answer).map(|text| (place, text)));
        }
        to.count(texts.len());
        for (place, text) in texts {
            to.count(place);
            to.text(text);
        }
    }

    fn read(from: &mut Reader, facts: &mut Facts) -> Option<(Vec<QuestionNo>, Vec<NoteNo>)> {
        facts.questions.reserve(from.ahead()?);
        let questions = from.all(|from| from.question().map(|one| facts.questions.number(one)))?;
        facts.notes.reserve(from.ahead()?);
        let notes = from.all(|from| {
            let question = from.one_of(&questions)?;
            let note = Note { question, answer: from.answer()?, for_all: from.maybe(Reader::answer)? };
            Some(facts.notes.number(note))
        })?;
        for (note, text) in from.all(|from| Some((from.one_of(&notes)?, from.string()?)))? {
            let Note { question, answer, .. } = facts.notes.get(note).clone();
            facts.say(question, answer, text);
        }
        Some((questions, notes))
    }
}

/// These records as a file, with its name.
pub fn write_records(facts: &Facts, maker: &Maker, at_ms: u64, records: &[Record]) -> (String, Vec<u8>) {
    let all = records.iter().flat_map(|record| {
        let beside = record.beside.iter().flat_map(|beside| beside.notes.iter());
        record.notes.iter().flat_map(|list| list.iter()).chain(&record.standpoint).chain(beside)
    });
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
        rest.0.push(u8::from(record.ended != Ended::Done));
        rest.maybe(record.word.as_deref(), Writer::text);
        rest.maybe(
            match &record.complete {
                Complete::Yes => None,
                Complete::No(why) => Some(why.as_str()),
                Complete::Unsaid => Some("nobody said that it is complete"),
            },
            |to, why| to.text(why),
        );
        rest.0.push(match record.observed_by {
            None => 0,
            Some(Observer::Engine) => 1,
            Some(Observer::PlugIn) => 2,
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
    to.maker(maker);
    to.number(at_ms);
    table.write(&mut to);
    to.0.extend_from_slice(&all_lists.0);
    to.0.extend_from_slice(&rest.0);
    write_tail(&mut to, records, &table);
    to.finish(RECORDS)
}

/// Reads a file of records with this name.
pub fn read_records(facts: &mut Facts, name: &str, bytes: &[u8]) -> Result<Vec<Record>> {
    let mut from = Reader::open(RECORDS, Some(name), bytes)?;
    let records = records(&mut from, facts, name).filter(|_| from.0.is_empty());
    records.ok_or_else(|| Error::new("it is not written as this version says"))
}

fn records(from: &mut Reader, facts: &mut Facts, name: &str) -> Option<Vec<Record>> {
    let (maker, at_ms) = (Rc::new(from.maker()?), from.number()?);
    let (_, notes) = Table::read(from, facts)?;
    let lists = from.all(|from| from.list(&notes))?;
    let mut place = 0;
    let mut records = from.all(|from| {
        let id = format!("{name}:{place}");
        place += 1;
        let (unit, of) = (from.string()?, from.maybe(Reader::string)?);
        let standpoint = from.maybe(|from| from.one_of(&notes))?;
        let (under, took_ms) = (from.number()?, from.number()?);
        let ended = match from.byte()? {
            0 => Ended::Done,
            1 => Ended::Failed,
            _ => return None,
        };
        let word = from.maybe(Reader::string)?;
        let complete = from.maybe(Reader::string)?.map_or(Complete::Yes, Complete::No);
        let observed_by = match from.byte()? {
            0 => None,
            1 => Some(Observer::Engine),
            2 => Some(Observer::PlugIn),
            _ => return None,
        };
        let outputs = from.all(|from| {
            let (name, path, content) = (from.string()?, from.maybe(Reader::string)?, from.string()?);
            Some((name, path.map_or(Kept::Text(content.clone()), |path| Kept::Path(read(&path), content))))
        })?;
        let outputs = outputs.into_iter().collect();
        let notes = from.all(|from| from.one_of(&lists))?;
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
            word,
            complete,
            observed_by,
            outputs,
            notes,
            beside: None,
        })
    })?;
    read_tail(from, &notes, &mut records)?;
    Some(records)
}

/// The kind of a part of the tail of a file of records: what the run of each record could have used and did not.
const BESIDE: u8 = 2;

/// Writes the tail of a file of records: after the records, the parts that only some files need, each after its kind, in
/// the order of the kinds. A file whose records need none of them is as one that was written before they came, and the
/// other way round.
fn write_tail(to: &mut Writer, records: &[Record], table: &Table) {
    let besides = records.iter().enumerate().filter_map(|(place, record)| Some((place, record.beside.as_ref()?)));
    let besides: Vec<(usize, &Unused)> = besides.collect();
    if besides.is_empty() {
        return;
    }
    to.0.push(BESIDE);
    to.count(besides.len());
    for (place, beside) in besides {
        to.count(place);
        let why = match &beside.complete {
            Complete::Yes => None,
            Complete::No(why) => Some(why.as_str()),
            Complete::Unsaid => Some("nobody said that it is all"),
        };
        to.maybe(why, Writer::text);
        // In the order of their places, each as the difference to the one before: mostly one byte.
        let mut places: Vec<usize> = beside.notes.iter().map(|note| table.note(*note)).collect();
        places.sort_unstable();
        places.dedup();
        to.count(places.len());
        let mut before = 0;
        for place in places {
            to.count(place - before);
            before = place;
        }
    }
}

/// Reads what [`write_tail`] wrote, if anything. Each kind comes once at most, and a kind that this version does not know
/// refuses the file.
fn read_tail(from: &mut Reader, notes: &[NoteNo], records: &mut [Record]) -> Option<()> {
    let mut last = 0;
    while let Some(kind) = from.byte() {
        if kind <= last {
            return None;
        }
        last = kind;
        match kind {
            BESIDE => read_beside(from, notes, records)?,
            _ => return None,
        }
    }
    Some(())
}

fn read_beside(from: &mut Reader, notes: &[NoteNo], records: &mut [Record]) -> Option<()> {
    let mut next = 0;
    for _ in 0..from.count()? {
        let place = usize::try_from(from.number()?).ok()?;
        let record = records.get_mut(place).filter(|_| place >= next)?;
        next = place + 1;
        let complete = from.maybe(Reader::string)?.map_or(Complete::Yes, Complete::No);
        let count = from.count()?;
        let mut list = Vec::with_capacity(count);
        let mut at: usize = 0;
        for one in 0..count {
            let step = usize::try_from(from.number()?).ok()?;
            if one > 0 && step == 0 {
                return None;
            }
            at = at.checked_add(step)?;
            list.push(*notes.get(at)?);
        }
        record.beside = Some(Unused { notes: list.into(), complete });
    }
    Some(())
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
        rest.maybe(facts.text(*question, &found.answer), |to, text| to.text(text));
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
    let (questions, notes) = Table::read(from, facts)?;
    let layers = from.all(|from| {
        let asker = from.maybe(Reader::string)?.map(&mut asker_no);
        let question = from.one_of(&questions)?;
        let answer = from.answer()?;
        let by_asker = match from.byte()? {
            0 => false,
            1 => true,
            _ => return None,
        };
        if let Some(text) = from.maybe(Reader::string)? {
            facts.say(question, answer.clone(), text);
        }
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
    let mut order: Vec<_> = stamps.iter().collect();
    order.sort_by_key(|(path, _)| *path);
    to.count(order.len());
    for (path, (stamp, content)) in order {
        to.bytes(path.as_os_str().as_bytes());
        for number in [stamp.file.0, stamp.file.1, stamp.size, u64::from(stamp.mode)] {
            to.number(number);
        }
        for number in [stamp.changed.0, stamp.changed.1, stamp.modified.0, stamp.modified.1] {
            to.number(number.cast_unsigned());
        }
        to.text(content);
    }
    to.finish(STAMPS).1
}

/// Reads a file of stamps.
pub fn read_stamps(bytes: &[u8]) -> Result<Stamps> {
    let mut from = Reader::open(STAMPS, None, bytes)?;
    let stamps = from.all(|from| {
        let path = PathBuf::from(OsString::from_vec(from.bytes()?.to_vec()));
        let file = (from.number()?, from.number()?);
        let (size, mode) = (from.number()?, u32::try_from(from.number()?).ok()?);
        let mut time = || Some((from.number()?.cast_signed(), from.number()?.cast_signed()));
        let (changed, modified) = (time()?, time()?);
        Some((path, (Stamp { file, size, mode, changed, modified }, from.string()?)))
    });
    let stamps = stamps.filter(|_| from.0.is_empty());
    Ok(stamps.ok_or_else(|| Error::new("it is not written as this version says"))?.into_iter().collect())
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The notes of "may `u` be kept" and of its known questions, and five more of the plug-in.
    fn notes(facts: &mut Facts) -> (Notes, Vec<NoteNo>) {
        let found = |text: &str| Answer::Found(text.to_owned());
        let may = facts.note(Question::MayKeep("u".to_owned()), found("yes"));
        let first = Notes::from([may, facts.note(Question::Asks("u".to_owned()), found(""))]);
        let code = |number: usize| Question::Own("code".to_owned(), format!("d{number}"));
        (first, (0..5).map(|number| facts.note(code(number), found(&number.to_string()))).collect())
    }

    fn record(first: &Notes, beside: Option<Unused>) -> Record {
        Record {
            id: String::new(),
            of: None,
            unit: "u".to_owned(),
            maker: Rc::new(maker()),
            at_ms: 7,
            standpoint: None,
            under: 0,
            took_ms: 1,
            ended: Ended::Done,
            word: None,
            complete: Complete::Yes,
            observed_by: Some(Observer::PlugIn),
            outputs: BTreeMap::from([("text".to_owned(), Kept::Text("made".to_owned()))]),
            notes: vec![first.clone()],
            beside,
        }
    }

    fn maker() -> Maker {
        Maker { plugin: "p".to_owned(), version: "1".to_owned(), by: BTreeMap::new() }
    }

    /// The list is written in the order of the places of its notes, each as the difference to the one before, whatever its
    /// order in the record, after the place of its record, which can be larger than what is left of the file.
    #[test]
    fn a_list_beside_a_record_is_written_as_sorted_differences_and_read_back() {
        let mut facts = Facts::default();
        let (first, code) = notes(&mut facts);
        let cut = Unused { notes: Notes::from([code[4], code[1], code[3], code[0]]), complete: Complete::No("cut".to_owned()) };
        let whole = Unused { notes: Notes::from([code[2]]), complete: Complete::Yes };
        let mut records: Vec<Record> = (0..130).map(|_| record(&first, None)).collect();
        (records[0].beside, records[129].beside) = (Some(cut), Some(whole));
        let (name, bytes) = write_records(&facts, &maker(), 7, &records);
        // Its kind, two lists; at 0, not all ("cut"), four steps from place 0 to the places 2, 3, 5 and 6 of the table;
        // at 129 (two bytes), all, one step to place 4.
        let tail = [BESIDE, 2, 0, 1, 3, b'c', b'u', b't', 4, 2, 1, 2, 1, 0x81, 0x01, 0, 1, 4];
        assert!(bytes.ends_with(&tail), "{:?}", &bytes[bytes.len() - tail.len()..]);
        let read = read_records(&mut facts, &name, &bytes).unwrap();
        let sorted = Unused { notes: Notes::from([code[0], code[1], code[3], code[4]]), complete: Complete::No("cut".to_owned()) };
        records[0].beside = Some(sorted);
        let read: Vec<Record> = read.into_iter().map(|record| Record { id: String::new(), ..record }).collect();
        assert_eq!(read, records);
    }

    /// A file without a list is written byte for byte as by the version before the list, `74be766e32a`, and its record reads
    /// as it did.
    #[test]
    fn a_file_without_a_list_is_as_before() {
        let mut facts = Facts::default();
        let (first, _) = notes(&mut facts);
        let (name, bytes) = write_records(&facts, &maker(), 7, &[record(&first, None)]);
        let hex: String = bytes.iter().map(|byte| format!("{byte:02x}")).collect();
        assert_eq!((name.as_str(), hex.as_str()), (OLD_NAME, OLD_HEX));
        let read = read_records(&mut facts, &name, &bytes).unwrap();
        assert_eq!(read, [Record { id: format!("{name}:0"), ..record(&first, None) }]);
    }

    /// A file whose tail has a kind that this version does not know, or a kind twice, is refused whole.
    #[test]
    fn a_tail_of_another_kind_or_twice_is_refused() {
        let mut facts = Facts::default();
        let (first, code) = notes(&mut facts);
        let beside = Unused { notes: Notes::from([code[0]]), complete: Complete::Yes };
        for (beside, more, holds) in [
            (None, vec![BESIDE, 0], true),
            (None, vec![9], false),
            (Some(beside.clone()), vec![], true),
            (Some(beside), vec![BESIDE, 0], false),
        ] {
            let (_, bytes) = write_records(&facts, &maker(), 7, &[record(&first, beside)]);
            let body = &bytes[bytes.iter().position(|byte| *byte == b'\n').unwrap() + 1..];
            let (name, bytes) = Writer([body, &more].concat()).finish(RECORDS);
            assert_eq!(read_records(&mut facts, &name, &bytes).is_ok(), holds, "{more:?}");
        }
    }

    /// Written by `write_records` of `74be766e32a`, for `record(&first, None)`.
    const OLD_NAME: &str = "0fb6c2dbceef0965cfb5722d8cd584861a715289ace28150c1ec246cfc914291";
    const OLD_HEX: &str = "696e6372656d656e74616c207265636f726473203220306662366332646263656566303936356366623537323264386364353834383631\
                           613731353238396163653238313530633165633234366366633931343239310a01700131000702090175000801750002000203796573\
                           00010200000001020002010175000000010000000201047465787400046d6164650100";
}
