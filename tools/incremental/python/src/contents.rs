//! What a pickle holds, as digests that are the same for equal contents and others for others.
//!
//! A pickle also says what no reader of its value can see, and what is another thing in each process: which of two equal
//! texts are one object, the random name that cloudpickle gives each class, the order of a set of classes, which is that of
//! their addresses, and the address in the name that pydantic gives a class. These are left out. The places of the code in
//! its source files are in a digest of their own. A path below a directory that may lie elsewhere has a word for that one.

use incremental::world::digest;
use std::borrow::Cow;
use std::collections::HashSet;

/// Whether a class of this name lies at this address of the process.
pub type IsNamed<'a> = dyn FnMut(&str, u64) -> Result<bool, String> + 'a;

/// What is the same in no two processes, or no two directories.
pub struct Leaves<'a> {
    /// The random names of classes.
    pub random: &'a HashSet<String>,
    pub is_named: &'a mut IsNamed<'a>,
    /// The directories that may lie elsewhere. Where one lies in another one, it comes first.
    pub places: &'a [Vec<u8>],
}

/// The digests of all else and of the places of its code in the source files.
pub fn contents(pickle: &[u8], leaves: Leaves) -> Result<(String, String), String> {
    let (others, lines) = without_lines(entries(pickle, leaves)?);
    Ok((digest(&others), digest(&lines)))
}

