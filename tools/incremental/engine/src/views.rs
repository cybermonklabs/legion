//! What units see and use in part: lists of questions with their answers, what differs between two of them, and keys.
//!
//! A list names other lists, so what an import gives is put together once and handed on. Each list has a number in this
//! process, and a digest of all that is in it, by which the store knows it. Two lists with one number are equal, and nothing
//! in them is looked at. The numbers are given by content and the digest has 256 bits, so no two lists get one by chance.

use crate::facts::{Facts, Map, NoteNo, Numbers, QuestionNo, Set};
use crate::file::{self, UnreadViews};
use crate::message::{Answer, Group};
use crate::store::Record;
use sha2::{Digest as _, Sha256};
use std::collections::HashMap;
use std::rc::Rc;

/// The digest of the content of a list.
pub type Digest = [u8; 32];

/// The digest that this text writes, as the name of an object does.
pub fn from_hex(text: &str) -> Option<Digest> {
    let digit = |byte: u8| match byte {
        b'0'..=b'9' => Some(byte - b'0'),
        b'a'..=b'f' => Some(byte - b'a' + 10),
        _ => None,
    };
    let text: &[u8; 64] = text.as_bytes().try_into().ok()?;
    let mut digest = [0; 32];
    for (to, pair) in digest.iter_mut().zip(text.as_chunks::<2>().0) {
        *to = digit(pair[0])? << 4 | digit(pair[1])?;
    }
    Some(digest)
}

/// The name of the object with this digest.
pub fn to_hex(digest: &Digest) -> String {
    digest.iter().map(|byte| format!("{byte:02x}")).collect()
}

/// The number of a list in [`Views`].
pub type ViewNo = u32;

/// An entry of a list.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Item {
    /// A question with its answer.
    Note(NoteNo),
    /// All that another list has.
    View(ViewNo),
}

/// What a list asks, without the answers. Two lists with one shape ask the same in the same order.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
enum Asks {
    Question(QuestionNo),
    Shape(u32),
}

struct View {
    items: Rc<[Item]>,
    shape: u32,
    digest: Digest,
}

/// The number of what differs between two lists, in [`Views`].
pub type SetNo = u32;

/// One question with two answers, each `None` where the list does not have the question. The two are not equal.
pub type Pair = (Option<NoteNo>, Option<NoteNo>);

/// What differs between two lists.
#[derive(Clone, Debug, Default, PartialEq, Eq, Hash)]
pub struct Changes {
    /// The questions with their two answers, by number ([`Views::pair`]).
    pub pairs: Vec<u32>,
    /// The questions that both lists have and that do not stay in their order, each with its answer today and the number of the
    /// list of those that stand on another side of it now, with theirs ([`Views::passed`]).
    pub moved: Vec<(NoteNo, u32)>,
    /// Whether a question joined, left or stands on another side of one that stayed.
    pub list: bool,
}

/// A list as a file has it.
pub struct Written {
    /// Its digest.
    pub digest: Digest,
    /// What is in it.
    pub items: Vec<WrittenItem>,
}

/// An entry of such a list.
#[derive(Clone, Copy)]
pub enum WrittenItem {
    /// A question with its answer.
    Note(NoteNo),
    /// The list with this digest, from any file.
    View(Digest),
}

/// All lists that the engine has met.
#[derive(Default)]
pub struct Views {
    all: Vec<View>,
    by_items: Map<Rc<[Item]>, ViewNo>,
    by_digest: HashMap<Digest, ViewNo>,
    shapes: Numbers<Vec<Asks>>,
    digests: Map<NoteNo, Digest>,
    pairs: Numbers<Pair>,
    sets: Numbers<Changes>,
    passed: Numbers<Vec<NoteNo>>,
    compared: Map<(ViewNo, ViewNo), SetNo>,
    walk: Walk,
    /// The files in which more lists are.
    files: Vec<UnreadViews>,
    /// The file and the place in it of each list that is only there.
    unread: HashMap<Digest, (usize, usize)>,
    /// How many lists were taken in from files.
    pub taken_in: usize,
}

