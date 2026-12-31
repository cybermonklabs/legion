//! What a store says of a variable in place of its value.
//!
//! A variable can hold a password, and a store is copied, shared and kept for weeks. So no value goes into one. A record has
//! a digest made with a key ([`Key`]) that the host keeps apart from its store: whoever reads the store without the key can
//! not even try values. Two runs with the same key can tell that the value is the same, and two with other keys can not,
//! which then counts as another value. The arguments of a plug-in are hidden in the same way.
//!
//! Some variables hold no secret by what they are for, such as the time zone. Their digest is made without the key, so that
//! machines whose keys differ share results that rest on them.

use crate::message::{Answer, Question};
use crate::world::hex;
use crate::{On, Result};
use sha2::{Digest, Sha256};
use std::fs::File;
use std::io::Read;

/// The variables of the system and of common libraries that hold no secret. A name that ends with `*` stands for all that
/// begin so. A host adds those of its language.
const PLAIN: [&str; 26] = [
    "CI",
    "COLUMNS",
    "HOME",
    "LANG",
    "LANGUAGE",
    "LC_*",
    "LD_LIBRARY_PATH",
    "LINES",
    "LOGNAME",
    "MALLOC_ARENA_MAX",
    "MKL_NUM_THREADS",
    "NO_COLOR",
    "OMP_*",
    "OPENBLAS_NUM_THREADS",
    "PATH",
    "PWD",
    "SHELL",
    "SHLVL",
    "SOURCE_DATE_EPOCH",
    "TEMP",
    "TERM",
    "TMP",
    "TMPDIR",
    "TZ",
    "TZDIR",
    "USER",
];

const WITH_KEY: &str = "hmac:";
const WITHOUT: &str = "sha256:";

/// What digests of values are made with.
#[derive(Clone, PartialEq, Eq)]
pub struct Key([u8; 32]);

impl Key {
    /// This key, or nothing where it has not 32 bytes.
    pub fn new(bytes: &[u8]) -> Option<Self> {
        bytes.try_into().ok().map(Self)
    }

    /// A key that nobody has.
    pub fn random() -> Result<Self> {
        let (from, mut key) = ("/dev/urandom", [0; 32]);
        File::open(from).and_then(|mut random| random.read_exact(&mut key)).on(from)?;
        Ok(Self(key))
    }

    pub(crate) fn bytes(&self) -> &[u8] {
        &self.0
    }

    /// HMAC-SHA256 (RFC 2104) of these parts, one after the other. A key of 32 bytes is filled up with zeros to a block.
    fn code(&self, parts: &[&[u8]]) -> Sha256 {
        let pad = |with: u8| {
            let mut block = [with; 64];
            block.iter_mut().zip(self.0).for_each(|(byte, key)| *byte ^= key);
            Sha256::new_with_prefix(block)
        };
        let inner = parts.iter().fold(pad(0x36), |hash, part| hash.chain_update(part));
        pad(0x5c).chain_update(inner.finalize())
    }

    /// What tells this key from another one, and nothing else about it.
    fn name(&self) -> String {
        hex(self.code(&[b"the name of this key"]))[..12].to_owned()
    }
}

/// How the values of variables are hidden.
#[derive(Clone)]
pub struct Hidden {
    key: Key,
    name: String,
    plain: Vec<String>,
}

impl Hidden {
    /// With this key, but for the variables that `plain` names beside those of every system.
    pub fn new(key: Key, plain: Vec<String>) -> Self {
        Self { name: key.name(), key, plain }
    }

    /// Whether this variable holds no secret.
    fn is_plain(&self, variable: &str) -> bool {
        let names = |one: &str| one.strip_suffix('*').map_or(one == variable, |start| variable.starts_with(start));
        PLAIN.into_iter().chain(self.plain.iter().map(String::as_str)).any(names)
    }

    /// What stands for this value of this variable. The name counts too, so that nobody sees that two have the same value.
    pub fn value(&self, variable: &str, value: &str) -> String {
        let parts = [variable.as_bytes(), b"\0", value.as_bytes()];
        if self.is_plain(variable) {
            format!("{WITHOUT}{}", hex(Sha256::new_with_prefix(parts.concat())))
        } else {
            format!("{WITH_KEY}{}:{}", self.name, hex(self.key.code(&parts)))
        }
    }

    /// Whether this text is already what stands for a value of this variable ([`Hidden::value`]): with this key, or as the
    /// digest of a variable that holds no secret. A host that carries a run's answer into a record gives that form, and it
    /// is noted as it is ([`crate::world::World::hide`]); hidden again, it would never equal the answer of now.
    pub fn stands_for_a_value(&self, variable: &str, text: &str) -> bool {
        let is_digest =
            |rest: &str| rest.len() == 64 && rest.bytes().all(|byte| matches!(byte, b'0'..=b'9' | b'a'..=b'f'));
        if self.is_plain(variable) {
            return text.strip_prefix(WITHOUT).is_some_and(is_digest);
        }
        let of_this_key = text.strip_prefix(WITH_KEY).and_then(|rest| rest.strip_prefix(self.name.as_str()));
        of_this_key.and_then(|rest| rest.strip_prefix(':')).is_some_and(is_digest)
    }

