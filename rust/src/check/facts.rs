//! The facts in force (`05-types.md` 10.4) and lists of facts, with indexes
//! by path, so that the cost of a read or a test of a path follows the facts
//! about that path, not every fact in force (issue #752).

use super::clock::tick;
use super::{FactKind, Path, Root};
use std::collections::HashMap;

/// The facts in force, a stack. A fact keeps its place: the order of the
/// facts about one path is the order of their tests.
///
/// The paths of the facts are held in a trie: one node for each root and
/// each path below it that a fact has named. A node keeps the places of the
/// facts about exactly its path and the number of non-null facts about it
/// or a path below it. A chain of reads walks the trie one key at a time
/// (`at` and `child`), so each step of a long chain costs its key, not the
/// length of the path (issue #752). Nodes are not removed when facts are
/// dropped, so a node found stays valid for the life of the stack.
#[derive(Default)]
pub(super) struct Facts {
    list: Vec<Path>,
    /// The node of each fact in `list`.
    node_of: Vec<usize>,
    /// The serial of each fact in `list`: a number no other push on this
    /// thread was given, so two facts at one place are the same push when
    /// their serials are equal.
    serial: Vec<u64>,
    /// The hash of each fact in `list` (`fact_hash`), once asked for.
    hash: Vec<Option<u64>>,
    nodes: Vec<Node>,
    roots: HashMap<Root, usize>,
}

/// A node of the trie of paths.
#[derive(Default)]
struct Node {
    parent: Option<usize>,
    children: HashMap<String, usize>,
    /// The places in `list` of the facts about exactly this path, in order.
    facts: Vec<usize>,
    /// The places of those that are facts of `is` (F4 6.4), in order.
    typed: Vec<usize>,
    /// The places of those that are facts of a test of a field (F5 5.2
    /// item 3), in order: whether one is in force is a look at the first,
    /// not a scan of every fact about the path (review of #766).
    fields: Vec<usize>,
    /// The number of non-null facts about this path or a path below it.
    below: usize,
}

thread_local! {
    /// The serial of the next fact pushed on this thread.
    static NEXT: std::cell::Cell<u64> = const { std::cell::Cell::new(0) };
}

/// A hash of a fact that equal facts about one path share.
fn fact_hash(k: &FactKind) -> u64 {
    match k {
        FactKind::NonNull => 0,
        FactKind::Null => 1,
        FactKind::Is(t, f) => super::ty::hash_of(t).rotate_left(2) ^ (2 + *f as u64),
        FactKind::IsNot(t, f) => super::ty::hash_of(t).rotate_left(2) ^ (4 + *f as u64),
    }
}

/// Whether a fact is a fact of `is` (F4 6.4).
fn typed(k: &FactKind) -> bool {
    matches!(k, FactKind::Is(..) | FactKind::IsNot(..))
}

/// Whether a fact is a fact of a test of a field (F5 5.2 item 3).
fn of_field(k: &FactKind) -> bool {
    matches!(k, FactKind::Is(_, true) | FactKind::IsNot(_, true))
}

/// A node of the trie: a path that a fact named, while the stack lives.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) struct At(usize);

impl Facts {
    pub(super) fn from_list(list: Vec<Path>) -> Facts {
        let mut f = Facts::default();
        f.extend(list);
        f
    }

    pub(super) fn len(&self) -> usize {
        self.list.len()
    }

    pub(super) fn list(&self) -> &[Path] {
        &self.list
    }

    /// The node of a path, made with its parents when it has none.
    fn make(&mut self, root: &Root, keys: &[String]) -> usize {
        let mut n = match self.roots.get(root) {
            Some(&n) => n,
            None => {
                let n = self.nodes.len();
                self.nodes.push(Node::default());
                self.roots.insert(root.clone(), n);
                n
            }
        };
        for k in keys {
            n = match self.nodes[n].children.get(k.as_str()) {
                Some(&c) => c,
                None => {
                    let c = self.nodes.len();
                    self.nodes.push(Node {
                        parent: Some(n),
                        ..Node::default()
                    });
                    self.nodes[n].children.insert(k.clone(), c);
                    c
                }
            };
        }
        n
    }

    /// Count a non-null fact in, or out, at a node and its parents.
    fn count(&mut self, mut n: usize, add: bool) {
        loop {
            let node = &mut self.nodes[n];
            if add {
                node.below += 1;
            } else {
                node.below -= 1;
            }
            match node.parent {
                Some(p) => n = p,
                None => break,
            }
        }
    }