/// What a walk through a list has met, by the number of the walk, so that nothing is cleared between two.
#[derive(Default)]
struct Walk {
    round: u32,
    views: Vec<u32>,
    questions: Vec<u32>,
}

impl Views {
    /// The number of the list with these entries. A list that has only another one is that one.
    pub fn number(&mut self, facts: &Facts, items: Vec<Item>) -> ViewNo {
        if let [Item::View(only)] = items[..] {
            return only;
        }
        if let Some(number) = self.by_items.get(&items[..]) {
            return *number;
        }
        let mut digest = Sha256::new();
        for item in &items {
            let (kind, of) = match item {
                Item::Note(note) => (0, self.digest_of(facts, *note)),
                Item::View(view) => (1, self.all[*view as usize].digest),
            };
            digest.update([kind]);
            digest.update(of);
        }
        self.add(facts, items.into(), digest.finalize().into())
    }

    fn add(&mut self, facts: &Facts, items: Rc<[Item]>, digest: Digest) -> ViewNo {
        let asks = items.iter().map(|item| match item {
            Item::Note(note) => Asks::Question(facts.notes.get(*note).question),
            Item::View(view) => Asks::Shape(self.all[*view as usize].shape),
        });
        let asks = asks.collect();
        let shape = self.shapes.number(asks);
        let number = u32::try_from(self.all.len()).expect("fewer than 2^32 lists");
        self.all.push(View { items: items.clone(), shape, digest });
        self.by_items.insert(items, number);
        self.by_digest.insert(digest, number);
        number
    }

    fn digest_of(&mut self, facts: &Facts, note: NoteNo) -> Digest {
        *self.digests.entry(note).or_insert_with(|| {
            let note = facts.notes.get(note);
            Sha256::digest(file::note(facts.questions.get(note.question), &note.answer)).into()
        })
    }

    /// The digest of a list.
    pub fn digest(&self, view: ViewNo) -> Digest {
        self.all[view as usize].digest
    }

    /// The entries of a list.
    pub fn items(&self, view: ViewNo) -> &[Item] {
        &self.all[view as usize].items
    }

    /// The list with this digest, where it was met or taken in.
    pub fn met(&self, digest: &Digest) -> Option<ViewNo> {
        self.by_digest.get(digest).copied()
    }

    /// Lets the lists of these files be found. Of two with one digest that of the later file counts.
    pub fn add_files(&mut self, files: Vec<UnreadViews>) {
        for file in files {
            let place = self.files.len();
            self.unread.extend(file.digests().enumerate().map(|(list, digest)| (*digest, (place, list))));
            self.files.push(file);
        }
    }

    /// The list with this digest, where it was met or a file has it ([`Views::add_files`]). Only then it is taken in, after those
    /// that it names. One that names a list that nobody has is not found, and neither is any that names it.
    pub fn find(&mut self, facts: &mut Facts, digest: &Digest) -> Option<ViewNo> {
        let mut next = Some(*digest);
        // Each names the one after it, which has to be there first.
        let mut open: Vec<(Digest, Vec<WrittenItem>, usize)> = Vec::new();
        while self.met(digest).is_none() {
            if let Some(one) = next.take() {
                // It goes from the list here, so one that would name itself is not found either.
                let (file, list) = self.unread.remove(&one)?;
                let items = self.files[file].items(facts, list);
                self.taken_in += 1;
                open.push((one, items, 0));
            }
            let (one, items, place) = open.last_mut()?;
            next = items[*place..].iter().find_map(|item| {
                *place += 1;
                match item {
                    WrittenItem::View(view) if !self.by_digest.contains_key(view) => Some(*view),
                    _ => None,
                }
            });
            if next.is_none() {
                let item = |item: &WrittenItem| match item {
                    WrittenItem::Note(note) => Item::Note(*note),
                    WrittenItem::View(view) => Item::View(self.by_digest[view]),
                };
                let (one, items) = (*one, items.iter().map(item).collect());
                self.add(facts, items, one);
                open.pop();
            }
        }
        self.met(digest)
    }

