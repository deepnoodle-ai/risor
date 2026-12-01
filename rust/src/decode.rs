//! Package F10: the decode of a result into a host type (`f10-config.md` 6.1
//! and 6.5).
//!
//! A decode first counts what it would copy against its copy limit (6.1 item
//! 12), before it copies anything. It then walks every failure of the value
//! against D(H), the type derived from the host type (F8 6.2). A value that
//! conforms is then copied into the host type, which fails only where the
//! host type is narrower than D(H): an integer out of range, an `f32` out of
//! range, a list of the wrong length for an array, an opaque value. The
//! decode is not a run: it charges nothing to a run, and copies.
//!
//! The count is of the value alone, by the table of 6.1 item 12, so it is
//! the same whatever implements [`Decode`]: a derived impl and one written
//! by hand need not count.

use crate::diag::{Diagnostic, Error, PathStep, Phase};
use crate::host::Data;
use crate::hosttype::{HostType, Opaque, OpaqueType};
use crate::value::{Kind, Value, ValueInner};
use std::collections::{BTreeMap, HashMap, VecDeque};
use std::rc::Rc;
use std::sync::Arc;

/// The nesting a decode reads at most (`f10-config.md` 4.1 item 4).
const MAX_DEPTH: usize = 200;

/// Where a decode is, and what it found wrong.
#[derive(Default)]
pub struct DecodeCx {
    path: Vec<PathStep>,
    failures: Vec<Diagnostic>,
}

impl DecodeCx {
    /// A failure at the path, with a message of the binding (6.1 item 9).
    pub fn fail(&mut self, message: impl Into<String>) {
        let mut d = Diagnostic::bare(Phase::Run, "not-conforming", message);
        d.class = Some("value");
        d.path = Some(Box::new(self.path.clone()));
        self.failures.push(d);
    }

    /// Decode the value of a key of a map.
    pub fn key<T: Decode>(&mut self, key: &str, v: &Value<'_>) -> Option<T> {
        self.path.push(PathStep::Key(key.to_string()));
        let r = T::decode(v, self);
        self.path.pop();
        r
    }

    /// The failure `missing` of a required key (6.1 item 5).
    pub fn missing(&mut self, key: &str) {
        self.path.push(PathStep::Key(key.to_string()));
        let msg = crate::messages::build(
            "not-conforming",
            "missing",
            &[("key", crate::messages::json_string(key))],
        );
        self.fail(msg);
        self.path.pop();
    }

    fn elem<T: Decode>(&mut self, i: usize, v: &Value<'_>) -> Option<T> {
        self.path.push(PathStep::Index(i));
        let r = T::decode(v, self);
        self.path.pop();
        r
    }
}

/// A host type a result decodes into (`f10-config.md` 6.5). The derive of
/// F1 6.3 implements it for a struct whose fields do; a borrowed type does
/// not implement it.
///
/// An impl does not count what it copies: [`decode`], [`decode_with`],
/// [`load`](crate::load) and [`load_with`](crate::load_with) count the whole
/// value against the copy limit before they call any impl (6.1 item 12).
pub trait Decode: Sized {
    /// The value of the type that holds `v`, or `None` after a failure.
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self>;
}

/// The options of [`decode_with`] and [`Value::to_data_with`]
/// (`f10-config.md` 6.1 item 12).
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct DecodeOptions {
    /// The copy limit in units, or `None` to turn it off, as
    /// [`Limits::allocation`](crate::Limits::allocation) is turned off. A
    /// copy counts 1 + `n` for a list of `n` elements, 1 + `n` and the size
    /// of each key for a map (or a struct) of `n` entries, and the size of
    /// each string, at each place a value stands. The size of a string is its
    /// weight in UTF-16 code units divided by 64, rounded down. The default
    /// is the default allocation limit, 1,000,000.
    pub limit: Option<u64>,
}

impl Default for DecodeOptions {
    fn default() -> DecodeOptions {
        DecodeOptions {
            limit: Some(crate::bounded::DEFAULT_LIMIT),
        }
    }
}

