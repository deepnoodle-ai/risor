//! The library entries (`04-library.md` 5): the 56 of Core and those of
//! the packages F6, F7, F13 and F17.
//!
//! Every call goes through the same steps (4.4): the argument tests of 2.6,
//! taken from the entry's signature in `suite/library.json` (the receiver
//! first, then each argument left to right, a kind before a whole number:
//! `04-library.md` 2.2); the call's step; then the entry's own order. Every failure an
//! entry raises has the span of the whole call (2.6 item 6). Each entry does
//! work of at most a constant times what it charges: the searches are the
//! platform's linear ones (`str::find`, `str::split`, which are two-way
//! searches), the sort is a stable merge sort, and joins and repeats build
//! their result once.

use super::{fail, kind_p, value_p, Arg, Fail, Run, R};
use crate::casemap;
use crate::library::{records, Record};
use crate::messages::json_string;
use crate::number::{self, from_text, NumErr};
use crate::source::Range;
use crate::types::text::{Bound, ParamType, Type};
use crate::value::{is_whole, release, weight, weight_upto, Kind, MapVal, Str, Value, ValueInner};
use std::cmp::Ordering;
use std::collections::{HashMap, HashSet};
use std::rc::Rc;

/// The strings of a parameter type that is a literal set and nothing else
/// (F7 6.2).
fn literal_set(t: &Type) -> Option<Vec<&str>> {
    match t {
        Type::Lit(s) => Some(vec![s.as_str()]),
        Type::Union(alts) => alts
            .iter()
            .map(|a| match a {
                Type::Lit(s) => Some(s.as_str()),
                _ => None,
            })
            .collect(),
        _ => None,
    }
}

/// The formulas each entry implements: name, receiver, steps, units. A unit
/// test holds them equal to `suite/library.json`.
pub const FORMULAS: [(&str, Option<Kind>, &str, &str); 82] = [
    ("walk", None, "2*k", "1 + k"),
    ("math.pow", None, "200", "0"),
    ("math.exp", None, "200", "0"),
    ("math.log", None, "200", "0"),
    ("math.log10", None, "200", "0"),
    ("math.sin", None, "200", "0"),
    ("math.cos", None, "200", "0"),
    ("math.tan", None, "200", "0"),
    ("math.asin", None, "200", "0"),
    ("math.acos", None, "200", "0"),
    ("math.atan", None, "200", "0"),
    ("math.atan2", None, "200", "0"),
    ("minBy", Some(Kind::List), "2*n + sz(keys)", "0"),
    ("maxBy", Some(Kind::List), "2*n + sz(keys)", "0"),
    ("uniqueBy", Some(Kind::List), "2*n + sz(keys)", "1 + k"),
    ("indexBy", Some(Kind::List), "2*n + sz(keys)", "1 + 2*n"),
    ("countBy", Some(Kind::List), "2*n + sz(keys)", "1 + 2*g"),
    (
        "mapValues",
        Some(Kind::Map),
        "2*n + L*(n + sz(keys))",
        "1 + 2*n",
    ),
    (
        "json.stringify",
        None,
        "walk(x) + sz(result)",
        "1 + sz(result)",
    ),
    ("json.parse", None, "8*sz(s) + c", "u"),
    ("time.parse", None, "sz(s)", "0"),
    ("time.format", None, "sz(result)", "1 + sz(result)"),
    ("time.duration", None, "sz(s)", "0"),
    ("math.sqrt", None, "0", "0"),
    (
        "base64.encode",
        None,
        "sz(s) + sz(result)",
        "1 + sz(result)",
    ),
    ("base64.decode", None, "sz(s)", "1 + sz(result)"),
    ("len", None, "sz(x)", "0"),
    (
        "string",
        None,
        "x is string ? 0 : walk(x) + sz(result)",
        "x is string ? 0 : 1 + sz(result)",
    ),
    ("int", None, "sz(x)", "0"),
    ("float", None, "sz(x)", "0"),
    ("bool", None, "0", "0"),
    ("type", None, "0", "0"),
    ("fail", None, "0", "0"),
    ("abs", None, "0", "0"),
    ("floor", None, "0", "0"),
    ("ceil", None, "0", "0"),
    ("round", None, "0", "0"),
    ("min", None, "len(arguments) - 1 + sz(arguments)", "0"),
    ("max", None, "len(arguments) - 1 + sz(arguments)", "0"),
    ("range", None, "k", "1 + k"),
    ("fixed", None, "0", "1"),
    ("toUpperCase", Some(Kind::String), "sz(s)", "1 + sz(s)"),
    ("toLowerCase", Some(Kind::String), "sz(s)", "1 + sz(s)"),
    ("trim", Some(Kind::String), "sz(s)", "1 + sz(result)"),
    (
        "removePrefix",
        Some(Kind::String),
        "sz(s)",
        "1 + sz(result)",
    ),
    (
        "removeSuffix",
        Some(Kind::String),
        "sz(s)",
        "1 + sz(result)",
    ),
    ("startsWith", Some(Kind::String), "sz(prefix)", "0"),
    ("endsWith", Some(Kind::String), "sz(suffix)", "0"),
    ("split", Some(Kind::String), "sz(s) + p", "1 + 2*p + sz(s)"),
    (
        "replaceAll",
        Some(Kind::String),
        "sz(s) + sz(result)",
        "1 + sz(result)",
    ),
    ("slice", Some(Kind::String), "sz(s)", "1 + sz(result)"),
    ("repeat", Some(Kind::String), "sz(result)", "1 + sz(result)"),
    (
        "padStart",
        Some(Kind::String),
        "sz(result)",
        "1 + sz(result)",
    ),
    ("padEnd", Some(Kind::String), "sz(result)", "1 + sz(result)"),
    ("indexOf", Some(Kind::String), "sz(s)", "0"),
    ("filter", Some(Kind::List), "2*n", "1 + k"),
    ("map", Some(Kind::List), "2*n", "1 + n"),
    ("flatMap", Some(Kind::List), "2*n + k", "1 + k"),
    ("some", Some(Kind::List), "2*v", "0"),
    ("every", Some(Kind::List), "2*v", "0"),
    ("find", Some(Kind::List), "2*v", "0"),
    ("count", Some(Kind::List), "2*n", "0"),
    ("reduce", Some(Kind::List), "2*n", "0"),
    ("sum", Some(Kind::List), "n", "0"),
    ("min", Some(Kind::List), "n + sz(elements)", "0"),
    ("max", Some(Kind::List), "n + sz(elements)", "0"),
    (
        "sort",
        Some(Kind::List),
        "n + L*(n + sz(elements))",
        "1 + n",
    ),
    (
        "sortBy",
        Some(Kind::List),
        "2*n + L*(n + sz(keys))",
        "1 + n",
    ),
    ("groupBy", Some(Kind::List), "2*n + sz(keys)", "1 + 3*g + n"),
    ("toMap", Some(Kind::List), "n + sz(keys)", "1 + 2*n"),
    ("unique", Some(Kind::List), "n + sz(elements)", "1 + k"),
    ("flat", Some(Kind::List), "n + k", "1 + k"),
    ("reverse", Some(Kind::List), "n", "1 + n"),
    ("first", Some(Kind::List), "0", "0"),
    ("last", Some(Kind::List), "0", "0"),
    ("slice", Some(Kind::List), "k", "1 + k"),
    ("join", Some(Kind::List), "n + sz(result)", "1 + sz(result)"),
    ("findIndex", Some(Kind::List), "2*v", "0"),
    ("indexOf", Some(Kind::List), "e", "0"),
    ("keys", Some(Kind::Map), "n + L*(n + sz(keys))", "1 + n"),
    ("values", Some(Kind::Map), "n + L*(n + sz(keys))", "1 + n"),
    (
        "entries",
        Some(Kind::Map),
        "n + L*(n + sz(keys))",
        "1 + 6*n",
    ),
];

/// The entries that `Run::list_each` runs.
#[derive(Clone, Copy, PartialEq)]
enum Each {
    FlatMap,
    Some,
    Every,
    Find,
    FindIndex,
    Count,
    GroupBy,
    SortBy,
}

/// What `Run::list_each` keeps of its results.
struct Gathered<'h> {
    out: Vec<Value<'h>>,
    keys: Vec<Value<'h>>,
    counted: usize,
}

/// `filter`'s element `e`, kept when the result `r` is truthy.
#[cfg_attr(debug_assertions, inline)]
#[cfg_attr(not(debug_assertions), inline(always))]
fn keep_if<'h>(out: &mut Vec<Value<'h>>, e: Value<'h>, r: Value<'h>) {
    if r.truthy() {
        out.push(e)
    } else {
        release(e)
    }
    release(r)
}

/// White space (3.9): exactly 25 code points.
pub fn is_space(c: char) -> bool {
    matches!(c,
        '\u{9}'..='\u{d}' | ' ' | '\u{a0}' | '\u{1680}' | '\u{2000}'..='\u{200a}'
        | '\u{2028}' | '\u{2029}' | '\u{202f}' | '\u{205f}' | '\u{3000}' | '\u{feff}')
}

/// The text of an optional string argument, read where it is.
fn text<'a>(v: &'a Option<Value<'_>>) -> &'a str {
    v.as_ref().and_then(|v| v.as_str()).unwrap_or_default()
}

