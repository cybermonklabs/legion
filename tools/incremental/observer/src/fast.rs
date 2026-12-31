//! Maps by a path or a number. The recorder asks several of them at each question of the work, while it holds its lock. The hash of the
//! standard library is made to stand against keys that somebody picked to meet each other, and takes most of the time of such a look. Here
//! the keys come from the work whose record this is, so a program that picks them so makes only its own record slower.

use std::collections::{HashMap, HashSet};
use std::hash::{BuildHasherDefault, Hasher};

pub type Map<K, V> = HashMap<K, V, BuildHasherDefault<Fast>>;
pub type Set<K> = HashSet<K, BuildHasherDefault<Fast>>;

/// Multiplies each word with all that came before it, and folds the two halves of the product.
#[derive(Default)]
pub struct Fast(u64);

impl Fast {
    fn add(&mut self, word: u64) {
        // Two odd numbers without a pattern: the digits of pi, as others take them.
        const FIRST: u64 = 0x243f_6a88_85a3_08d3;
        const SECOND: u64 = 0x1319_8a2e_0370_7345;
        let product = u128::from(self.0 ^ word ^ FIRST) * u128::from(self.0.rotate_left(32) ^ SECOND);
        self.0 = product as u64 ^ (product >> 64) as u64;
    }
}

impl Hasher for Fast {
    fn write(&mut self, bytes: &[u8]) {
        let (words, rest) = bytes.as_chunks::<8>();
        words.iter().for_each(|word| self.add(u64::from_le_bytes(*word)));
        // How long it is counts too, so that a zero byte at the end is not the same as none.
        let mut last = [0; 8];
        last[..rest.len()].copy_from_slice(rest);
        self.add(u64::from_le_bytes(last) ^ (bytes.len() as u64) << 56);
    }

    fn write_u8(&mut self, number: u8) {
        self.add(number.into());
    }

    fn write_u32(&mut self, number: u32) {
        self.add(number.into());
    }

    fn write_u64(&mut self, number: u64) {
        self.add(number);
    }

    fn write_usize(&mut self, number: usize) {
        self.add(number as u64);
    }

    fn finish(&self) -> u64 {
        self.0
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::hash::BuildHasher;

    /// A map takes the group from the lowest bits and the mark within it from the highest seven. Both have to be spread for paths that
    /// differ in little.
    #[test]
    fn paths_that_differ_in_little_are_spread() {
        let hash = |path: &str| BuildHasherDefault::<Fast>::default().hash_one(path.as_bytes());
        let paths: Vec<String> = (0..4096).map(|n| format!("/usr/lib/gcc/x86_64-linux-gnu/13/include/{n}.h")).collect();
        let most = |of: &dyn Fn(u64) -> u64, groups: usize| {
            let mut all = vec![0; groups];
            paths.iter().for_each(|path| all[of(hash(path)) as usize] += 1);
            all.into_iter().max().unwrap()
        };
        assert!(most(&|hash| hash & 1023, 1024) <= 16, "4 on average");
        assert!(most(&|hash| hash >> 57, 128) <= 64, "32 on average");
        let all: HashSet<u64> = paths.iter().map(|path| hash(path)).collect();
        assert_eq!(all.len(), paths.len());
        assert_ne!(hash("a"), hash("a\0"));
        assert_ne!(hash(""), hash("\0"));
    }
}
