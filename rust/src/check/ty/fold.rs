//! What the narrowings of a union of simple records share (issue #767).
//!
//! A `match` on a union's tag, a chain of `else if` tests of it, a chain of
//! `||` or of `is`, each takes the variants out of the union one at a time.
//! Each union so made has a flat (F5 2.3): the fold of Join over the
//! variants it keeps. Made anew it costs a Join for each variant kept, so a
//! construct over a union of n variants cost n squared Joins.
//!
//! On simple records (`simple_rec`) the Join is a semilattice: the same in
//! any order and in any grouping, and a record joined twice is joined once.
//! So the flat of the variants kept is the Join of the leaves of a tree, a
//! segment tree over the places of the union's variants, whose inner nodes
//! hold the Join of their leaves. A variant taken out empties its leaf, and
//! the Joins on its path are made again, up to the first that is the same as
//! it was: the work is the depth of the tree at most, not the variants.
//!
//! The tag is left out of the leaves: each variant gives it strings of its
//! own, so its Join changes at every node of the path. The tag field of the
//! flat is the union's set without the strings of the variants taken out,
//! which shares all but those paths of its tree with the union's.
//!
//! A union also keeps the place of each string of its tag sets, so a test of
//! the tag finds the variants it holds by its strings (hit, all, without),
//! not by a look at each variant.
//!
//! A union made this way is kept, by the identity of its list of variants,
//! with what it shares, among the last 4,096 unions met: a later narrowing
//! or test of it finds them there. A chain has at most 256 links
//! (`01-language.md` 13.3), so the unions of one chain stay while the facts
//! of the chain are gathered. They are kept for one check at most
//! (`scope`), and none is kept from a check that has stopped (`05-types.md`
//! 20.8).

use super::{find_tag, is_tag, join_rec, lits_key, lits_of, simple_rec, tag_set};
use super::{Field, Lits, Rec, Strs};
use super::{Ty, UnionOf};
use crate::check::clock::{stopped, tick};
use std::cell::RefCell;
use std::collections::{BTreeSet, HashMap, HashSet, VecDeque};
use std::sync::{Arc, OnceLock, Weak};

/// A union first met, whose narrowings share it: its variants, the place of
/// each by its identity, its tag, and the place of each string of a tag set.
pub(super) struct Base {
    vs: Vec<Arc<Rec>>,
    at: HashMap<usize, u32>,
    tag: String,
    by_str: HashMap<String, u32>,
}

/// A union of some of the variants of a [`Base`] (all of them, for the base
/// itself): its tag, and its tree. The base's own tree is made when a first
/// narrowing needs it.
pub(super) struct Version {
    base: Arc<Base>,
    tag: String,
    tree: OnceLock<Seg>,
}

/// A segment tree over the places of a base's variants, `None` where no
/// variant of its range is kept.
#[derive(Clone, Default)]
struct Seg(Option<Arc<Node>>);

struct Node {
    /// The Join of the leaves kept in the range, the tag left out.
    join: Arc<Rec>,
    left: Seg,
    right: Seg,
}

/// The most unions kept.
const KEPT: usize = 4096;

/// A union kept: the serial of its keeping, its list of variants, held
/// weakly, and its version.
type Entry = (u64, Weak<Vec<Arc<Rec>>>, Arc<Version>);

/// The unions kept, by the identity of their lists of variants, which they
/// hold weakly, with the order they came in: the first to come goes first.
#[derive(Default)]
struct Kept {
    by_list: HashMap<usize, Entry>,
    order: VecDeque<(usize, u64)>,
    serial: u64,
}

thread_local! {
    static UNIONS: RefCell<Kept> = RefCell::new(Kept::default());
    /// The checks running on this thread.
    static DEPTH: std::cell::Cell<u32> = const { std::cell::Cell::new(0) };
}

/// While it lives, a check runs. When the last check on the thread ends, the
/// unions kept are forgotten: nothing a check made outlives it.
pub struct Scope(());

/// A [`Scope`] for a check that starts now.
pub fn scope() -> Scope {
    DEPTH.with(|d| d.set(d.get() + 1));
    Scope(())
}

impl Drop for Scope {
    fn drop(&mut self) {
        let left = DEPTH.with(|d| {
            let n = d.get().saturating_sub(1);
            d.set(n);
            n
        });
        if left == 0 {
            UNIONS.with(|u| *u.borrow_mut() = Kept::default());
        }
    }
}

/// The count of the unions kept, for the tests.
#[cfg(test)]
pub(super) fn kept_count() -> usize {
    UNIONS.with(|u| u.borrow().by_list.len())
}

