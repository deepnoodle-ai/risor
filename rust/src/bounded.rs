//! Whole-value walks outside a run, each bounded by a limit of size
//! (`03-host.md` 3.2.4, `f10-config.md` 6.1 item 12): the JSON text, the
//! value the outcome command writes, and the count of a copy into host data.
//!
//! A run can build, for a few units, a value whose parts are shared: `const
//! a = [b, b]` at each of 30 levels holds 2^30 leaves. A walk outside the run
//! sees the tree, so each walk here counts as it goes and stops at its limit:
//! its time and its memory are bounded by the limit, not by the value. Each
//! keeps the containers it is in on a stack of its own, one entry for each
//! level, so data of any depth does not overflow the host's stack, and a list
//! is read one element at a time.

use crate::diag::{Diagnostic, Phase};
use crate::host::{HostList, HostMap};
use crate::value::{from_view, Str, Value, ValueInner};

/// The default text limit and copy limit, in units: the default allocation
/// limit (`03-host.md` 3.2.4 item 1, `f10-config.md` 6.1 item 12).
pub(crate) const DEFAULT_LIMIT: u64 = 1_000_000;

const ALLOCATION_EXCEEDED: &str = "allocation-exceeded";

/// The diagnostic of a text limit or a copy limit that a walk passed
/// (`03-host.md` 3.2.4 item 2): the one of a run that passes its allocation
/// limit, with this limit as its `limit`, and no span and no path.
pub(crate) fn limit_diagnostic(limit: u64) -> Diagnostic {
    let msg = crate::messages::build(
        ALLOCATION_EXCEEDED,
        "default",
        &[("limit", crate::number::to_text(limit as f64))],
    );
    let mut d = Diagnostic::bare(Phase::Run, ALLOCATION_EXCEEDED, msg);
    d.class = Some("limit");
    d
}

/// The most weight a text of size at most `limit` may have: a text of size
/// `s` weighs from `64 * s` to `64 * s + 63` (`02-evaluation.md` 4).
fn max_weight(limit: Option<u64>) -> u64 {
    limit.map_or(u64::MAX, |l| l.saturating_mul(64).saturating_add(63))
}

/// The children of a list or a map, read one at a time: a list or a map of
/// the run in place, host data through its view, and the keys of a host map
/// in code point order when the walk needs the order.
enum Kids<'a, 'h> {
    List(&'a [Value<'h>]),
    Map(&'a [(Str<'h>, Value<'h>)]),
    HList(&'h dyn HostList),
    HMap(&'h dyn HostMap, Vec<&'h str>),
}

/// A child: borrowed from a list or a map of the run, or made from a view of
/// host data, which holds no part of the run.
enum Item<'a, 'h> {
    Run(&'a Value<'h>),
    Host(Value<'h>),
}

impl<'a, 'h> Item<'a, 'h> {
    #[inline]
    fn value(&self) -> &Value<'h> {
        match self {
            Item::Run(v) => v,
            Item::Host(v) => v,
        }
    }

    /// The frame of the child when it is a list or a map.
    fn frame(&self, sorted: bool) -> Option<Frame<'a, 'h>> {
        match self {
            Item::Run(v) => Frame::of(v, sorted),
            Item::Host(v) => Frame::of_host(v, sorted),
        }
    }
}

/// A container a walk is in, and the next child to read.
struct Frame<'a, 'h> {
    kids: Kids<'a, 'h>,
    next: usize,
    len: usize,
    map: bool,
}

impl<'a, 'h> Frame<'a, 'h> {
    /// The frame of a list or a map; `None` for any other value. A host
    /// map's keys are sorted when `sorted`.
    fn of(v: &'a Value<'h>, sorted: bool) -> Option<Frame<'a, 'h>> {
        let (kids, len, map) = match &v.0 {
            ValueInner::List(l) => (Kids::List(&l.0), l.0.len(), false),
            ValueInner::Map(m) => (Kids::Map(&m.0), m.0.len(), true),
            _ => return Frame::of_host(v, sorted),
        };
        Some(Frame {
            kids,
            next: 0,
            len,
            map,
        })
    }

    /// The frame of host data. A view of host data never holds a list or a
    /// map of the run.
    fn of_host(v: &Value<'h>, sorted: bool) -> Option<Frame<'a, 'h>> {
        let (kids, len, map) = match &v.0 {
            ValueInner::HList(l) => (Kids::HList(*l), l.len(), false),
            ValueInner::HMap(m) => {
                let mut keys = m.keys();
                if sorted {
                    keys.sort_unstable();
                }
                let n = keys.len();
                (Kids::HMap(*m, keys), n, true)
            }
            _ => return None,
        };
        Some(Frame {
            kids,
            next: 0,
            len,
            map,
        })
    }

    /// The next child: its key when the container is a map, and its value.
    #[inline(always)]
    fn next(&mut self) -> Option<(Option<&'a str>, Item<'a, 'h>)> {
        if self.next >= self.len {
            return None;
        }
        let i = self.next;
        self.next += 1;
        let host = |x: Option<crate::host::View<'h>>| {
            Item::Host(x.map(from_view).unwrap_or(Value(ValueInner::Null)))
        };
        Some(match &self.kids {
            Kids::List(xs) => {
                let xs: &'a [Value<'h>] = xs;
                (None, Item::Run(&xs[i]))
            }
            Kids::Map(es) => {
                let es: &'a [(Str<'h>, Value<'h>)] = es;
                let (k, x) = &es[i];
                (Some(k.as_str()), Item::Run(x))
            }
            Kids::HList(l) => (None, host(l.get(i))),
            Kids::HMap(m, keys) => (Some(keys[i]), host(m.get(keys[i]))),
        })
    }
}