    /// Whether this holds of one of all the notes that the run of this record saw: those of the record, and those of the list
    /// that its unit saw in part then, with all lists that this one names. `None` where it holds of no note of the record and
    /// nobody took that list in ([`Views::find`]). Each question of a list counts, whoever gives its answer, and also where it
    /// comes again.
    ///
    /// `known` keeps what was found of each list, so one that many records name is gone through once. `is` has to say the same
    /// of a note each time.
    ///
    /// What the unit rests on as it is asked today has the list of now in place of that one: `Sight::notes_now` in the engine.
    pub fn any_then(
        &self,
        record: &Record,
        known: &mut Map<ViewNo, bool>,
        mut is: impl FnMut(NoteNo) -> bool,
    ) -> Option<bool> {
        if record.notes.iter().flat_map(|list| list.iter()).any(|note| is(*note)) {
            return Some(true);
        }
        let Some(sees) = &record.sees else { return Some(false) };
        let view = self.met(&sees.view)?;
        Some(self.any_in(view, known, is))
    }

    /// Whether this holds of one of the notes of this list, with all lists that it names. `known` and `is` as in
    /// [`Views::any_then`].
    pub fn any_in(&self, view: ViewNo, known: &mut Map<ViewNo, bool>, mut is: impl FnMut(NoteNo) -> bool) -> bool {
        // Each of these names the one after it.
        let mut open = if known.contains_key(&view) { Vec::new() } else { vec![(view, 0)] };
        while let Some((at, place)) = open.last_mut() {
            let holds = match self.items(*at).get(*place) {
                Some(Item::Note(note)) => is(*note),
                Some(Item::View(next)) => match known.get(next) {
                    Some(holds) => *holds,
                    None => {
                        open.push((*next, 0));
                        continue;
                    }
                },
                None => {
                    known.insert(*at, false);
                    open.pop();
                    continue;
                }
            };
            if holds {
                known.extend(open.drain(..).map(|(at, _)| (at, true)));
            } else {
                *place += 1;
            }
        }
        known[&view]
    }

    /// Every list below these, themselves included, each after those that it names.
    pub fn below(&mut self, views: impl IntoIterator<Item = ViewNo>) -> Vec<ViewNo> {
        let mut found = Vec::new();
        let round = self.walk.next(self.all.len(), 0);
        for view in views {
            let mut open: Vec<(ViewNo, usize)> = Vec::new();
            if std::mem::replace(&mut self.walk.views[view as usize], round) != round {
                open.push((view, 0));
            }
            while let Some((view, place)) = open.last_mut() {
                let (view, item) = (*view, self.all[*view as usize].items.get(*place));
                *place += 1;
                match item {
                    Some(Item::Note(_)) => {}
                    Some(Item::View(next)) => {
                        if std::mem::replace(&mut self.walk.views[*next as usize], round) != round {
                            open.push((*next, 0));
                        }
                    }
                    None => {
                        found.push(view);
                        open.pop();
                    }
                }
            }
        }
        found
    }

    /// The questions of a list with their answers, in order. One that comes again counts where it came first.
    pub fn flat(&mut self, facts: &Facts, view: ViewNo) -> Vec<NoteNo> {
        let round = self.walk.next(self.all.len(), facts.questions.len());
        let (mut flat, mut open) = (Vec::new(), vec![(view, 0)]);
        self.walk.views[view as usize] = round;
        while let Some((view, place)) = open.last_mut() {
            let item = self.all[*view as usize].items.get(*place);
            *place += 1;
            match item {
                Some(Item::Note(note)) => {
                    let question = facts.notes.get(*note).question as usize;
                    if std::mem::replace(&mut self.walk.questions[question], round) != round {
                        flat.push(*note);
                    }
                }
                Some(Item::View(next)) => {
                    if std::mem::replace(&mut self.walk.views[*next as usize], round) != round {
                        open.push((*next, 0));
                    }
                }
                None => drop(open.pop()),
            }
        }
        flat
    }

