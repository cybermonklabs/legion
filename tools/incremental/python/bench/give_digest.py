"""give_digest.py ENGINE_SRC: the trial in which the plug-in gives the digest of the very bytes that it read.

An answer may have "read": {path: sha256}. A layer is then kept only where the shared part's own look gave that digest, and
no window of time is asked for that path.
"""
import pathlib, sys

src = pathlib.Path(sys.argv[1])


def put(name, old, new):
    path = src / name
    text = path.read_text()
    assert text.count(old) == 1, (name, old, text.count(old))
    path.write_text(text.replace(old, new))


put("message.rs", """    #[serde(default)]
    pub complete: Complete,
}

fn given<""", """    #[serde(default)]
    pub complete: Complete,
    /// Trial: the SHA-256 of the very bytes that the plug-in read, for each file of `rests_on` that it read itself.
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub read: std::collections::BTreeMap<String, String>,
}

fn given<""")
put("plugin.rs", "                complete: full.complete,\n            }),", "                complete: full.complete,\n                read: full.read,\n            }),")
put("today.rs", "    grounds: Map<Key, (Answer, Vec<NoteNo>)>,\n}", "    grounds: Map<Key, (Answer, Vec<NoteNo>)>,\n    /// Trial: what the plug-in read itself for an answer, by path ([`Full::read`]).\n    read: Map<Key, std::collections::BTreeMap<String, String>>,\n}")
put("today.rs", "                    let rests_on = std::mem::take(&mut full.rests_on);\n", "                    let rests_on = std::mem::take(&mut full.rests_on);\n                    self.read.insert(key, std::mem::take(&mut full.read));\n")
put("today.rs", "                steady = steady && answer != Answer::Unknown && since == Some(Since::Same);\n", """                let read = match from.store.facts.questions.get(rest) {
                    Question::File(path) => self.read.get(&key).and_then(|read| read.get(path)),
                    _ => None,
                };
                let is_same = match read {
                    Some(read) => matches!(&answer, Answer::Found(now) if now.trim_end_matches(" x") == read),
                    None => since == Some(Since::Same),
                };
                steady = steady && answer != Answer::Unknown && is_same;
""")
path = src / "engine.rs"
text = path.read_text()
at = text.index("            Given::Answer(answer) => Full {")
end = text.index("                complete: ", at)
path.write_text(text[:end] + "                read: std::collections::BTreeMap::new(),\n" + text[end:])
