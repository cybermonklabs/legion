//! What the C compiler (`-MD`) and the linker (`--dependency-file`) list as read. The record of a step comes from the
//! recorder, and the tool's own list is only a cross-check of it: a file that the list names and the record does not is a
//! fault of the recorder's, or of how the plug-in reads it, and the step is not kept.

use std::path::{Component, Path, PathBuf};

/// The name that the recorder gives a path that a tool named: from the root where it is below it, else the whole path,
/// each without `.` and with each `..` taken back, as the kernel takes them back where no link is on the way.
pub(super) fn name_of(root: &Path, text: &str) -> String {
    let path = lexical(root, Path::new(text));
    path.strip_prefix(root).map_or_else(|_| path.display().to_string(), |below| below.display().to_string())
}

/// `path` without `.` and with each `..` taken back, below `root` where it is relative.
pub(super) fn lexical(root: &Path, path: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for part in root.join(path).components() {
        match part {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            part => out.push(part),
        }
    }
    out
}

/// The files that a list in the form of a makefile names as what its first target needs: `-MD` of the C compiler, and
/// `--dependency-file` of `ld.lld` and of GNU `ld`. A backslash at the end of a line goes on with the next one; a
/// backslash before a space or `#`, and `$$`, stand for the character.
pub(super) fn depfile(text: &str) -> Vec<String> {
    let (mut words, mut word, mut chars) = (Vec::new(), String::new(), text.chars().peekable());
    let mut is_target = true;
    let end_word = |word: &mut String, words: &mut Vec<String>, is_target: &mut bool| {
        if word.is_empty() {
            return;
        }
        let taken = std::mem::take(word);
        if *is_target {
            // the target ends at its colon
            if taken.ends_with(':') {
                *is_target = false;
            }
        } else {
            words.push(taken);
        }
    };
    while let Some(c) = chars.next() {
        match c {
            '\\' => match chars.peek() {
                Some('\n') => {
                    chars.next();
                    end_word(&mut word, &mut words, &mut is_target);
                }
                Some('\r') => {
                    chars.next();
                    if chars.peek() == Some(&'\n') {
                        chars.next();
                    }
                    end_word(&mut word, &mut words, &mut is_target);
                }
                Some(' ' | '#' | '\\') => word.push(chars.next().expect("it was there")),
                _ => word.push('\\'),
            },
            '$' if chars.peek() == Some(&'$') => {
                chars.next();
                word.push('$');
            }
            ' ' | '\t' => end_word(&mut word, &mut words, &mut is_target),
            '\n' | '\r' => {
                end_word(&mut word, &mut words, &mut is_target);
                if !is_target {
                    // the first rule ended: the others name no more than it does
                    break;
                }
            }
            c => word.push(c),
        }
    }
    end_word(&mut word, &mut words, &mut is_target);
    if is_target { Vec::new() } else { words }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_list_in_the_form_of_a_makefile() {
        let text =
            "x: src/a.c native/shim.h \\\n /usr/include/stdio.h a\\ b.h \\\r\n c$$d.h\n\nnative/shim.h:\n/other.h:\n";
        assert_eq!(depfile(text), ["src/a.c", "native/shim.h", "/usr/include/stdio.h", "a b.h", "c$d.h"]);
        // `ld.lld` puts each on a line of its own, and then each one as a target
        let text = "out.so: \\\n  a.o \\\n  native/libfoo.a \\\n  exports.map\n\na.o:\n\nnative/libfoo.a:\n";
        assert_eq!(depfile(text), ["a.o", "native/libfoo.a", "exports.map"]);
        assert_eq!(depfile(""), Vec::<String>::new());
        assert_eq!(depfile("x:"), Vec::<String>::new());
        // A list that ends before its target is no list
        assert_eq!(depfile("x"), Vec::<String>::new());
    }

    #[test]
    fn a_name_is_from_the_root_where_it_is_below_it() {
        let root = Path::new("/p/root");
        assert_eq!(name_of(root, ".lake/build/ir/./A/../B.c"), ".lake/build/ir/B.c");
        assert_eq!(name_of(root, "/p/root/native/x.h"), "native/x.h");
        assert_eq!(name_of(root, "../shared/x.h"), "/p/shared/x.h");
        assert_eq!(name_of(root, "/usr/lib/gcc/x/14/../../../x/crti.o"), "/usr/lib/x/crti.o");
    }
}