/// Decode a value into `T` (`f10-config.md` 6.1), with the default copy
/// limit of 1,000,000 units: [`decode_with`] and [`DecodeOptions::default`].
pub fn decode<T: Decode + HostType>(v: &Value<'_>) -> Result<T, Error> {
    decode_with(v, &DecodeOptions::default())
}

/// Decode a value into `T` (`f10-config.md` 6.1): the value, or an error
/// of phase `run` that holds the first failure, and any failure the decode
/// of the fields found beside it. The value is copied.
///
/// It is not a run and charges nothing to one. Before anything else it
/// counts what it would copy (6.1 item 12): past the copy limit it fails
/// with `allocation-exceeded`, of class `limit`, with no path and no span,
/// and copies nothing. A run can build, for a few units, a value whose parts
/// are shared and whose copy is larger than any memory.
///
/// ```
/// use risor::{decode_with, parse, CompileOptions, DecodeOptions, Env, NoVars};
/// let env = Env::default();
/// let src = r#"const s = "a".repeat(640); [s, s, s]"#;
/// let p = env.compile(&parse(src).unwrap(), CompileOptions::default()).unwrap();
/// let v = p.run(&NoVars).unwrap();
/// // 1 + 3 for the list and 10 for each string.
/// let e = decode_with::<Vec<String>>(&v, &DecodeOptions { limit: Some(33) }).unwrap_err();
/// assert_eq!(e.first().code, "allocation-exceeded");
/// assert!(decode_with::<Vec<String>>(&v, &DecodeOptions { limit: Some(34) }).is_ok());
/// assert!(decode_with::<Vec<String>>(&v, &DecodeOptions { limit: None }).is_ok());
/// ```
pub fn decode_with<T: Decode + HostType>(v: &Value<'_>, opts: &DecodeOptions) -> Result<T, Error> {
    decode_max(v, 1, opts.limit).map_err(|diagnostics| Error {
        phase: Phase::Run,
        diagnostics,
    })
}

/// Decode with the failures of the walk of every failure against D(T), up
/// to `max`: a load reports them all (F10 5.2). The copy is counted first,
/// against `limit`.
pub(crate) fn decode_max<T: Decode + HostType>(
    v: &Value<'_>,
    max: usize,
    limit: Option<u64>,
) -> Result<T, Vec<Diagnostic>> {
    let ty = crate::hosttype::type_of::<T>().map_err(|e| {
        let mut d = Diagnostic::bare(Phase::Run, "not-conforming", e.0);
        d.class = Some("value");
        vec![d]
    })?;
    // 6.1 item 12: the count of the copy, before any walk whose work grows
    // with the tree of the value.
    crate::bounded::charge_copy(v, limit).map_err(|d| vec![d])?;
    let ty = ty.into_ty();
    // The decode counts no steps (R324).
    let all = crate::conform::all(v, &ty, max.max(1), None);
    if !all.is_empty() {
        return Err(all.iter().map(|f| f.decode_diagnostic()).collect());
    }
    if depth(v, 0) > MAX_DEPTH {
        let mut d = Diagnostic::bare(
            Phase::Run,
            "depth-exceeded",
            "the value nests deeper than 200 levels",
        );
        d.class = Some("limit");
        return Err(vec![d]);
    }
    let mut cx = DecodeCx::default();
    match T::decode(v, &mut cx) {
        Some(x) if cx.failures.is_empty() => Ok(x),
        _ => Err(cx.failures),
    }
}

/// The nesting of a value, up to one past the bound.
fn depth(v: &Value<'_>, d: usize) -> usize {
    if d > MAX_DEPTH {
        return d;
    }
    match v.kind() {
        Kind::List => (0..v.len().unwrap_or(0))
            .map(|i| depth(&v.elem(i), d + 1))
            .max()
            .unwrap_or(d + 1),
        Kind::Map => v
            .entries()
            .iter()
            .map(|(_, x)| depth(x, d + 1))
            .max()
            .unwrap_or(d + 1),
        _ => d,
    }
}

fn kind_fail<T>(cx: &mut DecodeCx, what: &str) -> Option<T> {
    cx.fail(format!("the value is not {what}"));
    None
}