/// The version kept for a list of variants.
fn lookup(vs: &Arc<Vec<Arc<Rec>>>) -> Option<Arc<Version>> {
    UNIONS.with(|u| {
        let u = u.borrow();
        let (_, w, v) = u.by_list.get(&(Arc::as_ptr(vs) as usize))?;
        // A list dropped and another made in its place is not the same.
        (w.strong_count() > 0 && Weak::as_ptr(w) == Arc::as_ptr(vs)).then(|| v.clone())
    })
}

/// Keep a union's version, by its list of variants. Nothing is kept outside
/// a check, or from one that has stopped.
pub(super) fn keep(vs: &Arc<Vec<Arc<Rec>>>, v: Arc<Version>) {
    if stopped() || DEPTH.with(|d| d.get()) == 0 {
        return;
    }
    UNIONS.with(|u| {
        let mut u = u.borrow_mut();
        let key = Arc::as_ptr(vs) as usize;
        u.serial += 1;
        let serial = u.serial;
        u.by_list.insert(key, (serial, Arc::downgrade(vs), v));
        u.order.push_back((key, serial));
        while u.order.len() > KEPT {
            let Some((k, s)) = u.order.pop_front() else {
                break;
            };
            if u.by_list.get(&k).is_some_and(|e| e.0 == s) {
                u.by_list.remove(&k);
            }
        }
    });
}

/// The version of a union of simple records: the one kept, or a new base.
/// `None` when it is not a union of simple records, or past the check
/// deadline.
fn version_of(x: &Ty) -> Option<Arc<Version>> {
    let vs = x.variants.as_ref()?;
    if let Some(v) = lookup(vs) {
        return Some(v);
    }
    if stopped() {
        return None;
    }
    for v in vs.iter() {
        if tick() || !simple_rec(v) {
            return None;
        }
    }
    let tag = find_tag(&vs.iter().map(|v| &**v).collect::<Vec<_>>())?;
    let mut at = HashMap::with_capacity(vs.len());
    let mut by_str = HashMap::new();
    for (i, v) in vs.iter().enumerate() {
        at.insert(Arc::as_ptr(v) as usize, i as u32);
        for s in lits_of(v.fields.get(&tag))?.iter() {
            if tick() {
                return None;
            }
            by_str.insert(s.to_string(), i as u32);
        }
    }
    // The flat's tag field is the union of the tag sets: the flat is the
    // Join of the variants (F5 2.3).
    let f = x.map.as_ref()?.fields.get(&tag)?;
    if f.optional || lits_of(Some(f))?.len() != by_str.len() {
        return None;
    }
    let base = Arc::new(Base {
        vs: vs.as_ref().clone(),
        at,
        tag: tag.clone(),
        by_str,
    });
    let v = Arc::new(Version {
        base,
        tag,
        tree: OnceLock::new(),
    });
    keep(vs, v.clone());
    Some(v)
}

impl Version {
    /// The count of the base's variants: the places of the tree.
    fn places(&self) -> u32 {
        self.base.vs.len() as u32
    }

    /// The tree, made for the base when first asked for. `None` past the
    /// check deadline; then none is kept.
    fn tree(&self) -> Option<&Seg> {
        if self.tree.get().is_none() {
            let t = build(&self.base.vs, &self.base.tag, 0, self.places())?;
            if stopped() {
                return None;
            }
            let _ = self.tree.set(t);
        }
        self.tree.get()
    }

    /// Whether the variant at place `p` is kept. A base with no tree yet
    /// keeps each.
    fn has(&self, p: u32) -> bool {
        let Some(mut t) = self.tree.get() else {
            return true;
        };
        let (mut lo, mut hi) = (0, self.places());
        loop {
            let Some(n) = &t.0 else {
                return false;
            };
            if hi - lo == 1 {
                return true;
            }
            let mid = lo + (hi - lo) / 2;
            if p < mid {
                t = &n.left;
                hi = mid;
            } else {
                t = &n.right;
                lo = mid;
            }
        }
    }
}

/// A variant with its tag left out, and with no description: a Join gives
/// none to a field, and a Join that finds two records the same, as a node
/// does in `shared`, keeps one of them. `None` past the check deadline.
fn leaf(v: &Rec, tag: &str) -> Option<Rec> {
    let mut fields = v.fields.clone();
    fields.remove(tag);
    let mut described = Vec::new();
    for (k, f) in fields.iter() {
        if tick() {
            return None;
        }
        if f.doc.0.is_some() {
            described.push(k.clone());
        }
    }
    for k in described {
        if let Some(f) = fields.get(&k) {
            let f = Field {
                doc: Default::default(),
                ..f.clone()
            };
            fields.insert(k, f);
        }
    }
    Some(Rec {
        fields,
        rest: v.rest.clone(),
        closable: v.closable,
        cache: Default::default(),
        fills: Default::default(),
    })
}

