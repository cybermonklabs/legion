//! The bytes of Lean's records (`Lean.ModuleUsage.Enc`), and the hash of a name (`Lean.Name.hash`).

use incremental::{Error, Result};

/// A name as the bytes that stand for it.
pub type Name<'a> = &'a [u8];

/// A digest of 128 bits, the high part first.
pub type Digest = [u64; 2];

/// Reads a record. It refuses what the writer does not write.
pub struct Dec<'a> {
    bytes: &'a [u8],
    at: usize,
}

/// These bytes in hexadecimal.
pub fn hex(bytes: &[u8]) -> String {
    const DIGITS: &[u8; 16] = b"0123456789abcdef";
    bytes.iter().flat_map(|byte| [byte >> 4, byte & 15]).map(|digit| char::from(DIGITS[usize::from(digit)])).collect()
}

fn wrong<T>(what: impl Into<String>) -> Result<T> {
    Err(Error::new(what))
}

impl<'a> Dec<'a> {
    /// A record of this kind and version, after its first bytes.
    pub fn open(bytes: &'a [u8], magic: &[u8; 4], version: u64) -> Result<Self> {
        let mut from = Self { bytes, at: 0 };
        if from.take(4)? != magic {
            return wrong("another kind of record");
        }
        match from.number()? {
            found if found == version => Ok(from),
            found => wrong(format!("version {found} of its format, and this reads {version}")),
        }
    }

    /// Where it stands.
    pub fn at(&self) -> usize {
        self.at
    }

    /// The bytes from here on.
    pub fn rest(&self) -> &'a [u8] {
        &self.bytes[self.at..]
    }

    /// The next bytes, so many.
    pub fn take(&mut self, count: usize) -> Result<&'a [u8]> {
        let end = self.at.checked_add(count).filter(|end| *end <= self.bytes.len());
        let end = end.ok_or_else(|| Error::new("it ends too early"))?;
        let part = &self.bytes[self.at..end];
        self.at = end;
        Ok(part)
    }

    /// One byte.
    pub fn byte(&mut self) -> Result<u8> {
        Ok(self.take(1)?[0])
    }

    /// Yes or no, as the byte 1 or 0.
    pub fn flag(&mut self) -> Result<bool> {
        match self.byte()? {
            0 => Ok(false),
            1 => Ok(true),
            other => wrong(format!("{other} where it has to say yes or no")),
        }
    }

    /// Eight bytes, the lowest first.
    pub fn word(&mut self) -> Result<u64> {
        let word = self.take(8)?;
        Ok(u64::from_le_bytes(word.try_into().expect("they are eight")))
    }

    /// A number in seven bits a byte.
    pub fn number(&mut self) -> Result<u64> {
        let mut value = 0;
        for place in 0..10 {
            let byte = self.byte()?;
            if place == 9 && byte > 1 {
                break;
            }
            value |= u64::from(byte & 0x7f) << (7 * place);
            if byte < 0x80 {
                return if byte == 0 && place > 0 {
                    wrong("a number has a byte that it does not need")
                } else {
                    Ok(value)
                };
            }
        }
        wrong("a number has more than 64 bits")
    }

    /// How many things follow.
    pub fn count(&mut self) -> Result<usize> {
        usize::try_from(self.number()?).or_else(|_| wrong("a count is too large"))
    }

    /// A digest.
    pub fn digest(&mut self) -> Result<Digest> {
        Ok([self.word()?, self.word()?])
    }

    /// A text.
    pub fn text(&mut self) -> Result<&'a str> {
        let size = usize::try_from(self.word()?).or_else(|_| wrong("a text is too long"))?;
        std::str::from_utf8(self.take(size)?).or_else(|_| wrong("a text is not UTF-8"))
    }

    /// A natural number as its digits.
    fn digits(&mut self) -> Result<u64> {
        let text = self.text()?;
        let is_plain = text == "0" || !text.starts_with(['0', '+']);
        text.parse().ok().filter(|_| is_plain).ok_or_else(|| Error::new("a text is no number"))
    }

    /// A name.
    pub fn name(&mut self) -> Result<Name<'a>> {
        let from = self.at;
        for _ in 0..self.digits()? {
            match self.byte()? {
                1 => drop(self.text()?),
                2 => drop(self.digits()?),
                tag => return wrong(format!("a part of a name has the tag {tag}")),
            }
        }
        Ok(&self.bytes[from..self.at])
    }

    /// Bytes with their count.
    pub fn bytes(&mut self) -> Result<&'a [u8]> {
        let size = self.count()?;
        self.take(size)
    }

    /// Numbers of 64 bits in rising order, each once.
    pub fn hashes(&mut self) -> Result<Hashes<'a>> {
        let bytes = self.bytes()?;
        let (words, []) = bytes.as_chunks() else {
            return wrong("a list of hashes is cut");
        };
        let hashes = Hashes(words);
        if hashes.iter().zip(hashes.iter().skip(1)).any(|(one, next)| one >= next) {
            return wrong("a list of hashes is not in order");
        }
        Ok(hashes)
    }

    /// That nothing is left.
    pub fn end(&self) -> Result<()> {
        if self.at == self.bytes.len() { Ok(()) } else { wrong("it goes on after its end") }
    }
}

