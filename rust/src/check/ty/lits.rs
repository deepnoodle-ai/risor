//! A set of string literals that shares its structure. A copy is a pointer,
//! and a set made from another by a few insertions shares the rest of its
//! tree with it. A chain of `??`, a list of literals or the flat record of
//! a union, each of which adds a few literals to a set at each step, then
//! costs the work and the memory of the literals it adds at each step, not
//! of the whole set (issue #752).
//!
//! It is a height-balanced (AVL) tree with path copying, in code point
//! order: the order of `BTreeSet<String>`, which is the order of printing
//! (`05-types.md` 3.9).

use crate::check::clock::tick;
use std::cmp::Ordering;
use std::sync::Arc;

/// A set of strings in code point order.
#[derive(Clone, Default)]
pub struct Lits(Option<Arc<Node>>);

struct Node {
    key: Arc<str>,
    left: Lits,
    right: Lits,
    len: usize,
    /// The sum of the sizes of the strings of the subtree as strings
    /// (`02-evaluation.md` 4: weight divided by 64), which the size of a
    /// type counts (`05-types.md` 20.7), kept so that it is constant work.
    text: u64,
    height: u32,
}

/// A node of two subtrees whose heights differ by one at most.
fn node(key: Arc<str>, left: Lits, right: Lits) -> Lits {
    let len = left.len() + right.len() + 1;
    let text = crate::value::size(&key)
        .saturating_add(left.text_size())
        .saturating_add(right.text_size());
    let height = left.height().max(right.height()) + 1;
    Lits(Some(Arc::new(Node {
        key,
        left,
        right,
        len,
        text,
        height,
    })))
}

/// A node of two subtrees whose heights differ by two at most, balanced.
fn balance(key: Arc<str>, l: Lits, r: Lits) -> Lits {
    let (hl, hr) = (l.height(), r.height());
    if hl > hr + 1 {
        let ln = l.0.as_ref().expect("a left subtree");
        if ln.left.height() >= ln.right.height() {
            node(
                ln.key.clone(),
                ln.left.clone(),
                node(key, ln.right.clone(), r),
            )
        } else {
            let lr = ln.right.0.as_ref().expect("an inner subtree");
            node(
                lr.key.clone(),
                node(ln.key.clone(), ln.left.clone(), lr.left.clone()),
                node(key, lr.right.clone(), r),
            )
        }
    } else if hr > hl + 1 {
        let rn = r.0.as_ref().expect("a right subtree");
        if rn.right.height() >= rn.left.height() {
            node(
                rn.key.clone(),
                node(key, l, rn.left.clone()),
                rn.right.clone(),
            )
        } else {
            let rl = rn.left.0.as_ref().expect("an inner subtree");
            node(
                rl.key.clone(),
                node(key, l, rl.left.clone()),
                node(rn.key.clone(), rl.right.clone(), rn.right.clone()),
            )
        }
    } else {
        node(key, l, r)
    }
}

/// The set with `key` added; `None` when it holds the key. The recursion
/// follows the height of the tree, which is logarithmic in its length.
fn inserted(t: &Lits, key: &Arc<str>) -> Option<Lits> {
    match &t.0 {
        None => Some(node(key.clone(), Lits(None), Lits(None))),
        Some(n) => match key.as_ref().cmp(n.key.as_ref()) {
            Ordering::Equal => None,
            Ordering::Less => {
                inserted(&n.left, key).map(|l| balance(n.key.clone(), l, n.right.clone()))
            }
            Ordering::Greater => {
                inserted(&n.right, key).map(|r| balance(n.key.clone(), n.left.clone(), r))
            }
        },
    }
}

/// The least key of a tree that has one, and the tree without it.
fn take_min(n: &Node) -> (Arc<str>, Lits) {
    match &n.left.0 {
        None => (n.key.clone(), n.right.clone()),
        Some(l) => {
            let (m, rest) = take_min(l);
            (m, balance(n.key.clone(), rest, n.right.clone()))
        }
    }
}

/// The set without `key`; `None` when it lacks the key. It shares all but
/// a path of the tree with the set.
fn removed(t: &Lits, key: &str) -> Option<Lits> {
    let n = t.0.as_ref()?;
    Some(match key.cmp(n.key.as_ref()) {
        Ordering::Equal => match (&n.left.0, &n.right.0) {
            (_, None) => n.left.clone(),
            (None, _) => n.right.clone(),
            (_, Some(r)) => {
                let (m, right) = take_min(r);
                balance(m, n.left.clone(), right)
            }
        },
        Ordering::Less => balance(n.key.clone(), removed(&n.left, key)?, n.right.clone()),
        Ordering::Greater => balance(n.key.clone(), n.left.clone(), removed(&n.right, key)?),
    })
}