    /// What differs between two lists. It is found once for each two lists, and for lists of one shape from what differs
    /// between the lists that they name.
    pub fn changes(&mut self, facts: &Facts, then: ViewNo, now: ViewNo) -> SetNo {
        if then == now {
            return self.sets.number(Changes::default());
        }
        if let Some(set) = self.compared.get(&(then, now)) {
            return *set;
        }
        let changes = if self.all[then as usize].shape == self.all[now as usize].shape {
            self.of_one_shape(facts, then, now)
        } else {
            self.of_other_shapes(facts, then, now)
        };
        let set = self.sets.number(changes);
        self.compared.insert((then, now), set);
        set
    }

    /// The changes with this number.
    pub fn set(&self, set: SetNo) -> Rc<Changes> {
        self.sets.share(set)
    }

    /// The pair with this number.
    pub fn pair(&self, pair: u32) -> Pair {
        *self.pairs.get(pair)
    }

    /// The questions with this number, with their answers today, that a moved one has on another side of it now.
    pub fn passed(&self, passed: u32) -> &[NoteNo] {
        self.passed.get(passed)
    }

    fn of_one_shape(&mut self, facts: &Facts, then: ViewNo, now: ViewNo) -> Changes {
        let (then, now) = (self.all[then as usize].items.clone(), self.all[now as usize].items.clone());
        let (mut pairs, mut sets) = (Vec::new(), Vec::new());
        for two in then.iter().zip(now.iter()) {
            match two {
                (Item::Note(then), Item::Note(now)) if then != now => {
                    pairs.push(self.pairs.number((Some(*then), Some(*now))));
                }
                (Item::View(then), Item::View(now)) if then != now => sets.push(self.changes(facts, *then, *now)),
                _ => {}
            }
        }
        sets.sort_unstable();
        sets.dedup();
        if pairs.is_empty()
            && let [only] = sets[..]
        {
            return self.sets.get(only).clone();
        }
        sets.iter().for_each(|set| pairs.extend(&self.sets.get(*set).pairs));
        pairs.sort_unstable();
        pairs.dedup();
        // The lists that these name have one shape each too, so nothing moved there.
        Changes { pairs, ..Changes::default() }
    }

    /// The questions of two lists stand in one order where they are a longest run that both have in one order. Any other
    /// question that both have moved. What stands under a key is put together in the order of the list, so it is another one by a
    /// move only where one that moved and one that it passed both give something there. Of two that change places at least one
    /// moved.
    fn of_other_shapes(&mut self, facts: &Facts, then: ViewNo, now: ViewNo) -> Changes {
        let (then, now) = (self.flat(facts, then), self.flat(facts, now));
        let question = |note: &NoteNo| facts.notes.get(*note).question;
        let place_now: Map<QuestionNo, usize> = now.iter().map(question).zip(0..).collect();
        let place_then: Map<QuestionNo, usize> = then.iter().map(question).zip(0..).collect();
        let common: Vec<(usize, usize)> =
            then.iter().enumerate().filter_map(|(at, note)| Some((at, *place_now.get(&question(note))?))).collect();
        let stays = longest_run(&common);
        let mut pairs = Vec::new();
        let mut list = false;
        let mut moved = Vec::new();
        for (at, _) in stays.iter().enumerate().filter(|(_, stays)| !**stays) {
            list = true;
            let (before, today) = common[at];
            let other_side = |(one, other): &&(usize, usize)| (*one < before) != (*other < today);
            let passed = common.iter().filter(other_side).map(|(_, other)| now[*other]).collect();
            moved.push((now[today], self.passed.number(passed)));
        }
        let mut pair = |then, now| pairs.push(self.pairs.number((then, now)));
        for (then_at, now_at) in &common {
            let (then, now) = (then[*then_at], now[*now_at]);
            if then != now {
                pair(Some(then), Some(now));
            }
        }
        for note in then.iter().filter(|note| !place_now.contains_key(&question(note))) {
            list = true;
            pair(Some(*note), None);
        }
        for note in now.iter().filter(|note| !place_then.contains_key(&question(note))) {
            list = true;
            pair(None, Some(*note));
        }
        pairs.sort_unstable();
        pairs.dedup();
        Changes { pairs, moved, list }
    }
}

