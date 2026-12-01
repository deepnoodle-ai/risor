//! Types (`05-types.md` 2) and the operations on them (section 4), with
//! printing (3.9) and the reading of type text (3.3, 3.4, 19.5).
//!
//! A type is held as one optional slot for each kind, plus the marker `any`
//! (2.3). In Core the map slot holds at most one record. Every operation
//! recurses only into element, field and rest types, so the type depth limit
//! of 64 bounds it (20.6).

// A `Ref` is a key of the sets of references a type holds. Its order and
// equality are of its name, table number and index, which never change; its
// one interior mutability is its table's `OnceLock`, which they do not read.
#![allow(clippy::mutable_key_type)]

use crate::types::text::{self, Rest};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::sync::Arc;

mod lits;
mod pairs;
mod refs;

pub use lits::Lits;

pub use pairs::{fits_looking, passed, watch};
pub use refs::{
    add_alts, beside_its_kind, can_be_falsy, has_refs_deep, reach, strengthen, Kinds, Ref, Table,
};

#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum Num {
    Int,
    Float,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Strs {
    All,
    Lits(Lits),
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Field {
    pub ty: Ty,
    pub optional: bool,
    /// F16 11.4: its description, which travels with a field passed on
    /// unchanged and with nothing else.
    pub doc: Doc,
}

/// A field's description (F16 11.4). It is metadata: no rule reads it, so
/// two fields that differ only in descriptions are equal.
#[derive(Clone, Default)]
pub struct Doc(pub Option<Arc<str>>);

impl PartialEq for Doc {
    fn eq(&self, _: &Self) -> bool {
        true
    }
}

impl Eq for Doc {}

impl std::fmt::Debug for Doc {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("_")
    }
}

/// A record: fields and a rest (2.2). A rest of `never` makes it exact.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Rec {
    pub fields: BTreeMap<String, Field>,
    pub rest: Ty,
    /// The mark *closable* of F1 (`f01-host-types.md` 4.1). Only the mapping
    /// of a schema under the option `closed` sets it, and Close drops it, so
    /// every type outside that mapping has it `false`.
    pub closable: bool,
    /// The size of the record (`05-types.md` 20.7), its depth and whether it
    /// is plain, each worked out once.
    pub cache: Cache,
    /// F1 4.4: for each field a fill option made required, its base and its
    /// fill; the field's type is their Join. Only the mapping of a schema
    /// sets it, and it is gone from the type the mapping gives.
    pub fills: BTreeMap<String, (Ty, Ty)>,
}

/// The type size limit (`05-types.md` 20.7).
pub const SIZE_LIMIT: u64 = 100_000;

/// A record's size (`05-types.md` 20.7), its depth (2.5) and whether it is
/// plain, each kept with it once asked for, so that a record shared at many
/// places in a type is looked at once. A clone starts empty, since a cloned
/// record may then be changed; equality ignores it.
#[derive(Default)]
pub struct Cache {
    size: std::sync::OnceLock<u64>,
    depth: std::sync::OnceLock<usize>,
    plain: std::sync::OnceLock<bool>,
}

impl Clone for Cache {
    fn clone(&self) -> Self {
        Cache::default()
    }
}

impl PartialEq for Cache {
    fn eq(&self, _: &Self) -> bool {
        true
    }
}

impl Eq for Cache {}

impl std::fmt::Debug for Cache {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str("_")
    }
}

impl Rec {
    /// The size of the record: 1, plus each field's type, plus the rest (a
    /// rest of `never` counts 0). Saturates just above the limit.
    pub fn size(&self) -> u64 {
        *self.cache.size.get_or_init(|| {
            let mut n: u64 = 1;
            for f in self.fields.values() {
                n = n.saturating_add(f.ty.size());
                if n > SIZE_LIMIT {
                    return SIZE_LIMIT + 1;
                }
            }
            if !self.rest.is_never() {
                n = n.saturating_add(self.rest.size());
            }
            n.min(SIZE_LIMIT + 1)
        })
    }

    /// The depth of the record as a map alternative (2.5): one more than
    /// the deepest of its field types and its rest.
    pub fn depth(&self) -> usize {
        *self.cache.depth.get_or_init(|| {
            let inner = self
                .fields
                .values()
                .map(|f| f.ty.depth())
                .chain(std::iter::once(self.rest.depth()))
                .max()
                .unwrap_or(0);
            1 + inner
        })
    }

    /// Whether no reference stands anywhere in the record, definitions not
    /// followed. A computation on two plain records enters no pair, so its
    /// outcome depends on the two records alone (F17 12.5).
    pub fn plain(&self) -> bool {
        *self.cache.plain.get_or_init(|| {
            self.fields.values().all(|f| f.ty.plain())
                && self.rest.plain()
                && self.fills.values().all(|(b, f)| b.plain() && f.plain())
        })
    }
}

impl Rec {
    pub fn new(fields: BTreeMap<String, Field>, rest: Ty) -> Rec {
        Rec {
            fields,
            rest,
            closable: false,
            cache: Cache::default(),
            fills: Default::default(),
        }
    }
}

/// A type. With `any` set, the other slots are empty. With every slot empty
/// it is `never`.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Ty {
    pub any: bool,
    pub null: bool,
    pub boolean: bool,
    pub num: Option<Num>,
    pub str: Option<Strs>,
    pub list: Option<Arc<Ty>>,
    /// The record of the map alternative. For a tagged union (F5 2.2) it is
    /// flat(U) (F5 2.3), which every read of the union sees (F5 4.3, 5.1).
    pub map: Option<Arc<Rec>>,
    /// F5: when the map alternative is a tagged union, its variants, two or
    /// more, in the order of printing (F5 2.4). `map` is then their Join. A
    /// union narrowed by a fact shares the variants it keeps.
    pub variants: Option<Arc<Vec<Arc<Rec>>>>,
    pub opaque: BTreeSet<String>,
    /// F17 12.1: the references among its alternatives.
    pub refs: BTreeSet<Ref>,
}

/// The type of a key in a record: its field's type, else the rest (F4 6.2).
pub fn key_ty(r: &Rec, k: &str) -> Ty {
    r.fields
        .get(k)
        .map_or_else(|| r.rest.clone(), |f| f.ty.clone())
}

/// The tag of records (F5 2.1): the least key that each lists as required,
/// typed by a literal set and nothing else, with no string in two of the
/// sets. A key that any record fills (F1 4.4) is no tag (F5 8.1 item 6).
pub fn find_tag(recs: &[&Rec]) -> Option<String> {
    if recs.len() < 2 {
        return None;
    }
    'keys: for k in recs[0].fields.keys() {
        let mut seen: BTreeSet<&str> = BTreeSet::new();
        for r in recs {
            let Some(f) = r.fields.get(k) else {
                continue 'keys;
            };
            if f.optional || r.fills.contains_key(k) || f.ty.any || f.ty.kinds() != 1 {
                continue 'keys;
            }
            let Some(Strs::Lits(set)) = &f.ty.str else {
                continue 'keys;
            };
            if set.is_empty() {
                continue 'keys;
            }
            for x in set {
                if !seen.insert(x) {
                    continue 'keys;
                }
            }
        }
        return Some(k.clone());
    }
    None
}

