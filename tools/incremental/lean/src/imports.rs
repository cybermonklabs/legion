//! What a source imports, read here and not by Lean, for a run that begins with a guess ([`crate::graph::Graph::guess`]).
//!
//! It follows `Lean.parseImports'` step by step, since `lakeside` reads a header with that. Nothing rests on it: before
//! anything that stays, the run compares what it found with what Lean read ([`crate::plug::Guess`]). Where a text has a fault,
//! or something of which this does not know how Lean reads it, it says nothing.

use crate::project::Import;

/// Whether the source has the `module` header, and its imports in the order in which they are written, with those that Lean
/// adds.
pub fn of(text: &[u8]) -> Option<(bool, Vec<Import>)> {
    // Lean reads no source that is not UTF-8.
    std::str::from_utf8(text).ok()?;
    let mut rest = Rest(text);
    rest.whitespace()?;
    let is_module = rest.keyword("module")?;
    let mut imports = Vec::new();
    if !rest.keyword("prelude")? {
        for meta in [false, true] {
            imports.push(Import { module: "Init".to_owned(), all: false, public: true, meta });
        }
    }
    loop {
        let public = rest.keyword("public")?;
        let meta = rest.keyword("meta")?;
        if !rest.keyword("import")? {
            // What begins like an import and is none, as `public section`, belongs to what follows the header.
            break;
        }
        let all = rest.keyword("all")?;
        // Lean refuses these words without the `module` header.
        if !is_module && (public || meta || all) {
            return None;
        }
        imports.push(Import { module: rest.name()?, all, public: public || !is_module, meta });
        rest.whitespace()?;
    }
    Some((is_module, imports))
}

/// What is left of the text.
#[derive(Clone, Copy)]
struct Rest<'a>(&'a [u8]);