impl Decode for bool {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        match v.as_bool() {
            Some(b) => Some(b),
            None => kind_fail(cx, "a bool"),
        }
    }
}

impl Decode for String {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        match v.as_str() {
            Some(s) => Some(s.to_string()),
            None => kind_fail(cx, "a string"),
        }
    }
}

macro_rules! integer {
    ($($t:ty),*) => {$(
        impl Decode for $t {
            fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
                let Some(n) = v.as_f64() else {
                    return kind_fail(cx, "a number");
                };
                // 6.1 item 7: whole and within the type's range.
                if n.fract() == 0.0 && n >= <$t>::MIN as f64 && n <= <$t>::MAX as f64 {
                    Some(n as $t)
                } else {
                    cx.fail(format!(
                        "{} does not fit the host type {}",
                        crate::number::to_text(n),
                        stringify!($t)
                    ));
                    None
                }
            }
        }
    )*};
}

integer!(i8, i16, i32, i64, isize, u8, u16, u32, u64, usize);

impl Decode for f64 {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        match v.as_f64() {
            Some(n) => Some(n),
            None => kind_fail(cx, "a number"),
        }
    }
}

impl Decode for f32 {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        let Some(n) = v.as_f64() else {
            return kind_fail(cx, "a number");
        };
        // 6.1 item 11: rounded to nearest, ties to even; beyond the largest
        // finite value of `f32`, a failure.
        let x = n as f32;
        if x.is_finite() {
            Some(x)
        } else {
            cx.fail(format!(
                "{} does not fit the host type f32",
                crate::number::to_text(n)
            ));
            None
        }
    }
}

fn list<T: Decode>(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Vec<T>> {
    if v.kind() != Kind::List {
        return kind_fail(cx, "a list");
    }
    let mut out = Vec::new();
    let mut ok = true;
    for i in 0..v.len().unwrap_or(0) {
        match cx.elem::<T>(i, &v.elem(i)) {
            Some(x) => out.push(x),
            None => ok = false,
        }
    }
    ok.then_some(out)
}

impl<T: Decode> Decode for Vec<T> {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        list(v, cx)
    }
}

impl<T: Decode> Decode for VecDeque<T> {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        list(v, cx).map(VecDeque::from)
    }
}

impl<T: Decode, const N: usize> Decode for [T; N] {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        let n = v.len().unwrap_or(0);
        if v.kind() == Kind::List && n != N {
            cx.fail(format!(
                "a list of {n} elements does not fit an array of {N}"
            ));
            return None;
        }
        list::<T>(v, cx).and_then(|l| l.try_into().ok())
    }
}

fn map<T: Decode>(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Vec<(String, T)>> {
    if v.kind() != Kind::Map {
        return kind_fail(cx, "a map");
    }
    let mut out = Vec::new();
    let mut ok = true;
    for (k, x) in v.entries() {
        match cx.key::<T>(k.as_str(), &x) {
            Some(y) => out.push((k.as_str().to_string(), y)),
            None => ok = false,
        }
    }
    ok.then_some(out)
}

impl<T: Decode> Decode for HashMap<String, T> {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        map(v, cx).map(|m| m.into_iter().collect())
    }
}

impl<T: Decode> Decode for BTreeMap<String, T> {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        map(v, cx).map(|m| m.into_iter().collect())
    }
}

impl<T: Decode> Decode for Option<T> {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        if v.is_null() {
            Some(None)
        } else {
            T::decode(v, cx).map(Some)
        }
    }
}

impl<T: Decode> Decode for Box<T> {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        T::decode(v, cx).map(Box::new)
    }
}

impl<T: Decode> Decode for Rc<T> {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        T::decode(v, cx).map(Rc::new)
    }
}

impl<T: Decode> Decode for Arc<T> {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        T::decode(v, cx).map(Arc::new)
    }
}