    /// What stands in a store for the answer of a program of `--answers`, given as the plain digest of its bytes, its words
    /// and what it printed ([`crate::answers::ask`]). What it printed can be a password, and the rest is in the project, so
    /// the digest is made with the key: whoever reads the store can not try outputs against it. A run with another key has
    /// another answer, and runs what rests on it.
    pub fn answer(&self, digest: &str) -> String {
        format!("{WITH_KEY}{}:{}", self.name, hex(self.key.code(&[b"the answer of a program\0", digest.as_bytes()])))
    }
}

/// Whether both answers about a variable stand for values that nobody can compare, since they were noted with two keys.
pub fn are_of_two_keys(one: &Answer, other: &Answer) -> bool {
    fn key(answer: &Answer) -> Option<&str> {
        let Answer::Found(text) = answer else { return None };
        text.strip_prefix(WITH_KEY)?.split_once(':').map(|(key, _)| key)
    }
    matches!((key(one), key(other)), (Some(one), Some(other)) if one != other)
}

/// By which name the answer to this question is hidden, where it can hold a secret: a variable has its own, and the arguments
/// have one that no variable can have.
pub(crate) fn name_of(question: &Question) -> Option<&str> {
    match question {
        Question::Variable(name) => Some(name),
        Question::Arguments(()) => Some("=arguments"),
        _ => None,
    }
}

/// Whether this answer to a question that [`name_of`] names can go into a store.
pub(crate) fn is_hidden(answer: &Answer) -> bool {
    !matches!(answer, Answer::Found(text) if !text.starts_with(WITH_KEY) && !text.starts_with(WITHOUT))
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The cases 1 and 2 of RFC 4231, whose keys are shorter than 32 bytes and so filled up with the same zeros.
    #[test]
    fn the_code_is_that_of_the_standard() {
        let key = |start: &[u8]| {
            let mut key = [0; 32];
            key[..start.len()].copy_from_slice(start);
            Key(key)
        };
        let first = hex(key(&[0x0b; 20]).code(&[b"Hi ", b"There"]));
        assert_eq!(first, "b0344c61d8db38535ca8afceaf0bf12b881dc200c9833da726e9376c2e32cff7");
        let second = hex(key(b"Jefe").code(&[b"what do ya want ", b"for nothing?"]));
        assert_eq!(second, "5bdcc146bf60754e6a042426089575c75a003f089d2739839dec58b964ec3843");
    }

    #[test]
    fn a_value_is_the_same_with_the_same_key_alone() {
        let hidden = |key: u8| Hidden::new(Key([key; 32]), vec!["MINE_*".to_owned()]);
        let value = |key: u8, variable: &str, value: &str| Answer::Found(hidden(key).value(variable, value));
        assert_eq!(value(1, "TOKEN", "a"), value(1, "TOKEN", "a"));
        assert_ne!(value(1, "TOKEN", "a"), value(1, "TOKEN", "b"));
        assert_ne!(value(1, "TOKEN", "a"), value(1, "OTHER", "a"));
        assert_ne!(value(1, "TOKEN", "a"), value(2, "TOKEN", "a"));
        assert!(are_of_two_keys(&value(1, "TOKEN", "a"), &value(2, "TOKEN", "a")));
        assert!(!are_of_two_keys(&value(1, "TOKEN", "a"), &value(1, "TOKEN", "b")));
        for plain in ["TZ", "LC_ALL", "MINE_1"] {
            assert_eq!(value(1, plain, "a"), value(2, plain, "a"), "{plain}");
            assert!(!are_of_two_keys(&value(1, plain, "a"), &value(2, plain, "b")), "{plain}");
        }
        assert_ne!(value(1, "TZ_TOKEN", "a"), value(2, "TZ_TOKEN", "a"), "only the whole name counts");
    }

    #[test]
    fn what_stands_for_a_value_is_told_from_a_value() {
        let hidden = |key: u8| Hidden::new(Key([key; 32]), vec!["MINE_*".to_owned()]);
        let (one, other) = (hidden(1), hidden(2));
        for variable in ["TOKEN", "TZ", "MINE_1"] {
            let noted = one.value(variable, "a");
            assert!(one.stands_for_a_value(variable, &noted), "{variable}");
            assert!(!one.stands_for_a_value(variable, "a"), "a value is no such form: {variable}");
            assert!(!one.stands_for_a_value(variable, &noted[..noted.len() - 1]), "{variable}");
        }
        let of_the_other_key = other.value("TOKEN", "a");
        assert!(!one.stands_for_a_value("TOKEN", &of_the_other_key), "another key's form is hidden again");
        let plain_form = one.value("TZ", "a");
        assert!(!one.stands_for_a_value("TOKEN", &plain_form), "a secret's value in the plain form is hidden");
    }
}
