//! The fields of a record (`05-types.md` 2.2): a map from key to field, in
//! code point order of the keys, that shares its structure. A copy is a
//! pointer, and a map made from another by a few insertions shares the rest
//! of its tree with it. So a chain of `??`, `||` or `? :` over records, a
//! list of records or a map literal of many spreads, each of which adds a
//! few fields to a record at each step, costs the fields it adds at each
//! step, not the whole record (issue #752).
//!
//! It is a height-balanced (AVL) tree with path copying, as `Lits` is. Each
//! node keeps, for its subtree, what the size (20.7), the depth (2.5) and
//! whether the record is plain read of the fields, and how many fields are
//! required or carry a description, so that each is constant work for a
//! record however it was made.

use super::{Field, Ty, SIZE_LIMIT};
use std::cmp::Ordering;
use std::sync::Arc;

/// The fields of a record, in code point order of their keys.
#[derive(Clone, Default)]
pub struct Fields(Option<Arc<Node>>);

/// A field and what the record's measures read of it, found once when the
/// field is put in a map.
struct Entry {
    key: String,
    field: Field,
    /// The size of the key as a string, the description as a string, and of
    /// the field's type.
    size: u64,
    depth: usize,
    plain: bool,
    /// Whether any schema fill stands anywhere in the field's type.
    has_fills: bool,
    /// Required, or with a description: a Join with a record that lacks
    /// the key changes the field.
    strict: bool,
    /// Of type `any`, with no description: a Merge with `any` leaves the
    /// field as it is.
    loose: bool,
}

impl Entry {
    fn new(key: String, field: Field) -> Arc<Entry> {
        let doc_size = field.doc.0.as_deref().map_or(0, crate::value::size);
        let size = crate::value::size(&key)
            .saturating_add(doc_size)
            .saturating_add(field.ty.size())
            .min(SIZE_LIMIT + 1);
        Arc::new(Entry {
            size,
            depth: field.ty.depth(),
            plain: field.ty.plain(),
            has_fills: field.ty.has_fills(),
            strict: !field.optional || field.doc.0.is_some(),
            loose: field.ty.any && field.doc.0.is_none(),
            key,
            field,
        })
    }
}

struct Node {
    entry: Arc<Entry>,
    left: Fields,
    right: Fields,
    len: usize,
    height: u32,
    /// The sum of the entries' sizes, saturating just above the limit.
    size: u64,
    /// The greatest depth of the entries' types.
    depth: usize,
    /// Whether every entry's type is plain.
    plain: bool,
    /// Whether any entry's type carries a schema fill.
    has_fills: bool,
    /// The number of strict entries.
    strict: usize,
    /// Whether every entry is loose.
    loose: bool,
}

/// A node of two subtrees whose heights differ by one at most.
fn node(entry: Arc<Entry>, left: Fields, right: Fields) -> Fields {
    let (l, r) = (left.0.as_deref(), right.0.as_deref());
    let len = left.len() + right.len() + 1;
    let height = left.height().max(right.height()) + 1;
    let size = entry
        .size
        .saturating_add(l.map_or(0, |n| n.size))
        .saturating_add(r.map_or(0, |n| n.size))
        .min(SIZE_LIMIT + 1);
    let depth = entry
        .depth
        .max(l.map_or(0, |n| n.depth))
        .max(r.map_or(0, |n| n.depth));
    let plain = entry.plain && l.is_none_or(|n| n.plain) && r.is_none_or(|n| n.plain);
    let has_fills =
        entry.has_fills || l.is_some_and(|n| n.has_fills) || r.is_some_and(|n| n.has_fills);
    let strict = entry.strict as usize + l.map_or(0, |n| n.strict) + r.map_or(0, |n| n.strict);
    let loose = entry.loose && l.is_none_or(|n| n.loose) && r.is_none_or(|n| n.loose);
    Fields(Some(Arc::new(Node {
        entry,
        left,
        right,
        len,
        height,
        size,
        depth,
        plain,
        has_fills,
        strict,
        loose,
    })))
}