/// Bounded conversion of a value to owned [`Data`] (`f10-config.md` 6.1 item 8),
/// enforcing the 200-level nesting limit, refusing opaque values with
/// `not-conforming`, and refusing out-of-range host numbers with `number-range`.
/// Callers count the copy against the copy limit before calling this.
pub(crate) fn value_to_data(
    v: &Value<'_>,
    path: &mut Vec<PathStep>,
    depth: usize,
) -> Result<Data, Diagnostic> {
    match &v.0 {
        ValueInner::Null => Ok(Data::Null),
        ValueInner::Bool(b) => Ok(Data::Bool(*b)),
        ValueInner::Num(n) => Ok(Data::Float(*n)),
        ValueInner::Str(s) => Ok(Data::Str(s.as_str().to_string())),
        ValueInner::BadNum => {
            let msg = crate::messages::build("number-range", "host", &[]);
            let mut d = Diagnostic::bare(Phase::Run, "number-range", msg);
            d.class = Some("environment");
            d.path = Some(Box::new(path.clone()));
            Err(d)
        }
        ValueInner::Opaque(_) => {
            let mut d = Diagnostic::bare(
                Phase::Run,
                "not-conforming",
                "an opaque value is not decoded",
            );
            d.class = Some("value");
            d.path = Some(Box::new(path.clone()));
            Err(d)
        }
        ValueInner::List(_) | ValueInner::HList(_) => {
            if depth + 1 > MAX_DEPTH {
                return Err(crate::conform::too_deep());
            }
            let n = v.len().unwrap_or(0);
            let mut out = Vec::with_capacity(n.min(256));
            for i in 0..n {
                path.push(PathStep::Index(i));
                let item = value_to_data(&v.elem(i), path, depth + 1);
                path.pop();
                out.push(item?);
            }
            Ok(Data::List(out))
        }
        ValueInner::Map(_) | ValueInner::HMap(_) => {
            if depth + 1 > MAX_DEPTH {
                return Err(crate::conform::too_deep());
            }
            let mut out = BTreeMap::new();
            for (k, x) in v.entries() {
                let key = k.as_str().to_string();
                path.push(PathStep::Key(key.clone()));
                let val = value_to_data(&x, path, depth + 1);
                path.pop();
                out.insert(key, val?);
            }
            Ok(Data::Map(out))
        }
    }
}

impl Decode for Data {
    fn decode(v: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        // 6.1 item 8: bounded depth (200), opaque refused as `not-conforming`,
        // out-of-range host numbers refused as `number-range`. The decode
        // counted the copy before calling this.
        let depth = cx.path.len();
        match value_to_data(v, &mut cx.path, depth) {
            Ok(d) => Some(d),
            Err(d) => {
                cx.failures.push(d);
                None
            }
        }
    }
}

impl<T: OpaqueType> Decode for Opaque<T> {
    fn decode(_: &Value<'_>, cx: &mut DecodeCx) -> Option<Self> {
        cx.fail("an opaque value is not decoded");
        None
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::host::Data;

    fn v(d: Data) -> Value<'static> {
        Value::from_data(&d)
    }

    /// The decode with no copy limit, for the tests of what it gives.
    fn decode_max<T: Decode + HostType>(v: &Value<'_>, max: usize) -> Result<T, Vec<Diagnostic>> {
        super::decode_max(v, max, None)
    }

    fn strings(n: usize, weight: usize) -> Data {
        Data::List(vec![Data::Str("a".repeat(weight)); n])
    }