/// The number of entries of a list or a map, before its children are read.
fn len_of(v: &Value<'_>) -> Option<u64> {
    match &v.0 {
        ValueInner::List(l) => Some(l.0.len() as u64),
        ValueInner::HList(l) => Some(l.len() as u64),
        ValueInner::Map(m) => Some(m.0.len() as u64),
        ValueInner::HMap(m) => Some(m.len() as u64),
        _ => None,
    }
}

/// What a JSON text gives an opaque value.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum OpaqueText {
    /// The JSON text function refuses it with `wrong-kind` (`03-host.md`
    /// 3.2.4).
    Refuse,
    /// The outcome command writes it as a case file does,
    /// `{"$opaque":{"type":T,"id":N}}` (`suite/README.md`).
    CaseFile,
}

/// How a JSON text is written.
#[derive(Clone, Copy, Debug)]
pub(crate) struct TextOptions {
    /// The text limit in units, or `None` for none.
    pub limit: Option<u64>,
    /// The deepest nesting written, or `None` for any.
    pub depth: Option<usize>,
    pub opaque: OpaqueText,
}

impl TextOptions {
    /// The JSON text function's: no opaque value, depth 200, the limit given.
    pub(crate) fn json(limit: Option<u64>) -> TextOptions {
        TextOptions {
            limit,
            depth: Some(200),
            opaque: OpaqueText::Refuse,
        }
    }

    /// The outcome command's: an opaque value as a case file writes it, any
    /// depth, the limit given.
    pub(crate) fn case_file(limit: Option<u64>) -> TextOptions {
        TextOptions {
            limit,
            depth: None,
            opaque: OpaqueText::CaseFile,
        }
    }
}

/// A text being written, and its weight. A part is written only when the
/// weight with it is at most `cap`, so the text never grows past the limit.
struct Out {
    text: String,
    weight: u64,
    cap: u64,
    /// The text is kept. When it is not, the walk only measures: `text`
    /// holds at most one number at a time.
    keep: bool,
}