/// A node of two subtrees whose heights differ by two at most, balanced.
fn balance(entry: Arc<Entry>, l: Fields, r: Fields) -> Fields {
    let (hl, hr) = (l.height(), r.height());
    if hl > hr + 1 {
        let ln = l.0.as_ref().expect("a left subtree");
        if ln.left.height() >= ln.right.height() {
            node(
                ln.entry.clone(),
                ln.left.clone(),
                node(entry, ln.right.clone(), r),
            )
        } else {
            let lr = ln.right.0.as_ref().expect("an inner subtree");
            node(
                lr.entry.clone(),
                node(ln.entry.clone(), ln.left.clone(), lr.left.clone()),
                node(entry, lr.right.clone(), r),
            )
        }
    } else if hr > hl + 1 {
        let rn = r.0.as_ref().expect("a right subtree");
        if rn.right.height() >= rn.left.height() {
            node(
                rn.entry.clone(),
                node(entry, l, rn.left.clone()),
                rn.right.clone(),
            )
        } else {
            let rl = rn.left.0.as_ref().expect("an inner subtree");
            node(
                rl.entry.clone(),
                node(entry, l, rl.left.clone()),
                node(rn.entry.clone(), rl.right.clone(), rn.right.clone()),
            )
        }
    } else {
        node(entry, l, r)
    }
}

/// The map with `entry` put in, and the field it replaced. The recursion
/// follows the height of the tree, which is logarithmic in its length.
fn inserted(t: &Fields, entry: Arc<Entry>) -> (Fields, Option<Field>) {
    match &t.0 {
        None => (node(entry, Fields(None), Fields(None)), None),
        Some(n) => match entry.key.as_str().cmp(n.entry.key.as_str()) {
            Ordering::Equal => {
                let old = n.entry.field.clone();
                (node(entry, n.left.clone(), n.right.clone()), Some(old))
            }
            Ordering::Less => {
                let (l, old) = inserted(&n.left, entry);
                (balance(n.entry.clone(), l, n.right.clone()), old)
            }
            Ordering::Greater => {
                let (r, old) = inserted(&n.right, entry);
                (balance(n.entry.clone(), n.left.clone(), r), old)
            }
        },
    }
}

/// The least entry of a tree that has one, and the tree without it.
fn take_min(n: &Node) -> (Arc<Entry>, Fields) {
    match &n.left.0 {
        None => (n.entry.clone(), n.right.clone()),
        Some(l) => {
            let (m, rest) = take_min(l);
            (m, balance(n.entry.clone(), rest, n.right.clone()))
        }
    }
}

/// The map without `key`, and the field removed; `None` when it has none.
fn removed(t: &Fields, key: &str) -> Option<(Fields, Field)> {
    let n = t.0.as_ref()?;
    Some(match key.cmp(n.entry.key.as_str()) {
        Ordering::Equal => {
            let old = n.entry.field.clone();
            let rest = match (&n.left.0, &n.right.0) {
                (_, None) => n.left.clone(),
                (None, _) => n.right.clone(),
                (_, Some(r)) => {
                    let (m, right) = take_min(r);
                    balance(m, n.left.clone(), right)
                }
            };
            (rest, old)
        }
        Ordering::Less => {
            let (l, old) = removed(&n.left, key)?;
            (balance(n.entry.clone(), l, n.right.clone()), old)
        }
        Ordering::Greater => {
            let (r, old) = removed(&n.right, key)?;
            (balance(n.entry.clone(), n.left.clone(), r), old)
        }
    })
}

/// A balanced tree of entries sorted by key and distinct.
fn build(es: &[Arc<Entry>]) -> Fields {
    if es.is_empty() {
        return Fields(None);
    }
    let m = es.len() / 2;
    node(es[m].clone(), build(&es[..m]), build(&es[m + 1..]))
}

impl Fields {
    pub const fn new() -> Fields {
        Fields(None)
    }

    pub fn len(&self) -> usize {
        self.0.as_ref().map_or(0, |n| n.len)
    }

    pub fn is_empty(&self) -> bool {
        self.0.is_none()
    }