/// A balanced tree of keys sorted and distinct.
fn build(keys: &[Arc<str>]) -> Lits {
    if keys.is_empty() {
        return Lits(None);
    }
    let m = keys.len() / 2;
    node(keys[m].clone(), build(&keys[..m]), build(&keys[m + 1..]))
}

/// The base-2 logarithm of a length, rounded up, at least 1.
fn log2(n: usize) -> usize {
    (usize::BITS - n.leading_zeros()).max(1) as usize
}

impl Lits {
    pub const fn new() -> Lits {
        Lits(None)
    }

    pub fn len(&self) -> usize {
        self.0.as_ref().map_or(0, |n| n.len)
    }

    pub fn is_empty(&self) -> bool {
        self.0.is_none()
    }

    /// The sum of the sizes of its strings as strings (`05-types.md` 20.7):
    /// 0 when each weighs under 64. Kept with the tree.
    pub fn text_size(&self) -> u64 {
        self.0.as_ref().map_or(0, |n| n.text)
    }

    fn height(&self) -> u32 {
        self.0.as_ref().map_or(0, |n| n.height)
    }

    fn same(&self, o: &Lits) -> bool {
        match (&self.0, &o.0) {
            (Some(a), Some(b)) => Arc::ptr_eq(a, b),
            (None, None) => true,
            _ => false,
        }
    }

    /// The strings in code point order.
    pub fn iter(&self) -> Iter<'_> {
        Iter {
            walk: Walk::new(self),
        }
    }

    /// The least string.
    pub fn first(&self) -> Option<&str> {
        let mut n = self.0.as_ref()?;
        while let Some(l) = &n.left.0 {
            n = l;
        }
        Some(&n.key)
    }

    pub fn contains(&self, key: &str) -> bool {
        let mut t = self;
        while let Some(n) = &t.0 {
            t = match key.cmp(n.key.as_ref()) {
                Ordering::Equal => return true,
                Ordering::Less => &n.left,
                Ordering::Greater => &n.right,
            };
        }
        false
    }

    fn insert_arc(&mut self, key: &Arc<str>) -> bool {
        match inserted(self, key) {
            Some(t) => {
                *self = t;
                true
            }
            None => false,
        }
    }

    /// Add a string; `false` when the set holds it.
    pub fn insert(&mut self, key: &str) -> bool {
        if self.contains(key) {
            return false;
        }
        self.insert_arc(&Arc::from(key))
    }

    /// Add the strings of another set. A string the set holds costs a
    /// lookup and nothing else, and the set keeps its tree.
    pub fn extend_from(&mut self, o: &Lits) {
        if self.same(o) || o.is_empty() {
            return;
        }
        if self.is_empty() {
            *self = o.clone();
            return;
        }
        *self = self.union(o);
    }

    /// The union. The smaller set's strings are added to the larger, unless
    /// a merge of the two costs less.
    pub fn union(&self, o: &Lits) -> Lits {
        if self.same(o) || o.is_empty() {
            return self.clone();
        }
        if self.is_empty() {
            return o.clone();
        }
        let (big, small) = if self.len() >= o.len() {
            (self, o)
        } else {
            (o, self)
        };
        // `05-types.md` 20.8 item 3: a test in each loop over the parts of
        // a type. Past the check deadline the set is cut short.
        if small.len() * log2(big.len()) <= big.len() + small.len() {
            let mut out = big.clone();
            for k in small.iter_arc() {
                if tick() {
                    break;
                }
                out.insert_arc(k);
            }
            return out;
        }
        let mut keys: Vec<Arc<str>> = Vec::with_capacity(big.len() + small.len());
        let (mut a, mut b) = (self.iter_arc().peekable(), o.iter_arc().peekable());
        loop {
            if tick() {
                break;
            }
            match (a.peek(), b.peek()) {
                (Some(x), Some(y)) => match x.as_ref().cmp(y.as_ref()) {
                    Ordering::Less => keys.push(a.next().expect("a key").clone()),
                    Ordering::Greater => keys.push(b.next().expect("a key").clone()),
                    Ordering::Equal => {
                        keys.push(a.next().expect("a key").clone());
                        b.next();
                    }
                },
                (Some(_), None) => keys.push(a.next().expect("a key").clone()),
                (None, Some(_)) => keys.push(b.next().expect("a key").clone()),
                (None, None) => break,
            }
        }
        build(&keys)
    }

    /// The strings that `keep` keeps, as a set; the set itself when it keeps
    /// every one.
    pub fn filter(&self, mut keep: impl FnMut(&str) -> bool) -> Lits {
        let keys: Vec<Arc<str>> = self
            .iter_arc()
            .take_while(|_| !tick())
            .filter(|k| keep(k))
            .cloned()
            .collect();
        if keys.len() == self.len() {
            return self.clone();
        }
        build(&keys)
    }

    /// The strings not in `o`.
    pub fn difference(&self, o: &Lits) -> Lits {
        if o.is_empty() {
            return self.clone();
        }
        if self.same(o) {
            return Lits::new();
        }
        self.filter(|k| !o.contains(k))
    }

    pub fn is_subset(&self, o: &Lits) -> bool {
        if self.same(o) || self.is_empty() {
            return true;
        }
        if self.len() > o.len() {
            return false;
        }
        if self.len() * log2(o.len()) <= self.len() + o.len() {
            return self.iter().all(|k| !tick() && o.contains(k));
        }
        let mut b = o.iter();
        'keys: for k in self.iter() {
            for y in b.by_ref() {
                if tick() {
                    return false;
                }
                match k.cmp(y) {
                    Ordering::Equal => continue 'keys,
                    Ordering::Greater => {}
                    Ordering::Less => return false,
                }
            }
            return false;
        }
        true
    }

    pub fn is_disjoint(&self, o: &Lits) -> bool {
        if self.is_empty() || o.is_empty() {
            return true;
        }
        if self.same(o) {
            return false;
        }
        let (big, small) = if self.len() >= o.len() {
            (self, o)
        } else {
            (o, self)
        };
        !small.iter().any(|k| tick() || big.contains(k))
    }

    /// Take a string out; whether it was in. The set made shares all but a
    /// path of its tree with the set before.
    pub fn remove(&mut self, key: &str) -> bool {
        match removed(self, key) {
            Some(t) => {
                *self = t;
                true
            }
            None => false,
        }
    }

    /// The set of the strings of several sets, which it shares with them.
    pub fn union_all<'a>(sets: impl Iterator<Item = &'a Lits>) -> Lits {
        let mut keys: Vec<Arc<str>> = Vec::new();
        for l in sets {
            keys.extend(l.iter_arc().take_while(|_| !tick()).cloned());
        }
        keys.sort_unstable();
        keys.dedup();
        build(&keys)
    }

    fn iter_arc(&self) -> IterArc<'_> {
        IterArc {
            walk: Walk::new(self),
        }
    }
}

