//! The facts in force (`05-types.md` 10.4) and lists of facts, with indexes
//! by path, so that the cost of a read or a test of a path follows the facts
//! about that path, not every fact in force (issue #752).

use super::{FactKind, Path, Root};
use std::collections::{BTreeMap, HashMap};
use std::ops::Bound;

/// The facts in force, a stack. A fact keeps its place: the order of the
/// facts about one path is the order of their tests.
#[derive(Default)]
pub(super) struct Facts {
    list: Vec<Path>,
    /// The places in `list` of the facts about each path, in order.
    at: HashMap<Root, HashMap<Vec<String>, Vec<usize>>>,
    /// The number of non-null facts about each path. In key order, the
    /// paths below a path come right after it.
    nonnull: HashMap<Root, BTreeMap<Vec<String>, usize>>,
}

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

    pub(super) fn push(&mut self, p: Path) {
        let i = self.list.len();
        self.at
            .entry(p.root.clone())
            .or_default()
            .entry(p.keys.clone())
            .or_default()
            .push(i);
        if matches!(p.kind, FactKind::NonNull) {
            *self
                .nonnull
                .entry(p.root.clone())
                .or_default()
                .entry(p.keys.clone())
                .or_default() += 1;
        }
        self.list.push(p);
    }

    pub(super) fn extend(&mut self, ps: impl IntoIterator<Item = Path>) {
        for p in ps {
            self.push(p);
        }
    }

    pub(super) fn truncate(&mut self, k: usize) {
        while self.list.len() > k {
            let Some(p) = self.list.pop() else {
                break;
            };
            if let Some(m) = self.at.get_mut(&p.root) {
                if let Some(v) = m.get_mut(&p.keys) {
                    v.pop();
                    if v.is_empty() {
                        m.remove(&p.keys);
                    }
                }
            }
            if matches!(p.kind, FactKind::NonNull) {
                if let Some(m) = self.nonnull.get_mut(&p.root) {
                    if let Some(c) = m.get_mut(&p.keys) {
                        *c -= 1;
                        if *c == 0 {
                            m.remove(&p.keys);
                        }
                    }
                }
            }
        }
    }

    /// The facts about exactly the path, with their places, in order.
    pub(super) fn about<'s>(
        &'s self,
        root: &Root,
        keys: &[String],
    ) -> impl Iterator<Item = (usize, &'s Path)> + 's {
        self.at
            .get(root)
            .and_then(|m| m.get(keys))
            .into_iter()
            .flatten()
            .map(|&i| (i, &self.list[i]))
    }

    /// Whether a non-null fact is about the path or a path below it (10.4).
    pub(super) fn covered(&self, root: &Root, keys: &[String]) -> bool {
        self.nonnull.get(root).is_some_and(|m| {
            m.range::<[String], _>((Bound::Included(keys), Bound::Unbounded))
                .next()
                .is_some_and(|(k, _)| k.starts_with(keys))
        })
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
}

impl Listed {
    pub(super) fn new(list: Vec<Path>) -> Listed {
        let mut at: HashMap<(Root, Vec<String>, u8), Vec<usize>> = HashMap::new();
        for (i, p) in list.iter().enumerate() {
            at.entry((p.root.clone(), p.keys.clone(), kind_tag(&p.kind)))
                .or_default()
                .push(i);
        }
        Listed { list, at }
    }

    pub(super) fn contains(&self, p: &Path) -> bool {
        self.at
            .get(&(p.root.clone(), p.keys.clone(), kind_tag(&p.kind)))
            .is_some_and(|v| v.iter().any(|&i| self.list[i] == *p))
    }

    pub(super) fn push(&mut self, p: Path) {
        self.at
            .entry((p.root.clone(), p.keys.clone(), kind_tag(&p.kind)))
            .or_default()
            .push(self.list.len());
        self.list.push(p);
    }
}

/// Lists this short are compared fact by fact.
const SHORT: usize = 64;

/// The facts of the lists, each once, in order.
pub(super) fn union_all(v: Vec<Vec<Path>>) -> Vec<Path> {
    let mut l = Listed::new(Vec::new());
    for p in v.into_iter().flatten() {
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