impl Walk {
    /// The number of a new walk through so many lists and questions.
    fn next(&mut self, views: usize, questions: usize) -> u32 {
        self.views.resize(self.views.len().max(views), 0);
        self.questions.resize(self.questions.len().max(questions), 0);
        self.round = self.round.checked_add(1).unwrap_or_else(|| {
            self.views.fill(0);
            self.questions.fill(0);
            1
        });
        self.round
    }
}

/// Which of these stand in a longest run in which the second numbers rise. The first ones rise already.
fn longest_run(common: &[(usize, usize)]) -> Vec<bool> {
    let (mut ends, mut before): (Vec<usize>, Vec<Option<usize>>) = (Vec::new(), Vec::with_capacity(common.len()));
    for (number, (_, now)) in common.iter().enumerate() {
        let place = ends.partition_point(|end| common[*end].1 < *now);
        before.push(place.checked_sub(1).map(|place| ends[place]));
        if place < ends.len() { ends[place] = number } else { ends.push(number) }
    }
    let mut stays = vec![false; common.len()];
    let mut last = ends.last().copied();
    while let Some(number) = last {
        stays[number] = true;
        last = before[number];
    }
    stays
}

/// The keys that a run used, for many questions whether it used one of them.
pub struct Keys {
    groups: Vec<Group>,
    /// The places of the groups that have a kind.
    of_kind: Map<u64, Vec<usize>>,
    /// Bits that say of most names that no group has them.
    filter: Vec<u64>,
}

/// How many names there are for each word of [`Keys::filter`]: one bit of twelve or more is set.
const A_WORD: usize = 5;

impl Keys {
    /// These keys.
    pub fn new(mut groups: Vec<Group>) -> Self {
        sort(&mut groups);
        let count: usize = groups.iter().map(|(_, names)| names.len()).sum();
        let mut filter = vec![0; (count / A_WORD + 1).next_power_of_two()];
        let mut of_kind: Map<u64, Vec<usize>> = Map::default();
        for (place, (kinds, names)) in groups.iter().enumerate() {
            kinds.iter().for_each(|kind| of_kind.entry(*kind).or_default().push(place));
            for name in names {
                let (word, bit) = place_of(*name, filter.len());
                filter[word] |= bit;
            }
        }
        Self { groups, of_kind, filter }
    }

    /// The keys again, each group in order.
    pub fn into_groups(self) -> Vec<Group> {
        self.groups
    }

    /// The names of these keys that are among those used.
    pub fn names_of(&self, keys: &[Group]) -> Set<u64> {
        let mut found = Set::default();
        for (kinds, names) in keys {
            let mine = self.of_kinds(kinds);
            found.extend(names.iter().filter(|name| self.kind_with(&mine, **name).is_some()));
        }
        found
    }

    /// The first of these keys that is among those used and has one of these names.
    pub fn first_with(&self, keys: &[Group], with: &Set<u64>) -> Option<(u64, u64)> {
        keys.iter().find_map(|(kinds, names)| {
            let names = names.iter().filter(|name| with.contains(name)).copied().collect();
            self.first_of(&[(kinds.clone(), names)])
        })
    }

