//! What a module sees of those below it, as lists for the engine: one for each module, made of the lists of its imports.

use crate::graph::Node;
use incremental::message::{Answer, Question, Seen};

/// The output that says what a module gives to others.
pub const RECORD: &str = "qcontrib";

/// The kind of the question for a module of the toolchain. Its answer is the digest of the whole toolchain.
pub const TOOLCHAIN: &str = "toolchain";

/// The kind of the question how the first import line leads to a module: [`META`] or [`PLAIN`].
pub const LINE: &str = "line";

/// A line with `meta`.
pub const META: &str = "meta";

/// A line without it.
pub const PLAIN: &str = "plain";

/// The name of the list of what a module sees.
pub fn name_of(node: &Node) -> String {
    if node.module.is_some() { node.name.clone() } else { format!("{TOOLCHAIN} {}", node.name) }
}

/// Of each module, whether an import line with `meta` leads to it.
pub fn led_by_meta(nodes: &[Node]) -> Vec<bool> {
    let mut is_led = vec![false; nodes.len()];
    for edge in nodes.iter().flat_map(|node| &node.imports).filter(|edge| edge.meta) {
        is_led[edge.node] = true;
    }
    is_led
}

/// What a module sees, in order: for each import what that one sees, then itself, and then how the line leads to it.
///
/// Lean keeps of each module whether the line that led to it first has `meta`. What comes again in a list counts where it came
/// first, and that is at the same line. A module to which no line with `meta` leads has no such entry (`is_led`, which is
/// [`led_by_meta`]). The lines are those of the sources from which the list of units was made.
pub fn seen(nodes: &[Node], node: usize, is_led: &[bool], toolchain: &str) -> Vec<Seen> {
    let own = |kind: &str, of: &str| Question::Own(kind.to_owned(), of.to_owned());
    let mut seen = Vec::with_capacity(nodes[node].imports.len() * 2);
    for edge in &nodes[node].imports {
        let other = &nodes[edge.node];
        if !other.imports.is_empty() {
            seen.push(Seen::Asked(Question::View(name_of(other))));
        }
        seen.push(match other.module {
            Some(_) => Seen::Asked(Question::Output(other.name.clone(), RECORD.to_owned())),
            // The digest of the whole toolchain is in what each compile gets, so no two of them are ever compared.
            None => Seen::Got(own(TOOLCHAIN, &other.name), Answer::Found(toolchain.to_owned())),
        });
        if is_led[edge.node] {
            let line = if edge.meta { META } else { PLAIN };
            seen.push(Seen::Got(own(LINE, &other.name), Answer::Found(line.to_owned())));
        }
    }
    seen
}