    pub(super) fn push(&mut self, p: Path) {
        let i = self.list.len();
        let n = self.make(&p.root, &p.keys);
        self.nodes[n].facts.push(i);
        if typed(&p.kind) {
            self.nodes[n].typed.push(i);
        }
        if of_field(&p.kind) {
            self.nodes[n].fields.push(i);
        }
        if matches!(p.kind, FactKind::NonNull) {
            self.count(n, true);
        }
        self.node_of.push(n);
        self.hash.push(None);
        self.serial.push(NEXT.with(|c| {
            let s = c.get();
            c.set(s + 1);
            s
        }));
        self.list.push(p);
    }

    pub(super) fn extend(&mut self, ps: impl IntoIterator<Item = Path>) {
        for p in ps {
            self.push(p);
        }
    }

    pub(super) fn truncate(&mut self, k: usize) {
        while self.list.len() > k {
            let (Some(p), Some(n)) = (self.list.pop(), self.node_of.pop()) else {
                break;
            };
            self.serial.pop();
            self.hash.pop();
            self.nodes[n].facts.pop();
            if typed(&p.kind) {
                self.nodes[n].typed.pop();
            }
            if of_field(&p.kind) {
                self.nodes[n].fields.pop();
            }
            if matches!(p.kind, FactKind::NonNull) {
                self.count(n, false);
            }
        }
    }

    /// The node of a path; `None` when no fact has named it.
    pub(super) fn at(&self, root: &Root, keys: &[String]) -> Option<At> {
        let mut n = *self.roots.get(root)?;
        for k in keys {
            n = *self.nodes[n].children.get(k.as_str())?;
        }
        Some(At(n))
    }

    /// The node of the path one key below a node's.
    pub(super) fn child(&self, at: Option<At>, key: &str) -> Option<At> {
        let n = at?.0;
        self.nodes[n].children.get(key).map(|&c| At(c))
    }

    /// The facts about exactly the path of a node, with their places, in
    /// order.
    pub(super) fn about_at<'s>(
        &'s self,
        at: Option<At>,
    ) -> impl Iterator<Item = (usize, &'s Path)> + 's {
        at.into_iter()
            .flat_map(move |a| self.nodes[a.0].facts.iter())
            .map(|&i| (i, &self.list[i]))
    }

    /// Whether a fact equal to `p` is in force at the place `k` or above.
    /// The facts about its path are compared by their hashes first, each
    /// found once, so a chain that adds a fact at each step costs the
    /// square of its length in comparisons of two numbers, not of two types
    /// (issue #752).
    pub(super) fn held_above(&mut self, k: usize, p: &Path) -> bool {
        let Some(At(n)) = self.at(&p.root, &p.keys) else {
            return false;
        };
        let want = fact_hash(&p.kind);
        for j in (0..self.nodes[n].facts.len()).rev() {
            let i = self.nodes[n].facts[j];
            if i < k || tick() {
                break;
            }
            let h = match self.hash[i] {
                Some(h) => h,
                None => {
                    let h = fact_hash(&self.list[i].kind);
                    self.hash[i] = Some(h);
                    h
                }
            };
            if h == want && self.list[i] == *p {
                return true;
            }
        }
        false
    }

    /// The places of the facts of `is` about exactly the path of a node, in
    /// order.
    pub(super) fn typed_at(&self, at: Option<At>) -> &[usize] {
        at.map_or(&[], |a| &self.nodes[a.0].typed)
    }

    /// The place of the first fact of a test of a field about exactly the
    /// path of a node.
    pub(super) fn first_field_at(&self, at: Option<At>) -> Option<usize> {
        at.and_then(|a| self.nodes[a.0].fields.first().copied())
    }

    /// The serial of the fact at a place.
    pub(super) fn serial(&self, i: usize) -> u64 {
        self.serial[i]
    }

    /// Whether a non-null fact is about the path of a node or a path below
    /// it (10.4).
    pub(super) fn covered_at(&self, at: Option<At>) -> bool {
        at.is_some_and(|a| self.nodes[a.0].below > 0)
    }

    /// The facts about exactly the path, with their places, in order.
    pub(super) fn about<'s>(
        &'s self,
        root: &Root,
        keys: &[String],
    ) -> impl Iterator<Item = (usize, &'s Path)> + 's {
        self.about_at(self.at(root, keys))
    }

    /// Whether a non-null fact is about the path or a path below it (10.4).
    pub(super) fn covered(&self, root: &Root, keys: &[String]) -> bool {
        self.covered_at(self.at(root, keys))
    }
}

