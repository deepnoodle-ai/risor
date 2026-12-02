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

use crate::check::clock::tick;
use crate::types::text::{self, Rest};
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::sync::Arc;

mod fields;
mod fold;
mod lits;
mod pairs;
mod refs;

pub use fields::Fields;
pub use fold::scope;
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
    pub fields: Fields,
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

/// The variants of one tagged union at most (F5 2.6 item 3).
pub const VARIANT_LIMIT: usize = 256;

/// The message of `bad-type` for a union over [`VARIANT_LIMIT`].
pub const VARIANTS_MESSAGE: &str = "a union in the type has more than 256 variants";

/// The entries of one map literal that are a spread or a computed key at
/// most (`05-types.md` 20.9).
pub const MERGE_LIMIT: usize = 32;

thread_local! {
    /// The limits of variants and of merges a check holds the program to:
    /// the host's (`03-host.md` 3.6.1 item 7) while a check runs, the
    /// defaults otherwise, so a compile without a check, completion and
    /// hover read the defaults (`05-types.md` 20.9 items 4 and 6).
    static CAPS: std::cell::Cell<(usize, usize)> =
        const { std::cell::Cell::new((VARIANT_LIMIT, MERGE_LIMIT)) };
}

/// Holds the program's limits of variants and merges for as long as it
/// lives (`caps`).
pub struct Caps((usize, usize));

impl Drop for Caps {
    fn drop(&mut self) {
        CAPS.with(|c| c.set(self.0));
    }
}

/// Hold the program to `variants` variants in a union and `merges` merges
/// in a map literal until the guard drops.
pub fn caps(variants: usize, merges: usize) -> Caps {
    Caps(CAPS.with(|c| c.replace((variants, merges))))
}

/// The variants of one union a program type, or the Unite of two facts,
/// may have (F5 2.6 items 3 and 5).
pub fn variant_cap() -> usize {
    CAPS.with(|c| c.get().0)
}

/// The merges one map literal may have (`05-types.md` 20.9).
pub fn merge_cap() -> usize {
    CAPS.with(|c| c.get().1)
}

/// Whether a union in the type, at any depth, has more than 256 variants
/// (F5 2.6 items 3 and 4): the limit of declared type text and schemas.
pub fn too_many_variants(t: &Ty) -> bool {
    too_many_variants_over(t, VARIANT_LIMIT)
}

/// Whether a union in the type, at any depth, has more than `limit`
/// variants (F5 2.6 items 3 and 4). Each union is counted alone. A reference is not
/// followed: its definition is a type of its own, tested where it is
/// declared. A list or a record shared at many places in the type is looked
/// at once, so the work is in the parts of the type as held, not as
/// written out. Past the check deadline (20.8 item 3) it says no; the check
/// then ends, and nothing reads it.
pub fn too_many_variants_over(t: &Ty, limit: usize) -> bool {
    let mut seen: std::collections::HashSet<usize> = Default::default();
    let mut stack: Vec<&Ty> = vec![t];
    let mut recs: Vec<&Rec> = Vec::new();
    loop {
        while let Some(r) = recs.pop() {
            if tick() {
                return false;
            }
            for f in r.fields.values() {
                if tick() {
                    return false;
                }
                stack.push(&f.ty);
            }
            stack.push(&r.rest);
            for (b, f) in r.fills.values() {
                stack.push(b);
                stack.push(f);
            }
        }
        let Some(t) = stack.pop() else {
            return false;
        };
        if tick() {
            return false;
        }
        if t.any {
            continue;
        }
        if let Some(e) = &t.list {
            if seen.insert(Arc::as_ptr(e) as usize) {
                stack.push(e);
            }
        }
        match (&t.variants, &t.map) {
            (Some(vs), _) => {
                if vs.len() > limit {
                    return true;
                }
                for v in vs.iter() {
                    if seen.insert(Arc::as_ptr(v) as usize) {
                        recs.push(v);
                    }
                }
            }
            (None, Some(r)) => {
                if seen.insert(Arc::as_ptr(r) as usize) {
                    recs.push(r);
                }
            }
            (None, None) => {}
        }
    }
}

/// A record's size (`05-types.md` 20.7), its depth (2.5), whether it is
/// plain or scalar (`scalar_rec`) and its hash (`hash_of`), each kept with
/// it once asked for, so that a record shared at many
/// places in a type is looked at once. A clone starts empty, since a cloned
/// record may then be changed; equality ignores it.
#[derive(Default)]
pub struct Cache {
    size: std::sync::OnceLock<u64>,
    depth: std::sync::OnceLock<usize>,
    plain: std::sync::OnceLock<bool>,
    has_fills: std::sync::OnceLock<bool>,
    hash: std::sync::OnceLock<u64>,
    scalar: std::sync::OnceLock<bool>,
    simple: std::sync::OnceLock<bool>,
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
    /// The size of the record: 1, plus for each field the size of its key as
    /// a string, the size of its description as a string (R436), and the size
    /// of its type, plus the rest (a rest of `never` counts 0). Saturates just
    /// above the limit. The fields keep their sum, so this is constant work.
    pub fn size(&self) -> u64 {
        *self.cache.size.get_or_init(|| {
            let mut n: u64 = 1u64.saturating_add(self.fields.size());
            if !self.rest.is_never() {
                n = n.saturating_add(self.rest.size());
            }
            n.min(SIZE_LIMIT + 1)
        })
    }

    /// The depth of the record as a map alternative (2.5): one more than
    /// the deepest of its field types and its rest.
    pub fn depth(&self) -> usize {
        *self
            .cache
            .depth
            .get_or_init(|| 1 + self.fields.depth().max(self.rest.depth()))
    }

    /// Whether no reference stands anywhere in the record, definitions not
    /// followed. A computation on two plain records enters no pair, so its
    /// outcome depends on the two records alone (F17 12.5).
    pub fn plain(&self) -> bool {
        *self.cache.plain.get_or_init(|| {
            self.fields.plain()
                && self.rest.plain()
                && self.fills.values().all(|(b, f)| b.plain() && f.plain())
        })
    }

    /// Whether any schema fill (F1 4.4) stands anywhere in the record.
    pub fn has_fills(&self) -> bool {
        *self.cache.has_fills.get_or_init(|| {
            !self.fills.is_empty() || self.fields.has_fills() || self.rest.has_fills()
        })
    }
}