    /// 6.1 item 12: the largest value that decodes and one unit more. 50
    /// references to one string of weight 64,000 count 51 + 50,000.
    #[test]
    fn the_copy_limit_is_a_boundary() {
        let list = v(strings(50, 64_000));
        let at =
            |limit: u64| decode_with::<Vec<String>>(&list, &DecodeOptions { limit: Some(limit) });
        assert_eq!(at(50_051).unwrap().len(), 50);
        let e = at(50_050).unwrap_err();
        assert_eq!(e.phase, Phase::Run);
        assert_eq!(e.diagnostics.len(), 1);
        let d = &e.diagnostics[0];
        assert_eq!((d.code, d.class), ("allocation-exceeded", Some("limit")));
        assert!(d.path.is_none() && d.span.is_none());
        assert_eq!(
            d.message,
            "the run needed more than its limit of 50050 allocation units"
        );
        assert!(decode::<Vec<String>>(&list).is_ok());
        assert!(decode_with::<Vec<String>>(&list, &DecodeOptions { limit: None }).is_ok());
        // The default, 1,000,000, refuses 50 references to one string of
        // weight 6,400,000 (51 + 5,000,000), which a run shares, at once,
        // and copies nothing.
        let src = format!(
            "const s = \"a\".repeat(6400000); [{}]",
            ["s"; 50].join(", ")
        );
        let p = crate::env::Env::default()
            .compile(
                &crate::syntax::parse(&src).unwrap(),
                crate::api::CompileOptions::default(),
            )
            .unwrap();
        let big = p.run(&crate::host::NoVars).unwrap();
        assert_eq!(
            decode::<Vec<String>>(&big).unwrap_err().first().code,
            "allocation-exceeded"
        );
        // A map, a struct's source, counts its keys: 1 + 2 + 1 for the key of
        // weight 64. Into `Data` and through `to_data` the count is the same.
        let m = v(map(&[
            ("k".repeat(64).as_str(), Data::Int(1)),
            ("j", Data::Int(2)),
        ]));
        let lim = |l: u64| DecodeOptions { limit: Some(l) };
        assert!(decode_with::<BTreeMap<String, i64>>(&m, &lim(4)).is_ok());
        assert!(decode_with::<BTreeMap<String, i64>>(&m, &lim(3)).is_err());
        assert!(decode_with::<Data>(&m, &lim(4)).is_ok());
        assert!(decode_with::<Data>(&m, &lim(3)).is_err());
        assert!(m.to_data_with(&lim(4)).is_ok());
        assert_eq!(
            m.to_data_with(&lim(3)).unwrap_err().first().code,
            "allocation-exceeded"
        );
        // A scalar counts nothing, so a limit of 0 decodes it.
        assert_eq!(decode_with::<i64>(&v(Data::Int(7)), &lim(0)).unwrap(), 7);
    }

    /// A list shared at each of 30 levels, which a run builds for a few
    /// units, is refused at once and copies nothing.
    #[test]
    fn a_shared_value_is_refused_at_once() {
        let p = crate::bounded::tests::shared(30);
        let x = p.run(&crate::host::NoVars).unwrap();
        let t = std::time::Instant::now();
        assert_eq!(
            decode::<Vec<Vec<Data>>>(&x).unwrap_err().first().code,
            "allocation-exceeded"
        );
        assert_eq!(x.to_data().unwrap_err().first().code, "allocation-exceeded");
        assert!(t.elapsed() < std::time::Duration::from_secs(5));
    }

    fn map(entries: &[(&str, Data)]) -> Data {
        Data::Map(
            entries
                .iter()
                .map(|(k, x)| (k.to_string(), x.clone()))
                .collect(),
        )
    }

    #[test]
    fn scalars_and_lists() {
        assert_eq!(decode_max::<bool>(&v(Data::Bool(true)), 1).ok(), Some(true));
        assert_eq!(
            decode_max::<String>(&v(Data::Str("a".into())), 1).ok(),
            Some("a".into())
        );
        assert_eq!(decode_max::<i64>(&v(Data::Float(3.0)), 1).ok(), Some(3));
        assert_eq!(decode_max::<f64>(&v(Data::Float(1.5)), 1).ok(), Some(1.5));
        let l = Data::List(vec![Data::Float(1.0), Data::Float(2.0)]);
        assert_eq!(
            decode_max::<Vec<u8>>(&v(l.clone()), 1).ok(),
            Some(vec![1, 2])
        );
        assert_eq!(decode_max::<[u8; 2]>(&v(l.clone()), 1).ok(), Some([1, 2]));
        assert!(decode_max::<[u8; 3]>(&v(l), 1).is_err());
    }