/// The tag set of a variant under a tag.
fn tag_set<'a>(r: &'a Rec, tag: &str) -> &'a Lits {
    static EMPTY: Lits = Lits::new();
    match r.fields.get(tag).and_then(|f| f.ty.str.as_ref()) {
        Some(Strs::Lits(l)) => l,
        _ => &EMPTY,
    }
}

/// The map alternative a list of variants gives (F5 4.5 item 2).
enum UnionOf {
    None,
    /// The record, and the variants of a union (two or more) or none.
    Map(Arc<Rec>, Option<Vec<Arc<Rec>>>),
    /// Two or more records that form no tagged union.
    NoTag,
}

/// The Join of two records or more, folded from the left, each Join a
/// computation.
fn flat_of(recs: &[Arc<Rec>]) -> Rec {
    let mut flat = join_rec(&recs[0], &recs[1]);
    for v in &recs[2..] {
        flat = join_rec(&flat, v);
    }
    flat
}

fn union_of(recs: Vec<Arc<Rec>>) -> UnionOf {
    match recs.len() {
        0 => UnionOf::None,
        1 => UnionOf::Map(recs.into_iter().next().expect("one record"), None),
        _ => {
            let refs: Vec<&Rec> = recs.iter().map(|r| &**r).collect();
            let Some(tag) = find_tag(&refs) else {
                return UnionOf::NoTag;
            };
            let mut vs = recs;
            vs.sort_by(|a, b| {
                let x = tag_set(a, &tag).first();
                let y = tag_set(b, &tag).first();
                x.cmp(&y)
            });
            let flat = flat_of(&vs);
            UnionOf::Map(Arc::new(flat), Some(vs))
        }
    }
}

impl Ty {
    /// A type whose map alternative is a list of variants; `None` when they
    /// form no union.
    pub fn of_variants(recs: Vec<Arc<Rec>>) -> Option<Ty> {
        match union_of(recs) {
            UnionOf::NoTag => None,
            UnionOf::None => Some(Ty::never()),
            UnionOf::Map(r, vs) => Some(Ty {
                map: Some(r),
                variants: vs.map(Arc::new),
                ..Ty::default()
            }),
        }
    }

    /// The variants of the map alternative (F5 1.1): a union's, or the record
    /// alone.
    pub fn variants(&self) -> Vec<&Rec> {
        match (&self.variants, &self.map) {
            (Some(vs), _) => vs.iter().map(|v| &**v).collect(),
            (None, Some(r)) => vec![r.as_ref()],
            _ => Vec::new(),
        }
    }

    /// The variants of the map alternative, shared: what [`Ty::variants`]
    /// gives.
    pub fn variant_arcs(&self) -> Vec<Arc<Rec>> {
        match (&self.variants, &self.map) {
            (Some(vs), _) => vs.as_ref().clone(),
            (None, Some(r)) => vec![r.clone()],
            _ => Vec::new(),
        }
    }

    /// The tag of a union.
    pub fn tag(&self) -> Option<String> {
        let vs = self.variants.as_ref()?;
        find_tag(&vs.iter().map(|v| &**v).collect::<Vec<_>>())
    }

    /// This type with its map alternative replaced by a list of variants
    /// (F5 4.5 item 2); a list that forms no union falls back to its Join.
    pub fn with_variants(&self, recs: Vec<Arc<Rec>>) -> Ty {
        let mut t = self.clone();
        t.variants = None;
        t.map = None;
        match union_of(recs.clone()) {
            UnionOf::Map(r, vs) => {
                t.map = Some(r);
                t.variants = vs.map(Arc::new);
            }
            UnionOf::None => {}
            UnionOf::NoTag => {
                t.map = Some(Arc::new(flat_of(&recs)));
            }
        }
        t
    }
    pub fn never() -> Ty {
        Ty::default()
    }
    pub fn any() -> Ty {
        Ty {
            any: true,
            ..Ty::default()
        }
    }
    pub fn null() -> Ty {
        Ty {
            null: true,
            ..Ty::default()
        }
    }
    pub fn boolean() -> Ty {
        Ty {
            boolean: true,
            ..Ty::default()
        }
    }
    pub fn int() -> Ty {
        Ty {
            num: Some(Num::Int),
            ..Ty::default()
        }
    }
    pub fn float() -> Ty {
        Ty {
            num: Some(Num::Float),
            ..Ty::default()
        }
    }
    pub fn string() -> Ty {
        Ty {
            str: Some(Strs::All),
            ..Ty::default()
        }
    }
    pub fn lit(s: &str) -> Ty {
        Ty {
            str: Some(Strs::Lits([s].into())),
            ..Ty::default()
        }
    }
    pub fn lits<'a>(ss: impl Iterator<Item = &'a str>) -> Ty {
        Ty {
            str: Some(Strs::Lits(ss.collect())),
            ..Ty::default()
        }
    }
    pub fn list(e: Ty) -> Ty {
        Ty {
            list: Some(Arc::new(e)),
            ..Ty::default()
        }
    }
    pub fn rec(r: Rec) -> Ty {
        Ty {
            map: Some(Arc::new(r)),
            ..Ty::default()
        }
    }
    /// `map<T>`
    pub fn map_of(t: Ty) -> Ty {
        Ty::rec(Rec {
            fields: BTreeMap::new(),
            rest: t,
            closable: false,
            cache: Default::default(),
            fills: Default::default(),
        })
    }
    pub fn opaque(n: &str) -> Ty {
        Ty {
            opaque: [n.to_string()].into(),
            ..Ty::default()
        }
    }

    /// Whether no reference stands anywhere in the type, definitions not
    /// followed: [`Rec::plain`]. A record keeps its answer, so a record
    /// shared in the type is looked at once.
    pub fn plain(&self) -> bool {
        self.refs.is_empty()
            && self.list.as_ref().is_none_or(|e| e.plain())
            && self.map.as_ref().is_none_or(|r| r.plain())
            && self
                .variants
                .as_ref()
                .is_none_or(|vs| vs.iter().all(|v| v.plain()))
    }

    pub fn is_never(&self) -> bool {
        *self == Ty::default()
    }

    /// The size of the type (`05-types.md` 20.7), saturating just above the
    /// limit. A record's size is kept with it, so this is constant work for
    /// each level of list nesting.
    pub fn size(&self) -> u64 {
        if self.any {
            return 1;
        }
        let mut n: u64 = self.null as u64 + self.boolean as u64 + self.num.is_some() as u64;
        n += match &self.str {
            Some(Strs::All) => 1,
            Some(Strs::Lits(l)) => l.len() as u64,
            None => 0,
        };
        n += self.opaque.len() as u64;
        // F17 12.6 item 2: a reference has size 1.
        n += self.refs.len() as u64;
        if let Some(e) = &self.list {
            n = n.saturating_add(1 + e.size());
        }
        match &self.variants {
            // F5 2.6: the sum of the variants' sizes; flat is not counted.
            Some(vs) => {
                for v in vs.iter() {
                    n = n.saturating_add(v.size());
                }
            }
            None => {
                if let Some(r) = &self.map {
                    n = n.saturating_add(r.size());
                }
            }
        }
        // `never` is 1 when it stands alone.
        n.clamp(1, SIZE_LIMIT + 1)
    }

    /// Whether the type is over the size limit.
    pub fn too_big(&self) -> bool {
        self.size() > SIZE_LIMIT
    }

    /// The number of kinds that have an alternative, as written: a
    /// reference counts one. A rule of the checker reads the kinds of the
    /// unfolding (F17 12.5).
    pub fn kinds(&self) -> usize {
        self.null as usize
            + self.boolean as usize
            + self.num.is_some() as usize
            + self.str.is_some() as usize
            + self.list.is_some() as usize
            + self.map.is_some() as usize
            + self.opaque.len()
            + self.refs.len()
    }

    /// Exactly the type `null`.
    pub fn is_exactly_null(&self) -> bool {
        *self == Ty::null()
    }

    pub fn with_null(mut self) -> Ty {
        if !self.any {
            self.null = true;
        }
        self
    }

    /// nonnull(T) (4.5). F17 12.5 item 8: a reference whose definition has
    /// `null` is unfolded; another stays.
    pub fn nonnull(&self) -> Ty {
        let mut t = self.clone();
        t.null = false;
        if t.refs.is_empty() {
            return t;
        }
        for r in std::mem::take(&mut t.refs) {
            match r.unfolding() {
                Some(mut u) if u.null => {
                    u.null = false;
                    add_alts(&mut t, &u);
                }
                _ => {
                    if !t.any {
                        t.refs.insert(r);
                    }
                }
            }
        }
        t
    }

    /// The record of a type whose map slot holds one.
    pub fn record(&self) -> Option<&Rec> {
        self.map.as_deref()
    }

    /// Whether null is among the alternatives of its unfolding (F17 12.5).
    pub fn nullable(&self) -> bool {
        self.null
            || self
                .refs
                .iter()
                .any(|r| r.unfolding().is_some_and(|u| u.null))
    }

    /// Whether it is one reference and nothing else.
    pub fn is_one_ref(&self) -> bool {
        self.refs.len() == 1 && self.without_refs().is_never()
    }

    /// The depth of a type (2.5).
    pub fn depth(&self) -> usize {
        let mut d = 0;
        if let Some(e) = &self.list {
            d = d.max(1 + e.depth());
        }
        if let Some(r) = &self.map {
            d = d.max(r.depth());
        }
        d
    }
}