/// A set of names, each as its hash.
#[derive(Clone, Copy, Debug, Default)]
pub struct Hashes<'a>(&'a [[u8; 8]]);

impl Hashes<'_> {
    /// Each hash, in rising order.
    pub fn iter(&self) -> impl Iterator<Item = u64> {
        self.0.iter().map(|word| u64::from_le_bytes(*word))
    }

    /// Whether this one is there.
    pub fn has(&self, hash: u64) -> bool {
        self.0.binary_search_by(|word| u64::from_le_bytes(*word).cmp(&hash)).is_ok()
    }

    /// Whether there is none.
    pub fn is_empty(&self) -> bool {
        self.0.is_empty()
    }
}

/// `String.hash`.
pub fn hash_of_text(text: &str) -> u64 {
    const M: u64 = 0xc6a4_a793_5bd1_e995;
    let (words, rest) = text.as_bytes().as_chunks::<8>();
    let mut hash = 11 ^ (text.len() as u64).wrapping_mul(M);
    for word in words {
        let word = u64::from_le_bytes(*word).wrapping_mul(M);
        hash = (hash ^ (word ^ word >> 47).wrapping_mul(M)).wrapping_mul(M);
    }
    if !rest.is_empty() {
        let mut word = [0; 8];
        word[..rest.len()].copy_from_slice(rest);
        hash = (hash ^ u64::from_le_bytes(word)).wrapping_mul(M);
    }
    hash = (hash ^ hash >> 47).wrapping_mul(M);
    hash ^ hash >> 47
}

/// `mixHash`.
pub fn mix(hash: u64, with: u64) -> u64 {
    const M: u64 = 0xc6a4_a793_5bd1_e995;
    let with = with.wrapping_mul(M);
    (hash ^ (with ^ with >> 47 ^ M)).wrapping_mul(M)
}

/// The hash of the anonymous name.
pub const ANONYMOUS: u64 = 1723;

/// The hash of the name that is this one with a text added to it.
pub fn with_last(name: u64, last: &str) -> u64 {
    mix(name, hash_of_text(last))
}

/// The hashes of the name's beginnings: the anonymous one first, and the whole name last.
pub fn prefixes(name: Name) -> Result<Vec<u64>> {
    let mut from = Dec { bytes: name, at: 0 };
    let mut all = vec![ANONYMOUS];
    for _ in 0..from.digits()? {
        let before = *all.last().expect("it has the anonymous one");
        all.push(match from.byte()? {
            1 => with_last(before, from.text()?),
            _ => mix(before, from.digits()?),
        });
    }
    Ok(all)
}

