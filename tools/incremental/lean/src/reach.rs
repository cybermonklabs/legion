//! Which modules are below each module. The imports of a run do not change, so this is worked out once and answers what else
//! is a walk of all modules below for each compile: whether a module is below another, and which of a set of them are.

use crate::graph::Node;

/// The places of some modules, a bit for each.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Bits {
    words: Vec<u64>,
}

/// The place of the word of this module, and the bit in it.
fn at(place: usize) -> (usize, u64) {
    (place / 64, 1 << (place % 64))
}

impl Bits {
    /// None of so many modules.
    pub fn none(count: usize) -> Self {
        Self { words: vec![0; count.div_ceil(64)] }
    }

    /// All so many modules.
    pub fn all(count: usize) -> Self {
        let mut all = Self::none(count);
        (0..count).for_each(|place| all.set(place, true));
        all
    }

    /// Whether this module is one of them.
    pub fn has(&self, place: usize) -> bool {
        let (word, bit) = at(place);
        self.words.get(word).is_some_and(|word| word & bit != 0)
    }

    /// Puts this module in or takes it out. One beyond the count that they were made with is a fault of the caller, and panics:
    /// a module that was left out here without a word would be one that nobody is told of.
    pub fn set(&mut self, place: usize, is_in: bool) {
        let (word, bit) = at(place);
        if is_in {
            self.words[word] |= bit;
        } else {
            self.words[word] &= !bit;
        }
    }
}

/// Which modules are below each module.
pub struct Reach {
    /// The words of each module's own, one after the other.
    words: Vec<u64>,
    /// How many words each has.
    stride: usize,
}

impl Reach {
    /// Works out for every module what is below it. `order` has each module after those that it imports
    /// ([`crate::graph::Graph::order`]), so one pass over it gives all.
    pub fn of(nodes: &[Node], order: &[usize]) -> Self {
        let count = nodes.len();
        let stride = count.div_ceil(64).max(1);
        let mut words = vec![0_u64; stride * count];
        let mut row = vec![0_u64; stride];
        for node in order {
            row.iter_mut().for_each(|word| *word = 0);
            for edge in &nodes[*node].imports {
                let (word, bit) = at(edge.node);
                let from = edge.node * stride;
                row.iter_mut().zip(&words[from..from + stride]).for_each(|(row, below)| *row |= below);
                row[word] |= bit;
            }
            words[node * stride..(node + 1) * stride].copy_from_slice(&row);
        }
        Self { words, stride }
    }

    /// The words of what is below this module.
    fn of_node(&self, node: usize) -> &[u64] {
        &self.words[node * self.stride..(node + 1) * self.stride]
    }

    /// Whether `other` is below `node`. A module is not below itself, and neither is one that imports it.
    pub fn has(&self, node: usize, other: usize) -> bool {
        let (word, bit) = at(other);
        self.of_node(node).get(word).is_some_and(|word| word & bit != 0)
    }

    /// Whether any of `these` is below `node`.
    pub fn meets(&self, node: usize, these: &Bits) -> bool {
        self.of_node(node).iter().zip(&these.words).any(|(below, these)| below & these != 0)
    }

    /// Which of `these` are below `node`, from the first place.
    pub fn each<'a>(&'a self, node: usize, these: &'a Bits) -> impl Iterator<Item = usize> + 'a {
        let words = self.of_node(node).iter().zip(&these.words).enumerate();
        words.flat_map(|(at, (below, these))| {
            let word = below & these;
            (0..64).filter(move |bit| word >> bit & 1 == 1).map(move |bit| at * 64 + bit)
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::graph::{Edge, Graph};

    /// A graph of these modules, each with the places of its imports.
    fn graph_of(imports: &[&[usize]]) -> Graph {
        let edge = |node: &usize| Edge { node: *node, all: false, public: true, meta: false };
        let node = |(at, imports): (usize, &&[usize])| Node {
            name: format!("M{at}"),
            imports: imports.iter().map(edge).collect(),
            ..Node::default()
        };
        Graph::of(imports.iter().enumerate().map(node).collect())
    }

    /// The modules below this one, as a walk of the graph finds them.
    fn walked(graph: &Graph, node: usize) -> Vec<usize> {
        let mut all = graph.below(node);
        all.sort_unstable();
        all
    }

    #[test]
    fn what_is_below_each_module_is_what_the_walk_finds() {
        let graph = graph_of(&[&[], &[0], &[0], &[1, 2], &[3, 0]]);
        let reach = Reach::of(&graph.nodes, &graph.order);
        for node in 0..graph.nodes.len() {
            let below: Vec<usize> = (0..graph.nodes.len()).filter(|other| reach.has(node, *other)).collect();
            assert_eq!(below, walked(&graph, node), "below M{node}");
        }
    }

    /// Many modules, each importing two of those before it, as a project has them.
    #[test]
    fn what_is_below_each_of_many_modules_is_what_the_walk_finds() {
        let imports: Vec<Vec<usize>> =
            (0..200_usize).map(|at| (1..3).filter_map(|back| at.checked_sub(back)).collect()).collect();
        let graph = graph_of(&imports.iter().map(Vec::as_slice).collect::<Vec<_>>());
        let reach = Reach::of(&graph.nodes, &graph.order);
        for node in (0..graph.nodes.len()).step_by(7) {
            let below: Vec<usize> = (0..graph.nodes.len()).filter(|other| reach.has(node, *other)).collect();
            assert_eq!(below, walked(&graph, node), "below M{node}");
        }
    }

    #[test]
    fn a_module_is_not_below_itself_and_neither_is_one_that_imports_it() {
        let graph = graph_of(&[&[], &[0]]);
        let reach = Reach::of(&graph.nodes, &graph.order);
        assert!(reach.has(1, 0));
        assert!(!reach.has(0, 1));
        assert!(!reach.has(0, 0) && !reach.has(1, 1));
    }

    #[test]
    fn a_set_meets_what_is_below_only_where_one_of_it_is_there() {
        let graph = graph_of(&[&[], &[0], &[]]);
        let reach = Reach::of(&graph.nodes, &graph.order);
        let mut these = Bits::none(graph.nodes.len());
        these.set(2, true);
        assert!(!reach.meets(1, &these), "the third is below nothing");
        assert_eq!(reach.each(1, &these).collect::<Vec<_>>(), Vec::<usize>::new());
        these.set(0, true);
        assert!(reach.meets(1, &these));
        assert_eq!(reach.each(1, &these).collect::<Vec<_>>(), vec![0]);
        these.set(0, false);
        assert!(!reach.meets(1, &these));
    }

    #[test]
    fn bits_hold_the_modules_that_were_put_in() {
        let held = |bits: &Bits| (0..130).filter(|one| bits.has(*one)).collect::<Vec<_>>();
        let mut bits = Bits::none(130);
        assert!(held(&bits).is_empty());
        for one in [0, 64, 129] {
            bits.set(one, true);
        }
        assert_eq!(held(&bits), [0, 64, 129]);
        bits.set(64, false);
        assert_eq!(held(&bits), [0, 129]);
        assert_eq!(held(&Bits::all(130)).len(), 130);
    }

    #[test]
    #[should_panic(expected = "index out of bounds")]
    fn a_module_that_does_not_fit_is_not_left_out_without_a_word() {
        Bits::none(64).set(64, true);
    }
}