/// Join(A, B) (4.1, F17 12.5 item 4): one computation.
pub fn join(a: &Ty, b: &Ty) -> Ty {
    if a.any || b.any {
        return Ty::any();
    }
    pairs::run(Ty::any, |cx| cx.join(a, b))
}

/// The Join of two records, as the Join of two types of one record each.
pub fn join_rec(a: &Rec, b: &Rec) -> Rec {
    pairs::run(
        || Rec::new(BTreeMap::new(), Ty::any()),
        |cx| cx.join_rec(a, b),
    )
}

/// The Join of several types, folded from the left, each Join a computation
/// (F17 12.5 item 4). Literal sets are merged in place, so joining n
/// literals is n log n work, not n squared.
pub fn join_all<'a>(ts: impl Iterator<Item = &'a Ty>) -> Ty {
    let mut acc = Ty::never();
    for t in ts {
        join_into(&mut acc, t);
    }
    acc
}

/// `acc = Join(acc, t)`, with the literal set of `acc` extended in place: the
/// work is in the size of `t`, not of `acc`.
pub fn join_into(acc: &mut Ty, t: &Ty) {
    if acc.any {
        return;
    }
    if t.any {
        *acc = Ty::any();
        return;
    }
    if acc.has_refs() || t.has_refs() || acc.is_never() || t.is_never() {
        *acc = join(acc, t);
        return;
    }
    let s = match (acc.str.take(), &t.str) {
        (Some(Strs::Lits(mut a)), Some(Strs::Lits(b))) => {
            a.extend_from(b);
            Some(Strs::Lits(a))
        }
        (Some(_), Some(_)) => Some(Strs::All),
        (a, b) => a.or_else(|| b.clone()),
    };
    let mut u = t.clone();
    u.str = None;
    if u.is_never() {
        acc.str = s;
        return;
    }
    let mut j = join(acc, &u);
    if !j.any {
        j.str = s;
    }
    *acc = j;
}

/// Fits(S, T) (4.2, F17 12.5 item 3): one computation. `Some(uses_any)`
/// when S fits T.
pub fn fits(s: &Ty, t: &Ty) -> Option<bool> {
    if s.is_never() || t.any {
        return Some(false);
    }
    pairs::run(|| None, |cx| cx.fits(s, t))
}

/// Equal(A, B): the same by structure (F5 2.5, F17 12.5 item 5).
pub fn equal(a: &Ty, b: &Ty) -> bool {
    a == b || pairs::run(|| false, |cx| cx.equal(a, b))
}

/// Merge(R, M) (4.3): the entries of a map of type M written over a map of
/// record type R. `m` is `None` for `any`.
pub fn merge(r: &Rec, m: Option<&Rec>) -> Rec {
    let Some(m) = m else {
        return Rec {
            fields: r
                .fields
                .iter()
                .map(|(k, f)| {
                    (
                        k.clone(),
                        Field {
                            ty: Ty::any(),
                            optional: f.optional,
                            doc: Default::default(),
                        },
                    )
                })
                .collect(),
            rest: Ty::any(),
            closable: false,
            cache: Default::default(),
            fills: Default::default(),
        };
    };
    let mut fields = BTreeMap::new();
    for (k, fm) in &m.fields {
        let f = if !fm.optional {
            fm.clone()
        } else {
            let (rt, req) = match r.fields.get(k) {
                Some(fr) => (&fr.ty, !fr.optional),
                None => (&r.rest, false),
            };
            // F16 11.4: a field the left does not list, beside a left rest
            // of `never`, comes from the right alone and keeps its
            // description; one joined with the left's has none.
            let alone = !r.fields.contains_key(k) && r.rest.is_never();
            Field {
                ty: join(&fm.ty, rt),
                optional: !req,
                doc: if alone {
                    fm.doc.clone()
                } else {
                    Default::default()
                },
            }
        };
        fields.insert(k.clone(), f);
    }
    for (k, fr) in &r.fields {
        if !m.fields.contains_key(k) {
            let f = if m.rest.is_never() {
                fr.clone()
            } else {
                Field {
                    ty: join(&fr.ty, &m.rest),
                    optional: fr.optional,
                    doc: Default::default(),
                }
            };
            fields.insert(k.clone(), f);
        }
    }
    Rec {
        fields,
        rest: join(&r.rest, &m.rest),
        closable: false,
        cache: Default::default(),
        fills: Default::default(),
    }
}