impl Rest<'_> {
    /// Goes past this word and the space after it, where the word is next. As for Lean, a longer word that begins with it
    /// counts too.
    fn keyword(&mut self, word: &str) -> Option<bool> {
        let Some(rest) = self.0.strip_prefix(word.as_bytes()) else { return Some(false) };
        self.0 = rest;
        self.whitespace()?;
        Some(true)
    }

    /// Goes past spaces and comments. `None` where Lean finds a fault there: a tab, or a comment without an end.
    fn whitespace(&mut self) -> Option<()> {
        loop {
            match self.0 {
                [b' ' | b'\r' | b'\n', rest @ ..] => self.0 = rest,
                [b'\t', ..] => return None,
                [b'-', b'-', rest @ ..] => {
                    let end = rest.iter().position(|sign| *sign == b'\n').unwrap_or(rest.len());
                    self.0 = &rest[end..];
                }
                // These two begin a text that belongs to what follows the header.
                [b'/', b'-', b'-' | b'!', ..] => return Some(()),
                [b'/', b'-', rest @ ..] => {
                    // The first sign after the start belongs to the comment whatever it is, so `/-/` ends nothing there.
                    self.0 = rest.get(1..)?;
                    self.comment()?;
                }
                _ => return Some(()),
            }
        }
    }

    /// Goes past the end of the comment in which it is. A comment can have comments in it.
    fn comment(&mut self) -> Option<()> {
        let mut depth = 1;
        while depth > 0 {
            match self.0 {
                [b'-', b'/', rest @ ..] => (self.0, depth) = (rest, depth - 1),
                [b'/', b'-', rest @ ..] => (self.0, depth) = (rest, depth + 1),
                [_, rest @ ..] => self.0 = rest,
                [] => return None,
            }
        }
        Some(())
    }

    /// The name of a module, where it has only letters, digits and signs of ASCII that Lean takes in a name without `«»`.
    fn name(&mut self) -> Option<String> {
        let is_first = |sign: u8| sign.is_ascii_alphabetic() || sign == b'_';
        let is_rest = |sign: &u8| sign.is_ascii_alphanumeric() || b"_'!?".contains(sign);
        let mut end = 0;
        loop {
            if !is_first(*self.0.get(end)?) {
                return None;
            }
            end += 1 + self.0[end + 1..].iter().take_while(|sign| is_rest(sign)).count();
            let (next, after) = (self.0.get(end).copied(), self.0.get(end + 1).copied());
            // A sign of another script can go on with the name, or begin a part of it after the dot.
            if next.is_some_and(|sign| !sign.is_ascii())
                || next == Some(b'.') && after.is_some_and(|sign| !sign.is_ascii())
            {
                return None;
            }
            if next != Some(b'.') || !after.is_some_and(is_first) {
                break;
            }
            end += 1;
        }
        let (name, rest) = self.0.split_at(end);
        self.0 = rest;
        String::from_utf8(name.to_vec()).ok()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Each import as `lakeside` writes it in the file of headers: its flags (`a`, `p`, `m` or `-`), a colon and its name.
    fn said(text: &str) -> Option<String> {
        let (is_module, imports) = of(text.as_bytes())?;
        let flags = |one: &Import| {
            let flags: String = [(one.all, 'a'), (one.public, 'p'), (one.meta, 'm')]
                .iter()
                .filter(|(is, _)| *is)
                .map(|(_, flag)| flag)
                .collect();
            if flags.is_empty() { "-".to_owned() } else { flags }
        };
        let imports: Vec<String> = imports.iter().map(|one| format!("{}:{}", flags(one), one.module)).collect();
        Some(format!("{} {}", u8::from(is_module), imports.join(" ")))
    }

    /// What `Lean.parseImports'` of Lean 4.36 says of each text, as `lakeside` gave it; `None` where it finds a fault.
    const CASES: &[(&str, Option<&str>)] = &[
        ("import A", Some("0 p:Init pm:Init p:A")),
        ("import A.B.C\nimport D", Some("0 p:Init pm:Init p:A.B.C p:D")),
        ("-- c\nimport A", Some("0 p:Init pm:Init p:A")),
        ("/- a /- nested -/ still -/ import A", Some("0 p:Init pm:Init p:A")),
        ("/-- doc -/\nimport A", Some("0 p:Init pm:Init")),
        ("/-! doc -/\nimport A", Some("0 p:Init pm:Init")),
        ("/-/ x -/ import A", Some("0 p:Init pm:Init p:A")),
        ("/--/ import A", Some("0 p:Init pm:Init")),
        ("/-", None),
        ("/- x -", None),
        ("\timport A", None),
        ("import A\t", None),
        ("import A -- c\nimport B", Some("0 p:Init pm:Init p:A p:B")),
        (
            "module\nimport A\npublic import B\nmeta import C\npublic meta import D\nimport all E\npublic import all F\npublic meta import all G",
            Some("1 p:Init pm:Init -:A p:B m:C pm:D a:E ap:F apm:G"),
        ),
        ("module\npublic section", Some("1 p:Init pm:Init")),
        ("public import A", None),
        ("importA", Some("0 p:Init pm:Init p:A")),
        ("import allA", None),
        ("module\nimport allA", Some("1 p:Init pm:Init a:A")),
        ("modulex import A", Some("1 p:Init pm:Init")),
        ("prelude\nimport A", Some("0 p:A")),
        ("module prelude import A", Some("1 -:A")),
        ("import A.b'", Some("0 p:Init pm:Init p:A.b'")),
        ("import A?.B!", Some("0 p:Init pm:Init p:A?.B!")),
        ("import A..B", Some("0 p:Init pm:Init p:A")),
        ("import A. B", Some("0 p:Init pm:Init p:A")),
        ("import 1A", None),
        ("import", None),
        ("import A.1", Some("0 p:Init pm:Init p:A")),
        ("import A\r\nimport B", Some("0 p:Init pm:Init p:A p:B")),
        ("import A\n/-- doc -/\ndef x := 1\nimport B", Some("0 p:Init pm:Init p:A")),
        ("import A\ntheorem x : True := trivial\nimport B", Some("0 p:Init pm:Init p:A")),
        ("\u{feff}import A", Some("0 p:Init pm:Init")),
        ("module\nmeta public import A", Some("1 p:Init pm:Init")),
        ("import A /- c -/ import B", Some("0 p:Init pm:Init p:A p:B")),
        ("import A--c\nimport B", Some("0 p:Init pm:Init p:A p:B")),
        ("import _A._B", Some("0 p:Init pm:Init p:_A._B")),
        ("module\nimport A\npublicimport B", Some("1 p:Init pm:Init -:A p:B")),
        ("import A import B", Some("0 p:Init pm:Init p:A p:B")),
        ("import A.B.\nimport C", Some("0 p:Init pm:Init p:A.B")),
        ("/- -/-/ import A", Some("0 p:Init pm:Init")),
        ("/- /- -/ import A", None),
        ("module\n\n/-! doc -/\nimport A", Some("1 p:Init pm:Init")),
        ("prelude", Some("0 ")),
        ("import A\nimport", None),
        ("import A\npublic", Some("0 p:Init pm:Init p:A")),
        ("module\nimport A\npublic meta", Some("1 p:Init pm:Init -:A")),
    ];

    #[test]
    fn it_reads_as_lean_does() {
        for (text, then) in CASES {
            assert_eq!(said(text).as_deref(), *then, "{text:?}");
        }
    }

    /// Lean reads these, and this reader says nothing of them, rather than something of which it is not sure.
    #[test]
    fn it_leaves_to_lean_what_it_does_not_know() {
        for text in ["import\tA", "import A.«B»", "import Aα", "import A.α"] {
            assert_eq!(said(text), None, "{text:?}");
        }
    }
}