    /// The first of these keys that is among those used.
    pub fn first_of(&self, keys: &[Group]) -> Option<(u64, u64)> {
        for (kinds, names) in keys {
            let mine = self.of_kinds(kinds);
            if let Some(key) = names.iter().find_map(|name| Some((self.kind_with(&mine, *name)?, *name))) {
                return Some(key);
            }
        }
        None
    }

    /// Whether each of these keys is among those used.
    pub fn have_all(&self, keys: &[Group]) -> bool {
        keys.iter().all(|(kinds, names)| {
            kinds.iter().all(|kind| {
                let mine = self.of_kinds(&[*kind]);
                names.iter().all(|name| self.kind_with(&mine, *name).is_some())
            })
        })
    }

    /// The places of the groups that have one of these kinds.
    fn of_kinds(&self, kinds: &[u64]) -> Vec<(u64, &Vec<usize>)> {
        kinds.iter().filter_map(|kind| Some((*kind, self.of_kind.get(kind)?))).collect()
    }

    /// The first of these kinds under which there is this name.
    fn kind_with(&self, of_kinds: &[(u64, &Vec<usize>)], name: u64) -> Option<u64> {
        let (word, bit) = place_of(name, self.filter.len());
        if of_kinds.is_empty() || self.filter[word] & bit == 0 {
            return None;
        }
        let has = |places: &[usize]| places.iter().any(|place| self.groups[*place].1.binary_search(&name).is_ok());
        of_kinds.iter().find(|(_, places)| has(places)).map(|(kind, _)| *kind)
    }
}

/// The bit for this name in a filter of so many words, a power of two.
fn place_of(name: u64, words: usize) -> (usize, u64) {
    let mixed = name.wrapping_mul(0x9e37_79b9_7f4a_7c15);
    ((mixed >> 32) as usize & (words - 1), 1 << (mixed >> 58))
}

/// Puts the kinds and the names of each group in order, each once.
pub fn sort(groups: &mut Vec<Group>) {
    for (kinds, names) in groups.iter_mut() {
        for numbers in [kinds, names] {
            if !numbers.is_sorted_by(|one, next| one < next) {
                numbers.sort_unstable();
                numbers.dedup();
            }
        }
    }
    groups.retain(|(kinds, names)| !kinds.is_empty() && !names.is_empty());
}

/// The words that a file of keys starts with.
const KEYS: &[u8; 8] = b"keys   1";

/// Groups as bytes: how many there are, then for each how many kinds and names it has, and these.
pub fn write_groups(groups: &[Group]) -> Vec<u8> {
    let size: usize = groups.iter().map(|(kinds, names)| 2 + kinds.len() + names.len()).sum();
    let mut bytes = Vec::with_capacity(8 * (2 + size));
    bytes.extend(KEYS);
    let mut number = |number: u64| bytes.extend(number.to_le_bytes());
    number(groups.len() as u64);
    for (kinds, names) in groups {
        number(kinds.len() as u64);
        number(names.len() as u64);
        kinds.iter().chain(names).for_each(|one| number(*one));
    }
    bytes
}

/// The groups of [`write_groups`], or `None` where the bytes are none.
pub fn read_groups(bytes: &[u8]) -> Option<Vec<Group>> {
    let (words, []) = bytes.as_chunks::<8>() else { return None };
    let (first, words) = words.split_first()?;
    let mut numbers = words.iter().map(|word| u64::from_le_bytes(*word));
    let (count, mut left) = (numbers.next()?, words.len() - 1);
    let mut groups = Vec::new();
    for _ in 0..count {
        let (kinds, names) = (usize::try_from(numbers.next()?).ok()?, usize::try_from(numbers.next()?).ok()?);
        left = left.checked_sub(2)?.checked_sub(kinds)?.checked_sub(names)?;
        groups.push((numbers.by_ref().take(kinds).collect(), numbers.by_ref().take(names).collect()));
    }
    (first == KEYS && left == 0).then_some(groups)
}