/// Truthy(T) (4.4). F17 12.5 item 8: a reference stays when its definition
/// cannot be falsy; otherwise the rule is applied to its unfolding.
pub fn truthy(t: &Ty) -> Ty {
    if t.any {
        return Ty::any();
    }
    let mut out = truthy_core(t);
    for r in &t.refs {
        match r.unfolding() {
            Some(u) if can_be_falsy(&u) => add_alts(&mut out, &truthy_core(&u)),
            _ => {
                if !out.any {
                    out.refs.insert(r.clone());
                }
            }
        }
    }
    out
}

fn truthy_core(t: &Ty) -> Ty {
    if t.any {
        return Ty::any();
    }
    Ty {
        any: false,
        null: false,
        boolean: t.boolean,
        num: t.num,
        str: match &t.str {
            Some(Strs::Lits(l)) => {
                let l = l.filter(|s| !s.is_empty());
                if l.is_empty() {
                    None
                } else {
                    Some(Strs::Lits(l))
                }
            }
            s => s.clone(),
        },
        list: t.list.clone().filter(|e| !e.is_never()),
        map: t
            .map
            .clone()
            .filter(|r| !(r.fields.is_empty() && r.rest.is_never())),
        // F5 4.4: a union's truthy part is the union.
        variants: t.variants.clone(),
        opaque: t.opaque.clone(),
        refs: BTreeSet::new(),
    }
}

/// Falsy(T) (4.4), of the unfolding (F17 12.5 item 8).
pub fn falsy(t: &Ty) -> Ty {
    let t = &*t.view();
    if t.any {
        return Ty::any();
    }
    Ty {
        any: false,
        null: t.null,
        boolean: t.boolean,
        num: t.num,
        str: match &t.str {
            Some(Strs::All) => Some(Strs::Lits([""].into())),
            Some(Strs::Lits(l)) if l.contains("") => Some(Strs::Lits([""].into())),
            _ => None,
        },
        list: t.list.as_ref().map(|_| Arc::new(Ty::never())),
        map: t
            .map
            .as_ref()
            .filter(|r| r.fields.values().all(|f| f.optional))
            .map(|_| {
                Arc::new(Rec {
                    fields: BTreeMap::new(),
                    rest: Ty::never(),
                    closable: false,
                    cache: Default::default(),
                    fills: Default::default(),
                })
            }),
        variants: None,
        opaque: BTreeSet::new(),
        refs: t.refs.clone(),
    }
}

/// overlap(A, B) (4.5), of the unfoldings.
pub fn overlap(a: &Ty, b: &Ty) -> bool {
    let (a, b) = (&*a.view(), &*b.view());
    if a.is_never() || b.is_never() {
        return false;
    }
    if a.any || b.any {
        return true;
    }
    (a.null && b.null)
        || (a.boolean && b.boolean)
        || (a.num.is_some() && b.num.is_some())
        || match (&a.str, &b.str) {
            (Some(Strs::Lits(x)), Some(Strs::Lits(y))) => !x.is_disjoint(y),
            (Some(_), Some(_)) => true,
            _ => false,
        }
        || (a.list.is_some() && b.list.is_some())
        || (a.map.is_some() && b.map.is_some())
        || !a.opaque.is_disjoint(&b.opaque)
        || !a.refs.is_disjoint(&b.refs)
}

/// has-opaque(T) (4.5): an opaque name at any depth, references followed.
pub fn has_opaque(t: &Ty) -> bool {
    deep_any(t, |x| !x.any && !x.opaque.is_empty(), true)
}

/// has-any(T) (`05-types.md` 7.3): T is `any`, or an element, field or rest
/// type of T has `any`, at any depth, references followed.
pub fn has_any(t: &Ty) -> bool {
    deep_any(t, |x| x.any, false)
}

/// Whether `p` holds of the type or of a part at any depth, references
/// followed, each definition once. `stop_at_any`: the parts of `any` are
/// not looked into (it has none). The walk keeps its own stack. A list or a
/// record met again is not walked again, so a part shared at many places is
/// looked at once; the parts walked are kept, so that their addresses stay
/// theirs during the walk.
fn deep_any(t: &Ty, p: impl Fn(&Ty) -> bool, _stop_at_any: bool) -> bool {
    let mut seen_refs: std::collections::HashSet<(u64, u32)> = Default::default();
    let mut seen: std::collections::HashSet<usize> = Default::default();
    let mut keep: Vec<Ty> = Vec::new();
    let mut stack: Vec<Ty> = vec![t.clone()];
    while let Some(t) = stack.pop() {
        if p(&t) {
            return true;
        }
        if t.any {
            continue;
        }
        for r in &t.refs {
            if seen_refs.insert((r.table_id(), r.index())) {
                if let Some(d) = r.definition() {
                    stack.push(d);
                }
            }
        }
        if let Some(e) = &t.list {
            if seen.insert(Arc::as_ptr(e) as usize) {
                stack.push(e.as_ref().clone());
            }
        }
        // A tagged union's field types are its variants' (F5 2.3): the flat
        // record joins them, which can hide an opaque name beside `any`, or
        // make an `any` that no variant has.
        for r in t.variants() {
            if seen.insert(r as *const Rec as usize) {
                stack.extend(r.fields.values().map(|f| f.ty.clone()));
                stack.push(r.rest.clone());
            }
        }
        keep.push(t);
    }
    false
}

/// disjoint(A, B) (F4 6.2, F17 12.5 item 5): true when no value conforms to
/// both. Sound and not complete. One computation.
pub fn disjoint(a: &Ty, b: &Ty) -> bool {
    pairs::run(|| false, |cx| cx.disjoint(a, b))
}