/// The record that stands for `j`: the one of `others` that is the same,
/// shared, so that a node made again finds its children's Joins unchanged
/// by their identity. `None` past the check deadline.
fn shared(j: Rec, others: &[&Arc<Rec>]) -> Option<Arc<Rec>> {
    for o in others {
        if same_rec(o, &j)? {
            return Some(Arc::clone(o));
        }
    }
    Some(Arc::new(j))
}

/// Whether two records are the same, as `==` says (descriptions not read),
/// with the check clock tested at each field and each part of a type
/// (`05-types.md` 20.8): the records of a tree can have as many fields as
/// the size limit allows. Parts held in common are the same at once.
/// `None` past the check deadline.
pub(super) fn same_rec(a: &Rec, b: &Rec) -> Option<bool> {
    if std::ptr::eq(a, b) {
        return Some(true);
    }
    if tick() {
        return None;
    }
    if a.closable != b.closable
        || a.fields.len() != b.fields.len()
        || a.fills.len() != b.fills.len()
        || !same_ty(&a.rest, &b.rest)?
    {
        return Some(false);
    }
    for ((ka, (ba, fa)), (kb, (bb, fb))) in a.fills.iter().zip(&b.fills) {
        if ka != kb || !same_ty(ba, bb)? || !same_ty(fa, fb)? {
            return Some(false);
        }
    }
    if a.fields.same(&b.fields) {
        return Some(true);
    }
    for ((ka, fa), (kb, fb)) in a.fields.iter().zip(b.fields.iter()) {
        if tick() {
            return None;
        }
        if ka != kb || fa.optional != fb.optional || !same_ty(&fa.ty, &fb.ty)? {
            return Some(false);
        }
    }
    Some(true)
}

/// Whether two types are the same, as `==` says, with the clock tested as
/// in [`same_rec`]. `None` past the check deadline.
fn same_ty(a: &Ty, b: &Ty) -> Option<bool> {
    if std::ptr::eq(a, b) {
        return Some(true);
    }
    if tick() {
        return None;
    }
    if a.any != b.any
        || a.null != b.null
        || a.boolean != b.boolean
        || a.num != b.num
        || a.list.is_some() != b.list.is_some()
        || a.map.is_some() != b.map.is_some()
        || a.variants.is_some() != b.variants.is_some()
        || a.opaque.len() != b.opaque.len()
        || a.refs.len() != b.refs.len()
    {
        return Some(false);
    }
    match (&a.str, &b.str) {
        (None, None) | (Some(Strs::All), Some(Strs::All)) => {}
        (Some(Strs::Lits(x)), Some(Strs::Lits(y))) => {
            if !x.same(y) {
                if x.len() != y.len() {
                    return Some(false);
                }
                for (p, q) in x.iter().zip(y.iter()) {
                    if tick() {
                        return None;
                    }
                    if p != q {
                        return Some(false);
                    }
                }
            }
        }
        _ => return Some(false),
    }
    for (p, q) in a.opaque.iter().zip(&b.opaque) {
        if tick() {
            return None;
        }
        if p != q {
            return Some(false);
        }
    }
    for (p, q) in a.refs.iter().zip(&b.refs) {
        if tick() {
            return None;
        }
        if p != q {
            return Some(false);
        }
    }
    if let (Some(x), Some(y)) = (&a.list, &b.list) {
        if !Arc::ptr_eq(x, y) && !same_ty(x, y)? {
            return Some(false);
        }
    }
    if let (Some(x), Some(y)) = (&a.variants, &b.variants) {
        if !Arc::ptr_eq(x, y) {
            if x.len() != y.len() {
                return Some(false);
            }
            for (p, q) in x.iter().zip(y.iter()) {
                if !Arc::ptr_eq(p, q) && !same_rec(p, q)? {
                    return Some(false);
                }
            }
        }
    }
    if let (Some(x), Some(y)) = (&a.map, &b.map) {
        if !Arc::ptr_eq(x, y) && !same_rec(x, y)? {
            return Some(false);
        }
    }
    Some(true)
}