impl PartialEq for Lits {
    fn eq(&self, o: &Lits) -> bool {
        self.same(o) || (self.len() == o.len() && self.iter().eq(o.iter()))
    }
}

impl Eq for Lits {}

impl std::fmt::Debug for Lits {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_set().entries(self.iter()).finish()
    }
}

impl<S: AsRef<str>> FromIterator<S> for Lits {
    fn from_iter<I: IntoIterator<Item = S>>(it: I) -> Lits {
        let mut keys: Vec<Arc<str>> = it.into_iter().map(|s| Arc::from(s.as_ref())).collect();
        keys.sort_unstable();
        keys.dedup();
        build(&keys)
    }
}

impl<S: AsRef<str>, const N: usize> From<[S; N]> for Lits {
    fn from(a: [S; N]) -> Lits {
        a.into_iter().collect()
    }
}

impl<'a> IntoIterator for &'a Lits {
    type Item = &'a str;
    type IntoIter = Iter<'a>;
    fn into_iter(self) -> Iter<'a> {
        self.iter()
    }
}

/// The strings of a set in code point order.
pub struct Iter<'a> {
    walk: Walk<'a>,
}

impl<'a> Iterator for Iter<'a> {
    type Item = &'a str;
    fn next(&mut self) -> Option<&'a str> {
        self.walk.next().map(|n| &*n.key)
    }
}

/// The most nodes on a path of a tree: an AVL tree of height 48 has more
/// than 2^32 nodes.
const STACK: usize = 48;

/// The nodes of a tree in order. Its stack is held in place, so a walk of a
/// set allocates nothing.
struct Walk<'a> {
    stack: [Option<&'a Node>; STACK],
    n: usize,
}