/// without(X, T) (F4 6.2): what is left of X when a value of type X is
/// known not to conform to T. It is a rule of facts (F17 12.5 item 10): a
/// test past the bound does not hold, and the alternative or the variant
/// stays; where the flat of the variants left passes it, without removes
/// nothing. No computation of it ends the check.
pub fn without(x: &Ty, t: &Ty) -> Ty {
    let _facts = pairs::watch();
    let input = x;
    if x.any {
        return Ty::any();
    }
    // F17 12.5 item 8: each reference of X that shares a kind with T, null
    // included, is unfolded; the others stay.
    let unfolded;
    let x = if x.refs.is_empty() {
        x
    } else {
        let kt = Kinds::of(t);
        let mut y = x.without_refs();
        for r in &x.refs {
            match r.unfolding() {
                Some(u) if Kinds::of(&u).shares(&kt, true) || kt.is_any() => add_alts(&mut y, &u),
                _ => {
                    if !y.any {
                        y.refs.insert(r.clone());
                    }
                }
            }
        }
        unfolded = y;
        if unfolded.any {
            return Ty::any();
        }
        &unfolded
    };
    let sure = |a: Ty| fits(&a, t) == Some(false);
    let mut out = x.clone();
    if out.null && sure(Ty::null()) {
        out.null = false;
    }
    if out.boolean && sure(Ty::boolean()) {
        out.boolean = false;
    }
    if let Some(n) = out.num {
        let one = Ty {
            num: Some(n),
            ..Ty::default()
        };
        if sure(one) {
            out.num = None;
        }
    }
    if let Some(st) = out.str.clone() {
        let one = Ty {
            str: Some(st.clone()),
            ..Ty::default()
        };
        if sure(one) {
            out.str = None;
        } else if let (Strs::Lits(l), Some(Strs::Lits(tl))) = (&st, &t.view().str) {
            // T's literal set is that of its unfolding (F17 12.5).
            let left = l.difference(tl);
            out.str = if left.is_empty() {
                None
            } else {
                Some(Strs::Lits(left))
            };
        }
    }
    if let Some(e) = &out.list {
        if sure(Ty::list(e.as_ref().clone())) {
            out.list = None;
        }
    }
    if out.map.is_some() {
        // F5 4.5: the map alternative loses each variant that surely fits T.
        let left: Vec<Arc<Rec>> = x
            .variant_arcs()
            .into_iter()
            .filter(|v| {
                !sure(Ty {
                    map: Some(v.clone()),
                    ..Ty::default()
                })
            })
            .collect();
        if left.len() != x.variants().len() {
            let w = pairs::watch();
            let narrowed = out.with_variants(left);
            if w.passed() {
                return input.clone();
            }
            out = narrowed;
        }
    }
    let opaque: BTreeSet<String> = out
        .opaque
        .iter()
        .filter(|o| !sure(Ty::opaque(o)))
        .cloned()
        .collect();
    out.opaque = opaque;
    out
}

/// Unite(A, B) (F5 4.5, F17 12.5 item 9): the Join, but variants of the two
/// map alternatives that form a tagged union stay a union. Unite is a rule
/// of facts (F5 5.4): `None` when one of its computations passes the bound,
/// and the check goes on (12.5 item 10).
pub fn unite(a: &Ty, b: &Ty) -> Option<Ty> {
    let w = pairs::watch();
    let out = unite_steps(a, b, &w);
    if w.passed() {
        None
    } else {
        out
    }
}

/// The steps of 12.5 item 9, each computation its own; `None` once one has
/// passed the bound.
fn unite_steps(a: &Ty, b: &Ty, w: &pairs::Watch) -> Option<Ty> {
    if a.any || b.any {
        return Some(Ty::any());
    }
    let refs = a.has_refs() || b.has_refs();
    // Step 1: J, the whole Join(A, B), one computation.
    let (j, step8) = if refs {
        pairs::run(|| (Ty::any(), false), |cx| cx.join_traced(a, b))
    } else {
        (join(a, b), false)
    };
    if w.passed() {
        return None;
    }
    if j.any {
        return Some(j);
    }
    // Step 2: the sides whose variants are taken. With a reference, only a
    // Join that step 8 decided, with the references unfolded that it
    // unfolded; a reference not unfolded stands beside J and gives none.
    let unfolded;
    let (x, y) = if !refs {
        (a, b)
    } else if step8 {
        let (x, y, _) = pairs::Cx::unfold_pair(a, b);
        unfolded = (x, y);
        (&unfolded.0, &unfolded.1)
    } else {
        return Some(j);
    };
    // Step 3: A's variants before B's; each test of two is an Equal, a
    // computation of its own. Two variants of one side are never the same:
    // a union's tags differ. Their test is made where it may enter a pair,
    // when one of the two has a reference, and skipped where it enters none.
    //
    // `tested[s]` lists, in order, the places of the kept variants that a
    // plain variant of side `s` is tested with: each of the other side, and
    // each with a reference. A variant with a reference is tested with all.
    let mut vs: Vec<Arc<Rec>> = Vec::new();
    let mut tested: [Vec<usize>; 2] = [Vec::new(), Vec::new()];
    let sides = x.variant_arcs().into_iter().map(|v| (true, v));
    for (side, v) in sides.chain(y.variant_arcs().into_iter().map(|v| (false, v))) {
        let deep = !v.plain();
        let mut same = false;
        let all: Vec<usize>;
        let places: &[usize] = if deep {
            all = (0..vs.len()).collect();
            &all
        } else {
            &tested[side as usize]
        };
        for &i in places {
            if equal_rec(&vs[i], &v) {
                same = true;
                break;
            }
            if w.passed() {
                return None;
            }
        }
        if w.passed() {
            return None;
        }
        if !same {
            for s in [false, true] {
                if s != side || deep {
                    tested[s as usize].push(vs.len());
                }
            }
            vs.push(v);
        }
    }
    // Step 4: two or more that form a tagged union replace J's map
    // alternative; the flat is F5 2.3's, each Join of its fold a
    // computation of its own.
    if vs.len() >= 2 {
        if let Some(t) = Ty::of_variants(vs) {
            if w.passed() {
                return None;
            }
            let mut out = j;
            out.map = t.map;
            out.variants = t.variants;
            return Some(out);
        }
    }
    Some(j)
}

/// Equal of two records (F5 2.5, F17 12.5 item 5): one computation.
fn equal_rec(a: &Rec, b: &Rec) -> bool {
    a == b || pairs::run(|| false, |cx| cx.equal_rec(a, b))
}

/// hit(M, f, S) (F5 4.5): the variants in which the type of f is not
/// disjoint from the literal set of S.
pub fn hit(t: &Ty, f: &str, s: &BTreeSet<String>) -> Vec<Arc<Rec>> {
    let lits = Ty {
        str: Some(Strs::Lits(s.iter().collect())),
        ..Ty::default()
    };
    t.view()
        .variant_arcs()
        .into_iter()
        .filter(|v| !disjoint(&key_ty(v, f), &lits))
        .collect()
}