/// The same for a name as Lean prints it: with dots between its parts, a number as its digits, and a text that is no plain word
/// between « and ».
pub fn prefixes_of_text(text: &str) -> Result<Vec<u64>> {
    let mut all = vec![ANONYMOUS];
    let mut rest = if text == "[anonymous]" { None } else { Some(text) };
    while let Some(text) = rest {
        let before = *all.last().expect("it has the anonymous one");
        let (part, after) = match text.strip_prefix('«') {
            Some(text) => text.split_once('»').ok_or_else(|| Error::new("a name has no » after «"))?,
            None => text.split_at(text.find('.').unwrap_or(text.len())),
        };
        let is_number = !text.starts_with('«') && part.starts_with(|first: char| first.is_ascii_digit());
        all.push(if is_number {
            mix(before, part.parse().or_else(|_| wrong("a part of a name is no number"))?)
        } else {
            with_last(before, part)
        });
        rest = match after.strip_prefix('.') {
            None if after.is_empty() => None,
            None => return wrong("a name has a part that Lean does not print so"),
            rest => rest,
        };
    }
    Ok(all)
}

/// `Name.hash`.
pub fn hash(name: Name) -> Result<u64> {
    Ok(split(name)?.whole)
}

/// The hashes of a name and of the name without its last part, and that part where it is a text.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Split<'a> {
    /// `Name.hash`.
    pub whole: u64,
    /// The same of all but the last part.
    pub front: u64,
    /// The last part.
    pub last: Option<&'a str>,
}

/// A name as its hashes.
pub fn split(name: Name) -> Result<Split> {
    let mut from = Dec { bytes: name, at: 0 };
    let mut all = Split { whole: ANONYMOUS, front: ANONYMOUS, last: None };
    for _ in 0..from.digits()? {
        all.front = all.whole;
        all.last = if from.byte()? == 1 { Some(from.text()?) } else { None };
        all.whole = match all.last {
            Some(last) => with_last(all.front, last),
            None => mix(all.front, from.digits()?),
        };
    }
    Ok(all)
}

/// A name for people.
pub fn text(name: Name) -> Result<String> {
    let mut from = Dec { bytes: name, at: 0 };
    let mut parts = Vec::new();
    for _ in 0..from.digits()? {
        parts.push(if from.byte()? == 1 { from.text()?.to_owned() } else { from.digits()?.to_string() });
    }
    Ok(parts.join("."))
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The values that Lean prints for them.
    #[test]
    fn the_hashes_are_those_of_lean() {
        assert_eq!(hash_of_text(""), 9_877_294_847_684_254_529);
        assert_eq!(hash_of_text("Nat"), 7_337_748_955_408_223_552);
        assert_eq!(hash_of_text("abcdefghi"), 4_853_633_868_021_991_863);
        assert_eq!(mix(1, 2), 16_582_581_243_253_999_004);
        let nat = with_last(ANONYMOUS, "Nat");
        assert_eq!(nat, 11_442_535_297_760_353_691);
        assert_eq!(with_last(nat, "add"), 17_073_733_886_952_259_026);
        assert_eq!(mix(nat, 5), 14_711_088_523_483_246_013);
    }

    #[test]
    fn a_name_as_lean_prints_it() {
        // `A.«b.c».«2».3`, and what Lean writes for it.
        let mut bytes = Vec::new();
        let text = |to: &mut Vec<u8>, text: &str| {
            to.extend((text.len() as u64).to_le_bytes());
            to.extend(text.as_bytes());
        };
        text(&mut bytes, "4");
        for part in ["A", "b.c", "2"] {
            bytes.push(1);
            text(&mut bytes, part);
        }
        bytes.push(2);
        text(&mut bytes, "3");
        assert_eq!(prefixes_of_text("A.«b.c».«2».3").unwrap(), prefixes(&bytes).unwrap());
        assert_eq!(prefixes_of_text("[anonymous]").unwrap(), [ANONYMOUS]);
        assert!(["A.«b", "«a»b", "A.2b"].iter().all(|text| prefixes_of_text(text).is_err()));
    }

    #[test]
    fn a_count_that_no_file_can_have() {
        let mut from = Dec::open(b"KIND\x01\x05", b"KIND", 1).unwrap();
        assert!(from.take(usize::MAX).is_err());
        assert!(from.take(2).is_err());
        // What could not be read is still there.
        assert_eq!(from.byte().unwrap(), 5);
        assert!(from.byte().is_err() && from.end().is_ok());
    }
}