/// A string an entry made, with the weight its charge found.
fn made<'h>(s: &str, w: u128) -> Value<'h> {
    Value(ValueInner::Str(Str::weighed(s, u64::try_from(w).ok())))
}

/// Append `count` copies of `chunk` into `buf` (already reserved) by doubling.
fn push_repeated(buf: &mut Vec<u8>, chunk: &[u8], count: u64) {
    if count == 0 || chunk.is_empty() {
        return;
    }
    let start = buf.len();
    buf.extend_from_slice(chunk);
    let mut done = 1u64;
    while done < count {
        let add = done.min(count - done);
        let end = start + (add as usize) * chunk.len();
        buf.extend_from_within(start..end);
        done += add;
    }
}

/// Whether a value fits a parameter type by kind (2.6 item 3), and whether
/// the fit asks for a whole number.
fn fits(t: &Type, v: &Value<'_>, bounds: &[(char, Bound)]) -> (bool, bool) {
    let k = v.kind();
    match t {
        Type::Any => (true, false),
        Type::Null => (k == Kind::Null, false),
        Type::Bool => (k == Kind::Bool, false),
        Type::Int => (k == Kind::Number, true),
        Type::Float => (k == Kind::Number, false),
        Type::String | Type::Lit(_) => (k == Kind::String, false),
        Type::List(_) => (k == Kind::List, false),
        Type::MapOf(_) | Type::Record(_) => (k == Kind::Map, false),
        Type::Name(_) => (k == Kind::Opaque, false),
        Type::Never => (false, false),
        Type::Var(c) => match bounds.iter().find(|(b, _)| b == c).map(|(_, b)| *b) {
            Some(Bound::Number) => (k == Kind::Number, false),
            Some(Bound::Ordered) => (matches!(k, Kind::Number | Kind::String), false),
            None => (true, false),
        },
        Type::Union(alts) => {
            let mut whole = true;
            let mut ok = false;
            for a in alts {
                let (f, w) = fits(a, v, bounds);
                if f {
                    ok = true;
                    whole &= w;
                }
            }
            (ok, ok && whole)
        }
    }
}

/// The test of one argument (2.6 item 3), read once from its parameter's
/// type.
enum ArgTest {
    /// `any`, or a type variable with no bound.
    None,
    /// A callback parameter: an argument there that is a value fails
    /// (`04-library.md` 2.6 item 3, F17 5.5 item 3). Only a call of a
    /// function by name can reach the test with one: a method's shape test
    /// comes first (2.2).
    Callback,
    /// The kinds the parameter takes, as bits by `Kind`, and those of them
    /// for which it asks a whole number.
    Kinds { allowed: u8, whole: u8 },
    /// A parameter bound `ordered`.
    Ordered,
    /// A literal set (F7 6.2).
    Literals(Box<[Box<str>]>),
}

/// The tests of a record's arguments, by parameter.
struct Plan {
    params: Vec<ArgTest>,
    /// The last parameter is a rest parameter: it tests every later
    /// argument.
    rest: bool,
    /// For a method of a list, the function that runs it.
    list: ListEntry,
}

/// The function that runs a method of a list (`Run::lib_method`), read
/// once from the record's name.
#[derive(Clone, Copy, PartialEq)]
enum ListEntry {
    Map,
    Filter,
    Each(Each),
    Reduce,
    Plain,
}

fn list_entry(name: &str) -> ListEntry {
    match name {
        "map" => ListEntry::Map,
        "filter" => ListEntry::Filter,
        "flatMap" => ListEntry::Each(Each::FlatMap),
        "some" => ListEntry::Each(Each::Some),
        "every" => ListEntry::Each(Each::Every),
        "find" => ListEntry::Each(Each::Find),
        "findIndex" => ListEntry::Each(Each::FindIndex),
        "count" => ListEntry::Each(Each::Count),
        "groupBy" => ListEntry::Each(Each::GroupBy),
        "sortBy" => ListEntry::Each(Each::SortBy),
        "reduce" => ListEntry::Reduce,
        _ => ListEntry::Plain,
    }
}

fn plans() -> &'static [Plan] {
    static P: std::sync::OnceLock<Vec<Plan>> = std::sync::OnceLock::new();
    P.get_or_init(|| records().iter().map(plan).collect())
}

/// The plan of a record, from its signature, as `fits` reads a type.
fn plan(rec: &Record) -> Plan {
    let sig = &rec.sig;
    let kinds = [
        Kind::Null,
        Kind::Bool,
        Kind::Number,
        Kind::String,
        Kind::List,
        Kind::Map,
        Kind::Opaque,
    ];
    let params = sig
        .params
        .iter()
        .map(|p| {
            let ParamType::Type(t) = &p.ty else {
                return ArgTest::Callback;
            };
            let t = match (t, p.rest) {
                (Type::List(e), true) => e.as_ref(),
                (t, _) => t,
            };
            if let Type::Var(c) = t {
                if sig.bounds.contains(&(*c, Bound::Ordered)) {
                    return ArgTest::Ordered;
                }
            }
            if let Some(set) = literal_set(t) {
                return ArgTest::Literals(set.into_iter().map(Box::from).collect());
            }
            let (mut allowed, mut whole) = (0u8, 0u8);
            for k in kinds {
                let probe = match k {
                    Kind::Null => Value(ValueInner::Null),
                    Kind::Bool => Value(ValueInner::Bool(false)),
                    Kind::Number => Value(ValueInner::Num(0.5)),
                    Kind::String => Value(ValueInner::Str(Str::Lent(""))),
                    Kind::List => Value::list(Vec::new()),
                    Kind::Map => Value(ValueInner::Map(Rc::new(MapVal(Vec::new())))),
                    Kind::Opaque => Value(ValueInner::Opaque(Rc::new(
                        crate::host::OpaqueRef::new("", ()),
                    ))),
                };
                let (ok, w) = fits(t, &probe, &sig.bounds);
                if ok {
                    allowed |= 1 << k as u8;
                    if w {
                        whole |= 1 << k as u8;
                    }
                }
            }
            if allowed == 0x7f && whole == 0 {
                ArgTest::None
            } else {
                ArgTest::Kinds { allowed, whole }
            }
        })
        .collect();
    Plan {
        params,
        rest: sig.params.last().is_some_and(|p| p.rest),
        list: list_entry(&rec.name),
    }
}

/// The distinct strings of a sequence, each numbered in order of first
/// appearance. Few distinct keys are the common case, and are found by a
/// scan with no hashing; past [`Distinct::SCAN`] keys, a hash map.
struct Distinct<'a> {
    keys: Vec<&'a str>,
    map: Option<HashMap<&'a str, usize>>,
}

impl<'a> Distinct<'a> {
    const SCAN: usize = 16;

    fn new() -> Distinct<'a> {
        Distinct {
            keys: Vec::new(),
            map: None,
        }
    }

    /// The number of `k`, and whether it is new.
    #[inline]
    fn index(&mut self, k: &'a str) -> (usize, bool) {
        if let Some(m) = &mut self.map {
            let n = m.len();
            return match m.entry(k) {
                std::collections::hash_map::Entry::Occupied(e) => (*e.get(), false),
                std::collections::hash_map::Entry::Vacant(e) => {
                    e.insert(n);
                    self.keys.push(k);
                    (n, true)
                }
            };
        }
        if let Some(i) = self.keys.iter().position(|x| *x == k) {
            return (i, false);
        }
        let n = self.keys.len();
        self.keys.push(k);
        if self.keys.len() > Self::SCAN {
            self.map = Some(self.keys.iter().enumerate().map(|(i, k)| (*k, i)).collect());
        }
        (n, true)
    }
}

/// The ordered test of 3.6 over values in order: the index and kind of the
/// first value that is neither a number nor a string, or not of the first
/// value's kind.
fn ordered<'a, 'h: 'a>(vals: impl Iterator<Item = &'a Value<'h>>) -> Result<(), (usize, Kind)> {
    let mut first = None;
    for (i, v) in vals.enumerate() {
        let k = v.kind();
        if !matches!(k, Kind::Number | Kind::String) || first.is_some_and(|f| f != k) {
            return Err((i, k));
        }
        first.get_or_insert(k);
    }
    Ok(())
}

/// The order of two values of one ordered kind (3.6).
fn cmp(a: &Value<'_>, b: &Value<'_>) -> Ordering {
    match (a, b) {
        (Value(ValueInner::Num(x)), Value(ValueInner::Num(y))) => {
            x.partial_cmp(y).unwrap_or(Ordering::Equal)
        }
        (Value(ValueInner::Str(x)), Value(ValueInner::Str(y))) => x.as_str().cmp(y.as_str()),
        _ => Ordering::Equal,
    }
}

/// The resolved start and end of a slice against a length (3.10 item 4).
fn positions(start: f64, end: Option<f64>, len: usize) -> (usize, usize) {
    let len_f = len as f64;
    let resolve = |p: f64| {
        let p = if p < 0.0 { p + len_f } else { p };
        p.clamp(0.0, len_f) as usize
    };
    let s = resolve(start);
    let e = end.map_or(len, resolve);
    (s, e.max(s))
}