/// The tree of the places `lo` to `hi` of `vs`, each kept. `None` past the
/// check deadline.
fn build(vs: &[Arc<Rec>], tag: &str, lo: u32, hi: u32) -> Option<Seg> {
    if tick() {
        return None;
    }
    if hi - lo == 1 {
        return Some(Seg(Some(Arc::new(Node {
            join: Arc::new(leaf(&vs[lo as usize], tag)?),
            left: Seg(None),
            right: Seg(None),
        }))));
    }
    let mid = lo + (hi - lo) / 2;
    let left = build(vs, tag, lo, mid)?;
    let right = build(vs, tag, mid, hi)?;
    let (l, r) = (&left.0.as_ref()?.join, &right.0.as_ref()?.join);
    let join = shared(join_rec(l, r), &[l, r])?;
    Some(Seg(Some(Arc::new(Node { join, left, right }))))
}

/// The tree with the places `del` (sorted, within `lo` to `hi`) emptied.
/// The Join of a node is made again only when a child's has changed, and a
/// Join that comes out the same as the node's was is the node's. `None`
/// past the check deadline.
fn emptied(t: &Seg, lo: u32, hi: u32, del: &[u32]) -> Option<Seg> {
    if del.is_empty() {
        return Some(t.clone());
    }
    let Some(n) = &t.0 else {
        return Some(Seg(None));
    };
    if hi - lo == 1 {
        return Some(Seg(None));
    }
    if tick() {
        return None;
    }
    let mid = lo + (hi - lo) / 2;
    let split = del.partition_point(|&p| p < mid);
    let left = emptied(&n.left, lo, mid, &del[..split])?;
    let right = emptied(&n.right, mid, hi, &del[split..])?;
    let same = |new: &Seg, old: &Seg| match (&new.0, &old.0) {
        (Some(a), Some(b)) => Arc::ptr_eq(&a.join, &b.join),
        _ => false,
    };
    let join = match (&left.0, &right.0) {
        (None, None) => return Some(Seg(None)),
        (Some(a), None) | (None, Some(a)) => {
            if same_rec(&a.join, &n.join)? {
                n.join.clone()
            } else {
                a.join.clone()
            }
        }
        (Some(_), Some(_)) if same(&left, &n.left) && same(&right, &n.right) => n.join.clone(),
        (Some(a), Some(b)) => shared(join_rec(&a.join, &b.join), &[&n.join, &a.join, &b.join])?,
    };
    Some(Seg(Some(Arc::new(Node { join, left, right }))))
}

/// The union of `recs`, two or more of the variants of the union `x` in
/// its order, when `x` is a union of simple records: its tag, its variants
/// in the order of the tag, and its flat, made from what `x` shares, with
/// the version to keep. `None` when the narrowing is not of that kind, or
/// past the check deadline; the union is then made anew.
pub(super) fn narrow(x: &Ty, recs: &[Arc<Rec>]) -> Option<UnionOf> {
    let xs = x.variants.as_ref()?;
    let xv = version_of(x)?;
    let base = &xv.base;
    // The places of the variants of x not kept; those kept are some of x's
    // in its order.
    let mut del = Vec::new();
    let mut j = 0;
    for v in xs.iter() {
        if tick() {
            return None;
        }
        if j < recs.len() && Arc::ptr_eq(&recs[j], v) {
            j += 1;
        } else {
            del.push(*base.at.get(&(Arc::as_ptr(v) as usize))?);
        }
    }
    if j != recs.len() || recs.len() < 2 {
        return None;
    }
    del.sort_unstable();
    // The tag: x's tag is a tag of any of its variants, so it is the tag
    // of those kept unless a key before it is one (F5 2.1 item 6).
    let mut tag = xv.tag.clone();
    let mut refs: Option<Vec<&Rec>> = None;
    for k in recs[0].fields.keys() {
        if k.as_str() >= xv.tag.as_str() {
            break;
        }
        let refs = refs.get_or_insert_with(|| recs.iter().map(|r| &**r).collect());
        match is_tag(refs, k) {
            Some(true) => {
                tag = k.clone();
                break;
            }
            Some(false) => {}
            None => return None,
        }
    }
    let tree = emptied(xv.tree()?, 0, xv.places(), &del)?;
    let root = tree.0.as_ref()?;
    // The flat's field of the base's tag: x's set without the strings of
    // the variants not kept.
    let mut set: Lits = lits_of(x.map.as_ref()?.fields.get(&base.tag))?.clone();
    for &p in &del {
        for s in lits_of(base.vs[p as usize].fields.get(&base.tag))?.iter() {
            if tick() {
                return None;
            }
            set.remove(s);
        }
    }
    let mut fields = root.join.fields.clone();
    fields.insert(
        base.tag.clone(),
        Field {
            ty: Ty {
                str: Some(Strs::Lits(set)),
                ..Ty::default()
            },
            optional: false,
            doc: Default::default(),
        },
    );
    let flat = Rec {
        fields,
        rest: root.join.rest.clone(),
        closable: root.join.closable,
        cache: Default::default(),
        fills: Default::default(),
    };
    let mut vs = recs.to_vec();
    if tag != xv.tag {
        vs.sort_by(|a, b| tag_set(a, &tag).first().cmp(&tag_set(b, &tag).first()));
    }
    if stopped() {
        return None;
    }
    let version = Arc::new(Version {
        base: base.clone(),
        tag,
        tree: OnceLock::from(tree),
    });
    Some(UnionOf::Map(Arc::new(flat), Some(vs), Some(version)))
}