    fn height(&self) -> u32 {
        self.0.as_ref().map_or(0, |n| n.height)
    }

    /// Whether the two share one tree.
    pub fn same(&self, o: &Fields) -> bool {
        match (&self.0, &o.0) {
            (Some(a), Some(b)) => Arc::ptr_eq(a, b),
            (None, None) => true,
            _ => false,
        }
    }

    /// The sum, over the fields, of the size of the key as a string, the
    /// size of the description as a string (R436), and the size of the type
    /// (`05-types.md` 20.7), saturating just above the limit.
    pub fn size(&self) -> u64 {
        self.0.as_ref().map_or(0, |n| n.size)
    }

    /// The greatest depth of the fields' types (2.5); 0 for none.
    pub fn depth(&self) -> usize {
        self.0.as_ref().map_or(0, |n| n.depth)
    }

    /// Whether no reference stands in any field's type.
    pub fn plain(&self) -> bool {
        self.0.as_ref().is_none_or(|n| n.plain)
    }

    /// Whether any schema fill stands in any field's type.
    pub fn has_fills(&self) -> bool {
        self.0.as_ref().is_some_and(|n| n.has_fills)
    }

    /// The number of fields that are required or carry a description.
    pub fn strict(&self) -> usize {
        self.0.as_ref().map_or(0, |n| n.strict)
    }

    /// Whether the field of `key` is required or carries a description;
    /// `false` when there is none.
    pub fn is_strict(&self, key: &str) -> bool {
        self.entry(key).is_some_and(|e| e.strict)
    }

    fn entry(&self, key: &str) -> Option<&Entry> {
        let mut t = self;
        while let Some(n) = &t.0 {
            t = match key.cmp(n.entry.key.as_str()) {
                Ordering::Equal => return Some(&n.entry),
                Ordering::Less => &n.left,
                Ordering::Greater => &n.right,
            };
        }
        None
    }

    pub fn get(&self, key: &str) -> Option<&Field> {
        self.entry(key).map(|e| &e.field)
    }

    pub fn contains_key(&self, key: &str) -> bool {
        self.entry(key).is_some()
    }

    /// Put a field in; the field it replaced, if any.
    pub fn insert(&mut self, key: String, field: Field) -> Option<Field> {
        let (t, old) = inserted(self, Entry::new(key, field));
        *self = t;
        old
    }

    /// Take a field out; the field, if there was one.
    pub fn remove(&mut self, key: &str) -> Option<Field> {
        let (t, old) = removed(self, key)?;
        *self = t;
        Some(old)
    }

    /// The fields in code point order of their keys.
    pub fn iter(&self) -> Iter<'_> {
        let mut it = Iter {
            stack: [None; STACK],
            n: 0,
        };
        it.push_left(self);
        it
    }

    pub fn keys(&self) -> impl Iterator<Item = &String> {
        self.iter().map(|(k, _)| k)
    }

    pub fn values(&self) -> impl Iterator<Item = &Field> {
        self.iter().map(|(_, f)| f)
    }

    /// The fields of a Merge with `any` (F1 4.3): each of type `any`, with
    /// no description, required or optional as it was. A subtree whose
    /// fields are all so already is shared, so the work follows the fields
    /// that change, not all of them: a literal of n spreads of `any`, each
    /// with a key after it, costs n log n, not n squared (review of #766).
    /// Past the check deadline (`05-types.md` 20.8) it gives the fields as
    /// they are.
    pub fn loosened(&self) -> Fields {
        let Some(n) = &self.0 else {
            return Fields::new();
        };
        if n.loose || crate::check::clock::tick() {
            return self.clone();
        }
        let entry = if n.entry.loose {
            n.entry.clone()
        } else {
            let f = &n.entry.field;
            Entry::new(
                n.entry.key.clone(),
                Field {
                    ty: Ty::any(),
                    optional: f.optional,
                    doc: Default::default(),
                },
            )
        };
        node(entry, n.left.loosened(), n.right.loosened())
    }

    /// The fields with each type replaced by what `g` makes of it, in key
    /// order; marks and descriptions stay. Past the check deadline
    /// (`05-types.md` 20.8) it gives the fields as they are, whose result no
    /// one reads, and `g` is not called again.
    pub fn map_types(&self, mut g: impl FnMut(&Ty) -> Ty) -> Fields {
        let mut es: Vec<Arc<Entry>> = Vec::with_capacity(self.len());
        for (k, f) in self.iter() {
            if crate::check::clock::tick() {
                return self.clone();
            }
            let field = Field {
                ty: g(&f.ty),
                optional: f.optional,
                doc: f.doc.clone(),
            };
            es.push(Entry::new(k.clone(), field));
        }
        build(&es)
    }
}