/// The text of `x` rounded to `digits` places, half away from zero, from the
/// exact value of the double (5.2.8). `|x|` is below 1e21.
fn fixed_text(x: f64, digits: u32) -> String {
    let bits = x.abs().to_bits();
    let exp = ((bits >> 52) & 0x7ff) as i32;
    let frac = bits & ((1u64 << 52) - 1);
    let (m, e) = if exp == 0 {
        (frac as u128, -1074)
    } else {
        ((frac | (1 << 52)) as u128, exp - 1075)
    };
    // The digits of the rounded value times 10^digits, as text.
    let q = if e >= 0 {
        let mut t = (m << e).to_string();
        if m == 0 {
            t = "0".into();
        }
        t.push_str(&"0".repeat(digits as usize));
        t
    } else {
        let k = (-e) as u32;
        let n = m * 10u128.pow(digits);
        let q = if k >= 127 {
            0
        } else {
            let q = n >> k;
            let rem = n & ((1u128 << k) - 1);
            if rem >= 1u128 << (k - 1) {
                q + 1
            } else {
                q
            }
        };
        q.to_string()
    };
    let d = digits as usize;
    let q = format!("{q:0>width$}", width = d + 1);
    let zero = q.bytes().all(|b| b == b'0');
    let (int, fr) = q.split_at(q.len() - d);
    let mut out = String::new();
    if x < 0.0 && !zero {
        out.push('-');
    }
    out.push_str(int);
    if d > 0 {
        out.push('.');
        out.push_str(fr);
    }
    out
}