/// The kind of a fact, without its type.
fn kind_tag(k: &FactKind) -> u8 {
    match k {
        FactKind::NonNull => 0,
        FactKind::Null => 1,
        FactKind::Is(_, f) => 2 + *f as u8,
        FactKind::IsNot(_, f) => 4 + *f as u8,
    }
}

/// A list of facts with an index by path and kind: a test of whether it
/// holds a fact compares the fact with those of its path and kind alone.
pub(super) struct Listed {
    pub(super) list: Vec<Path>,
    at: HashMap<(Root, Vec<String>, u8), Vec<usize>>,
    /// The hash of each fact (`fact_hash`), once asked for.
    hash: Vec<std::cell::OnceCell<u64>>,
}

/// Facts of one path and kind this few are compared without their hashes.
const FEW: usize = 4;

impl Listed {
    pub(super) fn new(list: Vec<Path>) -> Listed {
        let mut at: HashMap<(Root, Vec<String>, u8), Vec<usize>> = HashMap::new();
        for (i, p) in list.iter().enumerate() {
            at.entry((p.root.clone(), p.keys.clone(), kind_tag(&p.kind)))
                .or_default()
                .push(i);
        }
        let hash = list.iter().map(|_| std::cell::OnceCell::new()).collect();
        Listed { list, at, hash }
    }

    /// Whether it holds the fact. Past the check deadline (`05-types.md`
    /// 20.8) it says yes, so that no more is added. Among many facts of
    /// its path and kind, the hashes are compared first, each found once
    /// (issue #752).
    pub(super) fn contains(&self, p: &Path) -> bool {
        let Some(v) = self
            .at
            .get(&(p.root.clone(), p.keys.clone(), kind_tag(&p.kind)))
        else {
            return false;
        };
        if v.len() <= FEW {
            return v.iter().any(|&i| tick() || self.list[i] == *p);
        }
        let want = fact_hash(&p.kind);
        v.iter().any(|&i| {
            tick()
                || (*self.hash[i].get_or_init(|| fact_hash(&self.list[i].kind)) == want
                    && self.list[i] == *p)
        })
    }

    pub(super) fn push(&mut self, p: Path) {
        self.at
            .entry((p.root.clone(), p.keys.clone(), kind_tag(&p.kind)))
            .or_default()
            .push(self.list.len());
        self.list.push(p);
        self.hash.push(std::cell::OnceCell::new());
    }
}

/// Lists this short are compared fact by fact.
const SHORT: usize = 64;

/// The facts of the lists, each once, in order.
pub(super) fn union_all(v: Vec<Vec<Path>>) -> Vec<Path> {
    let mut l = Listed::new(Vec::new());
    for p in v.into_iter().flatten() {
        if tick() {
            break;
        }
        if !l.contains(&p) {
            l.push(p);
        }
    }
    l.list
}

/// The facts of `a` that are in `b`, in order.
pub(super) fn inter(a: Vec<Path>, b: Vec<Path>) -> Vec<Path> {
    if a.len().saturating_mul(b.len()) <= SHORT {
        return a.into_iter().filter(|p| b.contains(p)).collect();
    }
    let l = Listed::new(b);
    a.into_iter().filter(|p| l.contains(p)).collect()
}

/// The facts of `first` that each list of `rest` holds and `keep` keeps,
/// in order.
pub(super) fn in_all(
    first: Vec<Path>,
    rest: Vec<Vec<Path>>,
    keep: impl Fn(&Path) -> bool,
) -> Vec<Path> {
    let total: usize = rest.iter().map(Vec::len).sum();
    if first.len().saturating_mul(total) <= SHORT {
        return first
            .into_iter()
            .filter(|p| keep(p) && rest.iter().all(|r| r.contains(p)))
            .collect();
    }
    let rest: Vec<Listed> = rest.into_iter().map(Listed::new).collect();
    first
        .into_iter()
        .filter(|p| keep(p) && rest.iter().all(|r| r.contains(p)))
        .collect()
}