/// all(M, f, S) (F5 4.5): the variants that list f as required with a type
/// that surely fits the literal set of S.
pub fn all_of(t: &Ty, f: &str, s: &BTreeSet<String>) -> Vec<Arc<Rec>> {
    let lits = Ty {
        str: Some(Strs::Lits(s.iter().collect())),
        ..Ty::default()
    };
    t.view()
        .variant_arcs()
        .into_iter()
        .filter(|v| {
            v.fields
                .get(f)
                .is_some_and(|fl| !fl.optional && fits(&fl.ty, &lits) == Some(false))
        })
        .collect()
}

/// The type of a list of variants (F5 4.5 item 2).
pub fn variants_ty(vs: Vec<Arc<Rec>>) -> Ty {
    Ty::never().with_variants(vs)
}

/// The alternatives of one `Type`, joined (`05-types.md` 3.4), with their
/// records forming the map alternative (F5 3.1): one record, or a tagged
/// union of two or more. `None` when two or more records form none.
///
/// F17 12.2 item 5: a complete reference that shares a kind other than null
/// with another alternative counts as its definition; any other stands
/// beside the alternatives as it is.
pub fn union_of_alts(ts: &[Ty]) -> Option<Ty> {
    let mut acc = Ty::never();
    let mut recs: Vec<Arc<Rec>> = Vec::new();
    let mut refs: BTreeSet<Ref> = BTreeSet::new();
    let kinds: Vec<Kinds> = if ts.iter().any(|t| t.has_refs()) {
        ts.iter().map(Kinds::of).collect()
    } else {
        Vec::new()
    };
    for (i, t) in ts.iter().enumerate() {
        let mut t = std::borrow::Cow::Borrowed(t);
        if t.has_refs() {
            let mut x = t.without_refs();
            for r in &t.refs {
                let u = r.unfolding();
                let counts = u.as_ref().is_some_and(|u| {
                    let k = Kinds::of(u);
                    kinds
                        .iter()
                        .enumerate()
                        .any(|(j, o)| j != i && k.shares(o, false))
                });
                match u {
                    Some(u) if counts => add_alts(&mut x, &u),
                    _ => {
                        refs.insert(r.clone());
                    }
                }
            }
            t = std::borrow::Cow::Owned(x);
        }
        recs.extend(t.variant_arcs());
        let mut rest = t.into_owned();
        rest.map = None;
        rest.variants = None;
        refs.extend(std::mem::take(&mut rest.refs));
        join_into(&mut acc, &rest);
    }
    if acc.any {
        return Some(acc);
    }
    if recs.len() >= 2 {
        let u = Ty::of_variants(recs)?;
        acc.map = u.map;
        acc.variants = u.variants;
    } else if let Some(r) = recs.pop() {
        acc.map = Some(r);
    }
    acc.refs.extend(refs);
    Some(acc)
}

/// The values of a finite type (4.5), or `None` when it is not finite.
pub fn finite_values(t: &Ty) -> Option<Vec<FiniteValue>> {
    let t = &*t.view();
    if t.any
        || t.has_refs()
        || t.num.is_some()
        || t.list.is_some()
        || t.map.is_some()
        || !t.opaque.is_empty()
    {
        return None;
    }
    let mut out = Vec::new();
    if t.null {
        out.push(FiniteValue::Null);
    }
    if t.boolean {
        out.push(FiniteValue::Bool(true));
        out.push(FiniteValue::Bool(false));
    }
    match &t.str {
        Some(Strs::All) => return None,
        Some(Strs::Lits(l)) => out.extend(l.iter().map(|s| FiniteValue::Str(s.to_string()))),
        None => {}
    }
    Some(out)
}

#[derive(Clone, Debug, PartialEq)]
pub enum FiniteValue {
    Null,
    Bool(bool),
    Str(String),
}

// ---- printing (3.9) ---------------------------------------------------------

/// The text of a type as it is written: whole, or up to a number of code
/// points. Past that number a write fails, and the printing stops there, so
/// a large type is not written whole to be cut (issue #752).
struct Text {
    s: String,
    /// The code points that may still be written; `None` for no limit.
    left: Option<usize>,
}

/// A write that fails once the text is full.
type Put = Result<(), ()>;

impl Text {
    fn put(&mut self, x: &str) -> Put {
        let Some(left) = &mut self.left else {
            self.s.push_str(x);
            return Ok(());
        };
        for c in x.chars() {
            if *left == 0 {
                return Err(());
            }
            self.s.push(c);
            *left -= 1;
        }
        Ok(())
    }

    /// A string in its JSON form (`01-language.md` 12).
    fn json(&mut self, x: &str) -> Put {
        self.put("\"")?;
        if self.left.is_none() {
            for c in x.chars() {
                crate::messages::push_json_char(&mut self.s, c);
            }
        } else {
            let mut one = String::new();
            for c in x.chars() {
                one.clear();
                crate::messages::push_json_char(&mut one, c);
                self.put(&one)?;
            }
        }
        self.put("\"")
    }
}

fn is_word(k: &str) -> bool {
    let b = k.as_bytes();
    !b.is_empty()
        && (b[0].is_ascii_alphabetic() || b[0] == b'_')
        && b.iter().all(|c| c.is_ascii_alphanumeric() || *c == b'_')
}

/// The number of parts the type prints at its top level.
fn parts(t: &Ty) -> usize {
    if t.any {
        return 1;
    }
    let lits = match &t.str {
        Some(Strs::Lits(l)) => l.len(),
        Some(Strs::All) => 1,
        None => 0,
    };
    let vars = t.variants.as_ref().map_or(0, |v| v.len().saturating_sub(1));
    t.kinds() - t.str.is_some() as usize + lits + vars
}

pub fn print(t: &Ty) -> String {
    let mut out = Text {
        s: String::new(),
        left: None,
    };
    let _ = write_ty(t, &mut out);
    out.s
}

/// The type text up to its 65th code point: all that the cut of a
/// parameter of a message reads (`03-host.md` 3.8.3), which keeps the first
/// 61 code points of a text longer than 64.
pub fn print_short(t: &Ty) -> String {
    let mut out = Text {
        s: String::new(),
        left: Some(65),
    };
    let _ = write_ty(t, &mut out);
    out.s
}