impl<'a> Walk<'a> {
    fn new(t: &'a Lits) -> Walk<'a> {
        let mut w = Walk {
            stack: [None; STACK],
            n: 0,
        };
        w.push_left(t);
        w
    }

    fn push_left(&mut self, mut t: &'a Lits) {
        while let Some(n) = &t.0 {
            self.stack[self.n] = Some(n);
            self.n += 1;
            t = &n.left;
        }
    }

    fn next(&mut self) -> Option<&'a Node> {
        if self.n == 0 {
            return None;
        }
        self.n -= 1;
        let n = self.stack[self.n].take()?;
        self.push_left(&n.right);
        Some(n)
    }
}

struct IterArc<'a> {
    walk: Walk<'a>,
}

impl<'a> Iterator for IterArc<'a> {
    type Item = &'a Arc<str>;
    fn next(&mut self) -> Option<&'a Arc<str>> {
        self.walk.next().map(|n| &n.key)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeSet;

    fn check(t: &Lits) -> (usize, u32) {
        match &t.0 {
            None => (0, 0),
            Some(n) => {
                let (ll, lh) = check(&n.left);
                let (rl, rh) = check(&n.right);
                assert!(lh.abs_diff(rh) <= 1, "unbalanced");
                assert_eq!(n.len, ll + rl + 1);
                assert_eq!(n.height, lh.max(rh) + 1);
                assert_eq!(
                    n.text,
                    crate::value::size(&n.key) + n.left.text_size() + n.right.text_size()
                );
                (n.len, n.height)
            }
        }
    }

    #[test]
    fn acts_as_a_sorted_set() {
        let mut want: BTreeSet<String> = BTreeSet::new();
        let mut got = Lits::new();
        let mut x: u64 = 7;
        for _ in 0..3000 {
            x = x
                .wrapping_mul(6364136223846793005)
                .wrapping_add(1442695040888963407);
            let s = format!("k{}", (x >> 33) % 1500);
            assert_eq!(want.insert(s.clone()), got.insert(&s));
            check(&got);
        }
        assert!(got.iter().eq(want.iter().map(String::as_str)));
        assert_eq!(got.len(), want.len());
        let other: Lits = (0..800).map(|i| format!("k{}", i * 3)).collect();
        let wother: BTreeSet<String> = (0..800).map(|i| format!("k{}", i * 3)).collect();
        let u = got.union(&other);
        check(&u);
        assert!(u.iter().eq(want.union(&wother).map(String::as_str)));
        let d = got.difference(&other);
        assert!(d.iter().eq(want.difference(&wother).map(String::as_str)));
        assert_eq!(got.is_disjoint(&other), want.is_disjoint(&wother));
        assert!(d.is_subset(&got));
        assert!(!got.is_subset(&d) || d.len() == got.len());
        assert!(other.is_subset(&u) && got.is_subset(&u));
        let one: Lits = ["k3"].into();
        assert_eq!(one.is_subset(&got), want.contains("k3"));
        assert_eq!(got.first(), want.iter().next().map(String::as_str));
        let mut e = got.clone();
        e.extend_from(&one);
        assert_eq!(e, got.union(&one));
        let mut r = got.clone();
        let mut wr = want.clone();
        for i in 0..1600 {
            let s = format!("k{}", (i * 7) % 1600);
            assert_eq!(r.remove(&s), wr.remove(&s));
            check(&r);
        }
        assert!(r.iter().eq(wr.iter().map(String::as_str)));
        assert!(got.iter().eq(want.iter().map(String::as_str)));
    }

    /// The sizes of the strings as strings are kept with the tree, through
    /// insertion, union and filter (`05-types.md` 20.7).
    #[test]
    fn keeps_the_size_of_its_text() {
        let long = |i: usize| format!("{i:04}{}", "x".repeat(60 + i));
        let mut s = Lits::new();
        for i in 0..200 {
            s.insert(&long(i));
            s.insert(&format!("short{i}"));
            check(&s);
        }
        let want: u64 = (0..200).map(|i| crate::value::size(&long(i))).sum();
        assert_eq!(s.text_size(), want);
        let other: Lits = (100..300).map(long).collect();
        let u = s.union(&other);
        check(&u);
        let want: u64 = (0..300).map(|i| crate::value::size(&long(i))).sum();
        assert_eq!(u.text_size(), want);
        let f = u.filter(|k| k.starts_with("short"));
        check(&f);
        assert_eq!(f.text_size(), 0);
    }
}