    #[test]
    fn narrower_than_the_type() {
        // 6.1 item 7: `int` for every integer type, the range by the host's.
        let e = decode_max::<u8>(&v(Data::Float(300.0)), 1).unwrap_err();
        assert_eq!(e[0].code, "not-conforming");
        assert!(decode_max::<f32>(&v(Data::Float(1e300)), 1).is_err());
        assert_eq!(
            decode_max::<f32>(&v(Data::Float(0.1)), 1).ok(),
            Some(0.1f32)
        );
        // Not whole: the walk's own failure.
        let e = decode_max::<i32>(&v(Data::Float(1.5)), 1).unwrap_err();
        assert_eq!(e[0].message, "expected int, found 1.5");
    }

    #[test]
    fn null_and_options() {
        assert_eq!(
            decode_max::<Option<i64>>(&v(Data::Null), 1).ok(),
            Some(None)
        );
        let e = decode_max::<i64>(&v(Data::Null), 1).unwrap_err();
        assert_eq!(e[0].message, "expected int, found null");
        assert_eq!(e[0].path.as_deref().map(|p| p.len()), Some(0));
    }

    #[test]
    fn maps_and_data() {
        let m = map(&[("a", Data::Float(1.0)), ("b", Data::Float(2.0))]);
        let got = decode_max::<BTreeMap<String, i64>>(&v(m.clone()), 1).unwrap();
        assert_eq!(got.get("b"), Some(&2));
        assert_eq!(
            decode_max::<HashMap<String, i64>>(&v(m.clone()), 1)
                .unwrap()
                .len(),
            2
        );
        assert_eq!(decode_max::<Data>(&v(m.clone()), 1).ok(), Some(m));
        let e = decode_max::<BTreeMap<String, i64>>(&v(map(&[("a", Data::Str("x".into()))])), 1)
            .unwrap_err();
        assert_eq!(
            e[0].path.as_deref().cloned(),
            Some(vec![PathStep::Key("a".into())])
        );
    }

    #[test]
    fn every_failure_up_to_the_maximum() {
        let m = map(&[("a", Data::Str("x".into())), ("b", Data::Str("y".into()))]);
        assert_eq!(
            decode_max::<BTreeMap<String, i64>>(&v(m.clone()), 5)
                .unwrap_err()
                .len(),
            2
        );
        assert_eq!(
            decode_max::<BTreeMap<String, i64>>(&v(m), 1)
                .unwrap_err()
                .len(),
            1
        );
    }

    #[test]
    fn decode_rejects_bad_num_with_number_range_and_bounds_data() {
        let bad_nan = v(Data::Float(f64::NAN));
        let bad_int = v(Data::Int(i64::MAX));
        let bad_list = v(Data::List(vec![Data::Float(f64::INFINITY)]));

        // decode_max into typed targets returns number-range (not not-conforming).
        let e = decode::<f64>(&bad_nan).unwrap_err();
        assert_eq!(e.first().code, "number-range");
        let e = decode::<i64>(&bad_int).unwrap_err();
        assert_eq!(e.first().code, "number-range");
        let e = decode::<Vec<f64>>(&bad_list).unwrap_err();
        assert_eq!(e.first().code, "number-range");
        assert_eq!(
            e.first().path.as_deref().map(Vec::as_slice),
            Some(&[PathStep::Index(0)][..])
        );

        // Decode for Data rejects BadNum with number-range, Opaque with
        // not-conforming, and depth > 200 with depth-exceeded.
        let e = decode::<Data>(&bad_nan).unwrap_err();
        assert_eq!(e.first().code, "number-range");
        let e = decode::<Data>(&bad_list).unwrap_err();
        assert_eq!(e.first().code, "number-range");
        assert_eq!(
            e.first().path.as_deref().map(Vec::as_slice),
            Some(&[PathStep::Index(0)][..])
        );

        let op = v(Data::Opaque(crate::host::OpaqueRef::new("Tok", 1u64)));
        let e = decode::<Data>(&op).unwrap_err();
        assert_eq!(e.first().code, "not-conforming");

        let mut d200 = Data::Int(1);
        for _ in 0..200 {
            d200 = Data::List(vec![d200]);
        }
        assert!(decode::<Data>(&v(d200.clone())).is_ok());
        let d201 = Data::List(vec![d200]);
        let e = decode::<Data>(&v(d201)).unwrap_err();
        assert_eq!(e.first().code, "depth-exceeded");
    }
}