impl<'h> Run<'h> {
    fn val(&self, args: &[Arg<'h>], i: usize) -> Option<Value<'h>> {
        match args.get(i) {
            Some(Arg::Val(v)) => Some(v.dup()),
            _ => None,
        }
    }

    fn lam(&self, args: &[Arg<'h>], i: usize, span: Range) -> R<'h, super::Fun> {
        match args.get(i) {
            Some(Arg::Lam(f)) => Ok(*f),
            _ => Err(self.internal(span)),
        }
    }

    fn unordered(&self, name: &str, k: Kind, span: Range) -> Box<Fail<'h>> {
        fail(
            "wrong-kind",
            "unordered",
            span,
            vec![("name", name.to_string()), ("kind", k.name().to_string())],
        )
    }

    fn element(&self, name: &str, v: &Value<'h>, span: Range) -> Box<Fail<'h>> {
        fail(
            "wrong-kind",
            "element",
            span,
            vec![("name", name.to_string()), ("kind", kind_p(v))],
        )
    }

    pub(super) fn entry_range(&self, name: &str, span: Range) -> Box<Fail<'h>> {
        fail(
            "number-range",
            "entry",
            span,
            vec![("name", name.to_string())],
        )
    }

    /// The two steps of an element (`02-evaluation.md` 5.6), then the
    /// element `i` of `recv`, read, for a call of a lambda.
    #[cfg_attr(debug_assertions, inline)]
    #[cfg_attr(not(debug_assertions), inline(always))]
    fn next_element(&mut self, recv: &Value<'h>, i: usize, span: Range) -> R<'h, Value<'h>> {
        self.charge(2)?;
        self.read(recv.elem(i), span)
    }

    /// A failed element scan charges 1 step for each element tested, the
    /// failing one included (4.5), then raises its failure.
    fn scan_failed(&mut self, tested: usize, f: Box<Fail<'h>>) -> R<'h, Value<'h>> {
        self.charge(tested as u64)?;
        Err(f)
    }

    /// The tests of 2.6 against the record's signature: kinds, and whole
    /// numbers for `int`, each argument left to right (`04-library.md` 2.2). For a
    /// parameter bound `ordered` every failure of kind is `unordered` (`04-library.md` 2.2).
    /// The tests are read from the record's plan ([`plan`]), built once.
    #[inline]
    fn arg_tests(&self, idx: usize, args: &[Arg<'h>], span: Range) -> R<'h, ()> {
        let plan = &plans()[idx];
        let mut ordered_first: Option<Kind> = None;
        for (i, a) in args.iter().enumerate() {
            let Arg::Val(v) = a else { continue };
            let test = match plan.params.get(i) {
                Some(t) => t,
                None if plan.rest => match plan.params.last() {
                    Some(t) => t,
                    None => continue,
                },
                None => continue,
            };
            match test {
                ArgTest::None => {}
                ArgTest::Callback => return Err(self.arg_kind(idx, v, span)),
                ArgTest::Kinds { allowed, whole } => {
                    let k = 1u8 << v.kind() as u8;
                    if allowed & k == 0 {
                        return Err(self.arg_kind(idx, v, span));
                    }
                    if whole & k != 0 {
                        if let Value(ValueInner::Num(n)) = v {
                            if !is_whole(*n) {
                                return Err(fail(
                                    "wrong-kind",
                                    "whole",
                                    span,
                                    vec![("found", value_p(v))],
                                ));
                            }
                        }
                    }
                }
                ArgTest::Ordered => {
                    let k = v.kind();
                    if !matches!(k, Kind::Number | Kind::String)
                        || ordered_first.is_some_and(|f| f != k)
                    {
                        return Err(self.unordered(&records()[idx].name, k, span));
                    }
                    ordered_first.get_or_insert(k);
                }
                // F7 6.2: a parameter whose type is a literal set.
                ArgTest::Literals(set) => {
                    let ok = matches!(v, Value(ValueInner::Str(x)) if set.iter().any(|s| &**s == x.as_str()));
                    if !ok {
                        return Err(fail(
                            "wrong-kind",
                            "order",
                            span,
                            vec![("name", records()[idx].name.clone()), ("found", value_p(v))],
                        ));
                    }
                }
            }
        }
        Ok(())
    }

    #[cold]
    #[inline(never)]
    fn arg_kind(&self, idx: usize, v: &Value<'h>, span: Range) -> Box<Fail<'h>> {
        fail(
            "wrong-kind",
            "argument",
            span,
            vec![("name", records()[idx].name.clone()), ("kind", kind_p(v))],
        )
    }

    /// A call of a library function, after its arguments. `measure` is the
    /// call's depth measure (`02-evaluation.md` 8.4 item 3), for an entry
    /// that calls a lambda.
    pub(super) fn lib_function(
        &mut self,
        idx: usize,
        args: &[Arg<'h>],
        span: Range,
        measure: u32,
    ) -> R<'h, Value<'h>> {
        let rec = &records()[idx];
        let name = rec.name.as_str();
        self.arg_tests(idx, args, span)?;
        self.charge(1)?;
        if name == "walk" {
            return self.lib_walk(args, span, measure);
        }
        let x = self.val(args, 0).unwrap_or(Value(ValueInner::Null));
        let num = |v: &Value<'h>| match v {
            Value(ValueInner::Num(n)) => *n,
            _ => 0.0,
        };
        match name {
            "len" => {
                let n = match &x {
                    Value(ValueInner::Str(s)) => {
                        self.charge(self.str_size(s))?;
                        s.as_str().chars().count()
                    }
                    _ => x.len().unwrap_or(0),
                };
                Ok(Value(ValueInner::Num(n as f64)))
            }
            "string" => {
                if let Value(ValueInner::Str(_)) = x {
                    return Ok(x);
                }
                let mut out = super::Rendering::new(String::new());
                self.render(&x, &mut out, true, span)?;
                let w = out.weight();
                self.charge(w / 64)?;
                self.alloc(1 + w / 64)?;
                let s = self.rendered(out, |r, o| r.render(&x, o, true, span))?;
                Ok(Value::str_w(&s, w))
            }
            "int" | "float" => {
                let n = match &x {
                    Value(ValueInner::Str(s)) => {
                        self.charge(self.str_size(s))?;
                        let text = s.as_str().trim_matches(is_space);
                        let p = |form: &'static str| {
                            fail(
                                "invalid-argument",
                                form,
                                span,
                                vec![("text", json_string(s.as_str()))],
                            )
                        };
                        match from_text(text) {
                            None => return Err(p("not-a-number")),
                            Some(Err(())) => return Err(p("not-finite")),
                            Some(Ok(n)) => n,
                        }
                    }
                    v => num(v),
                };
                if name == "float" {
                    return Ok(Value(ValueInner::Num(n)));
                }
                let t = n.trunc();
                if !is_whole(t) {
                    return Err(self.entry_range(name, span));
                }
                Ok(Value(ValueInner::Num(if t == 0.0 { 0.0 } else { t })))
            }
            "bool" => Ok(Value(ValueInner::Bool(x.truthy()))),
            "type" => Ok(Value(ValueInner::Str(Str::Lent(x.kind().name())))),
            "fail" => {
                let mut f = fail("failed", "default", span, vec![]);
                f.text = Some(x.as_str().unwrap_or_default().to_string());
                f.data = Some(self.val(args, 1).unwrap_or(Value(ValueInner::Null)));
                Err(f)
            }
            "abs" => Ok(Value(ValueInner::Num(number::neg(-num(&x)).abs()))),
            "floor" | "ceil" | "round" => {
                let n = num(&x);
                let r = match name {
                    "floor" => n.floor(),
                    "ceil" => n.ceil(),
                    // Half away from zero, of the exact value.
                    _ => n.round(),
                };
                if !is_whole(r) {
                    return Err(self.entry_range(name, span));
                }
                Ok(Value(ValueInner::Num(if r == 0.0 { 0.0 } else { r })))
            }
            "min" | "max" => {
                let vals: Vec<Value<'h>> =
                    (0..args.len()).filter_map(|i| self.val(args, i)).collect();
                let s = self.sz_all(vals.iter().filter_map(|v| v.as_text()));
                self.charge(vals.len() as u64 - 1 + s)?;
                let want = if name == "min" {
                    Ordering::Less
                } else {
                    Ordering::Greater
                };
                let mut best = vals[0].clone();
                for v in &vals[1..] {
                    if cmp(v, &best) == want {
                        best = v.clone();
                    }
                }
                Ok(best)
            }
            "range" => {
                let (a, b) = match self.val(args, 1) {
                    Some(b) => (num(&x), num(&b)),
                    None => (0.0, num(&x)),
                };
                let k: u64 = if b > a {
                    ((b as i64 as i128) - (a as i64 as i128)) as u64
                } else {
                    0
                };
                self.charge(k)?;
                self.alloc(k.saturating_add(1))?;
                let Ok(cap) = usize::try_from(k) else {
                    return Err(self.internal(span));
                };
                let mut out = Vec::new();
                if out.try_reserve_exact(cap).is_err() {
                    return Err(self.internal(span));
                }
                for i in 0..k {
                    out.push(Value(ValueInner::Num(a + i as f64)));
                }
                Ok(Value::list(out))
            }
            "fixed" => {
                let d = num(&self.val(args, 1).unwrap_or(Value(ValueInner::Null)));
                if !(0.0..=20.0).contains(&d) {
                    return Err(fail(
                        "invalid-argument",
                        "bad-digits",
                        span,
                        vec![("digits", number::to_text(d))],
                    ));
                }
                let xv = num(&x);
                if xv.abs() >= 1e21 {
                    return Err(fail(
                        "invalid-argument",
                        "too-large",
                        span,
                        vec![("x", number::to_text(xv))],
                    ));
                }
                self.alloc(1)?;
                Ok(Value::str(fixed_text(xv, d as u32)))
            }
            // F13 3: the value test, the 200 steps, then the result.
            n if n.starts_with("math.") && n != "math.sqrt" => {
                let a: Vec<f64> = (0..args.len())
                    .map(|i| self.val(args, i).map_or(0.0, |v| num(&v)))
                    .collect();
                if crate::math::not_real(n, &a) {
                    return Err(fail(
                        "invalid-argument",
                        "not-real",
                        span,
                        vec![("name", n.to_string())],
                    ));
                }
                self.charge(200)?;
                let r = crate::math::eval(n, &a);
                if !r.is_finite() {
                    return Err(self.entry_range(n, span));
                }
                Ok(Value(ValueInner::Num(r)))
            }
            // F6: an entry of an opt-in group.
            n if n.contains('.') => self.group_entry(n, x, span),
            _ => Err(self.internal(span)),
        }
    }

    /// A library method: the argument tests, the call's step, then the
    /// entry.
    ///
    /// Stack: each entry is a function of its own. The frame of an entry
    /// that calls a lambda is live while the lambda runs, so it holds only
    /// its loop; what an entry does after the loop, and every entry that
    /// calls no lambda, is out of line (`DESIGN.md`, Stack).
    pub(super) fn lib_method(
        &mut self,
        idx: usize,
        recv: Value<'h>,
        args: &[Arg<'h>],
        span: Range,
        measure: u32,
    ) -> R<'h, Value<'h>> {
        let rec = &records()[idx];
        self.arg_tests(idx, args, span)?;
        self.charge(1)?;
        let name = rec.name.as_str();
        let recv = &recv;
        match rec.receiver {
            Some(Kind::String) => self.string_method(rec, recv, args, span),
            Some(Kind::Map) if name == "mapValues" => self.map_values(recv, args, span, measure),
            Some(Kind::Map) => self.map_method(rec, recv, span),
            _ if rec.queries => self.query_method(rec, recv, args, span, measure),
            _ => match plans()[idx].list {
                ListEntry::Map => self.list_map(name, recv, args, span, measure),
                ListEntry::Filter => self.list_filter(name, recv, args, span, measure),
                ListEntry::Each(op) => self.list_each(op, name, recv, args, span, measure),
                ListEntry::Reduce => self.list_reduce(name, recv, args, span, measure),
                ListEntry::Plain => self.list_plain(name, recv, args, span),
            },
        }
    }

    #[inline(never)]
    fn string_method(
        &mut self,
        rec: &Record,
        recv: &Value<'h>,
        args: &[Arg<'h>],
        span: Range,
    ) -> R<'h, Value<'h>> {
        // Nothing is copied before it is charged: the receiver and the
        // arguments are read where they are. The receiver's weight is found
        // only by an entry whose charge holds it, and from the weight kept
        // with it when it has one (`Run::weigh`).
        let s = recv.as_str().unwrap_or_default();
        let text_s = match recv {
            Value(ValueInner::Str(t)) => Some(t),
            _ => None,
        };
        let w_s = |run: &Self| text_s.map_or(0, |t| run.weigh(t));
        let sz_s = |run: &Self| text_s.map_or(0, |t| run.str_size(t));
        let a0 = self.val(args, 0);
        let a1 = self.val(args, 1);
        let num = |v: &Option<Value<'h>>| match v {
            Some(Value(ValueInner::Num(n))) => Some(*n),
            _ => None,
        };
        // Steps, units, then the result, for an entry that charges by
        // `sz(s)` and `1 + sz(result)`.
        let by_s = |run: &mut Self, result: &str| -> R<'h, Value<'h>> {
            run.charge(sz_s(run))?;
            // Fewer than 64 bytes have size 0, found with no scan.
            let w = (result.len() >= 64).then(|| weight(result));
            run.alloc(1 + w.map_or(0, |w| w / 64))?;
            Ok(Value(ValueInner::Str(Str::weighed(result, w))))
        };
        match rec.name.as_str() {
            "toUpperCase" | "toLowerCase" => {
                // The result has the receiver's weight, found where the
                // size needs it.
                let w = (s.len() >= 64).then(|| w_s(self));
                let sz = w.map_or(0, |w| w / 64);
                self.charge(sz)?;
                self.alloc(1 + sz)?;
                let r = if rec.name == "toUpperCase" {
                    casemap::upper(s)
                } else {
                    casemap::lower(s)
                };
                Ok(Value(ValueInner::Str(Str::weighed(&r, w))))
            }
            "trim" => by_s(self, s.trim_matches(is_space)),
            "removePrefix" => by_s(self, s.strip_prefix(text(&a0)).unwrap_or(s)),
            "removeSuffix" => by_s(self, s.strip_suffix(text(&a0)).unwrap_or(s)),
            "startsWith" | "endsWith" => {
                let p = text(&a0);
                // The lengths answer first when the prefix is the longer.
                let r = p.len() <= s.len()
                    && if rec.name == "startsWith" {
                        s.starts_with(p)
                    } else {
                        s.ends_with(p)
                    };
                // The charge is the argument's size alone.
                self.charge(a0.as_ref().map_or(0, |v| self.value_size(v)))?;
                Ok(Value(ValueInner::Bool(r)))
            }
            "split" => {
                let sep = text(&a0);
                // A separator longer than the text is answered
                // from the lengths.
                let p = if sep.is_empty() {
                    s.chars().count()
                } else if sep.len() > s.len() {
                    1
                } else {
                    s.matches(sep).count() + 1
                };
                let sz_s = sz_s(self);
                self.charge(sz_s + p as u64)?;
                self.alloc(1 + 2 * p as u64 + sz_s)?;
                let parts: Vec<Value<'h>> = if sep.is_empty() {
                    s.chars().map(|c| Value::str(c.to_string())).collect()
                } else if sep.len() > s.len() {
                    vec![Value::str(s.to_string())]
                } else {
                    s.split(sep).map(|t| Value::str(t.to_string())).collect()
                };
                Ok(Value::list(parts))
            }
            "replaceAll" => {
                let old = text(&a0);
                let new = text(&a1);
                if old.is_empty() {
                    return Err(fail("invalid-argument", "empty-search", span, vec![]));
                }
                let c = if old.len() > s.len() {
                    0
                } else {
                    s.matches(old).count()
                } as u128;
                // `new` and `old` are measured only when they are used.
                let ws = w_s(self);
                let (wn, wo) = if c == 0 {
                    (0, 0)
                } else {
                    (weight(new) as u128, weight(old) as u128)
                };
                let w = (ws as u128 + c * wn).saturating_sub(c * wo);
                let sz_r = (w / 64).min(u64::MAX as u128) as u64;
                // `ws` holds the charge of `sz(s)`: past the steps that
                // remain, the charge fails, and when it passes `w` is the
                // result's weight.
                self.charge((ws / 64).saturating_add(sz_r))?;
                self.alloc(sz_r.saturating_add(1))?;
                Ok(if c == 0 {
                    made(s, w)
                } else {
                    made(&s.replace(old, new), w)
                })
            }
            "indexOf" => {
                self.charge(sz_s(self))?;
                let t = text(&a0);
                // A text longer than the receiver is answered from the
                // lengths. `str::find` is linear.
                let at = if t.len() > s.len() { None } else { s.find(t) };
                Ok(match at {
                    Some(b) => Value(ValueInner::Num(s[..b].chars().count() as f64)),
                    None => Value(ValueInner::Null),
                })
            }
            "slice" => {
                // Charge receiver steps before scanning or slicing.
                self.charge(sz_s(self))?;
                let n = s.chars().count();
                let (a, b) = positions(num(&a0).unwrap_or(0.0), num(&a1), n);
                let slice = if a >= b {
                    ""
                } else {
                    let mut start_byte = s.len();
                    let mut end_byte = s.len();
                    for (ci, (bi, _)) in s.char_indices().enumerate() {
                        if ci == a {
                            start_byte = bi;
                        }
                        if ci == b {
                            end_byte = bi;
                            break;
                        }
                    }
                    &s[start_byte..end_byte]
                };
                let w = (slice.len() >= 64).then(|| {
                    let cap = self.m.limits.allocation.map_or(u64::MAX, |l| {
                        l.saturating_sub(self.m.units).saturating_mul(64)
                    });
                    weight_upto(slice, cap)
                });
                self.alloc(1 + w.map_or(0, |w| w / 64))?;
                Ok(Value(ValueInner::Str(Str::weighed(slice, w))))
            }
            "repeat" => {
                let count = num(&a0).unwrap_or(0.0);
                if count < 0.0 {
                    return Err(fail(
                        "invalid-argument",
                        "negative-count",
                        span,
                        vec![("count", number::to_text(count))],
                    ));
                }
                let count_u64 = count as u64;
                // The receiver is measured only when the count uses it.
                let w = if count_u64 == 0 {
                    0
                } else {
                    count_u64 as u128 * w_s(self) as u128
                };
                let sz_r = (w / 64).min(u64::MAX as u128) as u64;
                self.charge(sz_r)?;
                self.alloc(sz_r.saturating_add(1))?;
                if s.is_empty() || count_u64 == 0 {
                    return Ok(made("", 0));
                }
                let Some(total_bytes) = (s.len() as u128)
                    .checked_mul(count_u64 as u128)
                    .and_then(|b| usize::try_from(b).ok())
                else {
                    return Err(self.internal(span));
                };
                let mut buf = Vec::new();
                if buf.try_reserve_exact(total_bytes).is_err() {
                    return Err(self.internal(span));
                }
                push_repeated(&mut buf, s.as_bytes(), count_u64);
                let r = String::from_utf8(buf).expect("repeated UTF-8 string");
                Ok(made(&r, w))
            }
            "padStart" | "padEnd" => {
                let length = num(&a0).unwrap_or(0.0);
                let fill = match &a1 {
                    Some(_) => text(&a1),
                    None => " ",
                };
                let n = s.chars().count() as u64;
                let missing: u64 = if fill.is_empty() || length <= n as f64 {
                    0
                } else {
                    (length as u64).saturating_sub(n)
                };
                // Read at most `missing` code points of `fill` without
                // allocating (02-evaluation.md 6.2 item 3).
                let mut fill_cps = 0u64;
                let mut fill_w = 0u128;
                let mut prefix_bytes = fill.len();
                for (bi, ch) in fill.char_indices() {
                    if fill_cps == missing {
                        prefix_bytes = bi;
                        break;
                    }
                    fill_cps += 1;
                    fill_w += if ch as u32 > 0xFFFF { 2 } else { 1 };
                }
                let (copies, rem_bytes, rem_w) = if fill_cps == missing {
                    (0u64, prefix_bytes, fill_w)
                } else {
                    let rem_cps = missing % fill_cps;
                    let mut rb = 0usize;
                    let mut rw = 0u128;
                    for (ci, (bi, ch)) in fill.char_indices().enumerate() {
                        if ci as u64 == rem_cps {
                            rb = bi;
                            break;
                        }
                        rw += if ch as u32 > 0xFFFF { 2 } else { 1 };
                        rb = bi + ch.len_utf8();
                    }
                    (missing / fill_cps, rb, rw)
                };
                let w = (w_s(self) as u128)
                    .saturating_add((copies as u128).saturating_mul(fill_w))
                    .saturating_add(rem_w);
                let sz_r = (w / 64).min(u64::MAX as u128) as u64;
                self.charge(sz_r)?;
                self.alloc(sz_r.saturating_add(1))?;
                let Some(total_bytes) = (copies as u128)
                    .checked_mul(fill.len() as u128)
                    .and_then(|b| b.checked_add(rem_bytes as u128))
                    .and_then(|b| b.checked_add(s.len() as u128))
                    .and_then(|b| usize::try_from(b).ok())
                else {
                    return Err(self.internal(span));
                };
                let mut buf = Vec::new();
                if buf.try_reserve_exact(total_bytes).is_err() {
                    return Err(self.internal(span));
                }
                if rec.name == "padStart" {
                    push_repeated(&mut buf, fill.as_bytes(), copies);
                    buf.extend_from_slice(&fill.as_bytes()[..rem_bytes]);
                    buf.extend_from_slice(s.as_bytes());
                } else {
                    buf.extend_from_slice(s.as_bytes());
                    push_repeated(&mut buf, fill.as_bytes(), copies);
                    buf.extend_from_slice(&fill.as_bytes()[..rem_bytes]);
                }
                let r = String::from_utf8(buf).expect("padded UTF-8 string");
                Ok(made(&r, w))
            }
            _ => Err(self.internal(span)),
        }
    }

    /// F7 6.9: `mapValues`. The key order is charged first; then each
    /// entry, in key order: 2 steps, then `f(value, key)`.
    #[inline(never)]
    fn map_values(
        &mut self,
        recv: &Value<'h>,
        args: &[Arg<'h>],
        span: Range,
        measure: u32,
    ) -> R<'h, Value<'h>> {
        let es = self.entries_in_order(recv)?;
        let f = self.lam(args, 0, span)?;
        let f = self.callback(f);
        let mut out = Vec::with_capacity(es.len().min(256));
        for (i, (k, v)) in es.into_iter().enumerate() {
            self.charge(2)?;
            let v = self.read(v, span)?;
            let r = self.call2(
                &f,
                "mapValues",
                i,
                v,
                Value(ValueInner::Str(k.clone())),
                measure,
                span,
            )?;
            out.push((k, r));
        }
        self.alloc(1 + 2 * out.len() as u64)?;
        Ok(Value(ValueInner::Map(Rc::new(MapVal(out)))))
    }

    /// The entries of a map in key order, the order charged.
    #[inline(never)]
    fn entries_in_order(&mut self, m: &Value<'h>) -> R<'h, Vec<(Str<'h>, Value<'h>)>> {
        let es = m.entries();
        let n = es.len() as u64;
        self.charge(self.order_cost(n, es.iter().map(|(k, _)| k)))?;
        Ok(es)
    }

    /// F7 6.4 to 6.8: `minBy`, `maxBy`, `uniqueBy`, `indexBy`, `countBy`:
    /// the loop of calls, then the result (`query_result`).
    #[inline(never)]
    fn query_method(
        &mut self,
        rec: &Record,
        recv: &Value<'h>,
        args: &[Arg<'h>],
        span: Range,
        measure: u32,
    ) -> R<'h, Value<'h>> {
        let name = rec.name.as_str();
        let n = recv.len().unwrap_or(0);
        let f = self.lam(args, 0, span)?;
        let f = self.callback(f);
        let mut elems: Vec<Value<'h>> = Vec::with_capacity(n);
        let mut keys: Vec<Value<'h>> = Vec::with_capacity(n);
        let string_keys = matches!(name, "indexBy" | "countBy");
        for i in 0..n {
            let e = self.next_element(recv, i, span)?;
            let k = self.call2(
                &f,
                name,
                i,
                e.dup(),
                Value(ValueInner::Num(i as f64)),
                measure,
                span,
            )?;
            if string_keys && k.kind() != Kind::String {
                return Err(self.result_kind(name, &k, span));
            }
            elems.push(e);
            keys.push(k);
        }
        self.query_result(name, n, elems, keys, span)
    }

    /// The end of a query entry: the keys' test and charge, then the
    /// entry's result.
    #[inline(never)]
    fn query_result(
        &mut self,
        name: &str,
        n: usize,
        elems: Vec<Value<'h>>,
        keys: Vec<Value<'h>>,
        span: Range,
    ) -> R<'h, Value<'h>> {
        let string_keys = matches!(name, "indexBy" | "countBy");
        if !string_keys {
            if let Err((_, k)) = ordered(keys.iter()) {
                return Err(self.unordered(name, k, span));
            }
        }
        self.charge(self.sz_all(keys.iter().filter_map(|k| k.as_text())))?;
        match name {
            "minBy" | "maxBy" => {
                let want = if name == "minBy" {
                    Ordering::Less
                } else {
                    Ordering::Greater
                };
                let mut best: Option<usize> = None;
                for i in 0..n {
                    match best {
                        None => best = Some(i),
                        Some(b) if cmp(&keys[i], &keys[b]) == want => best = Some(i),
                        _ => {}
                    }
                }
                Ok(best.map_or(Value(ValueInner::Null), |b| elems[b].clone()))
            }
            "uniqueBy" => {
                // Numbers are equal by value, strings by code point.
                let mut seen_n: HashSet<u64> = HashSet::new();
                let mut seen_s = Distinct::new();
                let mut out = Vec::new();
                for (e, k) in elems.into_iter().zip(keys.iter()) {
                    let new = match k {
                        Value(ValueInner::Num(x)) => {
                            seen_n.insert(if *x == 0.0 { 0 } else { x.to_bits() })
                        }
                        Value(ValueInner::Str(x)) => seen_s.index(x.as_str()).1,
                        _ => seen_s.index("").1,
                    };
                    if new {
                        out.push(e);
                    }
                }
                self.alloc(1 + out.len() as u64)?;
                Ok(Value::list(out))
            }
            "indexBy" => {
                self.alloc(1 + 2 * n as u64)?;
                let es: Vec<(Str<'h>, Value<'h>)> = keys
                    .into_iter()
                    .zip(elems)
                    .filter_map(|(k, e)| match k {
                        Value(ValueInner::Str(s)) => Some((s, e)),
                        _ => None,
                    })
                    .collect();
                Ok(Value(ValueInner::Map(Rc::new(MapVal::from_written(es)))))
            }
            _ => {
                // countBy
                let mut seen = Distinct::new();
                let mut counts: Vec<(Str<'h>, u64)> = Vec::new();
                for k in &keys {
                    if let Value(ValueInner::Str(s)) = k {
                        let (i, new) = seen.index(s.as_str());
                        if new {
                            counts.push((s.clone(), 0));
                        }
                        counts[i].1 += 1;
                    }
                }
                let g = counts.len() as u64;
                self.alloc(1 + 2 * g)?;
                let es: Vec<(Str<'h>, Value<'h>)> = counts
                    .into_iter()
                    .map(|(s, c)| (s, Value(ValueInner::Num(c as f64))))
                    .collect();
                Ok(Value(ValueInner::Map(Rc::new(MapVal::from_written(es)))))
            }
        }
    }

    #[inline(never)]
    fn map_method(&mut self, rec: &Record, recv: &Value<'h>, _span: Range) -> R<'h, Value<'h>> {
        let es = recv.entries();
        let n = es.len() as u64;
        self.charge(n + self.order_cost(n, es.iter().map(|(k, _)| k)))?;
        match rec.name.as_str() {
            "keys" => {
                self.alloc(1 + n)?;
                Ok(Value::list(
                    es.into_iter()
                        .map(|(k, _)| Value(ValueInner::Str(k)))
                        .collect(),
                ))
            }
            "values" => {
                self.alloc(1 + n)?;
                Ok(Value::list(es.into_iter().map(|(_, v)| v).collect()))
            }
            _ => {
                self.alloc(1 + 6 * n)?;
                Ok(Value::list(
                    es.into_iter()
                        .map(|(k, v)| {
                            Value(ValueInner::Map(Rc::new(MapVal(vec![
                                (Str::Lent("key"), Value(ValueInner::Str(k))),
                                (Str::Lent("value"), v),
                            ]))))
                        })
                        .collect(),
                ))
            }
        }
    }

    /// `map`: for each element, 2 steps, then the call.
    #[inline(never)]
    fn list_map(
        &mut self,
        name: &str,
        recv: &Value<'h>,
        args: &[Arg<'h>],
        span: Range,
        measure: u32,
    ) -> R<'h, Value<'h>> {
        let n = recv.len().unwrap_or(0);
        let f = self.lam(args, 0, span)?;
        let f = self.callback(f);
        let mut out: Vec<Value<'h>> = Vec::with_capacity(n.min(256));
        for i in 0..n {
            let e = self.next_element(recv, i, span)?;
            out.push(self.call2(
                &f,
                name,
                i,
                e,
                Value(ValueInner::Num(i as f64)),
                measure,
                span,
            )?);
        }
        self.alloc(1 + out.len() as u64)?;
        Ok(Value::list(out))
    }

    /// F17 5: `walk(root, children)`, the nodes in pre-order. The place of
    /// the walk is a stack of its own, one entry for each list of children
    /// entered: the list and the position of its next element. No level of
    /// the walk recurses natively (5.3), so a walk at the depth limit needs
    /// no more host stack than a walk of one node. The stack has at most one
    /// entry for each depth the depth test lets through.
    ///
    /// Each node: 2 steps; a child is read as a host value; the depth test
    /// of the call of `children` with its depth added to the measure (5.4);
    /// the call; the test of its result. Then `1 + k` units, and the list.
    #[inline(never)]
    fn lib_walk(&mut self, args: &[Arg<'h>], span: Range, measure: u32) -> R<'h, Value<'h>> {
        const NAME: &str = "walk";
        let root = self.val(args, 0).unwrap_or(Value(ValueInner::Null));
        let f = self.lam(args, 1, span)?;
        let f = self.callback(f);
        let mut out: Vec<Value<'h>> = Vec::new();
        let mut stack: Vec<(Value<'h>, usize)> = Vec::new();
        let mut next = Some(root);
        loop {
            let node = match next.take() {
                // The root was read where its argument was evaluated.
                Some(root) => {
                    self.charge(2)?;
                    root
                }
                None => {
                    // The next element of the innermost list that has one.
                    let Some((list, pos)) = stack.last_mut() else {
                        break;
                    };
                    if *pos >= list.len().unwrap_or(0) {
                        if let Some((list, _)) = stack.pop() {
                            release(list);
                        }
                        continue;
                    }
                    // The 2 steps come first: a host list is not asked
                    // for a child the run cannot pay for (5.2 item 5).
                    self.charge(2)?;
                    let e = list.elem(*pos);
                    *pos += 1;
                    self.read(e, span)?
                }
            };
            // The depth of a node is the number of lists entered above it.
            let depth = stack.len();
            let index = out.len();
            out.push(node.dup());
            let d = depth as u32;
            let r = self.call2(
                &f,
                NAME,
                index,
                node,
                Value(ValueInner::Num(depth as f64)),
                measure + d,
                span,
            )?;
            match r.kind() {
                Kind::Null => {}
                Kind::List => stack.push((r, 0)),
                _ => return Err(self.result_kind(NAME, &r, span)),
            }
        }
        self.alloc(1 + out.len() as u64)?;
        Ok(Value::list(out))
    }

    /// `filter`: as `map`, keeping the elements whose result is truthy.
    #[inline(never)]
    fn list_filter(
        &mut self,
        name: &str,
        recv: &Value<'h>,
        args: &[Arg<'h>],
        span: Range,
        measure: u32,
    ) -> R<'h, Value<'h>> {
        let n = recv.len().unwrap_or(0);
        let f = self.lam(args, 0, span)?;
        let f = self.callback(f);
        let mut out: Vec<Value<'h>> = Vec::new();
        for i in 0..n {
            let e = self.next_element(recv, i, span)?;
            let r = self.call2(
                &f,
                name,
                i,
                e.dup(),
                Value(ValueInner::Num(i as f64)),
                measure,
                span,
            )?;
            keep_if(&mut out, e, r);
        }
        self.alloc(1 + out.len() as u64)?;
        Ok(Value::list(out))
    }

    /// `flatMap`, `some`, `every`, `find`, `count`, `sortBy` and `groupBy`:
    /// the loop of calls (`each_result` takes each result), then the
    /// entry's result (`each_done`).
    #[inline(never)]
    fn list_each(
        &mut self,
        op: Each,
        name: &str,
        recv: &Value<'h>,
        args: &[Arg<'h>],
        span: Range,
        measure: u32,
    ) -> R<'h, Value<'h>> {
        let n = recv.len().unwrap_or(0);
        let f = self.lam(args, 0, span)?;
        let mut g = Gathered {
            out: Vec::new(),
            keys: Vec::new(),
            counted: 0,
        };
        let f = self.callback(f);
        // The element is kept only where the result uses it.
        let keep = matches!(op, Each::Find | Each::GroupBy | Each::SortBy);
        for i in 0..n {
            let mut e = self.next_element(recv, i, span)?;
            let arg = if keep {
                e.dup()
            } else {
                std::mem::replace(&mut e, Value(ValueInner::Null))
            };
            let r = self.call2(
                &f,
                name,
                i,
                arg,
                Value(ValueInner::Num(i as f64)),
                measure,
                span,
            )?;
            if let Some(v) = self.each_result(op, name, r, e, &mut g, span)? {
                return Ok(v);
            }
        }
        self.each_done(op, name, n, g, args, span)
    }

    /// The result `r` of the call for element `e` in `list_each`: kept, or
    /// the entry's result when it is known now.
    #[inline(never)]
    fn each_result(
        &mut self,
        op: Each,
        name: &str,
        r: Value<'h>,
        e: Value<'h>,
        g: &mut Gathered<'h>,
        span: Range,
    ) -> R<'h, Option<Value<'h>>> {
        match op {
            Each::FlatMap => {
                if r.kind() != Kind::List {
                    return Err(self.result_kind(name, &r, span));
                }
                // Keep the inner list and count total elements with checked
                // arithmetic; charge steps and allocation units before
                // flattening (02-evaluation.md 6.2 item 3).
                g.counted = g
                    .counted
                    .checked_add(r.len().unwrap_or(0))
                    .ok_or_else(|| self.limit(super::ALLOCATION_EXCEEDED, None))?;
                g.out.push(r);
            }
            Each::Some if r.truthy() => return Ok(Some(Value(ValueInner::Bool(true)))),
            Each::Every if !r.truthy() => return Ok(Some(Value(ValueInner::Bool(false)))),
            Each::Find if r.truthy() => return Ok(Some(e)),
            // `counted` is the index of the element: one more for each miss.
            Each::FindIndex if r.truthy() => {
                return Ok(Some(Value(ValueInner::Num(g.counted as f64))))
            }
            Each::FindIndex => {
                g.counted += 1;
                release(r);
                release(e)
            }
            Each::Count => {
                g.counted += r.truthy() as usize;
                release(r)
            }
            Each::Some | Each::Every | Each::Find => {
                release(r);
                release(e)
            }
            Each::GroupBy => {
                if r.kind() != Kind::String {
                    return Err(self.result_kind(name, &r, span));
                }
                g.keys.push(r);
                g.out.push(e);
            }
            Each::SortBy => {
                g.keys.push(r);
                g.out.push(e);
            }
        }
        Ok(None)
    }

    /// The end of `list_each`, after the last element.
    #[inline(never)]
    fn each_done(
        &mut self,
        op: Each,
        name: &str,
        n: usize,
        g: Gathered<'h>,
        args: &[Arg<'h>],
        span: Range,
    ) -> R<'h, Value<'h>> {
        match op {
            Each::FlatMap => {
                let k = g.counted as u64;
                self.charge(k)?;
                let units = k
                    .checked_add(1)
                    .ok_or_else(|| self.limit(super::ALLOCATION_EXCEEDED, None))?;
                self.alloc(units)?;
                let mut flat = Vec::with_capacity(g.counted);
                for inner in g.out {
                    for j in 0..inner.len().unwrap_or(0) {
                        flat.push(inner.elem(j));
                    }
                    release(inner);
                }
                Ok(Value::list(flat))
            }
            Each::Some => Ok(Value(ValueInner::Bool(false))),
            Each::Every => Ok(Value(ValueInner::Bool(true))),
            Each::Find | Each::FindIndex => Ok(Value(ValueInner::Null)),
            Each::Count => Ok(Value(ValueInner::Num(g.counted as f64))),
            Each::SortBy => self.sorted_by_keys(name, n, g.keys, g.out, args, span),
            Each::GroupBy => self.grouped_by_keys(n, g.keys, g.out),
        }
    }

    /// The result of a callback that is not of the kind the entry needs.
    #[cold]
    #[inline(never)]
    fn result_kind(&self, name: &str, r: &Value<'h>, span: Range) -> Box<Fail<'h>> {
        fail(
            "wrong-kind",
            "result",
            span,
            vec![("name", name.to_string()), ("kind", kind_p(r))],
        )
    }

    /// The end of `sortBy`: the keys' test and charge, then the elements in
    /// the order of their keys.
    #[inline(never)]
    fn sorted_by_keys(
        &mut self,
        name: &str,
        n: usize,
        keys: Vec<Value<'h>>,
        out: Vec<Value<'h>>,
        args: &[Arg<'h>],
        span: Range,
    ) -> R<'h, Value<'h>> {
        if let Err((_, k)) = ordered(keys.iter()) {
            return Err(self.unordered(name, k, span));
        }
        let nn = n as u64;
        self.charge(self.order_cost(nn, keys.iter().filter_map(|k| k.as_text())))?;
        self.alloc(1 + nn)?;
        let mut idx: Vec<usize> = (0..n).collect();
        // F7 6.3: `"desc"` is a stable sort in descending
        // order of the keys.
        let desc =
            matches!(self.val(args, 1), Some(Value(ValueInner::Str(d))) if d.as_str() == "desc");
        if desc {
            idx.sort_by(|&a, &b| cmp(&keys[b], &keys[a]));
        } else {
            idx.sort_by(|&a, &b| cmp(&keys[a], &keys[b]));
        }
        Ok(Value::list(idx.into_iter().map(|i| out[i].dup()).collect()))
    }

    /// The end of `groupBy`: the elements in groups by key.
    #[inline(never)]
    fn grouped_by_keys(
        &mut self,
        n: usize,
        keys: Vec<Value<'h>>,
        out: Vec<Value<'h>>,
    ) -> R<'h, Value<'h>> {
        self.charge(self.sz_all(keys.iter().filter_map(|k| k.as_text())))?;
        let mut seen = Distinct::new();
        let mut groups: Vec<(Str<'h>, Vec<Value<'h>>)> = Vec::new();
        for (k, e) in keys.iter().zip(out.iter()) {
            let Value(ValueInner::Str(ks)) = k else {
                continue;
            };
            let (i, new) = seen.index(ks.as_str());
            if new {
                groups.push((ks.clone(), Vec::new()));
            }
            groups[i].1.push(e.dup());
        }
        let g = groups.len() as u64;
        self.alloc(1 + 3 * g + n as u64)?;
        let es: Vec<(Str<'h>, Value<'h>)> = groups
            .into_iter()
            .map(|(k, list)| (k, Value::list(list)))
            .collect();
        Ok(Value(ValueInner::Map(Rc::new(MapVal::from_written(es)))))
    }

    /// `reduce`: for each element, 2 steps, then the call with the
    /// accumulator.
    #[inline(never)]
    fn list_reduce(
        &mut self,
        name: &str,
        recv: &Value<'h>,
        args: &[Arg<'h>],
        span: Range,
        measure: u32,
    ) -> R<'h, Value<'h>> {
        let n = recv.len().unwrap_or(0);
        let f = self.lam(args, 0, span)?;
        let f = self.callback(f);
        let mut acc = self.val(args, 1).unwrap_or(Value(ValueInner::Null));
        for i in 0..n {
            let e = self.next_element(recv, i, span)?;
            acc = self.call3(
                &f,
                name,
                i,
                [acc, e, Value(ValueInner::Num(i as f64))],
                measure,
                span,
            )?;
        }
        Ok(acc)
    }

    /// The methods of a list that call no lambda.
    #[inline(never)]
    fn list_plain(
        &mut self,
        name: &str,
        recv: &Value<'h>,
        args: &[Arg<'h>],
        span: Range,
    ) -> R<'h, Value<'h>> {
        let n = recv.len().unwrap_or(0);
        match name {
            "sum" => {
                let mut xs = Vec::with_capacity(n);
                for i in 0..n {
                    let e = self.read(recv.elem(i), span)?;
                    match e {
                        Value(ValueInner::Num(x)) => xs.push(x),
                        other => {
                            let f = self.element(name, &other, span);
                            return self.scan_failed(i + 1, f);
                        }
                    }
                }
                self.charge(n as u64)?;
                let mut t = 0.0;
                for x in xs {
                    t = match number::add(t, x) {
                        Ok(v) => v,
                        Err(NumErr::Range | NumErr::DivZero) => {
                            return Err(self.entry_range(name, span))
                        }
                    };
                }
                Ok(Value(ValueInner::Num(t)))
            }
            "min" | "max" | "sort" | "unique" => {
                let xs = self.ordered_scan(name, recv, span)?;
                let nn = n as u64;
                let strs = || xs.iter().filter_map(|v| v.as_text());
                match name {
                    "min" | "max" => {
                        self.charge(nn + self.sz_all(strs()))?;
                        let want = if name == "min" {
                            Ordering::Less
                        } else {
                            Ordering::Greater
                        };
                        let mut best: Option<Value<'h>> = None;
                        for v in xs {
                            if best.as_ref().is_none_or(|b| cmp(&v, b) == want) {
                                best = Some(v);
                            }
                        }
                        Ok(best.unwrap_or(Value(ValueInner::Null)))
                    }
                    "sort" => {
                        self.charge(nn + self.order_cost(nn, strs()))?;
                        self.alloc(1 + nn)?;
                        let mut xs = xs;
                        xs.sort_by(cmp);
                        Ok(Value::list(xs))
                    }
                    _ => {
                        self.charge(nn + self.sz_all(strs()))?;
                        let mut seen_n: HashSet<u64> = HashSet::new();
                        let mut seen_s = Distinct::new();
                        let keep: Vec<bool> = xs
                            .iter()
                            .map(|v| match v {
                                Value(ValueInner::Num(x)) => {
                                    seen_n.insert(if *x == 0.0 { 0 } else { x.to_bits() })
                                }
                                Value(ValueInner::Str(t)) => seen_s.index(t.as_str()).1,
                                _ => false,
                            })
                            .collect();
                        drop(seen_s);
                        let out: Vec<Value<'h>> = xs
                            .into_iter()
                            .zip(keep)
                            .filter_map(|(v, k)| k.then_some(v))
                            .collect();
                        self.alloc(1 + out.len() as u64)?;
                        Ok(Value::list(out))
                    }
                }
            }
            "toMap" => {
                let mut es: Vec<(Str<'h>, Value<'h>)> = Vec::with_capacity(n.min(256));
                for i in 0..n {
                    let e = self.read(recv.elem(i), span)?;
                    if e.kind() != Kind::Map {
                        let f = self.element(name, &e, span);
                        return self.scan_failed(i + 1, f);
                    }
                    let missing = |f: &str| {
                        fail(
                            "missing-field",
                            "field",
                            span,
                            vec![("name", f.to_string())],
                        )
                    };
                    let Some(k) = e.field("key") else {
                        return self.scan_failed(i + 1, missing("key"));
                    };
                    let k = self.read(k, span)?;
                    let Value(ValueInner::Str(ks)) = k else {
                        let f = fail("wrong-kind", "key", span, vec![("found", value_p(&k))]);
                        return self.scan_failed(i + 1, f);
                    };
                    let Some(v) = e.field("value") else {
                        return self.scan_failed(i + 1, missing("value"));
                    };
                    es.push((ks, v));
                }
                let s = self.sz_all(es.iter().map(|(k, _)| k));
                self.charge(n as u64 + s)?;
                self.alloc(1 + 2 * n as u64)?;
                Ok(Value(ValueInner::Map(Rc::new(MapVal::from_written(es)))))
            }
            "flat" => {
                let mut k = 0usize;
                for i in 0..n {
                    let e = self.read(recv.elem(i), span)?;
                    if e.kind() != Kind::List {
                        let f = self.element(name, &e, span);
                        return self.scan_failed(i + 1, f);
                    }
                    k += e.len().unwrap_or(0);
                }
                self.charge((n + k) as u64)?;
                self.alloc(1 + k as u64)?;
                let mut out = Vec::with_capacity(k);
                for i in 0..n {
                    let e = recv.elem(i);
                    for j in 0..e.len().unwrap_or(0) {
                        out.push(e.elem(j));
                    }
                }
                Ok(Value::list(out))
            }
            "indexOf" => {
                // Each comparison charges as `x in xs` does (`e`).
                let x = self.val(args, 0).unwrap_or(Value(ValueInner::Null));
                for i in 0..n {
                    let e = self.read(recv.elem(i), span)?;
                    if self.in_elem(&x, &e, span)? {
                        return Ok(Value(ValueInner::Num(i as f64)));
                    }
                }
                Ok(Value(ValueInner::Null))
            }
            "reverse" => {
                self.charge(n as u64)?;
                self.alloc(1 + n as u64)?;
                Ok(Value::list((0..n).rev().map(|i| recv.elem(i)).collect()))
            }
            "first" | "last" => {
                if n == 0 {
                    return Ok(Value(ValueInner::Null));
                }
                let i = if name == "first" { 0 } else { n - 1 };
                self.read(recv.elem(i), span)
            }
            "slice" => {
                let num = |v: Option<Value<'h>>| match v {
                    Some(Value(ValueInner::Num(x))) => Some(x),
                    _ => None,
                };
                let (a, b) = positions(
                    num(self.val(args, 0)).unwrap_or(0.0),
                    num(self.val(args, 1)),
                    n,
                );
                let k = (b - a) as u64;
                self.charge(k)?;
                self.alloc(1 + k)?;
                Ok(Value::list((a..b).map(|i| recv.elem(i)).collect()))
            }
            "join" => {
                let sep = self
                    .val(args, 0)
                    .and_then(|v| v.as_str().map(String::from))
                    .unwrap_or_default();
                let mut parts: Vec<Str<'h>> = Vec::with_capacity(n.min(256));
                for i in 0..n {
                    let e = self.read(recv.elem(i), span)?;
                    match e {
                        Value(ValueInner::Str(s)) => parts.push(s),
                        other => {
                            let f = self.element(name, &other, span);
                            return self.scan_failed(i + 1, f);
                        }
                    }
                }
                // The parts' weights stop past the steps that remain, where
                // the charge fails; when it passes, `w` is the result's.
                let w: u128 = self.weigh_all(parts.iter()) as u128
                    + (n.saturating_sub(1) as u128) * weight(&sep) as u128;
                let sz_r = (w / 64).min(u64::MAX as u128) as u64;
                self.charge((n as u64).saturating_add(sz_r))?;
                self.alloc(sz_r.saturating_add(1))?;
                let bytes: usize = parts.iter().map(|p| p.as_str().len()).sum::<usize>()
                    + n.saturating_sub(1) * sep.len();
                let mut out = String::with_capacity(bytes);
                for (i, p) in parts.iter().enumerate() {
                    if i > 0 {
                        out.push_str(&sep);
                    }
                    out.push_str(p.as_str());
                }
                Ok(made(&out, w))
            }
            _ => Err(self.internal(span)),
        }
    }

    /// The elements of a list under the ordered test of 3.6, each read as it
    /// is tested. A failed test charges by 4.5, then fails.
    fn ordered_scan(&mut self, name: &str, recv: &Value<'h>, span: Range) -> R<'h, Vec<Value<'h>>> {
        let n = recv.len().unwrap_or(0);
        let mut xs: Vec<Value<'h>> = Vec::with_capacity(n.min(256));
        let mut first: Option<Kind> = None;
        for i in 0..n {
            let e = self.read(recv.elem(i), span)?;
            let k = e.kind();
            if !matches!(k, Kind::Number | Kind::String) || first.is_some_and(|f| f != k) {
                let f = self.unordered(name, k, span);
                self.charge(i as u64 + 1)?;
                return Err(f);
            }
            first.get_or_insert(k);
            xs.push(e);
        }
        Ok(xs)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_formulas_are_the_records() {
        let recs = records();
        // 56 of Core, 8 of F6, 6 of F7, 11 of F13 and `walk` of F17
        // (`f17-recursion.md` 1.3).
        assert_eq!(recs.len(), 82);
        let core = recs.iter().filter(|r| r.group.is_none()).count();
        assert_eq!(core, 63);
        let functions = recs
            .iter()
            .filter(|r| r.group.is_none() && r.receiver.is_none())
            .count();
        assert_eq!(functions, 16);
        for r in recs {
            let f = FORMULAS
                .iter()
                .find(|(n, k, _, _)| *n == r.name && *k == r.receiver)
                .unwrap_or_else(|| panic!("no entry for {}", r.name));
            assert_eq!(
                (f.2, f.3),
                (r.steps.as_str(), r.units.as_str()),
                "{}",
                r.name
            );
        }
    }

    #[test]
    fn fixed_rounds_the_exact_value() {
        for (x, d, t) in [
            (2.5, 0, "3"),
            (-2.5, 0, "-3"),
            (1.005, 2, "1.00"),
            (-0.001, 2, "0.00"),
            (1e20, 2, "100000000000000000000.00"),
            (0.1, 20, "0.10000000000000000555"),
            (7.0, 0, "7"),
            (12.345, 1, "12.3"),
            (0.0, 3, "0.000"),
            (5e-324, 20, "0.00000000000000000000"),
        ] {
            assert_eq!(fixed_text(x, d), t, "{x} {d}");
        }
    }

    #[test]
    fn huge_allocations_without_limits_return_internal_error() {
        let env = crate::env::Env::builder()
            .limits(crate::Limits {
                steps: None,
                allocation: None,
                ..crate::Limits::default()
            })
            .build()
            .unwrap();
        for src in [
            r#""a".repeat(9007199254740991)"#,
            r#""a".padStart(9007199254740991, "b")"#,
            r#""a".padEnd(9007199254740991, "b")"#,
            r#"range(0, 9007199254740991)"#,
        ] {
            let p = env
                .compile(
                    &crate::syntax::parse(src).unwrap(),
                    crate::api::CompileOptions::default(),
                )
                .unwrap();
            let err = p.run(&crate::host::NoVars).unwrap_err();
            assert_eq!(err.first().code, "internal-error", "{src}");
        }
    }

    #[test]
    fn string_slice_charges_before_allocating() {
        use std::collections::BTreeMap;
        // A 16 MB host string sliced under tiny step and allocation limits
        // must fail quickly without copying the full string.
        let big = "a".repeat(16 * 1024 * 1024);
        let mut vars = BTreeMap::new();
        vars.insert("s".to_string(), crate::Data::Str(big));

        let env_steps = crate::env::Env::builder()
            .var("s", "string")
            .limits(crate::Limits {
                steps: Some(10),
                ..crate::Limits::default()
            })
            .build()
            .unwrap();
        let p_steps = env_steps
            .compile(
                &crate::syntax::parse("s.slice(0)").unwrap(),
                crate::api::CompileOptions::default(),
            )
            .unwrap();
        let start = std::time::Instant::now();
        for _ in 0..50 {
            let err = p_steps.run(&vars).unwrap_err();
            assert_eq!(err.first().code, "steps-exceeded");
        }
        assert!(
            start.elapsed() < std::time::Duration::from_millis(500),
            "string.slice scanned/allocated too much under tiny step limit: {:?}",
            start.elapsed()
        );

        let env_alloc = crate::env::Env::builder()
            .var("s", "string")
            .limits(crate::Limits {
                steps: None,
                allocation: Some(10),
                ..crate::Limits::default()
            })
            .build()
            .unwrap();
        let p_alloc = env_alloc
            .compile(
                &crate::syntax::parse("s.slice(0)").unwrap(),
                crate::api::CompileOptions::default(),
            )
            .unwrap();
        let err = p_alloc.run(&vars).unwrap_err();
        assert_eq!(err.first().code, "allocation-exceeded");
    }
}