fn write_ty(t: &Ty, o: &mut Text) -> Put {
    if t.any {
        return o.put("any");
    }
    if t.is_never() {
        return o.put("never");
    }
    let mut first = true;
    let mut part = |o: &mut Text, x: &str| -> Put {
        if !std::mem::take(&mut first) {
            o.put(" | ")?;
        }
        o.put(x)
    };
    if t.boolean {
        part(o, "bool")?;
    }
    match t.num {
        Some(Num::Int) => part(o, "int")?,
        Some(Num::Float) => part(o, "float")?,
        None => {}
    }
    match &t.str {
        Some(Strs::All) => part(o, "string")?,
        Some(Strs::Lits(l)) => {
            for s in l {
                part(o, "")?;
                o.json(s)?;
            }
        }
        None => {}
    }
    if let Some(e) = &t.list {
        if parts(e) > 1 {
            part(o, "(")?;
            write_ty(e, o)?;
            o.put(")[]")?;
        } else {
            part(o, "")?;
            write_ty(e, o)?;
            o.put("[]")?;
        }
    }
    // F5 2.4: a union's variants stand where the record stands.
    match &t.variants {
        Some(vs) => {
            for v in vs.iter() {
                part(o, "")?;
                write_rec(v, o)?;
            }
        }
        None => {
            if let Some(r) = &t.map {
                part(o, "")?;
                write_rec(r, o)?;
            }
        }
    }
    // A type variable of a signature being printed is held as an opaque name
    // that starts with VAR_MARK, so it sorts after every opaque name.
    for x in &t.opaque {
        part(o, x.strip_prefix(VAR_MARK).unwrap_or(x))?;
    }
    // F17 12.6 item 3: references after the opaque names, by name.
    for r in &t.refs {
        part(o, r.name())?;
    }
    if t.null {
        part(o, "null")?;
    }
    Ok(())
}

fn write_rec(r: &Rec, o: &mut Text) -> Put {
    if r.fields.is_empty() {
        if r.rest.is_never() {
            return o.put("{}");
        }
        o.put("map<")?;
        write_ty(&r.rest, o)?;
        return o.put(">");
    }
    o.put("{")?;
    for (i, (k, f)) in r.fields.iter().enumerate() {
        if i > 0 {
            o.put(", ")?;
        }
        if is_word(k) {
            o.put(k)?;
        } else {
            o.json(k)?;
        }
        o.put(if f.optional { "?: " } else { ": " })?;
        write_ty(&f.ty, o)?;
    }
    if r.rest.any {
        o.put(", ...")?;
    } else if !r.rest.is_never() {
        o.put(", ...")?;
        write_ty(&r.rest, o)?;
    }
    o.put("}")
}

// ---- type text to types ------------------------------------------------------

/// The mark of a type variable held as an opaque name, for printing a
/// signature (`f01-host-types.md` 5.2): no opaque name holds it, and it sorts
/// after every character an opaque name may have.
pub const VAR_MARK: char = '\u{10FFFF}';

/// The type of a signature's type text, for printing: each type variable
/// stands as itself, after the opaque names and before `null`.
pub fn sig_type<N: TypeNames + ?Sized>(t: &text::Type, opaque: &N) -> Ty {
    let sol: Solutions = ('A'..='Z')
        .map(|c| (c, Ty::opaque(&format!("{VAR_MARK}{c}"))))
        .collect();
    substitute(t, opaque, &sol)
}

/// The type names an environment gives (`03-host.md` 3.3.1; F4 3): its
/// opaque types and, with F4, its named types.
pub trait TypeNames {
    fn lookup(&self, name: &str) -> Option<Ty>;
}

impl TypeNames for [String] {
    fn lookup(&self, name: &str) -> Option<Ty> {
        self.iter().any(|o| o == name).then(|| Ty::opaque(name))
    }
}

impl<const N: usize> TypeNames for [String; N] {
    fn lookup(&self, name: &str) -> Option<Ty> {
        self.as_slice().lookup(name)
    }
}

impl TypeNames for Vec<String> {
    fn lookup(&self, name: &str) -> Option<Ty> {
        self.as_slice().lookup(name)
    }
}

/// The opaque types and the named types of an environment (F4 3.1). A named
/// type's type is held once and shared.
#[derive(Clone, Debug, Default)]
pub struct Names {
    pub opaque: Vec<String>,
    pub named: Vec<(String, Ty)>,
}

impl TypeNames for Names {
    fn lookup(&self, name: &str) -> Option<Ty> {
        if self.opaque.iter().any(|o| o == name) {
            return Some(Ty::opaque(name));
        }
        self.named
            .iter()
            .find(|(n, _)| n == name)
            .map(|(_, t)| t.clone())
    }
}

/// The solutions of a signature's type variables, while a call is solved.
pub type Solutions = HashMap<char, Ty>;

/// Read a type text as a type (3.3, 3.4). `opaque` is the environment's
/// declared opaque types. `vars` gives the solution of each `Var` (an
/// unbound one is `never`); with `None`, a `Var` is an error. The error is
/// the message of `bad-type`.
pub fn from_text(
    t: &text::Type,
    opaque: &(impl TypeNames + ?Sized),
    vars: Option<&Solutions>,
) -> Result<Ty, String> {
    // F17 12.5 item 7: a Join that the union of records makes may pass the
    // bound of pairs; the type is then refused (`bad-type`, and in a host
    // signature `bad-signature`, R317).
    let w = watch();
    let ty = convert(t, opaque, vars)?;
    if w.passed() {
        return Err("comparing the types takes more than 4096 pairs of types".into());
    }
    drop(w);
    // F4 3.5: depth (step 5) before size (step 6).
    if ty.depth() > 64 {
        return Err("the type is deeper than 64".into());
    }
    if ty.too_big() {
        return Err(format!("the type is larger than {SIZE_LIMIT}"));
    }
    Ok(ty)
}

/// A signature's type with its type variables replaced by their solutions
/// (13.5). No depth limit: the checker tests the depth where 20.4 says.
pub fn substitute<N: TypeNames + ?Sized>(t: &text::Type, opaque: &N, sol: &Solutions) -> Ty {
    convert(t, opaque, Some(sol)).unwrap_or_default()
}

fn convert<N: TypeNames + ?Sized>(
    t: &text::Type,
    opaque: &N,
    vars: Option<&Solutions>,
) -> Result<Ty, String> {
    convert_with(t, true, &mut |n: &str, _top: bool| opaque.lookup(n), vars)
}