#[derive(Clone, PartialEq, Eq)]
enum Entry<'p> {
    /// A text in parts: what stands there, or the number of a place.
    Text(Vec<Part<'p>>),
    /// A name in a module, as the bytes of both.
    Name(Vec<u8>),
    Bytes(&'p [u8]),
    /// What the pickle numbered and is none of those, by the order in which it came.
    Again(u64),
    /// Each other operation, with its argument.
    Other(u8, &'p [u8]),
}

#[derive(Clone, PartialEq, Eq)]
enum Part<'p> {
    Is(Cow<'p, [u8]>),
    Place(u8),
}

impl Entry<'_> {
    /// Adds this to `to`, so that no other list of entries gives the same bytes.
    fn write(&self, to: &mut Vec<u8>) {
        let sized = |to: &mut Vec<u8>, kind: u8, bytes: &[u8]| {
            to.push(kind);
            to.extend_from_slice(&(bytes.len() as u64).to_le_bytes());
            to.extend_from_slice(bytes);
        };
        match self {
            Self::Text(parts) => {
                to.push(b't');
                to.extend_from_slice(&(parts.len() as u64).to_le_bytes());
                for part in parts {
                    match part {
                        Part::Is(text) => sized(to, b'i', text),
                        Part::Place(number) => to.extend_from_slice(&[b'p', *number]),
                    }
                }
            }
            Self::Name(both) => sized(to, b'n', both),
            Self::Bytes(bytes) => sized(to, b'b', bytes),
            Self::Again(number) => sized(to, b'a', &number.to_le_bytes()),
            Self::Other(op, argument) => {
                to.push(b'o');
                sized(to, *op, argument);
            }
        }
    }

    fn is_number(&self) -> bool {
        matches!(self, Self::Other(b'J' | b'K' | b'M', _))
    }

    fn is(&self, text: &[u8]) -> bool {
        matches!(self, Self::Text(parts) if matches!(&parts[..], [Part::Is(one)] if **one == *text))
    }
}

const MARK: u8 = b'(';
const STACK_GLOBAL: u8 = 0x93;
const MEMOIZE: u8 = 0x94;
const ADDITEMS: u8 = 0x90;
const FROZENSET: u8 = 0x91;

/// The argument of the operation at the start of `rest`, and what comes behind it.
fn argument(op: u8, rest: &[u8]) -> Option<(&[u8], &[u8])> {
    let sized = |width: usize| {
        let (size, rest) = rest.split_at_checked(width)?;
        let mut eight = [0; 8];
        eight[..width].copy_from_slice(size);
        rest.split_at_checked(usize::try_from(u64::from_le_bytes(eight)).ok()?)
    };
    match op {
        b'K' | b'h' | b'q' | 0x82 | 0x80 => rest.split_at_checked(1),
        b'M' | 0x83 => rest.split_at_checked(2),
        b'J' | b'j' | b'r' | 0x84 => rest.split_at_checked(4),
        b'G' | 0x95 => rest.split_at_checked(8),
        0x8a | b'U' | b'C' | 0x8c => sized(1),
        0x8b | b'T' | b'B' | b'X' => sized(4),
        0x8e | 0x96 | 0x8d => sized(8),
        // NEXT_BUFFER, READONLY_BUFFER, NONE, NEWTRUE, NEWFALSE, the empty ones, what builds, and STOP.
        0x97 | 0x98 | b'N' | 0x88 | 0x89 | b']' | b'a' | b'e' | b'l' | b')' | b't' | 0x85
        | 0x86 | 0x87 | b'}' | b'd' | b's' | b'u' | 0x8f | ADDITEMS | FROZENSET | b'0' | b'2'
        | MARK | b'1' | MEMOIZE | STACK_GLOBAL | b'R' | b'b' | b'o' | 0x81 | 0x92 | b'.' | b'Q' => {
            Some((&[], rest))
        }
        // The rest are of old protocols, whose arguments end with their line. Nothing here writes them.
        _ => None,
    }
}

fn number_of(argument: &[u8]) -> u64 {
    argument
        .iter()
        .rev()
        .fold(0, |number, byte| number << 8 | u64::from(*byte))
}

fn entries<'p>(pickle: &'p [u8], mut leaves: Leaves) -> Result<Vec<Entry<'p>>, String> {
    // What the pickle numbered: one of which no reader can tell whether it is another object, or the order of the others.
    let mut numbered: Vec<Entry> = Vec::new();
    let mut others = 0;
    let (mut found, mut marks): (Vec<Entry>, Vec<usize>) = (Vec::new(), Vec::new());
    let mut last: Option<Entry> = None;
    let mut rest = pickle;
    while let Some((op, behind)) = rest.split_first() {
        let op = *op;
        let (argument, behind) = argument(op, behind).ok_or_else(|| {
            format!(
                "operation {op:#x} at byte {} of a pickle is not known",
                pickle.len() - rest.len()
            )
        })?;
        rest = behind;
        match op {
            // The protocol, and the size of what comes.
            0x80 | 0x95 => continue,
            MEMOIZE => {
                numbered.push(last.clone().unwrap_or_else(|| {
                    others += 1;
                    Entry::Again(others - 1)
                }));
                continue;
            }
            b'h' | b'j' => {
                let one = usize::try_from(number_of(argument))
                    .ok()
                    .and_then(|number| numbered.get(number));
                let one = one
                    .ok_or("a pickle names an object that it did not number")?
                    .clone();
                last = (!matches!(one, Entry::Again(_))).then(|| one.clone());
                found.push(one);
                continue;
            }
            _ => last = None,
        }
        match op {
            MARK => marks.push(found.len()),
            b'e' | b'l' | b't' | b'd' | b'u' | ADDITEMS | FROZENSET | b'1' | b'o' => {
                let since = marks
                    .pop()
                    .ok_or("a pickle has no mark where it needs one")?
                    + 1;
                let all = found.get_mut(since..).unwrap_or_default();
                if matches!(op, ADDITEMS | FROZENSET)
                    && all.iter().all(|one| matches!(one, Entry::Name(_)))
                {
                    all.sort_by_cached_key(|one| {
                        if let Entry::Name(name) = one {
                            name.clone()
                        } else {
                            Vec::new()
                        }
                    });
                }
            }
            _ => {}
        }
        match op {
            STACK_GLOBAL => {
                let (Some(name), Some(module)) = (found.pop(), found.pop()) else {
                    return Err("a pickle has a name without its two texts".to_owned());
                };
                let mut both = Vec::new();
                module.write(&mut both);
                name.write(&mut both);
                last = Some(Entry::Name(both));
            }
            0x8c | b'X' | 0x8d => last = Some(text(argument, &mut leaves)?),
            b'C' | b'B' | 0x8e => last = Some(Entry::Bytes(argument)),
            _ => {
                found.push(Entry::Other(op, argument));
                continue;
            }
        }
        found.extend(last.clone());
    }
    Ok(found)
}

fn text<'p>(text: &'p [u8], leaves: &mut Leaves) -> Result<Entry<'p>, String> {
    if std::str::from_utf8(text).is_ok_and(|text| leaves.random.contains(text)) {
        return Ok(Entry::Text(Vec::new()));
    }
    let text = without_address(text, leaves.is_named)?;
    Ok(Entry::Text(without_places(text, leaves.places)))
}