/// The answer of a note, or that there is none.
pub fn answer(facts: &Facts, note: Option<NoteNo>) -> Answer {
    note.map_or(Answer::Absent, |note| facts.notes.get(note).answer.clone())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::message::Question;

    /// The questions among these notes, each once.
    fn questions(facts: &Facts, notes: &[NoteNo]) -> Set<QuestionNo> {
        notes.iter().map(|note| facts.notes.get(*note).question).collect()
    }

    fn note(facts: &mut Facts, name: &str, answer: &str) -> Item {
        Item::Note(facts.note(Question::File(name.to_owned()), Answer::Found(answer.to_owned())))
    }

    /// For small lists of lists, `changes` gives what a comparison of the two flat lists by hand gives, whichever way it takes.
    #[test]
    fn what_differs_is_what_the_flat_lists_say() {
        let (mut seed, mut both) = (7_u64, [0, 0]);
        let mut next = |below: u64| {
            seed = seed.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1);
            (seed >> 33) % below
        };
        for _ in 0..4000 {
            let (mut facts, mut views) = (Facts::default(), Views::default());
            // One state of the project is the answers and the lists. The other one has some of both changed.
            let mut lists: Vec<Vec<(bool, u64)>> = Vec::new();
            for list in 0..4 {
                let items = 1 + next(4);
                lists.push(
                    (0..items)
                        .map(|_| if list > 0 && next(2) == 0 { (true, next(list)) } else { (false, next(5)) })
                        .collect(),
                );
            }
            let mut answers = [0; 5];
            let mut state = |answers: &[u64; 5], lists: &[Vec<(bool, u64)>], facts: &mut Facts| {
                let mut made: Vec<ViewNo> = Vec::new();
                for list in lists {
                    let item = |(is_list, number): &(bool, u64)| {
                        if *is_list {
                            Item::View(made[*number as usize])
                        } else {
                            note(facts, &number.to_string(), &answers[*number as usize].to_string())
                        }
                    };
                    let items = list.iter().map(item).collect();
                    made.push(views.number(facts, items));
                }
                made[3]
            };
            let then = state(&answers, &lists, &mut facts);
            answers[next(5) as usize] = 1;
            if next(2) == 0 {
                let (list, by) = (next(4) as usize, next(2) as usize);
                lists[list].rotate_left(by);
                if next(2) == 0 && lists[list].len() > 1 {
                    lists[list].pop();
                }
            }
            let now = state(&answers, &lists, &mut facts);
            both[usize::from(views.all[then as usize].shape == views.all[now as usize].shape)] += 1;
            let set = views.changes(&facts, then, now);
            let found = views.set(set);
            let (then, now) = (views.flat(&facts, then), views.flat(&facts, now));
            let of =
                |list: &[NoteNo], question| list.iter().position(|note| facts.notes.get(*note).question == question);
            let pairs: Vec<Pair> = found.pairs.iter().map(|pair| views.pair(*pair)).collect();
            // The questions that one that moved passed.
            let passed = |question| {
                let is = |note: &NoteNo| facts.notes.get(*note).question == question;
                let moved = found.moved.iter().find(|(note, _)| is(note));
                moved.map(|(_, passed)| {
                    views.passed(*passed).iter().map(|note| facts.notes.get(*note).question).collect::<Set<_>>()
                })
            };
            for question in questions(&facts, &[&then[..], &now[..]].concat()) {
                match (of(&then, question), of(&now, question)) {
                    (Some(a), None) => assert!(pairs.contains(&(Some(then[a]), None)) && found.list),
                    (None, Some(b)) => assert!(pairs.contains(&(None, Some(now[b]))) && found.list),
                    (Some(a), Some(b)) if then[a] != now[b] => {
                        assert!(pairs.contains(&(Some(then[a]), Some(now[b]))));
                    }
                    _ => {}
                }
                // Of two questions that changed places, one moved and passed the other.
                for other in questions(&facts, &then) {
                    if let (Some(a), Some(b), Some(c), Some(d)) =
                        (of(&then, question), of(&now, question), of(&then, other), of(&now, other))
                        && (a < c) != (b < d)
                    {
                        let has = |one, other: &QuestionNo| passed(one).is_some_and(|passed| passed.contains(other));
                        assert!(found.list && (has(question, &other) || has(other, &question)));
                    } else if let Some(passed) = passed(question)
                        && of(&then, other).is_some()
                    {
                        assert!(!passed.contains(&other));
                    }
                }
            }
            if then == now {
                assert_eq!(*found, Changes::default());
            }
        }
        assert!(both.iter().all(|count| *count > 500), "both ways were taken: {both:?}");
    }

    #[test]
    fn a_list_is_the_same_by_its_digest_alone_only_where_all_in_it_is() {
        let (mut facts, mut views) = (Facts::default(), Views::default());
        let (a, b, other) = (note(&mut facts, "a", "1"), note(&mut facts, "b", "1"), note(&mut facts, "b", "2"));
        let inner = views.number(&facts, vec![a, b]);
        let one = views.number(&facts, vec![Item::View(inner), other]);
        let digests = [vec![a, b], vec![b, a], vec![a, other], vec![a], vec![]]
            .map(|items| views.number(&facts, items))
            .map(|view| views.digest(view));
        assert_eq!(digests[0], views.digest(inner));
        for (place, digest) in digests.iter().enumerate() {
            assert!(!digests[..place].contains(digest) && *digest != views.digest(one));
        }
        // Read into another process, it is the same list, and one whose part is missing is none.
        let (mut read, mut facts_there) = (Views::default(), Facts::default());
        let file = |view: ViewNo| {
            let (name, bytes) = file::write_views(&facts, &views, &[view]);
            UnreadViews::new(&name, bytes).unwrap()
        };
        read.add_files(vec![file(one)]);
        assert_eq!(read.find(&mut facts_there, &views.digest(one)), None);
        read.add_files(vec![file(one), file(inner)]);
        let back = read.find(&mut facts_there, &views.digest(one)).unwrap();
        let text = |facts: &Facts, notes: Vec<NoteNo>| {
            notes
                .iter()
                .map(|note| format!("{:?} {:?}", facts.question(*note), facts.notes.get(*note).answer))
                .collect::<Vec<_>>()
        };
        let there = read.flat(&facts_there, back);
        assert_eq!(text(&facts_there, there), text(&facts, views.flat(&facts, one)));
    }

    #[test]
    fn keys_are_found_by_kind_and_name() {
        let names: Vec<u64> = (0..3000).map(|number| number * number * 7919).collect();
        let groups = vec![(vec![2, 1], names.iter().rev().copied().collect()), (vec![3], vec![5]), (vec![9], vec![])];
        let keys = Keys::new(groups.clone());
        assert_eq!(keys.first_of(&[(vec![1], vec![6, 7919])]), Some((1, 7919)));
        assert_eq!(keys.first_of(&[(vec![3], vec![7919]), (vec![9], vec![5])]), None);
        assert_eq!(keys.first_of(&[(vec![8, 3], vec![5])]), Some((3, 5)));
        for number in 0..3000 {
            assert_eq!(keys.first_of(&[(vec![2], vec![number])]).is_some(), names.contains(&number));
        }
        let mut sorted = groups;
        sort(&mut sorted);
        let bytes = write_groups(&sorted);
        assert_eq!(read_groups(&bytes), Some(sorted));
        assert_eq!(read_groups(&bytes[..bytes.len() - 8]), None);
        assert_eq!(read_groups(&[&bytes[..], &[0; 8]].concat()), None);
    }
}