/// Read a type text as a type, with `lookup` giving the type each name
/// stands for, told whether the name stands at a top place (F17 12.1): not
/// inside a list's element, a record's field or rest, or `map<T>`.
pub fn convert_with(
    t: &text::Type,
    top: bool,
    lookup: &mut dyn FnMut(&str, bool) -> Option<Ty>,
    vars: Option<&Solutions>,
) -> Result<Ty, String> {
    Ok(match t {
        text::Type::Null => Ty::null(),
        text::Type::Bool => Ty::boolean(),
        text::Type::Int => Ty::int(),
        text::Type::Float => Ty::float(),
        text::Type::String => Ty::string(),
        text::Type::Any => Ty::any(),
        text::Type::Never => Ty::never(),
        text::Type::Lit(s) => Ty::lit(s),
        text::Type::MapOf(e) => Ty::map_of(convert_with(e, false, lookup, vars)?),
        text::Type::Record(r) => {
            let mut fields = BTreeMap::new();
            for f in &r.fields {
                let ty = convert_with(&f.ty, false, lookup, vars)?;
                if fields
                    .insert(
                        f.key.clone(),
                        Field {
                            ty,
                            optional: f.optional,
                            doc: Doc(f.doc.clone()),
                        },
                    )
                    .is_some()
                {
                    return Err(format!("the key {:?} is written twice in a record", f.key));
                }
            }
            let rest = match &r.rest {
                Rest::Exact => Ty::never(),
                Rest::Any => Ty::any(),
                Rest::Typed(t) => convert_with(t, false, lookup, vars)?,
            };
            Ty::rec(Rec::new(fields, rest))
        }
        text::Type::Name(n) => match lookup(n, top) {
            Some(t) => t,
            None => return Err(format!("{n} is not a declared opaque type or named type")),
        },
        text::Type::Var(c) => match vars {
            Some(v) => v.get(c).cloned().unwrap_or_default(),
            None => return Err(format!("the type variable {c} stands outside a signature")),
        },
        text::Type::List(e) => Ty::list(convert_with(e, false, lookup, vars)?),
        text::Type::Union(alts) => {
            let ts: Vec<Ty> = alts
                .iter()
                .map(|a| convert_with(a, top, lookup, vars))
                .collect::<Result<_, _>>()?;
            union_of_alts(&ts)
                .ok_or_else(|| "two records in one type that form no tagged union".to_string())?
        }
    })
}

/// Every name of a type text, with whether it stands at a top place (F17
/// 12.1), in order.
pub fn text_names(t: &text::Type, top: bool, f: &mut dyn FnMut(&str, bool)) {
    match t {
        text::Type::Name(n) => f(n, top),
        text::Type::MapOf(e) | text::Type::List(e) => text_names(e, false, f),
        text::Type::Record(r) => {
            for fl in &r.fields {
                text_names(&fl.ty, false, f);
            }
            if let Rest::Typed(t) = &r.rest {
                text_names(t, false, f);
            }
        }
        text::Type::Union(alts) => {
            for a in alts {
                text_names(a, top, f);
            }
        }
        _ => {}
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::types::text::parse_type;

    fn ty(s: &str) -> Ty {
        from_text(&parse_type(s).unwrap(), &["Time".into()], None).unwrap()
    }

    #[test]
    fn printing_round_trips() {
        for s in [
            "never[]",
            "int[][]",
            "\"fail\" | \"pass\" | null",
            "int[] | null",
            "(int | null)[]",
            "{action: string, ...}",
            "{note?: string, owner: string | null}",
            "map<any>",
            "map<float>",
            "{}",
            "bool | int | string | int[] | {a: int} | Time | null",
            "{\"a-b\": int, if: string}",
            "{a: int, ...string}",
            "any",
            "never",
            "(\"a\" | \"b\")[]",
        ] {
            let t = ty(s);
            assert_eq!(print(&t), s);
            assert_eq!(ty(&print(&t)), t);
        }
    }

    #[test]
    fn join_laws() {
        let ts: Vec<Ty> = [
            "int",
            "float",
            "\"a\"",
            "string",
            "null",
            "int[]",
            "{a: int}",
            "{b?: string, ...}",
            "map<int>",
            "Time",
            "any",
            "never",
            "bool | null",
            "{a: \"x\", b: int}",
        ]
        .iter()
        .map(|s| ty(s))
        .collect();
        for a in &ts {
            assert_eq!(join(a, a), *a, "idempotent {}", print(a));
            assert_eq!(join(a, &Ty::never()), *a);
            assert_eq!(join(&truthy(a), &falsy(a)), *a, "truthy+falsy {}", print(a));
            for b in &ts {
                assert_eq!(join(a, b), join(b, a), "commutative");
                // Each side fits the join.
                assert!(fits(a, &join(a, b)).is_some(), "{} in join", print(a));
                for c in &ts {
                    assert_eq!(join(&join(a, b), c), join(a, &join(b, c)), "associative");
                }
            }
        }
        assert_eq!(print(&join(&ty("int"), &ty("float"))), "float");
        assert_eq!(
            print(&join(&ty("{a: int}"), &ty("{b: string}"))),
            "{a?: int, b?: string}"
        );
        assert_eq!(
            print(&join(&ty("{a: int}"), &ty("map<string>"))),
            "{a?: int | string, ...string}"
        );
    }

    #[test]
    fn fits_rules() {
        let f = |a: &str, b: &str| fits(&ty(a), &ty(b));
        assert_eq!(f("{a: int}", "map<int>"), Some(false));
        assert_eq!(f("{a: int}", "{a: int, ...}"), Some(false));
        assert_eq!(f("{a: int}", "{a: int, b?: string}"), Some(false));
        assert_eq!(f("{a: int, b: int}", "{a: int}"), None);
        assert_eq!(f("{a?: int}", "{a: int}"), None);
        assert_eq!(f("any", "int"), Some(true));
        assert_eq!(f("int", "any"), Some(false));
        assert_eq!(f("never", "int"), Some(false));
        assert_eq!(f("any[]", "int[]"), Some(true));
        assert_eq!(f("\"a\"", "\"a\" | \"b\""), Some(false));
        assert_eq!(f("string", "\"a\""), None);
        assert_eq!(f("int", "float"), Some(false));
        assert_eq!(f("float", "int"), None);
        assert_eq!(f("int | null", "int"), None);
    }

    #[test]
    fn merge_rules() {
        let r = |s: &str| ty(s).map.unwrap();
        // 7.6
        let m = merge(&r("{a: int}"), Some(&r("{b: string}")));
        assert_eq!(print(&Ty::rec(m)), "{a: int, b: string}");
        let m = merge(&r("{a: int}"), Some(&r("map<\"x\">")));
        assert_eq!(print(&Ty::rec(m)), "{a: int | \"x\", ...\"x\"}");
    }

    #[test]
    fn truthy_and_falsy() {
        assert_eq!(print(&falsy(&ty("{id: int}"))), "never");
        assert_eq!(print(&falsy(&ty("Time"))), "never");
        assert_eq!(print(&truthy(&ty("null"))), "never");
        assert_eq!(
            print(&falsy(&ty("string | int[] | {a?: int}"))),
            "int".replace("int", "\"\" | never[] | {}")
        );
        assert_eq!(print(&truthy(&ty("\"\" | \"a\""))), "\"a\"");
    }

    #[test]
    fn two_records_are_an_error() {
        let e = from_text(&parse_type("{a: int} | {b: string}").unwrap(), &[], None);
        assert!(e.is_err());
        let e = from_text(&parse_type("Order").unwrap(), &[], None);
        assert!(e.is_err());
        let e = from_text(&parse_type("{x: {a: int, a: int}}").unwrap(), &[], None);
        assert!(e.is_err());
    }
}