/// The first `:` before a number, and the end of that number.
fn address(text: &[u8]) -> Option<(usize, usize)> {
    let mut from = 0;
    while let Some(at) = text[from..]
        .iter()
        .position(|byte| *byte == b':')
        .map(|at| at + from)
    {
        let digits = text[at + 1..]
            .iter()
            .take_while(|byte| byte.is_ascii_digit())
            .count();
        if digits > 0 {
            return Some((at, at + 1 + digits));
        }
        from = at + 1;
    }
    None
}

/// Pydantic names a type in its schema by module, name and address: `lib.Pair:94210[int:9311]`. Only a text that begins with a
/// name and the address of just that type is such a one. In any other a number after a colon is the user's.
fn without_address<'p>(text: &'p [u8], is_named: &mut IsNamed) -> Result<Cow<'p, [u8]>, String> {
    let of_type = address(text).and_then(|(at, end)| {
        let name = std::str::from_utf8(&text[..at])
            .ok()
            .filter(|name| !name.is_empty())?;
        Some((
            name,
            std::str::from_utf8(&text[at + 1..end])
                .ok()?
                .parse::<u64>()
                .ok()?,
        ))
    });
    match of_type {
        Some((name, number)) if is_named(name, number)? => {
            let (mut left, mut without) = (text, Vec::with_capacity(text.len()));
            while let Some((at, end)) = address(left) {
                without.extend_from_slice(&left[..at]);
                left = &left[end..];
            }
            without.extend_from_slice(left);
            Ok(Cow::Owned(without))
        }
        _ => Ok(Cow::Borrowed(text)),
    }
}

/// The text in parts, with the number of a place for its whole path, alone or before something below it, and not for a
/// directory beside it whose name begins the same.
fn without_places<'p>(text: Cow<'p, [u8]>, places: &[Vec<u8>]) -> Vec<Part<'p>> {
    let of_word = |byte: u8| {
        byte.is_ascii_alphanumeric() || matches!(byte, b'_' | b'.' | b'-') || byte >= 0x80
    };
    let starts = |at: usize| {
        let is_here = |place: &Vec<u8>| {
            text[at..]
                .strip_prefix(&place[..])
                .is_some_and(|rest| matches!(rest.first(), None | Some(b'/' | b':')))
        };
        if text[at] != b'/' || at > 0 && of_word(text[at - 1]) {
            return None;
        }
        let number = places
            .iter()
            .position(|place| !place.is_empty() && is_here(place))?;
        Some((u8::try_from(number).ok()?, at + places[number].len()))
    };
    let (mut parts, mut from, mut at) = (Vec::new(), 0, 0);
    while at < text.len() {
        match starts(at) {
            Some((number, end)) => {
                parts.push(Part::Is(Cow::Owned(text[from..at].to_vec())));
                parts.push(Part::Place(number));
                (from, at) = (end, end);
            }
            None => at += 1,
        }
    }
    if parts.is_empty() {
        return vec![Part::Is(text)];
    }
    parts.push(Part::Is(Cow::Owned(text[from..].to_vec())));
    parts
}

/// The entries without the places of code in the source files, and these. A code object is written as its names, the number of
/// its first line, the table of its lines and columns, and the table of its handlers: a whole number and two byte strings in
/// a row. A class has the number of its first line by a name. Whatever else has one of these forms is in the second list too,
/// so nothing is in neither.
fn without_lines(found: Vec<Entry>) -> (Vec<u8>, Vec<u8>) {
    let (mut others, mut lines) = (Vec::new(), Vec::new());
    let is_bytes = |at: usize| matches!(found.get(at), Some(Entry::Bytes(_)));
    let mut at = 0;
    while at < found.len() {
        let is_number = found[at].is_number();
        if is_number && at > 0 && found[at - 1].is(b"__firstlineno__") {
            found[at].write(&mut lines);
            others.push(b'.');
            at += 1;
        } else if is_number && is_bytes(at + 1) && is_bytes(at + 2) {
            found[at].write(&mut lines);
            found[at + 1].write(&mut lines);
            others.push(b'.');
            at += 2;
        } else {
            found[at].write(&mut others);
            at += 1;
        }
    }
    (others, lines)
}