impl PartialEq for Fields {
    fn eq(&self, o: &Fields) -> bool {
        self.same(o) || (self.len() == o.len() && self.iter().eq(o.iter()))
    }
}

impl Eq for Fields {}

impl std::fmt::Debug for Fields {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_map().entries(self.iter()).finish()
    }
}

impl From<std::collections::BTreeMap<String, Field>> for Fields {
    fn from(m: std::collections::BTreeMap<String, Field>) -> Fields {
        let es: Vec<Arc<Entry>> = m.into_iter().map(|(k, f)| Entry::new(k, f)).collect();
        build(&es)
    }
}

/// As a `BTreeMap` collects: a key given twice keeps its last field.
impl FromIterator<(String, Field)> for Fields {
    fn from_iter<I: IntoIterator<Item = (String, Field)>>(it: I) -> Fields {
        let mut v: Vec<(String, Field)> = it.into_iter().collect();
        v.sort_by(|a, b| a.0.cmp(&b.0));
        let mut es: Vec<Arc<Entry>> = Vec::with_capacity(v.len());
        let mut last: Option<(String, Field)> = None;
        for (k, f) in v {
            if let Some((lk, lf)) = last.take() {
                if lk != k {
                    es.push(Entry::new(lk, lf));
                }
            }
            last = Some((k, f));
        }
        if let Some((k, f)) = last {
            es.push(Entry::new(k, f));
        }
        build(&es)
    }
}

impl<'a> IntoIterator for &'a Fields {
    type Item = (&'a String, &'a Field);
    type IntoIter = Iter<'a>;
    fn into_iter(self) -> Iter<'a> {
        self.iter()
    }
}

/// The most nodes on a path of a tree: an AVL tree of height 48 has more
/// than 2^32 nodes.
const STACK: usize = 48;

/// The fields of a map in code point order of their keys. Its stack is
/// held in place, so a walk of a small record allocates nothing.
pub struct Iter<'a> {
    stack: [Option<&'a Node>; STACK],
    n: usize,
}

impl<'a> Iter<'a> {
    fn push_left(&mut self, mut t: &'a Fields) {
        while let Some(n) = &t.0 {
            self.stack[self.n] = Some(n);
            self.n += 1;
            t = &n.left;
        }
    }
}