impl Out {
    /// Charge `w` code units for a part about to be written.
    #[inline]
    fn charge(&mut self, w: u64) -> Result<(), &'static str> {
        let total = self.weight.saturating_add(w);
        if total > self.cap {
            return Err(ALLOCATION_EXCEEDED);
        }
        self.weight = total;
        Ok(())
    }

    /// A part of ASCII text, whose weight is its length.
    #[inline]
    fn ascii(&mut self, t: &str) -> Result<(), &'static str> {
        self.charge(t.len() as u64)?;
        if self.keep {
            self.text.push_str(t);
        }
        Ok(())
    }

    /// One ASCII character, which weighs 1.
    #[inline(always)]
    fn byte(&mut self, c: u8) -> Result<(), &'static str> {
        self.charge(1)?;
        if self.keep {
            self.text.push(c as char);
        }
        Ok(())
    }

    /// A number, written and then taken back when it does not fit: its text
    /// is ASCII of at most 25 bytes.
    fn number(&mut self, n: f64) -> Result<(), &'static str> {
        let before = self.text.len();
        crate::number::push_text(&mut self.text, n);
        let r = self.charge((self.text.len() - before) as u64);
        if r.is_err() || !self.keep {
            self.text.truncate(before);
        }
        r
    }

    /// A string in its JSON form. Its weight is found first, by a scan that
    /// stops past what is left, and the string is written only when it fits.
    fn string(&mut self, s: &str) -> Result<(), &'static str> {
        let room = self.cap - self.weight;
        if room < 2 {
            return Err(ALLOCATION_EXCEEDED);
        }
        let w = escaped_weight_upto(s, room - 2);
        self.charge(w + 2)?;
        if !self.keep {
            return Ok(());
        }
        self.text.push('"');
        for c in s.chars() {
            crate::messages::push_json_char(&mut self.text, c);
        }
        self.text.push('"');
        Ok(())
    }
}

/// The weight of a string's JSON form without its quotes, or, when it is
/// above `cap`, a number above `cap`: the scan stops there. Only ASCII is
/// escaped (`01-language.md` 12), so each byte's share is known: a
/// continuation byte counts 0 and one that begins four bytes counts 2.
fn escaped_weight_upto(s: &str, cap: u64) -> u64 {
    let mut w: u64 = 0;
    for chunk in s.as_bytes().chunks(4096) {
        for &b in chunk {
            w += match b {
                b'"' | b'\\' | 0x08 | 0x0c | b'\n' | b'\r' | b'\t' => 2,
                0x00..=0x1f => 6,
                0x20..=0x7f => 1,
                0x80..=0xbf => 0,
                0xc0..=0xef => 1,
                _ => 2,
            };
        }
        if w > cap {
            break;
        }
    }
    w
}