impl Rec {
    pub fn new(fields: impl Into<Fields>, rest: Ty) -> Rec {
        Rec {
            fields: fields.into(),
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

/// A hash of a type that equal types share: of the parts that equality
/// reads, but descriptions and fills, which can only make two types that
/// differ hash alike. A record keeps its hash, so a record shared at many
/// places in a type is hashed once.
pub fn hash_of(t: &Ty) -> u64 {
    let mut h = std::collections::hash_map::DefaultHasher::new();
    hash_ty(t, &mut h);
    std::hash::Hasher::finish(&h)
}

fn hash_ty(t: &Ty, h: &mut std::collections::hash_map::DefaultHasher) {
    use std::hash::Hash;
    (t.any, t.null, t.boolean, t.num.map(|n| n as u8)).hash(h);
    match &t.str {
        None => 0u8.hash(h),
        Some(Strs::All) => 1u8.hash(h),
        Some(Strs::Lits(l)) => {
            (2u8, l.len()).hash(h);
            for s in l.iter() {
                if tick() {
                    break;
                }
                s.hash(h);
            }
        }
    }
    match &t.list {
        None => 0u8.hash(h),
        Some(e) => {
            1u8.hash(h);
            hash_ty(e, h);
        }
    }
    match &t.map {
        None => 0u8.hash(h),
        Some(r) => (1u8, r.hash_code()).hash(h),
    }
    match &t.variants {
        None => 0u8.hash(h),
        Some(vs) => {
            (1u8, vs.len()).hash(h);
            for v in vs.iter() {
                if tick() {
                    break;
                }
                v.hash_code().hash(h);
            }
        }
    }
    t.opaque.hash(h);
    t.refs.hash(h);
}

impl Rec {
    /// The hash of the record (`hash_of`).
    /// A hash that a stopped check (`05-types.md` 20.8) cut short is not
    /// kept: the record may outlive the check, in the environment.
    pub fn hash_code(&self) -> u64 {
        if let Some(h) = self.cache.hash.get() {
            return *h;
        }
        use std::hash::Hash;
        let mut h = std::collections::hash_map::DefaultHasher::new();
        for (k, f) in &self.fields {
            if tick() {
                break;
            }
            (k, f.optional).hash(&mut h);
            hash_ty(&f.ty, &mut h);
        }
        hash_ty(&self.rest, &mut h);
        self.closable.hash(&mut h);
        let h = std::hash::Hasher::finish(&h);
        if !crate::check::clock::stopped() {
            let _ = self.cache.hash.set(h);
        }
        h
    }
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
    for k in recs[0].fields.keys() {
        match is_tag(recs, k) {
            Some(true) => return Some(k.clone()),
            Some(false) => {}
            None => return None,
        }
    }
    None
}

/// Whether `k` is a tag of two records or more (`find_tag`); `None` past
/// the check deadline.
fn is_tag(recs: &[&Rec], k: &str) -> Option<bool> {
    let mut seen: std::collections::HashSet<&str> =
        std::collections::HashSet::with_capacity(recs.len());
    for r in recs {
        // `05-types.md` 20.8 item 3: a test in each loop over parts.
        if tick() {
            return None;
        }
        let Some(f) = r.fields.get(k) else {
            return Some(false);
        };
        if f.optional || r.fills.contains_key(k) || f.ty.any || f.ty.kinds() != 1 {
            return Some(false);
        }
        let Some(Strs::Lits(set)) = &f.ty.str else {
            return Some(false);
        };
        if set.is_empty() {
            return Some(false);
        }
        for x in set {
            // 20.8 item 3: the literals of a candidate are parts too.
            if tick() {
                return None;
            }
            if !seen.insert(x) {
                return Some(false);
            }
        }
    }
    Some(true)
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
    /// The record, and the variants of a union (two or more) or none; with
    /// what a narrowing of the union shares, when it was made by one
    /// (`fold`).
    Map(Arc<Rec>, Option<Vec<Arc<Rec>>>, Option<Arc<fold::Version>>),
    /// Two or more records that form no tagged union, given back.
    NoTag(Vec<Arc<Rec>>),
}

/// Strips schema fills (F1 4.4) from records at every depth while preserving
/// `closable` (F1 4.1). Used when flattening a tagged union (`flat(U)`, F5 8.2
/// item 4; R433) so a field filled in only one variant becomes optional in the
/// flat record even when that union is flattened into an outer untagged `anyOf`.
#[derive(Default)]
struct FillStripper {
    lists: std::collections::HashMap<usize, Arc<Ty>>,
    recs: std::collections::HashMap<usize, Arc<Rec>>,
}

impl FillStripper {
    fn rec(&mut self, r: &Rec) -> Rec {
        if !r.has_fills() {
            return r.clone();
        }
        let fields: Fields = r
            .fields
            .iter()
            .map(|(k, f)| {
                (
                    k.clone(),
                    Field {
                        ty: self.ty(&f.ty),
                        optional: f.optional,
                        doc: f.doc.clone(),
                    },
                )
            })
            .collect();
        Rec {
            fields,
            rest: self.ty(&r.rest),
            closable: r.closable,
            cache: Cache::default(),
            fills: Default::default(),
        }
    }

    fn ty(&mut self, t: &Ty) -> Ty {
        if !t.has_fills() {
            return t.clone();
        }
        let mut out = t.clone();
        if let Some(e) = &t.list {
            let key = Arc::as_ptr(e) as usize;
            let c = match self.lists.get(&key) {
                Some(c) => c.clone(),
                None => {
                    let c = Arc::new(self.ty(e));
                    self.lists.insert(key, c.clone());
                    c
                }
            };
            out.list = Some(c);
        }
        if let Some(vs) = &t.variants {
            let stripped: Vec<Arc<Rec>> = vs.iter().map(|v| Arc::new(self.rec(v))).collect();
            let u = Ty::of_variants(stripped.clone())
                .unwrap_or_else(|| Ty::never().with_variants(stripped));
            out.map = u.map;
            out.variants = u.variants;
        } else if let Some(r) = &t.map {
            let key = Arc::as_ptr(r) as usize;
            let c = match self.recs.get(&key) {
                Some(c) => c.clone(),
                None => {
                    let c = Arc::new(self.rec(r));
                    self.recs.insert(key, c.clone());
                    c
                }
            };
            out.map = Some(c);
        }
        out
    }
}

/// The Join of two records or more, folded from the left, each Join a
/// computation. Flattening a tagged union drops schema fills (F1 4.4 item 3,
/// F5 8.2 item 4; R433).
fn flat_of(recs: &[Arc<Rec>]) -> Rec {
    if recs.iter().any(|r| r.has_fills()) {
        let mut strip = FillStripper::default();
        let stripped: Vec<Rec> = recs.iter().map(|r| strip.rec(r)).collect();
        let mut flat = join_rec(&stripped[0], &stripped[1]);
        for v in &stripped[2..] {
            if tick() {
                break;
            }
            flat = join_rec(&flat, v);
        }
        return flat;
    }
    let mut flat = join_rec(&recs[0], &recs[1]);
    for v in &recs[2..] {
        if tick() {
            break;
        }
        flat = join_rec(&flat, v);
    }
    flat
}

fn union_of(recs: Vec<Arc<Rec>>) -> UnionOf {
    union_within(recs, None)
}

/// `union_of`, for records that are some of the variants of the union `of`
/// when given.
fn union_within(recs: Vec<Arc<Rec>>, of: Option<&Ty>) -> UnionOf {
    match recs.len() {
        0 => UnionOf::None,
        1 => UnionOf::Map(recs.into_iter().next().expect("one record"), None, None),
        _ => {
            // Some of the variants of a union of simple records: the flat
            // of those kept is made from what the union shares (issue #767).
            if let Some(u) = of.and_then(|x| fold::narrow(x, &recs)) {
                return u;
            }
            let refs: Vec<&Rec> = recs.iter().map(|r| &**r).collect();
            let Some(tag) = find_tag(&refs) else {
                drop(refs);
                return UnionOf::NoTag(recs);
            };
            let mut vs = recs;
            vs.sort_by(|a, b| {
                let x = tag_set(a, &tag).first();
                let y = tag_set(b, &tag).first();
                x.cmp(&y)
            });
            let scalar = vs.iter().all(|v| !tick() && scalar_rec(v));
            let flat = scalar
                .then(|| {
                    let tag = of.and_then(|u| narrowed_tag(u, &vs));
                    flat_scalar(&vs, tag.as_ref().map(|(k, f)| (k, f.clone())))
                })
                .flatten()
                .unwrap_or_else(|| flat_of(&vs));
            UnionOf::Map(Arc::new(flat), Some(vs), None)
        }
    }
}

impl Ty {
    /// A type whose map alternative is a list of variants; `None` when they
    /// form no union.
    pub fn of_variants(recs: Vec<Arc<Rec>>) -> Option<Ty> {
        match union_of(recs) {
            UnionOf::NoTag(_) => None,
            UnionOf::None => Some(Ty::never()),
            UnionOf::Map(r, vs, _) => Some(Ty {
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
        self.with_variants_within(recs, None)
    }

    /// `with_variants`, for some of the variants of the union `of` when
    /// given.
    pub fn with_variants_within(&self, recs: Vec<Arc<Rec>>, of: Option<&Ty>) -> Ty {
        let mut t = self.clone();
        t.variants = None;
        t.map = None;
        match union_within(recs, of) {
            UnionOf::Map(r, vs, version) => {
                t.map = Some(r);
                t.variants = vs.map(Arc::new);
                if let (Some(vs), Some(v)) = (&t.variants, version) {
                    fold::keep(vs, v);
                }
            }
            UnionOf::None => {}
            UnionOf::NoTag(recs) => {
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
            fields: Fields::new(),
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

    /// Whether any schema fill (F1 4.4) stands anywhere in the type.
    pub fn has_fills(&self) -> bool {
        if self.any {
            return false;
        }
        self.list.as_deref().is_some_and(Ty::has_fills)
            || self.map.as_deref().is_some_and(Rec::has_fills)
            || self
                .variants
                .as_deref()
                .is_some_and(|vs| vs.iter().any(|v| v.has_fills()))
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
        // 20.7 with R422: a string of a literal set, an opaque name and a
        // reference's name each add their size as a string, which is 0 for
        // a weight under 64. A literal set keeps the sum with its tree.
        n = n.saturating_add(match &self.str {
            Some(Strs::All) => 1,
            Some(Strs::Lits(l)) => (l.len() as u64).saturating_add(l.text_size()),
            None => 0,
        });
        for o in &self.opaque {
            n = n.saturating_add(1 + crate::value::size(o));
        }
        // F17 12.6 item 2: a reference has size 1, plus its name's.
        for r in &self.refs {
            n = n.saturating_add(1 + crate::value::size(r.name()));
        }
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
        if tick() {
            break;
        }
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
            fields: r.fields.loosened(),
            rest: Ty::any(),
            closable: false,
            cache: Default::default(),
            fills: Default::default(),
        };
    };
    // With a right rest of `never`, each field of the left that the right
    // lacks stays as it is, so the right's fields are put in the left's map,
    // which shares the rest: a literal of n spreads of a small map costs n
    // log n, not n squared (issue #752).
    let onto = m.rest.is_never() && m.fields.len() <= r.fields.len();
    // With a right rest of `any`, each field of the left that the right
    // lacks is joined with `any`: `any`, with no description, its mark
    // kept. The left's fields loosened so share the fields already so.
    let loose = m.rest.any;
    // With a right rest of `never` or `any` and more fields on the right,
    // the right's required fields are as the right has them, so the left's
    // fields are put in the right's map: a spread of a large record into a
    // literal shares its fields, not copies them (issue #767).
    let under = !onto && (m.rest.is_never() || loose) && m.fields.len() > r.fields.len();
    let mut fields = if onto {
        r.fields.clone()
    } else if under {
        m.fields.clone()
    } else if loose {
        r.fields.loosened()
    } else {
        Fields::new()
    };
    for (k, fm) in &m.fields {
        if tick() {
            break;
        }
        if under && !fm.optional {
            continue;
        }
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
        if onto || (loose && !under) || tick() {
            break;
        }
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
            // The empty string is the one falsy string: a set without it
            // stays as it is, at no cost (issue #752).
            Some(Strs::Lits(l)) if !l.contains("") => Some(Strs::Lits(l.clone())),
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
            // 20.8 item 3: a test before each field; past the deadline the
            // type is not read.
            .filter(|r| r.fields.values().all(|f| !tick() && f.optional))
            .map(|_| {
                Arc::new(Rec {
                    fields: Fields::new(),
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
        if tick() {
            return false;
        }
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
            // 20.8 item 3: a test before each variant and each field.
            if tick() {
                return false;
            }
            if seen.insert(r as *const Rec as usize) {
                for f in r.fields.values() {
                    if tick() {
                        return false;
                    }
                    stack.push(f.ty.clone());
                }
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
        // A variant that gives a key of T's record a literal set with no
        // string of T's set for it fits no more than the key does: it
        // stays, with no test (issue #752).
        let probe = lits_key(t);
        let surely = |v: &Arc<Rec>| {
            sure(Ty {
                map: Some(v.clone()),
                ..Ty::default()
            })
        };
        // A union of simple records finds the variants whose tag strings
        // the probe's set holds by the strings, and tests those alone: the
        // others stay with no test, as below (issue #767).
        let left: Option<Vec<Arc<Rec>>> =
            match probe.and_then(|(k, set)| fold::kept(x, k, set, surely)) {
                // None goes: the union stays as it is.
                Some(None) => None,
                Some(Some(left)) => Some(left),
                None => Some(
                    x.variant_arcs()
                        .into_iter()
                        .filter(|v| {
                            // 20.8 item 3; past the deadline, the variants stay.
                            if tick() {
                                return true;
                            }
                            probe.is_some_and(|(k, set)| {
                                v.plain()
                                    && lits_of(v.fields.get(k)).is_some_and(|l| l.is_disjoint(set))
                            }) || !surely(v)
                        })
                        .collect(),
                ),
            };
        let had = x.variants.as_ref().map_or(1, |vs| vs.len());
        if let Some(left) = left.filter(|l| l.len() != had) {
            let w = pairs::watch();
            let narrowed = out.with_variants_within(left, Some(x));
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

/// The literal set of a field typed by a nonempty literal set and nothing
/// else, with no reference.
fn lits_of(f: Option<&Field>) -> Option<&Lits> {
    let f = f?;
    match &f.ty.str {
        Some(Strs::Lits(l))
            if !f.ty.any && f.ty.kinds() == 1 && f.ty.refs.is_empty() && !l.is_empty() =>
        {
            Some(l)
        }
        _ => None,
    }
}

/// A key of the record of a plain type with one record and no union, whose
/// field is typed by a literal set alone (`lits_of`), and the set. A record
/// that gives the key a literal set with no string of it does not fit the
/// type (F1 3.6): its field does not fit the field.
fn lits_key(t: &Ty) -> Option<(&String, &Lits)> {
    let r = t.map.as_ref()?;
    if !t.refs.is_empty() || t.variants.is_some() || !r.plain() {
        return None;
    }
    r.fields
        .iter()
        .find_map(|(k, f)| lits_of(Some(f)).map(|l| (k, l)))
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
    if !refs {
        if let Some(out) = unite_onto(a, b, &j) {
            return Some(out);
        }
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
    //
    // A test of two plain variants enters no pair, so it cannot pass the
    // bound, and two equal plain records have one hash (`hash_of`): of the
    // places in `tested[s]`, a plain variant is tested only with those of
    // its hash and those with a reference, in the same order. The tests
    // left out each give false, so the outcome is the same, and a Unite of
    // two unions of n variants each is not n squared tests (issue #767).
    let mut vs: Vec<Arc<Rec>> = Vec::new();
    let mut tested: [Vec<usize>; 2] = [Vec::new(), Vec::new()];
    let mut deep_at: [Vec<usize>; 2] = [Vec::new(), Vec::new()];
    let mut by_hash: [HashMap<u64, Vec<usize>>; 2] = [HashMap::new(), HashMap::new()];
    let by_rule = unite_by_rule();
    let sides = x.variant_arcs().into_iter().map(|v| (true, v));
    for (side, v) in sides.chain(y.variant_arcs().into_iter().map(|v| (false, v))) {
        let deep = !v.plain();
        let h = if deep || by_rule { 0 } else { v.hash_code() };
        let mut same = false;
        let all: Vec<usize>;
        let places: &[usize] = if deep {
            all = (0..vs.len()).collect();
            &all
        } else if by_rule {
            &tested[side as usize]
        } else {
            let s = side as usize;
            let alike = by_hash[s].get(&h).map_or(&[][..], |v| v.as_slice());
            all = merge_places(alike, &deep_at[s]);
            &all
        };
        for &i in places {
            // 20.8 item 3; past the deadline no union is made.
            if tick() {
                return None;
            }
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
                    let s = s as usize;
                    tested[s].push(vs.len());
                    if deep {
                        deep_at[s].push(vs.len());
                    } else if !by_rule {
                        by_hash[s].entry(h).or_default().push(vs.len());
                    }
                }
            }
            vs.push(v);
        }
    }
    // Step 4: two or more that form a tagged union replace J's map
    // alternative; the flat is F5 2.3's, each Join of its fold a
    // computation of its own.
    if vs.len() >= 2 {
        // F5 5.4 item 4: a union of more variants than the program's
        // limit (2.6 item 5) gives no fact, as a Unite past its bound does.
        if vs.len() > variant_cap() {
            let refs: Vec<&Rec> = vs.iter().map(|v| &**v).collect();
            if find_tag(&refs).is_some() {
                return None;
            }
        }
        if let Some(t) = Ty::of_variants(vs) {
            if w.passed() {
                return None;
            }
            let mut out = j;
            out.map = t.map;
            out.variants = t.variants;
            if !refs {
                keep_united(&out, None);
            }
            return Some(out);
        }
    }
    Some(j)
}

/// Two increasing lists of places as one increasing list.
fn merge_places(a: &[usize], b: &[usize]) -> Vec<usize> {
    let mut out = Vec::with_capacity(a.len() + b.len());
    let (mut i, mut j) = (0, 0);
    while i < a.len() || j < b.len() {
        if j == b.len() || (i < a.len() && a[i] < b[j]) {
            out.push(a[i]);
            i += 1;
        } else {
            out.push(b[j]);
            j += 1;
        }
    }
    out
}

#[cfg(test)]
thread_local! {
    /// For the tests: Unite tests every pair of step 3, as the rule says.
    static UNITE_BY_RULE: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
}

/// Whether Unite tests every pair of step 3 (for the tests of its fast
/// path).
fn unite_by_rule() -> bool {
    #[cfg(test)]
    {
        UNITE_BY_RULE.with(|c| c.get())
    }
    #[cfg(not(test))]
    {
        false
    }
}

/// The last union that Unite made of simple records (`simple_rec`), by the
/// identity of its variants and its flat, and its
/// tag. A Unite of it with one more record of the kind can add the record
/// in place of making the union anew (`unite_onto`).
struct United {
    variants: std::sync::Weak<Vec<Arc<Rec>>>,
    map: std::sync::Weak<Rec>,
    tag: String,
}

thread_local! {
    static UNITED: std::cell::RefCell<Option<United>> = const { std::cell::RefCell::new(None) };
}

/// Whether a type has no part that a Join can make depend on the order of
/// its operands: `any`, or no list, record, union or reference.
fn scalar_ty(t: &Ty) -> bool {
    t.any || (t.list.is_none() && t.map.is_none() && t.variants.is_none() && t.refs.is_empty())
}

/// Whether a record has no fill and only scalar types. The Join of records
/// of scalar types is the same whatever their order: each field is the
/// Join, which on scalar types is a union of parts, of what each record
/// gives the key, its mark is required when each has the key required, and
/// a record is closable when one is and each is closable or exact. So the
/// flat of a union of them (F5 2.3), a fold from the left in the order of
/// the tags, is the flat of any of its variants joined with the rest.
fn scalar_rec(r: &Rec) -> bool {
    if let Some(s) = r.cache.scalar.get() {
        return *s;
    }
    let s = r.fills.is_empty()
        && scalar_ty(&r.rest)
        && r.fields.values().all(|f| !tick() && scalar_ty(&f.ty));
    // A stopped check (20.8) cut it short: not kept.
    if !crate::check::clock::stopped() {
        let _ = r.cache.scalar.set(s);
    }
    s
}

/// Whether a record is simple: no fill, and each field type and the rest
/// simple (`simple_ty`). Its fields may carry descriptions; the records
/// inside them carry none. On simple records the Join is a semilattice:
/// the same in any order and in any grouping, and a record joined twice is
/// joined once. Each part of a type joins by a union of parts (`null`,
/// `bool`, the numbers, the strings, opaque names, `any`), by the Join of
/// what it holds (a list's element, a record's fields and rest), or as it
/// is when one side alone has it; a mark is required when each record has
/// the key required, and closable when one is and each is closable or
/// exact. The descriptions the Join keeps are of what one side alone gives,
/// and a field the Join makes has none, so with no description below the
/// fields, the grouping keeps the same ones. A union inside, the one part
/// whose Join keeps the left side's (F5 4.1), and a reference, are not
/// simple. Kept with the record, as `scalar_rec` is.
fn simple_rec(r: &Rec) -> bool {
    if let Some(s) = r.cache.simple.get() {
        return *s;
    }
    let s = r.fills.is_empty()
        && simple_ty(&r.rest)
        && r.fields.values().all(|f| !tick() && simple_ty(&f.ty));
    // A stopped check (20.8) cut it short: not kept.
    if !crate::check::clock::stopped() {
        let _ = r.cache.simple.set(s);
    }
    s
}

/// Whether a type is simple (`simple_rec`): `any`, or no reference and no
/// union, with a simple list element and a simple record whose fields carry
/// no description.
fn simple_ty(t: &Ty) -> bool {
    t.any
        || (t.refs.is_empty()
            && t.variants.is_none()
            && t.list.as_ref().is_none_or(|e| simple_ty(e))
            && t.map.as_ref().is_none_or(|r| {
                simple_rec(r) && r.fields.values().all(|f| !tick() && f.doc.0.is_none())
            }))
}

/// The Join of scalar types (`scalar_ty`), all at once: the union of their
/// parts, `any` when one is. It is what a fold of Join gives, in any order.
fn join_scalars<'a>(ts: impl Iterator<Item = &'a Ty>) -> Ty {
    let mut out = Ty::never();
    let mut all = false;
    let mut lits: Option<Vec<&'a Lits>> = None;
    for t in ts {
        if tick() {
            break;
        }
        if t.any {
            return Ty::any();
        }
        out.null |= t.null;
        out.boolean |= t.boolean;
        out.num = out.num.max(t.num);
        match &t.str {
            Some(Strs::All) => all = true,
            Some(Strs::Lits(l)) => lits.get_or_insert_with(Vec::new).push(l),
            None => {}
        }
        if !t.opaque.is_empty() {
            out.opaque.extend(t.opaque.iter().cloned());
        }
    }
    out.str = if all {
        Some(Strs::All)
    } else {
        lits.map(|v| match v.as_slice() {
            [one] => Strs::Lits((*one).clone()),
            _ => Strs::Lits(Lits::union_all(v.into_iter())),
        })
    };
    out
}

/// The field of the flat of some of the variants of a union of exact
/// records of scalar types, for a key that each variant of the union lists
/// as required, typed by a literal set alone, with no string in two of the
/// sets, as a tag (F5 2.1); with its key. The flat of the union has the
/// union of the sets for the key, so the field of the variants kept is that
/// set without the strings of the variants left out: it shares all but a
/// few paths of its tree with the union's, and a chain of tests that
/// narrows a union of n variants one at a time makes no n squared new
/// strings (issue #752). `None` when the union is not of that kind.
fn narrowed_tag(of: &Ty, kept: &[Arc<Rec>]) -> Option<(String, Field)> {
    let (Some(vs), Some(flat)) = (&of.variants, &of.map) else {
        return None;
    };
    if !of.refs.is_empty()
        || !flat.rest.is_never()
        || !vs
            .iter()
            .all(|v| !tick() && scalar_rec(v) && v.rest.is_never())
    {
        return None;
    }
    let (key, set) = flat.fields.iter().find_map(|(k, f)| {
        (!f.optional)
            .then(|| lits_of(Some(f)).map(|l| (k, l)))
            .flatten()
    })?;
    let mut total = 0usize;
    for v in vs.iter() {
        if tick() {
            return None;
        }
        let f = v.fields.get(key)?;
        total += lits_of(Some(f)).filter(|_| !f.optional)?.len();
    }
    if total != set.len() {
        return None;
    }
    let ids: std::collections::HashSet<*const Rec> = kept.iter().map(Arc::as_ptr).collect();
    let mut set = set.clone();
    let mut found = 0;
    for v in vs.iter() {
        if tick() {
            return None;
        }
        if ids.contains(&Arc::as_ptr(v)) {
            found += 1;
            continue;
        }
        for s in lits_of(v.fields.get(key))?.iter() {
            if tick() {
                return None;
            }
            set.remove(s);
        }
    }
    if found != kept.len() {
        return None;
    }
    let field = Field {
        ty: Ty {
            str: Some(Strs::Lits(set)),
            ..Ty::default()
        },
        optional: false,
        doc: Default::default(),
    };
    Some((key.clone(), field))
}

/// The flat (F5 2.3) of exact records (a rest of `never`) of scalar types,
/// all at once: the fold of Join from the left gives the same, in any order
/// (`scalar_rec`). Each key has the Join of the types of the records that
/// list it, and is optional when one record lacks it or has it optional.
/// The work follows the fields of the records, not their number times
/// their keys. `given` is a key whose field is known, and is not computed.
/// `None` when a record is not exact.
fn flat_scalar(recs: &[Arc<Rec>], given: Option<(&String, Field)>) -> Option<Rec> {
    if !recs.iter().all(|r| r.rest.is_never()) {
        return None;
    }
    // 20.8 item 3: a test before each field, as it is grouped and as it is
    // joined. Past the deadline an empty record stands for the flat, which
    // no one reads, and nothing more is built.
    let stopped = || Some(Rec::new(Fields::new(), Ty::never()));
    let mut keys: BTreeMap<&String, (Vec<&Ty>, bool)> = BTreeMap::new();
    for r in recs {
        for (k, f) in &r.fields {
            if tick() {
                return stopped();
            }
            if given.as_ref().is_some_and(|g| g.0 == k) {
                continue;
            }
            let e = keys.entry(k).or_default();
            e.0.push(&f.ty);
            e.1 |= f.optional;
        }
    }
    let mut fields: Vec<(String, Field)> = Vec::with_capacity(keys.len() + 1);
    for (k, (tys, optional)) in keys {
        if tick() {
            return stopped();
        }
        let field = Field {
            optional: optional || tys.len() < recs.len(),
            ty: join_scalars(tys.into_iter()),
            doc: Default::default(),
        };
        fields.push((k.clone(), field));
    }
    // The last Join may have met the stop, with no test after it.
    if crate::check::clock::stopped() {
        return stopped();
    }
    fields.extend(given.map(|(k, f)| (k.clone(), f)));
    let fields: Fields = fields.into_iter().collect();
    Some(Rec {
        fields,
        rest: Ty::never(),
        closable: recs.iter().any(|r| r.closable),
        cache: Default::default(),
        fills: Default::default(),
    })
}

/// Keep a union that Unite made as the last (`United`), when its variants
/// are simple. `tag` is its tag when known, and then its variants are known
/// to be simple.
fn keep_united(t: &Ty, tag: Option<String>) {
    let (Some(vs), Some(m)) = (&t.variants, &t.map) else {
        return;
    };
    let kept = if crate::check::clock::stopped() {
        None
    } else if tag.is_some() || vs.iter().all(|v| !tick() && simple_rec(v)) {
        tag.or_else(|| t.tag()).map(|tag| United {
            variants: Arc::downgrade(vs),
            map: Arc::downgrade(m),
            tag,
        })
    } else {
        None
    };
    UNITED.with(|u| *u.borrow_mut() = kept);
}

/// Unite(A, B) by adding B's record to the union A that Unite made last,
/// when the outcome is surely that of steps 2 to 4 (issue #752): A's
/// variants and B's record are simple (`simple_rec`, issue #767; of scalar
/// types before) and B's record has A's tag,
/// required, with a literal set that no variant of A has a string of. Then
/// B's record is Equal to no variant of A, A's tag stays the tag (a key
/// before it is no tag of A's variants, so none of theirs and B's), the
/// variants in the order of their tags are A's with B's record put in its
/// place, and their flat is J's map: the Join of A's flat and B's record,
/// as the Join of simple records is the same in any order and grouping.
/// The work is a copy of A's list of variants, not their Joins, so a chain
/// of n `is` tests joined by `||` costs n squared copies of a pointer, not
/// n squared Joins.
fn unite_onto(a: &Ty, b: &Ty, j: &Ty) -> Option<Ty> {
    let (Some(vs), Some(flat), None, Some(r)) = (&a.variants, &a.map, &b.variants, &b.map) else {
        return None;
    };
    let tag = UNITED.with(|u| {
        let u = u.borrow();
        let u = u.as_ref()?;
        (std::sync::Weak::as_ptr(&u.variants) == Arc::as_ptr(vs)
            && std::sync::Weak::as_ptr(&u.map) == Arc::as_ptr(flat))
        .then(|| u.tag.clone())
    })?;
    // One more variant may pass the limit of variants (F5 5.4 item 4): the
    // whole rule decides.
    if vs.len() >= variant_cap() || !simple_rec(r) {
        return None;
    }
    let f = r.fields.get(&tag)?;
    let Some(Strs::Lits(set)) = &f.ty.str else {
        return None;
    };
    if f.optional || f.ty.any || f.ty.kinds() != 1 || set.is_empty() {
        return None;
    }
    if !set.is_disjoint(tag_set(flat, &tag)) {
        return None;
    }
    let key = set.first();
    let at = vs.partition_point(|v| tag_set(v, &tag).first() < key);
    let mut nv: Vec<Arc<Rec>> = Vec::with_capacity(vs.len() + 1);
    for (i, v) in vs.iter().enumerate() {
        if tick() {
            return None;
        }
        if i == at {
            nv.push(r.clone());
        }
        nv.push(v.clone());
    }
    if at == vs.len() {
        nv.push(r.clone());
    }
    let mut out = j.clone();
    out.variants = Some(Arc::new(nv));
    keep_united(&out, Some(tag));
    Some(out)
}

/// Equal of two records (F5 2.5, F17 12.5 item 5): one computation.
fn equal_rec(a: &Rec, b: &Rec) -> bool {
    a == b || pairs::run(|| false, |cx| cx.equal_rec(a, b))
}

/// hit(M, f, S) (F5 4.5): the variants in which the type of f is not
/// disjoint from the literal set of S.
pub fn hit(t: &Ty, f: &str, s: &BTreeSet<String>) -> Vec<Arc<Rec>> {
    // A union of simple records finds the variants whose tag sets hold a
    // string of the set by the strings (issue #767).
    if let Some(found) = fold::with_strings(&t.view(), f, s) {
        return found;
    }
    let set: Lits = s.iter().collect();
    let lits = Ty {
        str: Some(Strs::Lits(set.clone())),
        ..Ty::default()
    };
    // A field typed by a literal set alone is disjoint from the set when
    // they share no string, with no computation (issue #752).
    t.view()
        .variant_arcs()
        .into_iter()
        .take_while(|_| !tick())
        .filter(|v| match lits_of(v.fields.get(f)) {
            Some(l) => !l.is_disjoint(&set),
            None => !disjoint(&key_ty(v, f), &lits),
        })
        .collect()
}

/// all(M, f, S) (F5 4.5): the variants that list f as required with a type
/// that surely fits the literal set of S.
pub fn all_of(t: &Ty, f: &str, s: &BTreeSet<String>) -> Vec<Arc<Rec>> {
    let set: Lits = s.iter().collect();
    // A union of simple records: a variant whose tag set is within the set
    // has a string of it, so it is among those found by the strings (issue
    // #767).
    if let Some(found) = fold::with_strings(&t.view(), f, s) {
        return found
            .into_iter()
            .filter(|v| lits_of(v.fields.get(f)).is_some_and(|l| l.is_subset(&set)))
            .collect();
    }
    let lits = Ty {
        str: Some(Strs::Lits(set.clone())),
        ..Ty::default()
    };
    // A field typed by a literal set alone surely fits the set when each
    // of its strings is in it, with no computation (issue #752).
    t.view()
        .variant_arcs()
        .into_iter()
        .take_while(|_| !tick())
        .filter(|v| {
            v.fields.get(f).is_some_and(|fl| {
                !fl.optional
                    && match lits_of(Some(fl)) {
                        Some(l) => l.is_subset(&set),
                        None => fits(&fl.ty, &lits) == Some(false),
                    }
            })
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
        if tick() {
            break;
        }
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
/// a large type is not written whole to be cut (issue #752, R440).
pub(crate) struct Text {
    s: String,
    /// The code points that may still be written; `None` for no limit.
    left: Option<usize>,
}

/// A write that fails once the text is full.
pub(crate) type Put = Result<(), ()>;

impl Text {
    pub(crate) fn unlimited() -> Self {
        Self {
            s: String::new(),
            left: None,
        }
    }

    pub(crate) fn limited(limit: usize) -> Self {
        Self {
            s: String::new(),
            left: Some(limit),
        }
    }

    pub(crate) fn finish(self) -> String {
        self.s
    }

    /// A write; it fails once the text is full, and past the check deadline
    /// (`05-types.md` 20.8 item 3), so printing stops there.
    pub(crate) fn put(&mut self, x: &str) -> Put {
        if tick() {
            return Err(());
        }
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

    /// Write a type into this text, stopping once full.
    pub(crate) fn ty(&mut self, t: &Ty) -> Put {
        write_ty(t, self)
    }

    /// A string in its JSON form (`01-language.md` 12).
    fn json(&mut self, x: &str) -> Put {
        self.put("\"")?;
        if self.left.is_none() {
            for c in x.chars() {
                if tick() {
                    return Err(());
                }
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
    let mut out = Text::unlimited();
    let _ = write_ty(t, &mut out);
    out.finish()
}

/// The type text up to `limit` code points: printing stops once `limit`
/// code points have been written (issue #752, R440).
pub fn print_limit(t: &Ty, limit: usize) -> String {
    let mut out = Text::limited(limit);
    let _ = write_ty(t, &mut out);
    out.finish()
}

/// The type text up to its 65th code point: all that the cut of a
/// parameter of a message reads (`03-host.md` 3.8.3), which keeps the first
/// 61 code points of a text longer than 64.
pub fn print_short(t: &Ty) -> String {
    print_limit(t, 65)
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
    // F4 3.5: depth (step 5) before size (step 6); F5 2.6 item 4: the
    // count of variants between them.
    if ty.depth() > 64 {
        return Err("the type is deeper than 64".into());
    }
    if too_many_variants(&ty) {
        return Err(VARIANTS_MESSAGE.into());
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

    /// A small generator of numbers for the tests of the shortcuts below.
    struct Gen(u64);

    impl Gen {
        fn next(&mut self, n: usize) -> usize {
            self.0 = self
                .0
                .wrapping_mul(6364136223846793005)
                .wrapping_add(1442695040888963407);
            ((self.0 >> 33) % n as u64) as usize
        }
    }

    const SCALARS: [&str; 9] = [
        "int",
        "float",
        "\"x\"",
        "\"y\" | null",
        "bool",
        "string",
        "any",
        "never",
        "Time",
    ];

    /// A record of scalar types: up to `max` of `keys` keys, some optional
    /// or described (all optional and none described when `loose`), exact
    /// or with a rest when `open`.
    fn scalar_rec(g: &mut Gen, keys: usize, max: usize, open: bool, loose: bool) -> Rec {
        let mut fields = BTreeMap::new();
        for _ in 0..g.next(max + 1) {
            let doc = (!loose && g.next(4) == 0).then(|| Arc::from("d"));
            fields.insert(
                format!("k{}", g.next(keys)),
                Field {
                    ty: ty(SCALARS[g.next(SCALARS.len())]),
                    optional: loose || g.next(2) == 0,
                    doc: Doc(doc),
                },
            );
        }
        let rest = if open && g.next(2) == 0 {
            ty(SCALARS[g.next(SCALARS.len())])
        } else {
            Ty::never()
        };
        let mut r = Rec::new(fields, rest);
        r.closable = g.next(2) == 0;
        r
    }

    /// The Join of two records with no fills, by F1 4.4 with no shortcut.
    fn join_rec_by_rule(a: &Rec, b: &Rec) -> Rec {
        let keys: BTreeSet<&String> = a.fields.keys().chain(b.fields.keys()).collect();
        let fields: BTreeMap<String, Field> = keys
            .into_iter()
            .map(|k| {
                let f = match (a.fields.get(k), b.fields.get(k)) {
                    (Some(x), Some(y)) => (join(&x.ty, &y.ty), x.optional || y.optional),
                    (Some(x), None) => (join(&x.ty, &b.rest), true),
                    (None, Some(y)) => (join(&y.ty, &a.rest), true),
                    (None, None) => unreachable!(),
                };
                let field = Field {
                    ty: f.0,
                    optional: f.1,
                    doc: Default::default(),
                };
                (k.clone(), field)
            })
            .collect();
        let mut r = Rec::new(fields, join(&a.rest, &b.rest));
        r.closable = (a.closable || b.closable)
            && (a.closable || a.rest.is_never())
            && (b.closable || b.rest.is_never());
        r
    }

    /// Merge(R, M) by 4.3, with no shortcut.
    fn merge_by_rule(r: &Rec, m: &Rec) -> Rec {
        let mut fields = BTreeMap::new();
        for (k, fm) in &m.fields {
            let f = if !fm.optional {
                fm.clone()
            } else {
                let (rt, req) = match r.fields.get(k) {
                    Some(fr) => (&fr.ty, !fr.optional),
                    None => (&r.rest, false),
                };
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
        Rec::new(fields, join(&r.rest, &m.rest))
    }

    /// The Join of a large record and a small one, which shares the large
    /// one's fields, and Merge of a small map over a large record, which
    /// does too, give what the rules give (issue #752).
    #[test]
    fn shortcuts_of_join_and_merge_keep_the_rules() {
        let mut g = Gen(11);
        for i in 0..3000 {
            let big = scalar_rec(&mut g, 24, 20, true, i % 2 == 0);
            let small = scalar_rec(&mut g, 24, 3, true, false);
            assert_eq!(join_rec(&big, &small), join_rec_by_rule(&big, &small));
            assert_eq!(join_rec(&small, &big), join_rec_by_rule(&small, &big));
            assert_eq!(merge(&big, Some(&small)), merge_by_rule(&big, &small));
            assert_eq!(merge(&small, Some(&big)), merge_by_rule(&small, &big));
            let mut loose = big.clone();
            loose.rest = Ty::any();
            assert_eq!(merge(&small, Some(&loose)), merge_by_rule(&small, &loose));
            // Merge with `any`, and with a map of rest `any`, which share
            // the fields already `any` (review of #766).
            let any = Rec::new(BTreeMap::new(), Ty::any());
            assert_eq!(merge(&big, None), merge_by_rule(&big, &any));
            let mut open = small.clone();
            open.rest = Ty::any();
            let twice = merge(&merge(&big, Some(&open)), None);
            assert_eq!(merge(&big, Some(&open)), merge_by_rule(&big, &open));
            assert_eq!(twice, merge_by_rule(&merge_by_rule(&big, &open), &any));
        }
    }

    /// The flat of records of scalar types, taken at once, is the fold of
    /// Join from the left, in any order (issue #752).
    #[test]
    fn the_flat_of_scalar_records_is_the_fold() {
        let mut g = Gen(5);
        for _ in 0..2000 {
            let recs: Vec<Arc<Rec>> = (0..2 + g.next(6))
                .map(|_| Arc::new(scalar_rec(&mut g, 6, 4, false, false)))
                .collect();
            let fold = flat_of(&recs);
            assert_eq!(flat_scalar(&recs, None).unwrap(), fold);
            let mut back = recs.clone();
            back.reverse();
            assert_eq!(flat_of(&back), fold);
        }
    }

    /// Unite of a union with one record at a time, and without of one
    /// variant at a time, give the union of the variants as made at once
    /// (issue #752).
    #[test]
    fn unite_and_without_one_at_a_time_keep_the_union() {
        let variant = |i: usize| {
            let extra = match i % 3 {
                0 => ", v: int",
                1 => ", v?: float, w: \"s\" | null",
                _ => "",
            };
            ty(&format!("{{tag: \"t{i}\"{extra}}}"))
        };
        let n = 60;
        let ts: Vec<Ty> = (0..n).map(variant).collect();
        let recs: Vec<Arc<Rec>> = ts.iter().map(|t| t.map.clone().unwrap()).collect();
        let mut acc = ts[0].clone();
        for (i, t) in ts.iter().enumerate().skip(1) {
            acc = unite(&acc, t).unwrap();
            assert_eq!(acc, Ty::of_variants(recs[..=i].to_vec()).unwrap(), "{i}");
        }
        let mut g = Gen(3);
        let mut left = recs.clone();
        let mut t = acc;
        while left.len() > 1 {
            let j = g.next(left.len());
            let tag = match &left[j].fields.get("tag").unwrap().ty.str {
                Some(Strs::Lits(l)) => l.first().unwrap().to_string(),
                _ => unreachable!(),
            };
            t = without(&t, &ty(&format!("{{tag: \"{tag}\", ...}}")));
            left.remove(j);
            assert_eq!(t, Ty::of_variants(left.clone()).unwrap(), "{tag}");
        }
    }

    /// Text of a length about the weight 64 that a size counts from.
    fn text(g: &mut Gen, tag: &str) -> String {
        let n = [2, 62, 63, 64, 65, 129, 200][g.next(7)];
        let unit = ["x", "é", "😀"][g.next(3)];
        format!("{tag}{}", unit.repeat(n))
    }

    fn rand_ty(g: &mut Gen, depth: u32) -> Ty {
        let t = match g.next(7) {
            0 => Ty::int(),
            1 => {
                let a = text(g, "a");
                let b = text(g, "b");
                Ty::lits([a.as_str(), b.as_str()].into_iter().take(1 + g.next(2)))
            }
            2 => Ty::string(),
            3 => Ty::opaque(&text(g, "T")),
            4 if depth > 0 => Ty::list(rand_ty(g, depth - 1)),
            5 if depth > 0 => Ty::rec(rand_rec(g, depth - 1, None)),
            _ => Ty::boolean(),
        };
        if g.next(4) == 0 {
            join(&t, &Ty::null())
        } else {
            t
        }
    }

    /// A record of up to four keys, some long, with the tag `t<i>` when
    /// given, and a rest at times.
    fn rand_rec(g: &mut Gen, depth: u32, tag: Option<usize>) -> Rec {
        let mut fields = BTreeMap::new();
        for _ in 0..g.next(5) {
            let k = if g.next(3) == 0 {
                text(g, "k")
            } else {
                format!("k{}", g.next(6))
            };
            let f = Field {
                ty: rand_ty(g, depth),
                optional: g.next(2) == 0,
                doc: Default::default(),
            };
            fields.insert(k, f);
        }
        if let Some(i) = tag {
            let lit = format!(
                "t{i}{}",
                if g.next(2) == 0 {
                    text(g, "")
                } else {
                    String::new()
                }
            );
            fields.insert(
                "tag".into(),
                Field {
                    ty: Ty::lit(&lit),
                    optional: false,
                    doc: Default::default(),
                },
            );
        }
        let rest = if tag.is_none() && g.next(3) == 0 {
            rand_ty(g, depth)
        } else {
            Ty::never()
        };
        Rec::new(fields, rest)
    }

    /// The size of a type by 20.7, from scratch: no sum that a type, a
    /// record, a set of fields or a literal set keeps.
    fn size_by_rule(t: &Ty) -> u64 {
        if t.any {
            return 1;
        }
        let mut n = t.null as u64 + t.boolean as u64 + t.num.is_some() as u64;
        match &t.str {
            Some(Strs::All) => n += 1,
            Some(Strs::Lits(l)) => {
                for s in l.iter() {
                    n += 1 + crate::value::size(s);
                }
            }
            None => {}
        }
        for o in &t.opaque {
            n += 1 + crate::value::size(o);
        }
        if let Some(e) = &t.list {
            n += 1 + size_by_rule(e);
        }
        match &t.variants {
            Some(vs) => n += vs.iter().map(|v| rec_size_by_rule(v)).sum::<u64>(),
            None => n += t.map.as_ref().map_or(0, |r| rec_size_by_rule(r)),
        }
        n.max(1)
    }

    fn rec_size_by_rule(r: &Rec) -> u64 {
        let mut n = 1;
        for (k, f) in r.fields.iter() {
            n += crate::value::size(k)
                + f.doc.0.as_deref().map_or(0, crate::value::size)
                + size_by_rule(&f.ty);
        }
        if !r.rest.is_never() {
            n += size_by_rule(&r.rest);
        }
        n
    }

    /// Each size a type keeps, and those of its records and their fields,
    /// are the sizes by the rule.
    fn assert_sizes(t: &Ty) {
        assert_eq!(t.size(), size_by_rule(t), "{}", print(t));
        let recs = t.variants().into_iter().chain(t.map.as_deref());
        for r in recs {
            assert_eq!(r.size(), rec_size_by_rule(r));
            let fields: u64 = r
                .fields
                .iter()
                .map(|(k, f)| {
                    crate::value::size(k)
                        + f.doc.0.as_deref().map_or(0, crate::value::size)
                        + size_by_rule(&f.ty)
                })
                .sum();
            assert_eq!(r.fields.size(), fields);
            for f in r.fields.values() {
                assert_sizes(&f.ty);
            }
        }
        if let Some(Strs::Lits(l)) = &t.str {
            let text: u64 = l.iter().map(crate::value::size).sum();
            assert_eq!(l.text_size(), text);
        }
        if let Some(e) = &t.list {
            assert_sizes(e);
        }
    }

    /// The sizes kept with types, records, fields and literal sets stay
    /// right through random Joins, Unites, narrowings and removals, with
    /// text that counts (review of #766).
    #[test]
    fn kept_sizes_are_the_sizes_by_the_rule() {
        let mut g = Gen(17);
        for _ in 0..150 {
            let mut pool: Vec<Ty> = (0..6).map(|_| rand_ty(&mut g, 2)).collect();
            let mut next = 0;
            let mut u = Ty::rec(rand_rec(&mut g, 1, Some(next)));
            for _ in 0..30 {
                let (a, b) = (g.next(pool.len()), g.next(pool.len()));
                match g.next(7) {
                    0 => {
                        let j = join(&pool[a], &pool[b]);
                        pool.push(j);
                    }
                    1 => {
                        let b = pool[b].clone();
                        join_into(&mut pool[a], &b);
                    }
                    2 => {
                        next += 1;
                        let v = Ty::rec(rand_rec(&mut g, 1, Some(next)));
                        if let Some(x) = unite(&u, &v) {
                            u = x;
                        }
                    }
                    3 => {
                        let vs = u.variant_arcs();
                        if let Some(v) = vs.get(g.next(vs.len().max(1))) {
                            let tag = v.fields.get("tag").map(|f| f.ty.clone());
                            let mut probe = Rec::new(BTreeMap::new(), Ty::any());
                            if let Some(t) = tag {
                                probe.fields.insert(
                                    "tag".into(),
                                    Field {
                                        ty: t,
                                        optional: false,
                                        doc: Default::default(),
                                    },
                                );
                            }
                            u = without(&u, &Ty::rec(probe));
                        }
                    }
                    4 => pool[a] = truthy(&pool[a]),
                    5 => pool[a] = falsy(&join(&pool[a], &pool[b])),
                    _ => {
                        if let Some(r) = pool[a].map.as_deref() {
                            let mut r = r.clone();
                            let first = r.fields.keys().next().cloned();
                            if let Some(k) = first {
                                r.fields.remove(&k);
                            }
                            pool[a] = Ty::rec(r);
                        }
                    }
                }
                for t in pool.iter().chain([&u]) {
                    assert_sizes(t);
                }
            }
        }
    }

    /// hit and all (F5 4.5), which skip the computation for a field typed
    /// by a literal set alone, give the variants the rules give (review of
    /// #766).
    #[test]
    fn hit_and_all_keep_the_rules() {
        let mut g = Gen(23);
        let field_tys = [
            "\"a\"",
            "\"a\" | \"b\"",
            "\"b\" | \"c\" | \"d\"",
            "string",
            "\"a\" | null",
            "int",
            "\"a\" | int",
            "any",
        ];
        for _ in 0..400 {
            let mut recs = Vec::new();
            for i in 0..2 + g.next(5) {
                let f = field_tys[g.next(field_tys.len())];
                let opt = if g.next(3) == 0 { "?" } else { "" };
                let text = format!("{{tag: \"t{i}\", f{opt}: {f}}}");
                recs.push(ty(&text).map.unwrap());
            }
            let Some(t) = Ty::of_variants(recs) else {
                continue;
            };
            let strs = ["a", "b", "c", "z"];
            let set: BTreeSet<String> = strs
                .iter()
                .filter(|_| g.next(2) == 0)
                .map(|s| s.to_string())
                .collect();
            if set.is_empty() {
                continue;
            }
            let lits = Ty {
                str: Some(Strs::Lits(set.iter().collect())),
                ..Ty::default()
            };
            let by_rule: Vec<Arc<Rec>> = t
                .variant_arcs()
                .into_iter()
                .filter(|v| !disjoint(&key_ty(v, "f"), &lits))
                .collect();
            assert_eq!(hit(&t, "f", &set), by_rule, "hit {} {set:?}", print(&t));
            let by_rule: Vec<Arc<Rec>> = t
                .variant_arcs()
                .into_iter()
                .filter(|v| {
                    v.fields
                        .get("f")
                        .is_some_and(|f| !f.optional && fits(&f.ty, &lits) == Some(false))
                })
                .collect();
            assert_eq!(all_of(&t, "f", &set), by_rule, "all {} {set:?}", print(&t));
        }
    }

    /// Without (F5 4.5) of a union, which keeps a variant with no test when
    /// its literal set for a key of T's misses T's set, and makes the tag of
    /// the variants kept from the union's, gives what the rule gives: each
    /// variant that surely fits T goes, and the union of the rest is made
    /// anew (review of #766).
    #[test]
    fn without_keeps_the_rule() {
        let mut g = Gen(29);
        let extra = ["", ", v: int", ", v?: \"x\" | null", ", w: string"];
        for _ in 0..300 {
            let n = 2 + g.next(8);
            let recs: Vec<Arc<Rec>> = (0..n)
                .map(|i| {
                    let more = if g.next(3) == 0 {
                        format!(" | \"u{i}\"")
                    } else {
                        String::new()
                    };
                    let e = extra[g.next(extra.len())];
                    ty(&format!("{{tag: \"t{i}\"{more}{e}}}")).map.unwrap()
                })
                .collect();
            let Some(u) = Ty::of_variants(recs) else {
                continue;
            };
            let tags: Vec<String> = (0..n)
                .filter(|_| g.next(3) == 0)
                .map(|i| format!("\"t{i}\""))
                .chain(["\"zz\"".to_string()])
                .collect();
            let probe = match g.next(3) {
                0 => format!("{{tag: {}, ...}}", tags.join(" | ")),
                1 => format!("{{tag: {}, v: int, ...}}", tags.join(" | ")),
                _ => format!("{{tag: {}}}", tags.join(" | ")),
            };
            let x = ty(&probe);
            let kept: Vec<Arc<Rec>> = u
                .variant_arcs()
                .into_iter()
                .filter(|v| {
                    fits(
                        &Ty {
                            map: Some(v.clone()),
                            ..Ty::default()
                        },
                        &x,
                    ) != Some(false)
                })
                .collect();
            let by_rule = if kept.len() == n {
                u.clone()
            } else {
                u.with_variants_within(kept, None)
            };
            assert_eq!(without(&u, &x), by_rule, "{} without {probe}", print(&u));
        }
    }

    /// A stop in the middle of a loop over the parts of a type ends the
    /// operation, which gives a cheap stand-in that no one reads: the tag of
    /// records whose last literal set is large, and the Join of a record of
    /// many optional fields with one of half as many (review of #766).
    #[test]
    fn a_stop_ends_the_work_in_progress() {
        use crate::check::clock::stop_after;
        let field = |ty: Ty, optional: bool| Field {
            ty,
            optional,
            doc: Default::default(),
        };
        // find_tag: the stop comes inside the 2,048 literals of the last
        // record, after the test of each record has passed.
        let small = ty("{tag: \"a\"}").map.unwrap();
        let names: Vec<String> = (0..2048).map(|i| format!("b{i}")).collect();
        let mut fields = BTreeMap::new();
        fields.insert(
            "tag".to_string(),
            field(Ty::lits(names.iter().map(|s| s.as_str())), false),
        );
        let big = Rec::new(fields, Ty::never());
        assert_eq!(find_tag(&[&small, &big]).as_deref(), Some("tag"));
        {
            let _c = stop_after(100);
            assert_eq!(find_tag(&[&small, &big]), None);
        }
        // Join: the record of 4,096 optional fields and the one of 2,048
        // other keys take the shortcut onto the larger's fields; the stop
        // comes in the scan that tests it, and the Join is the larger's
        // fields alone.
        let rec = |tag: &str, n: usize| {
            let fs: BTreeMap<String, Field> = (0..n)
                .map(|i| (format!("{tag}{i}"), field(Ty::int(), true)))
                .collect();
            Ty::rec(Rec::new(fs, Ty::never()))
        };
        let (a, b) = (rec("a", 4096), rec("b", 2048));
        assert_eq!(join(&a, &b).map.unwrap().fields.len(), 6144);
        {
            let _c = stop_after(100);
            assert_eq!(join(&a, &b).map.unwrap().fields.len(), 4096);
        }
    }

    /// The short print of a type, which stops at its 65th code point, is
    /// the start of the whole print, for random types with long and
    /// multibyte text and for tagged unions (review of #766).
    #[test]
    fn the_short_print_is_the_start_of_the_print() {
        let mut g = Gen(31);
        for _ in 0..2000 {
            let mut t = rand_ty(&mut g, 2);
            if g.next(3) == 0 {
                let mut u = Ty::rec(rand_rec(&mut g, 1, Some(0)));
                for i in 1..1 + g.next(4) {
                    if let Some(x) = unite(&u, &Ty::rec(rand_rec(&mut g, 1, Some(i)))) {
                        u = x;
                    }
                }
                t = join(&t, &u);
            }
            let whole: String = print(&t).chars().take(65).collect();
            assert_eq!(print_short(&t), whole);
        }
    }

    /// A record of `rand_rec` made richer for the tests of simple records:
    /// `float`, `any` and `never` among the types of its own fields,
    /// descriptions on some of them, and closable at times.
    fn enrich(g: &mut Gen, mut r: Rec) -> Rec {
        let keys: Vec<String> = r.fields.keys().cloned().collect();
        for k in keys {
            if k == "tag" {
                continue;
            }
            let Some(f) = r.fields.get(&k) else {
                continue;
            };
            let mut f = f.clone();
            match g.next(8) {
                0 => f.ty = Ty::float(),
                1 => f.ty = Ty::any(),
                2 => f.ty = Ty::never(),
                3 => f.ty = join(&Ty::float(), &Ty::lit("x")),
                _ => {}
            }
            if g.next(3) == 0 {
                f.doc = Doc(Some(Arc::from("d")));
            }
            r.fields.insert(k, f);
        }
        r.closable = g.next(3) == 0;
        r
    }

    /// A variant `i` of `n` for the tests of the unions of simple records:
    /// an enriched `rand_rec` with the tag `t<i>`, and most often a key `a`
    /// with a literal of its own or, at times, of another variant, so that
    /// `a` is the tag of some sets of the variants and not of others.
    fn simple_variant(g: &mut Gen, i: usize, n: usize) -> Rec {
        let r = rand_rec(g, 1, Some(i));
        let mut r = enrich(g, r);
        if g.next(3) != 0 {
            let lit = format!("a{}", if g.next(4) == 0 { g.next(n) } else { i });
            r.fields.insert(
                "a".into(),
                Field {
                    ty: Ty::lit(&lit),
                    optional: g.next(6) == 0,
                    doc: Default::default(),
                },
            );
        }
        r
    }

    /// The Join of simple records (`simple_rec`) is a semilattice: the fold
    /// from the left is the same in any order, in any grouping, and with a
    /// record twice. The flat of a union of them taken from a tree of Joins
    /// rests on this (issue #767).
    #[test]
    fn join_is_a_semilattice_on_simple_records() {
        let mut g = Gen(41);
        let tree = |rs: &[Arc<Rec>]| -> Rec {
            fn go(rs: &[Arc<Rec>]) -> Rec {
                if rs.len() == 1 {
                    return rs[0].as_ref().clone();
                }
                let m = rs.len() / 2;
                join_rec(&go(&rs[..m]), &go(&rs[m..]))
            }
            go(rs)
        };
        for round in 0..4000 {
            let n = 2 + g.next(7);
            let recs: Vec<Arc<Rec>> = (0..n)
                .map(|i| {
                    let tag = if g.next(2) == 0 { Some(i) } else { None };
                    let r = rand_rec(&mut g, 2, tag);
                    Arc::new(enrich(&mut g, r))
                })
                .collect();
            assert!(recs.iter().all(|r| simple_rec(r)));
            let fold = flat_of(&recs);
            let mut back = recs.clone();
            back.reverse();
            assert_eq!(flat_of(&back), fold, "reverse {round}");
            let mut sh = recs.clone();
            for i in (1..sh.len()).rev() {
                let j = g.next(i + 1);
                sh.swap(i, j);
            }
            assert_eq!(flat_of(&sh), fold, "shuffle {round}");
            assert_eq!(tree(&recs), fold, "tree {round}");
            let mut dup = recs.clone();
            dup.push(recs[g.next(n)].clone());
            assert_eq!(flat_of(&dup), fold, "idempotent {round}");
            // A Join gives no field a description.
            assert!(fold.fields.values().all(|f| f.doc.0.is_none()), "{round}");
        }
    }

    /// The top-level descriptions of a type, by key.
    fn docs_of(t: &Ty) -> Vec<(String, bool)> {
        t.map
            .iter()
            .flat_map(|r| r.fields.iter().map(|(k, f)| (k.clone(), f.doc.0.is_some())))
            .collect()
    }

    fn assert_same(a: &Ty, b: &Ty, what: &str) {
        assert_eq!(a, b, "{what}");
        assert_eq!(docs_of(a), docs_of(b), "descriptions: {what}");
        assert_eq!(a.tag(), b.tag(), "tag: {what}");
    }

    /// A type of one record that gives `tag` the literal set `set`.
    fn tag_probe(set: &BTreeSet<String>, optional: bool, open: bool) -> Ty {
        let mut fields = BTreeMap::new();
        fields.insert(
            "tag".to_string(),
            Field {
                ty: Ty {
                    str: Some(Strs::Lits(set.iter().collect())),
                    ..Ty::default()
                },
                optional,
                doc: Default::default(),
            },
        );
        Ty::rec(Rec::new(fields, if open { Ty::any() } else { Ty::never() }))
    }

    /// The strings of the sets of `tag` among the variants of `u`, some of
    /// them, and one no variant has.
    fn some_tags(g: &mut Gen, u: &Ty) -> BTreeSet<String> {
        let mut set: BTreeSet<String> = BTreeSet::new();
        for v in u.variant_arcs() {
            if let Some(l) = lits_of(v.fields.get("tag")) {
                for s in l.iter() {
                    if g.next(3) == 0 {
                        set.insert(s.to_string());
                    }
                }
            }
        }
        set.insert("zz".into());
        set
    }

    /// The fast paths for unions of simple records (`fold`, issue #767) give
    /// what the rules give, descriptions and tag included: a narrowing to
    /// some of the variants, whose tag may change to a lesser key; hit and
    /// all; the disjoint test; and without, along a chain of narrowings that
    /// find the unions kept in the check's scope.
    #[test]
    fn union_fast_paths_keep_the_rules() {
        let mut g = Gen(43);
        let mut narrowed = 0;
        let mut retagged = 0;
        for round in 0..400 {
            let _s = scope();
            let n = 2 + g.next(12);
            let recs: Vec<Arc<Rec>> = (0..n)
                .map(|i| Arc::new(simple_variant(&mut g, i, n)))
                .collect();
            let Some(mut u) = Ty::of_variants(recs) else {
                continue;
            };
            for step in 0..8 {
                if u.variants.is_none() {
                    break;
                }
                let what = format!("round {round} step {step}: {}", print(&u));
                let vs = u.variant_arcs();
                // A narrowing to some of the variants, in their order.
                let kept: Vec<Arc<Rec>> = vs.iter().filter(|_| g.next(3) != 0).cloned().collect();
                if kept.len() >= 2 {
                    let fast = u.with_variants_within(kept.clone(), Some(&u));
                    let rule = u.with_variants_within(kept, None);
                    assert_same(&fast, &rule, &format!("narrow {what}"));
                    narrowed += 1;
                    retagged += usize::from(fast.tag() != u.tag());
                }
                // hit and all, of `tag` and of `a`.
                let set = some_tags(&mut g, &u);
                let lits = Ty {
                    str: Some(Strs::Lits(set.iter().collect())),
                    ..Ty::default()
                };
                for f in ["tag", "a"] {
                    let rule: Vec<Arc<Rec>> = vs
                        .iter()
                        .filter(|v| !disjoint(&key_ty(v, f), &lits))
                        .cloned()
                        .collect();
                    assert_eq!(hit(&u, f, &set), rule, "hit {f} {set:?} {what}");
                    let rule: Vec<Arc<Rec>> = vs
                        .iter()
                        .filter(|v| {
                            v.fields
                                .get(f)
                                .is_some_and(|x| !x.optional && fits(&x.ty, &lits) == Some(false))
                        })
                        .cloned()
                        .collect();
                    assert_eq!(all_of(&u, f, &set), rule, "all {f} {set:?} {what}");
                }
                // The disjoint test, both ways.
                let probe = tag_probe(&set, g.next(3) == 0, g.next(2) == 0);
                let rule = vs
                    .iter()
                    .all(|v| disjoint(&Ty::rec(v.as_ref().clone()), &probe));
                assert_eq!(disjoint(&u, &probe), rule, "disjoint {set:?} {what}");
                assert_eq!(disjoint(&probe, &u), rule, "disjoint {set:?} {what}");
                // Without, from which the next step goes on.
                let x = tag_probe(&set, false, g.next(3) != 0);
                let kept: Vec<Arc<Rec>> = vs
                    .iter()
                    .filter(|v| {
                        let t = Ty {
                            map: Some(Arc::clone(v)),
                            ..Ty::default()
                        };
                        fits(&t, &x) != Some(false)
                    })
                    .cloned()
                    .collect();
                let rule = if kept.len() == vs.len() {
                    u.clone()
                } else {
                    u.with_variants_within(kept, None)
                };
                let w = without(&u, &x);
                assert_same(&w, &rule, &format!("without {set:?} {what}"));
                u = w;
            }
        }
        // The cases the test is for came up.
        assert!(narrowed > 1000, "{narrowed}");
        assert!(retagged > 20, "{retagged}");
    }

    /// Unite of two unions of simple records, which tests a variant only
    /// with those of its hash (issue #767), gives what Unite gives when it
    /// tests every pair; and a union of simple records united one record at
    /// a time is the union made at once.
    #[test]
    fn unite_of_simple_records_keeps_the_rule() {
        let by_rule = |a: &Ty, b: &Ty| {
            UNITE_BY_RULE.with(|c| c.set(true));
            let r = unite(a, b);
            UNITE_BY_RULE.with(|c| c.set(false));
            r
        };
        let mut g = Gen(47);
        for round in 0..400 {
            let n = 2 + g.next(10);
            let recs: Vec<Arc<Rec>> = (0..n)
                .map(|i| Arc::new(simple_variant(&mut g, i, n)))
                .collect();
            // Two unions that share some variants, by identity or by value.
            let mut pick = || -> Vec<Arc<Rec>> {
                let mut out = Vec::new();
                for r in &recs {
                    match g.next(4) {
                        0 => out.push(r.clone()),
                        1 => out.push(Arc::new(r.as_ref().clone())),
                        _ => {}
                    }
                }
                out
            };
            let (xa, xb) = (pick(), pick());
            let (Some(a), Some(b)) = (Ty::of_variants(xa), Ty::of_variants(xb)) else {
                continue;
            };
            assert_eq!(
                unite(&a, &b),
                by_rule(&a, &b),
                "{round}: {} {}",
                print(&a),
                print(&b)
            );
            assert_eq!(unite(&b, &a), by_rule(&b, &a), "{round}");
            // One record at a time.
            let ts: Vec<Ty> = recs.iter().map(|r| Ty::rec(r.as_ref().clone())).collect();
            let mut acc = Some(ts[0].clone());
            for (i, t) in ts.iter().enumerate().skip(1) {
                let Some(x) = acc else {
                    break;
                };
                let rule = by_rule(&x, t);
                acc = unite(&x, t);
                assert_eq!(acc, rule, "{round} one at a time {i}");
            }
        }
    }

    /// A stop in the middle of a fast path for unions leaves nothing that a
    /// later check reads: no union kept once the check has ended, no answer
    /// kept in a record that the stop cut short, and the same results after
    /// it, at each place a stop can come.
    #[test]
    fn a_stop_in_a_union_fast_path_leaves_nothing() {
        use crate::check::clock::stop_after;
        let mut g = Gen(53);
        let n = 64;
        let recs: Vec<Arc<Rec>> = (0..n)
            .map(|i| Arc::new(simple_variant(&mut g, i, n)))
            .collect();
        let u = Ty::of_variants(recs).unwrap();
        let vs = u.variant_arcs();
        let set = some_tags(&mut g, &u);
        let x = tag_probe(&set, false, true);
        let rule = {
            let kept: Vec<Arc<Rec>> = vs
                .iter()
                .filter(|v| {
                    let t = Ty {
                        map: Some(Arc::clone(v)),
                        ..Ty::default()
                    };
                    fits(&t, &x) != Some(false)
                })
                .cloned()
                .collect();
            u.with_variants_within(kept, None)
        };
        let half: Vec<Arc<Rec>> = vs.iter().step_by(2).cloned().collect();
        let narrowed = u.with_variants_within(half.clone(), None);
        for k in (1..400).step_by(7).chain([1000, 3000, 10_000]) {
            {
                let _s = scope();
                let _c = stop_after(k);
                let _ = without(&u, &x);
                let _ = hit(&u, "tag", &set);
                let _ = u.with_variants_within(half.clone(), Some(&u));
                let _ = disjoint(&u, &x);
            }
            assert_eq!(fold::kept_count(), 0, "{k}");
            for v in &vs {
                if let Some(s) = v.cache.simple.get() {
                    let fresh = Rec {
                        cache: Default::default(),
                        ..v.as_ref().clone()
                    };
                    assert_eq!(*s, simple_rec(&fresh), "{k}");
                }
            }
            let _s = scope();
            assert_same(&without(&u, &x), &rule, &format!("after a stop at {k}"));
            let again = u.with_variants_within(half.clone(), Some(&u));
            assert_same(&again, &narrowed, &format!("after a stop at {k}"));
        }
    }

    /// The comparison of records that the trees of `fold` make, which tests
    /// the check clock (20.8), says what `==` says: of records alike but
    /// not shared, of records that differ in one part, and of records of
    /// two shapes. A stop in a comparison of many fields ends it.
    #[test]
    fn the_metered_comparison_of_records_is_equality() {
        use crate::check::clock::stop_after;
        let make = |seed: u64| {
            let mut g = Gen(seed);
            let r = rand_rec(&mut g, 2, Some((seed % 5) as usize));
            let mut r = enrich(&mut g, r);
            if g.next(4) == 0 {
                let vs = vec![
                    Arc::new(simple_variant(&mut g, 0, 2)),
                    Arc::new(simple_variant(&mut g, 1, 2)),
                ];
                let u = Ty::of_variants(vs).unwrap_or_else(Ty::int);
                let optional = g.next(2) == 0;
                r.fields.insert(
                    "u".into(),
                    Field {
                        ty: u,
                        optional,
                        doc: Default::default(),
                    },
                );
            }
            r
        };
        let change = |g: &mut Gen, r: &Rec| {
            let mut r = r.clone();
            let keys: Vec<String> = r.fields.keys().cloned().collect();
            let key = (!keys.is_empty()).then(|| keys[g.next(keys.len())].clone());
            match (g.next(6), key) {
                (0, _) => r.closable = !r.closable,
                (1, Some(k)) => {
                    let mut f = r.fields.get(&k).unwrap().clone();
                    f.optional = !f.optional;
                    r.fields.insert(k, f);
                }
                (2, Some(k)) => {
                    let mut f = r.fields.get(&k).unwrap().clone();
                    f.ty = rand_ty(g, 1);
                    r.fields.insert(k, f);
                }
                (3, Some(k)) => {
                    let mut f = r.fields.get(&k).unwrap().clone();
                    f.doc = Doc(Some(Arc::from("another")));
                    r.fields.insert(k, f);
                }
                (4, _) => r.rest = [Ty::never(), Ty::any(), Ty::int()][g.next(3)].clone(),
                _ => {
                    r.fields.insert(
                        "zz".into(),
                        Field {
                            ty: Ty::int(),
                            optional: false,
                            doc: Default::default(),
                        },
                    );
                }
            }
            r
        };
        let (mut equal, mut unequal) = (0, 0);
        for seed in 0..800u64 {
            let a = make(seed);
            let b = make(seed);
            let c = make(seed + 1000);
            let d = change(&mut Gen(seed ^ 0x5eed), &a);
            for (x, y) in [(&a, &b), (&a, &c), (&a, &d), (&d, &b), (&c, &d)] {
                assert_eq!(fold::same_rec(x, y), Some(x == y), "seed {seed}");
                assert_eq!(fold::same_rec(y, x), Some(x == y), "seed {seed}");
                if x == y {
                    equal += 1;
                } else {
                    unequal += 1;
                }
            }
        }
        assert!(equal > 800 && unequal > 1600, "{equal} {unequal}");
        let wide = || {
            let fields: BTreeMap<String, Field> = (0..2048)
                .map(|i| {
                    let f = Field {
                        ty: Ty::lits(["x", "y"].into_iter()),
                        optional: false,
                        doc: Default::default(),
                    };
                    (format!("k{i}"), f)
                })
                .collect();
            Rec::new(fields, Ty::never())
        };
        let (x, y) = (wide(), wide());
        assert_eq!(fold::same_rec(&x, &y), Some(true));
        let _c = stop_after(1000);
        assert_eq!(fold::same_rec(&x, &y), None);
    }

    /// A stop in the last Join of `flat_scalar`, which has no test after
    /// it, still ends it before the fields are built (review of #766).
    #[test]
    fn a_stop_in_the_last_join_ends_the_flat() {
        use crate::check::clock::stop_after;
        let field = |ty: Ty| Field {
            ty,
            optional: false,
            doc: Default::default(),
        };
        let mut first = BTreeMap::new();
        for i in 0..10 {
            first.insert(format!("k{i}"), field(Ty::int()));
        }
        first.insert("zz".to_string(), field(Ty::int()));
        let mut recs = vec![Arc::new(Rec::new(first, Ty::never()))];
        for i in 0..299 {
            let mut f = BTreeMap::new();
            f.insert("zz".to_string(), field(Ty::lit(&format!("s{i}"))));
            recs.push(Arc::new(Rec::new(f, Ty::never())));
        }
        assert_eq!(flat_scalar(&recs, None).unwrap().fields.len(), 11);
        // About 330 ticks come before the Join of the 300 types of `zz`.
        let _c = stop_after(450);
        assert!(flat_scalar(&recs, None).unwrap().fields.is_empty());
    }
}