impl<'a> Iterator for Iter<'a> {
    type Item = (&'a String, &'a Field);
    fn next(&mut self) -> Option<Self::Item> {
        if self.n == 0 {
            return None;
        }
        self.n -= 1;
        let n = self.stack[self.n].take().expect("a node");
        self.push_left(&n.right);
        Some((&n.entry.key, &n.entry.field))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;

    fn check(t: &Fields) -> (usize, u32, usize) {
        match &t.0 {
            None => (0, 0, 0),
            Some(n) => {
                let (ll, lh, ls) = check(&n.left);
                let (rl, rh, rs) = check(&n.right);
                assert!(lh.abs_diff(rh) <= 1, "unbalanced");
                assert_eq!(n.len, ll + rl + 1);
                assert_eq!(n.height, lh.max(rh) + 1);
                let s = ls + rs + n.entry.strict as usize;
                assert_eq!(n.strict, s);
                let f = &n.entry.field;
                assert_eq!(n.entry.loose, f.ty.any && f.doc.0.is_none());
                let loose = n.entry.loose
                    && n.left.0.as_ref().is_none_or(|l| l.loose)
                    && n.right.0.as_ref().is_none_or(|r| r.loose);
                assert_eq!(n.loose, loose);
                (n.len, n.height, s)
            }
        }
    }

    fn field(n: u64, optional: bool) -> Field {
        let ty = if n.is_multiple_of(3) {
            Ty::int()
        } else if n.is_multiple_of(5) {
            Ty::any()
        } else {
            Ty::list(Ty::string())
        };
        Field {
            ty,
            optional,
            doc: Default::default(),
        }
    }

    #[test]
    fn acts_as_a_sorted_map() {
        let mut want: BTreeMap<String, Field> = BTreeMap::new();
        let mut got = Fields::new();
        let mut x: u64 = 7;
        for i in 0..4000 {
            x = x
                .wrapping_mul(6364136223846793005)
                .wrapping_add(1442695040888963407);
            let k = format!("k{}", (x >> 33) % 1500);
            if i % 5 == 4 {
                assert_eq!(want.remove(&k), got.remove(&k), "remove {k}");
            } else {
                let f = field(x >> 40, i % 2 == 0);
                assert_eq!(want.insert(k.clone(), f.clone()), got.insert(k, f));
            }
            check(&got);
        }
        assert!(got.iter().eq(want.iter()));
        assert_eq!(got.len(), want.len());
        assert_eq!(Fields::from(want.clone()), got);
        let size: u64 = want
            .iter()
            .map(|(k, f)| {
                crate::value::size(k)
                    + f.doc.0.as_deref().map_or(0, crate::value::size)
                    + f.ty.size()
            })
            .sum();
        assert_eq!(got.size(), size);
        assert_eq!(
            got.depth(),
            want.values().map(|f| f.ty.depth()).max().unwrap()
        );
        assert_eq!(got.strict(), want.values().filter(|f| !f.optional).count());
        let again: Fields = want
            .iter()
            .rev()
            .chain(want.iter())
            .map(|(k, f)| (k.clone(), f.clone()))
            .collect();
        assert_eq!(again, got);
        for k in want.keys() {
            assert_eq!(got.get(k), want.get(k));
            assert_eq!(got.is_strict(k), !want[k].optional);
        }
        assert!(got.get("none").is_none());
        // Loosened: each field `any` with no description, its mark kept,
        // and a loosened map loosened again is itself (review of #766).
        let loose = got.loosened();
        check(&loose);
        assert!(loose
            .iter()
            .zip(want.iter())
            .all(|((k, f), (wk, wf))| k == wk
                && f.ty.any
                && f.doc.0.is_none()
                && f.optional == wf.optional));
        assert!(loose.loosened().same(&loose));
    }

    /// A stop in the middle of `map_types` ends it: `g` is not called again
    /// and the fields stand as they are (review of #766).
    #[test]
    fn a_stop_ends_map_types() {
        let fs: Fields = (0..1000)
            .map(|i| (format!("k{i}"), field(i, true)))
            .collect();
        let mut calls = 0;
        let _c = crate::check::clock::stop_after(10);
        let out = fs.map_types(|_| {
            calls += 1;
            Ty::boolean()
        });
        assert!(out.same(&fs));
        assert!(calls <= 10, "{calls} calls");
    }

    #[test]
    fn field_doc_counts_toward_size_and_drops_on_loosened() {
        let mut fs = Fields::new();
        fs.insert(
            "a".into(),
            Field {
                ty: Ty::int(),
                optional: false,
                doc: super::super::Doc(Some(Arc::from("x".repeat(63)))),
            },
        );
        // Under 64 UTF-16 code units: doc adds 0, int adds 1.
        assert_eq!(fs.size(), 1);
        fs.insert(
            "b".into(),
            Field {
                ty: Ty::int(),
                optional: true,
                doc: super::super::Doc(Some(Arc::from("x".repeat(256)))),
            },
        );
        // 256 / 64 = 4 for doc + 1 for int = 5; total = 6.
        assert_eq!(fs.size(), 6);
        let loose = fs.loosened();
        // Loosening drops descriptions, leaving 1 + 1 = 2.
        assert_eq!(loose.size(), 2);
    }
}