/// The JSON text of a value, written in order and counted as it is written
/// (`03-host.md` 3.2.4). It fails with `allocation-exceeded` when the size of
/// the text would pass the limit, and stops there; with `wrong-kind` on an
/// opaque value that `opts` refuses; with `depth-exceeded` past the depth;
/// with `number-range` on a host number that cannot enter. Each failure is
/// the first in the order of the text.
pub(crate) fn write_json(v: &Value<'_>, opts: TextOptions) -> Result<String, &'static str> {
    walk_json(v, opts, true)
}

/// [`write_json`] for a caller that needs the text only when there is one:
/// the value is measured first, with no text kept, and written only when it
/// fits. A value past the limit then costs a walk that allocates nothing.
pub(crate) fn json_or_code(v: &Value<'_>, opts: TextOptions) -> Result<String, &'static str> {
    walk_json(v, opts, false)?;
    walk_json(v, opts, true)
}

/// The walk of [`write_json`]; when not `keep`, it measures and gives an
/// empty text.
fn walk_json(v: &Value<'_>, opts: TextOptions, keep: bool) -> Result<String, &'static str> {
    let mut out = Out {
        text: String::new(),
        weight: 0,
        cap: max_weight(opts.limit),
        keep,
    };
    let mut stack: Vec<Frame<'_, '_>> = Vec::new();
    write_value(&mut out, &mut stack, Item::Run(v), opts)?;
    while let Some(top) = stack.last_mut() {
        let first = top.next == 0;
        let map = top.map;
        match top.next() {
            None => {
                stack.pop();
                out.byte(if map { b'}' } else { b']' })?;
            }
            Some((key, x)) => {
                if !first {
                    out.byte(b',')?;
                }
                if let Some(k) = key {
                    out.string(k)?;
                    out.byte(b':')?;
                }
                write_value(&mut out, &mut stack, x, opts)?;
            }
        }
    }
    Ok(out.text)
}

/// Write one value; a list or a map is opened and left on the stack.
#[inline(always)]
fn write_value<'a, 'h>(
    out: &mut Out,
    stack: &mut Vec<Frame<'a, 'h>>,
    x: Item<'a, 'h>,
    opts: TextOptions,
) -> Result<(), &'static str> {
    match &x.value().0 {
        ValueInner::Null => out.ascii("null"),
        ValueInner::Bool(b) => out.ascii(if *b { "true" } else { "false" }),
        ValueInner::Num(n) => out.number(*n),
        ValueInner::BadNum => Err("number-range"),
        ValueInner::Str(s) => out.string(s.as_str()),
        ValueInner::Opaque(o) => match opts.opaque {
            OpaqueText::Refuse => Err("wrong-kind"),
            OpaqueText::CaseFile => {
                let id = o.value.downcast_ref::<u64>().copied().unwrap_or(0);
                out.ascii("{\"$opaque\":{\"type\":")?;
                out.string(&o.type_name)?;
                out.ascii(&format!(",\"id\":{id}}}}}"))
            }
        },
        ValueInner::List(_) | ValueInner::HList(_) | ValueInner::Map(_) | ValueInner::HMap(_) => {
            if opts.depth.is_some_and(|d| stack.len() + 1 > d) {
                return Err("depth-exceeded");
            }
            let f = x.frame(true).expect("a list or a map has a frame");
            out.byte(if f.map { b'{' } else { b'[' })?;
            stack.push(f);
            Ok(())
        }
    }
}

/// Whether the case-file text of a value passes the limit: the test of the
/// outcome command (`suite/README.md`, item 4 of the lines), which writes
/// such a value as `"large": true`.
pub(crate) fn too_large(v: &Value<'_>, limit: Option<u64>) -> bool {
    walk_json(v, TextOptions::case_file(limit), false) == Err(ALLOCATION_EXCEEDED)
}

/// Whether a value is too large to write, from what the JSON text function
/// gave it at the same limit. A text means the case-file text is the same
/// text; `allocation-exceeded` means the two texts were the same up to the
/// limit. Only after another failure is the value measured again.
pub(crate) fn too_large_after(
    v: &Value<'_>,
    limit: Option<u64>,
    json: &Result<String, &'static str>,
) -> bool {
    match json {
        Ok(_) => false,
        Err(ALLOCATION_EXCEEDED) => true,
        Err(_) => too_large(v, limit),
    }
}

/// The count of a copy of `v` into host data (`f10-config.md` 6.1 item 12),
/// taken before anything is copied: 1 + `n` for a list of `n` elements, 1 +
/// `n` and the size of each key for a map of `n` entries, its size for a
/// string, and 0 for any other value, at each place a value stands. `Err`
/// with the limit's diagnostic when the count passes `limit`: the walk stops
/// there, so its work is bounded by the limit. With no limit it counts
/// nothing.
pub(crate) fn charge_copy(v: &Value<'_>, limit: Option<u64>) -> Result<(), Diagnostic> {
    let Some(limit) = limit else {
        return Ok(());
    };
    let mut count = Count { total: 0, limit };
    let mut stack: Vec<Frame<'_, '_>> = Vec::new();
    count.place(&mut stack, Item::Run(v))?;
    while let Some(top) = stack.last_mut() {
        match top.next() {
            None => {
                stack.pop();
            }
            Some((key, x)) => {
                if let Some(k) = key {
                    count.string(&Str::Lent(k))?;
                }
                count.place(&mut stack, x)?;
            }
        }
    }
    Ok(())
}

/// The count of a copy so far, which is never above its limit.
struct Count {
    total: u64,
    limit: u64,
}

impl Count {
    /// Charge `n` units, before the work they are for.
    fn charge(&mut self, n: u64) -> Result<(), Diagnostic> {
        let total = self.total.saturating_add(n);
        if total > self.limit {
            return Err(limit_diagnostic(self.limit));
        }
        self.total = total;
        Ok(())
    }

    /// Charge the size of a string, found by a scan that stops once the
    /// size passes what is left.
    fn string(&mut self, s: &Str<'_>) -> Result<(), Diagnostic> {
        let left = self.limit - self.total;
        let cap = left.saturating_add(1).saturating_mul(64).saturating_sub(1);
        self.charge(s.weight_upto(cap) / 64)
    }

    /// Charge a value at one place; a list or a map is then left on the
    /// stack, and a host map's keys are read only after its count passed.
    fn place<'a, 'h>(
        &mut self,
        stack: &mut Vec<Frame<'a, 'h>>,
        x: Item<'a, 'h>,
    ) -> Result<(), Diagnostic> {
        let v = x.value();
        if let ValueInner::Str(s) = &v.0 {
            return self.string(s);
        }
        if let Some(n) = len_of(v) {
            self.charge(n.saturating_add(1))?;
            if let Some(f) = x.frame(false) {
                stack.push(f);
            }
        }
        Ok(())
    }
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;
    use crate::host::Data;

    fn list(n: usize, x: Data) -> Data {
        Data::List(vec![x; n])
    }

    /// A list shared at each of `levels` levels, built by a run for a few
    /// units: its tree holds 2 ^ (levels + 1) numbers.
    pub(crate) fn shared(levels: usize) -> crate::compile::Program {
        let mut src = String::from("const a0 = [1, 2];");
        for i in 1..=levels {
            src.push_str(&format!(" const a{i} = [a{}, a{}];", i - 1, i - 1));
        }
        src.push_str(&format!(" a{levels}"));
        crate::env::Env::default()
            .compile(
                &crate::syntax::parse(&src).unwrap(),
                crate::api::CompileOptions::default(),
            )
            .unwrap()
    }

    #[test]
    fn a_text_stops_at_its_limit() {
        // "a" * 61 and its quotes weigh 63: size 0. One more weighs 64.
        let v = Value::from_data(&Data::Str("a".repeat(61)));
        assert!(write_json(&v, TextOptions::json(Some(0))).is_ok());
        let v = Value::from_data(&Data::Str("a".repeat(62)));
        assert_eq!(
            write_json(&v, TextOptions::json(Some(0))),
            Err("allocation-exceeded")
        );
        assert!(write_json(&v, TextOptions::json(None)).is_ok());
        // A list of 40 numbers: `[0,1,...,39]` weighs 111.
        let xs = Data::List((0..40).map(Data::Int).collect());
        let t = write_json(&Value::from_data(&xs), TextOptions::json(Some(1))).unwrap();
        assert_eq!(t.len(), 111);
        // Escapes weigh what is written; a code point above U+FFFF weighs 2.
        let v = Value::from_data(&Data::Str("\n".repeat(30) + "x"));
        assert!(write_json(&v, TextOptions::json(Some(0))).is_ok());
        let v = Value::from_data(&Data::Str("\n".repeat(31)));
        assert!(write_json(&v, TextOptions::json(Some(0))).is_err());
        let v = Value::from_data(&Data::Str("\u{1F600}".repeat(30) + "x"));
        assert!(write_json(&v, TextOptions::json(Some(0))).is_ok());
        let v = Value::from_data(&Data::Str("\u{1F600}".repeat(31)));
        assert!(write_json(&v, TextOptions::json(Some(0))).is_err());
        let v = Value::from_data(&Data::Str("\u{1}".repeat(10)));
        assert_eq!(write_json(&v, TextOptions::json(None)).unwrap().len(), 62);
    }

    #[test]
    fn the_first_failure_in_the_order_of_the_text() {
        let o = Data::Opaque(crate::host::OpaqueRef::new("T", 7u64));
        let v = Value::from_data(&Data::List(vec![o.clone(), Data::Str("a".repeat(200))]));
        assert_eq!(
            write_json(&v, TextOptions::json(Some(0))),
            Err("wrong-kind")
        );
        // Too large to write is decided on the case-file text, measured, or
        // read from the JSON text function's answer when that settles it.
        // `[{"$opaque":{"type":"T","id":7}},"a...a"]` weighs 236: size 3.
        assert!(too_large(&v, Some(2)) && !too_large(&v, Some(3)));
        assert!(too_large_after(&v, Some(2), &Err("wrong-kind")));
        assert!(!too_large_after(&v, Some(3), &Err("wrong-kind")));
        let small = Value::from_data(&Data::Str("a".repeat(62)));
        for limit in [0, 1] {
            let json = write_json(&small, TextOptions::json(Some(limit)));
            assert_eq!(
                too_large_after(&small, Some(limit), &json),
                too_large(&small, Some(limit))
            );
        }
        let v = Value::from_data(&Data::List(vec![Data::Str("a".repeat(200)), o]));
        assert_eq!(
            write_json(&v, TextOptions::json(Some(0))),
            Err("allocation-exceeded")
        );
        assert_eq!(
            write_json(&v, TextOptions::case_file(Some(10))).unwrap(),
            format!(
                "[\"{}\",{{\"$opaque\":{{\"type\":\"T\",\"id\":7}}}}]",
                "a".repeat(200)
            )
        );
        // Depth: 200 levels are written, 201 are not; the case-file form
        // writes any depth.
        let mut deep = Data::Null;
        for _ in 0..200 {
            deep = Data::List(vec![deep]);
        }
        assert!(write_json(&Value::from_data(&deep), TextOptions::json(None)).is_ok());
        let deeper = Data::List(vec![deep]);
        let v = Value::from_data(&deeper);
        assert_eq!(
            write_json(&v, TextOptions::json(None)),
            Err("depth-exceeded")
        );
        assert!(write_json(&v, TextOptions::case_file(None)).is_ok());
    }

    #[test]
    fn a_shared_value_stops_early() {
        // 30 levels: 2^31 numbers, a text of about 8 GiB. Stopped at the
        // default limit, the writer holds at most 64 MB.
        let p = shared(30);
        let v = p.run(&crate::host::NoVars).unwrap();
        let t = std::time::Instant::now();
        assert_eq!(
            write_json(&v, TextOptions::json(Some(10))),
            Err("allocation-exceeded")
        );
        assert!(too_large(&v, Some(10)));
        assert!(charge_copy(&v, Some(10)).is_err());
        assert!(t.elapsed() < std::time::Duration::from_secs(1));
        let t = std::time::Instant::now();
        assert_eq!(
            write_json(&v, TextOptions::json(Some(DEFAULT_LIMIT))),
            Err("allocation-exceeded")
        );
        assert!(charge_copy(&v, Some(DEFAULT_LIMIT)).is_err());
        assert!(t.elapsed() < std::time::Duration::from_secs(10));
    }

    #[test]
    fn a_copy_counts_by_the_table() {
        let count = |d: &Data, limit: u64| charge_copy(&Value::from_data(d), Some(limit)).is_ok();
        // A list of n: 1 + n. Numbers, bools and null: 0.
        let l = list(9, Data::Int(1));
        assert!(count(&l, 10) && !count(&l, 9));
        // A string: its size. Weight 127 is size 1, 128 is size 2.
        let s = |n: usize| Data::Str("a".repeat(n));
        assert!(count(&s(127), 1) && !count(&s(128), 1));
        // A map of n entries: 1 + n and the size of each key.
        let m = Data::Map([("k".repeat(64), Data::Int(1)), ("j".into(), s(64))].into());
        assert!(count(&m, 5) && !count(&m, 4));
        // At each place it stands: 50 references to one string of weight
        // 6,400,000, which a run shares, count 51 + 50 * 100,000.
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
        assert!(charge_copy(&big, Some(5_000_051)).is_ok());
        assert!(charge_copy(&big, Some(5_000_050)).is_err());
        let e = charge_copy(&big, Some(1_000_000)).unwrap_err();
        assert_eq!(e.code, "allocation-exceeded");
        assert_eq!(e.class, Some("limit"));
        assert!(e.path.is_none() && e.span.is_none());
        assert_eq!(
            e.message,
            "the run needed more than its limit of 1000000 allocation units"
        );
        assert!(charge_copy(&big, None).is_ok());
    }
}