/// The variants of the union of simple records `x` that stay when a value
/// of it is known not to conform to a type whose record gives the key `k`
/// the literal set `set` (without, F4 6.2): a variant whose tag set holds
/// none of the strings of `set` stays with no test, and one that does goes
/// when `surely` says it fits. `Some(None)` when none goes. `None` when `k`
/// is not the tag of the base, `x` is not a union of simple records, or
/// past the check deadline: the rule then looks at each variant.
pub(super) fn kept(
    x: &Ty,
    k: &str,
    set: &Lits,
    surely: impl Fn(&Arc<Rec>) -> bool,
) -> Option<Option<Vec<Arc<Rec>>>> {
    let xs = x.variants.as_ref()?;
    let xv = version_of(x)?;
    let base = &xv.base;
    if k != base.tag {
        return None;
    }
    let mut found: Vec<u32> = Vec::new();
    for s in set.iter() {
        if tick() {
            return None;
        }
        if let Some(&p) = base.by_str.get(s) {
            if xv.has(p) {
                found.push(p);
            }
        }
    }
    found.sort_unstable();
    found.dedup();
    let mut gone: HashSet<usize> = HashSet::new();
    for p in found {
        if tick() {
            return None;
        }
        let v = &base.vs[p as usize];
        if surely(v) {
            gone.insert(Arc::as_ptr(v) as usize);
        }
    }
    if gone.is_empty() {
        return Some(None);
    }
    let mut left = Vec::with_capacity(xs.len() - gone.len().min(xs.len()));
    for v in xs.iter() {
        if tick() {
            return None;
        }
        if !gone.contains(&(Arc::as_ptr(v) as usize)) {
            left.push(v.clone());
        }
    }
    Some(Some(left))
}

/// The variants of the union of simple records `t` whose tag set holds a
/// string of `s`, in the order of `t`, when `f` is the tag of `t` and of its
/// base. `None` otherwise, or past the check deadline: the rule then looks
/// at each variant.
pub(super) fn with_strings(t: &Ty, f: &str, s: &BTreeSet<String>) -> Option<Vec<Arc<Rec>>> {
    t.variants.as_ref()?;
    let v = version_of(t)?;
    if f != v.base.tag || v.tag != v.base.tag {
        return None;
    }
    let mut found: Vec<u32> = Vec::new();
    for x in s {
        if tick() {
            return None;
        }
        if let Some(&p) = v.base.by_str.get(x.as_str()) {
            if v.has(p) {
                found.push(p);
            }
        }
    }
    // With the base's tag, the order of the tag is the order of the places.
    found.sort_unstable();
    found.dedup();
    Some(
        found
            .into_iter()
            .map(|p| v.base.vs[p as usize].clone())
            .collect(),
    )
}

/// The variants of the union of simple records `u` that may share a value
/// with `t`, a type of one record that gives the base's tag a literal set
/// alone (`lits_key`): those whose tag set holds a string of it. Each other
/// variant is disjoint from the record (F4 6.2): its tag is required, and
/// its type there is disjoint from the record's. `None` when `u` or `t` is
/// not of that kind, or past the check deadline: the rule then looks at each
/// variant.
pub(super) fn meeting(u: &Ty, t: &Ty) -> Option<Vec<Arc<Rec>>> {
    u.variants.as_ref()?;
    let (k, set) = lits_key(t)?;
    let v = version_of(u)?;
    if *k != v.base.tag {
        return None;
    }
    let mut found: Vec<u32> = Vec::new();
    for x in set.iter() {
        if tick() {
            return None;
        }
        if let Some(&p) = v.base.by_str.get(x) {
            if v.has(p) {
                found.push(p);
            }
        }
    }
    found.sort_unstable();
    found.dedup();
    Some(
        found
            .into_iter()
            .map(|p| v.base.vs[p as usize].clone())
            .collect(),
    )
}
