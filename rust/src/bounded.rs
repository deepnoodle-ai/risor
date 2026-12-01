//! Whole-value walks outside a run, each bounded by a limit of size
//! (`03-host.md` 3.2.4, `f10-config.md` 6.1 item 12): the JSON text, the
//! value the outcome command and a report write, the count of a copy into
//! host data, and `Debug` of a value.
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

    /// The frame of the child when it is a list or a map. A host map's keys
    /// are in its own order until [`Frame::sort_keys`].
    fn frame(&self) -> Option<Frame<'a, 'h>> {
        match self {
            Item::Run(v) => Frame::of(v),
            Item::Host(v) => Frame::of_host(v),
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
    /// The frame of a list or a map; `None` for any other value.
    fn of(v: &'a Value<'h>) -> Option<Frame<'a, 'h>> {
        let (kids, len, map) = match &v.0 {
            ValueInner::List(l) => (Kids::List(&l.0), l.0.len(), false),
            ValueInner::Map(m) => (Kids::Map(&m.0), m.0.len(), true),
            _ => return Frame::of_host(v),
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
    fn of_host(v: &Value<'h>) -> Option<Frame<'a, 'h>> {
        let (kids, len, map) = match &v.0 {
            ValueInner::HList(l) => (Kids::HList(*l), l.len(), false),
            ValueInner::HMap(m) => {
                let keys = m.keys();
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

    /// The bytes of a host map's keys, which its text holds at least; 0 for
    /// any other container. Found before the keys are sorted, so a map that
    /// cannot fit is refused without comparing them.
    fn host_key_bytes(&self) -> u64 {
        match &self.kids {
            Kids::HMap(_, keys) => keys.iter().map(|k| k.len() as u64).sum(),
            _ => 0,
        }
    }

    /// Put a host map's keys in code point order (UTF-8 byte order), as a
    /// text shows them. A map of the run keeps its keys in that order.
    fn sort_keys(&mut self) {
        if let Kids::HMap(_, keys) = &mut self.kids {
            keys.sort_unstable();
        }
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
    /// A host number that cannot enter is written `null`, as a report writes
    /// it, and is not a failure.
    pub bad_number_null: bool,
}

impl TextOptions {
    /// The JSON text function's: no opaque value, depth 200, the limit given.
    pub(crate) fn json(limit: Option<u64>) -> TextOptions {
        TextOptions {
            limit,
            depth: Some(200),
            opaque: OpaqueText::Refuse,
            bad_number_null: false,
        }
    }

    /// The outcome command's: an opaque value as a case file writes it, any
    /// depth, the limit given.
    pub(crate) fn case_file(limit: Option<u64>) -> TextOptions {
        TextOptions {
            limit,
            depth: None,
            opaque: OpaqueText::CaseFile,
            bad_number_null: false,
        }
    }

    /// A report's (`f09-testing.md` 6.2 item 4): as the outcome command's,
    /// but a host number that cannot enter is `null`. Nothing but the limit
    /// stops it, so its walk sees the whole value.
    pub(crate) fn report(limit: Option<u64>) -> TextOptions {
        TextOptions {
            bad_number_null: true,
            ..TextOptions::case_file(limit)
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

    /// Whether `w` more code units fit, charging nothing.
    #[inline]
    fn room_for(&self, w: u64) -> Result<(), &'static str> {
        if self.weight.saturating_add(w) > self.cap {
            return Err(ALLOCATION_EXCEEDED);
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
/// the first in the order of the text, but a map that cannot fit is refused
/// with `allocation-exceeded` before its entries are read.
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
        ValueInner::BadNum if opts.bad_number_null => out.ascii("null"),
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
            // A map of n entries weighs at least 5n + 1 (`{"":0}` and a
            // comma between entries). One that cannot fit is refused before
            // its keys are read and sorted, so a host map's size costs
            // nothing (`03-host.md` 3.2.4 item 2).
            if let ValueInner::Map(_) | ValueInner::HMap(_) = &x.value().0 {
                let n = len_of(x.value()).unwrap_or(0);
                if n > 0 {
                    out.room_for(n.saturating_mul(5).saturating_add(1))?;
                }
            }
            let mut f = x.frame().expect("a list or a map has a frame");
            // A key of b bytes is at least b / 3 code units, so a host map
            // whose keys cannot fit is refused before they are sorted.
            let bytes = f.host_key_bytes();
            if bytes > 0 {
                let n = f.len as u64;
                out.room_for(
                    n.saturating_mul(5)
                        .saturating_add(1)
                        .saturating_add(bytes / 3),
                )?;
            }
            f.sort_keys();
            out.byte(if f.map { b'{' } else { b'[' })?;
            stack.push(f);
            Ok(())
        }
    }
}

/// Whether a value is too large to write (`f09-testing.md` 6.2 item 4): the
/// text a report writes of it passes the limit. The walk measures, keeps no
/// text, and stops only at the limit: an opaque value, a host number that
/// cannot enter and any depth are written as a report writes them. So
/// `false` means the whole value fits, and a report may then walk it.
pub(crate) fn too_large(v: &Value<'_>, limit: Option<u64>) -> bool {
    walk_json(v, TextOptions::report(limit), false) == Err(ALLOCATION_EXCEEDED)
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

/// The most text one `Debug` of a value writes, in bytes, before its `...`.
pub(crate) const DEBUG_TEXT: u64 = 1_000_000;

/// The deepest nesting `Debug` shows; deeper parts are `...`.
const DEBUG_DEPTH: usize = 64;

/// Text written to a formatter with a budget in bytes. Every byte is charged.
/// Where the budget ends the text is cut, `...` is written, and nothing more.
struct Budget<'f, 'b> {
    f: &'f mut std::fmt::Formatter<'b>,
    left: u64,
    cut: bool,
}

impl Budget<'_, '_> {
    fn put(&mut self, s: &str) -> std::fmt::Result {
        if self.cut {
            return Ok(());
        }
        if s.len() as u64 <= self.left {
            self.left -= s.len() as u64;
            return self.f.write_str(s);
        }
        let mut end = self.left as usize;
        while !s.is_char_boundary(end) {
            end -= 1;
        }
        self.cut = true;
        self.left = 0;
        self.f.write_str(&s[..end])?;
        self.f.write_str("...")
    }

    /// A string as `Debug` of a `str` writes it, written a piece at a time
    /// so a long one is cut, not copied. That `Debug` escapes each character
    /// on its own, so pieces cut at character boundaries give the same text.
    fn string(&mut self, s: &str) -> std::fmt::Result {
        use std::fmt::Write;
        self.put("\"")?;
        let mut piece = String::with_capacity(1024);
        let mut start = 0;
        while start < s.len() && !self.cut {
            let mut end = (start + 240).min(s.len());
            while !s.is_char_boundary(end) {
                end += 1;
            }
            piece.clear();
            write!(piece, "{:?}", &s[start..end])?;
            self.put(&piece[1..piece.len() - 1])?;
            start = end;
        }
        self.put("\"")
    }
}

/// `Debug` of a value (`value.rs`): Rust's notation, written in order with
/// a stack of its own, at most `budget` bytes and the `...` that ends a cut
/// text. A list or a map that cannot show 3 bytes for each entry (`0, `) is
/// cut before its entries are read, so a host map's keys are not collected.
pub(crate) fn debug(
    v: &Value<'_>,
    f: &mut std::fmt::Formatter<'_>,
    budget: u64,
) -> std::fmt::Result {
    let mut b = Budget {
        f,
        left: budget,
        cut: false,
    };
    let mut stack: Vec<Frame<'_, '_>> = Vec::new();
    debug_value(&mut b, &mut stack, Item::Run(v))?;
    while !b.cut {
        let Some(top) = stack.last_mut() else {
            break;
        };
        let first = top.next == 0;
        let map = top.map;
        match top.next() {
            None => {
                stack.pop();
                b.put(if map { "}" } else { "]" })?;
            }
            Some((key, x)) => {
                if !first {
                    b.put(", ")?;
                }
                if let Some(k) = key {
                    b.string(k)?;
                    b.put(": ")?;
                }
                debug_value(&mut b, &mut stack, x)?;
            }
        }
    }
    Ok(())
}

fn debug_value<'a, 'h>(
    b: &mut Budget<'_, '_>,
    stack: &mut Vec<Frame<'a, 'h>>,
    x: Item<'a, 'h>,
) -> std::fmt::Result {
    match &x.value().0 {
        ValueInner::Null => b.put("null"),
        ValueInner::Bool(v) => b.put(if *v { "true" } else { "false" }),
        ValueInner::Num(n) => b.put(&crate::number::to_text(*n)),
        ValueInner::BadNum => b.put("<host number out of range>"),
        ValueInner::Str(s) => b.string(s.as_str()),
        ValueInner::Opaque(o) => {
            b.put("opaque ")?;
            b.put(&o.type_name)?;
            b.put(&format!(" at {:p}", std::sync::Arc::as_ptr(&o.value)))
        }
        ValueInner::List(_) | ValueInner::HList(_) | ValueInner::Map(_) | ValueInner::HMap(_) => {
            let v = x.value();
            let map = matches!(v.0, ValueInner::Map(_) | ValueInner::HMap(_));
            b.put(if map { "{" } else { "[" })?;
            let n = len_of(v).unwrap_or(0);
            if n == 0 {
                return b.put(if map { "}" } else { "]" });
            }
            let cut = |b: &mut Budget<'_, '_>| {
                b.put("...")?;
                b.put(if map { "}" } else { "]" })
            };
            if stack.len() >= DEBUG_DEPTH || n.saturating_mul(3) > b.left {
                return cut(b);
            }
            // A key's `Debug` text is at least its bytes: a host map whose
            // keys cannot be shown is cut before they are sorted.
            let mut f = x.frame().expect("a list or a map has a frame");
            if f.host_key_bytes().saturating_add(n.saturating_mul(3)) > b.left {
                return cut(b);
            }
            f.sort_keys();
            stack.push(f);
            Ok(())
        }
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
    /// Below the copy's depth cutoff the copy holds null, which counts 0.
    fn place<'a, 'h>(
        &mut self,
        stack: &mut Vec<Frame<'a, 'h>>,
        x: Item<'a, 'h>,
    ) -> Result<(), Diagnostic> {
        if stack.len() > crate::value::COPY_DEPTH {
            return Ok(());
        }
        let v = x.value();
        if let ValueInner::Str(s) = &v.0 {
            return self.string(s);
        }
        if let Some(n) = len_of(v) {
            self.charge(n.saturating_add(1))?;
            if let Some(f) = x.frame() {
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

    /// Review of PR #761, finding 1: a host number that cannot enter does not
    /// stop the size walk, so a value with one is still measured whole.
    #[test]
    fn a_bad_number_does_not_end_the_size_walk() {
        let p = shared(30);
        let a = p.run(&crate::host::NoVars).unwrap();
        let bad = Value::from_data(&Data::Int(i64::MAX));
        assert!(matches!(bad.0, ValueInner::BadNum));
        let v = Value(ValueInner::List(std::rc::Rc::new(crate::value::ListVal(
            vec![bad.dup(), a.dup(), a.dup()],
        ))));
        let t = std::time::Instant::now();
        assert!(too_large(&v, Some(10)));
        assert!(too_large(&v, Some(DEFAULT_LIMIT)));
        let json = write_json(&v, TextOptions::json(Some(10)));
        assert_eq!(json, Err("number-range"));
        assert!(too_large_after(&v, Some(10), &json));
        assert!(t.elapsed() < std::time::Duration::from_secs(10));
        // A small value with one is not too large: a report writes `null`.
        let v = Value::from_data(&Data::List(vec![Data::Int(i64::MAX), Data::Int(1)]));
        assert!(!too_large(&v, Some(0)));
        assert_eq!(
            write_json(&v, TextOptions::report(Some(0))).unwrap(),
            "[null,1]"
        );
    }

    /// A host map whose keys must not be read: it has `len` entries.
    struct Wide(usize);

    impl crate::host::HostMap for Wide {
        fn len(&self) -> usize {
            self.0
        }
        fn get(&self, _: &str) -> Option<crate::host::View<'_>> {
            Some(crate::host::View::Null)
        }
        fn keys(&self) -> Vec<&str> {
            panic!("the keys of a map that cannot fit were read")
        }
    }

    impl crate::host::Host for Wide {
        fn view(&self) -> crate::host::View<'_> {
            crate::host::View::Map(self)
        }
    }

    /// Finding 2: a map that cannot fit is refused by its length, before its
    /// keys are collected and sorted.
    #[test]
    fn a_map_that_cannot_fit_is_refused_by_its_length() {
        let m = Wide(10_000_000);
        let v = from_view(crate::host::Host::view(&m));
        for opts in [
            TextOptions::json(Some(0)),
            TextOptions::json(Some(100_000)),
            TextOptions::case_file(Some(100_000)),
            TextOptions::report(Some(100_000)),
        ] {
            assert_eq!(write_json(&v, opts), Err("allocation-exceeded"));
        }
        assert!(too_large(&v, Some(0)));
        assert!(charge_copy(&v, Some(DEFAULT_LIMIT)).is_err());
        assert_eq!(format!("{:?}", D(&v, 1000)), "{...}");
    }

    /// A host map with two keys, given in the wrong order.
    struct Two(String, String);

    impl crate::host::HostMap for Two {
        fn len(&self) -> usize {
            2
        }
        fn get(&self, _: &str) -> Option<crate::host::View<'_>> {
            Some(crate::host::View::Int(1))
        }
        fn keys(&self) -> Vec<&str> {
            vec![&self.1, &self.0]
        }
    }

    impl crate::host::Host for Two {
        fn view(&self) -> crate::host::View<'_> {
            crate::host::View::Map(self)
        }
    }

    /// Second review, finding 3: a host map whose keys cannot fit is refused
    /// by their bytes, before they are sorted; one that fits is sorted.
    #[test]
    fn a_host_map_is_refused_by_its_keys_before_they_are_sorted() {
        let prefix = "p".repeat(1 << 20);
        let m = Two(format!("{prefix}a"), format!("{prefix}b"));
        let v = from_view(crate::host::Host::view(&m));
        let f = Frame::of_host(&v).unwrap();
        assert_eq!(f.host_key_bytes(), 2 * ((1 << 20) + 1));
        // The keys are at least 699,050 units: past a limit of 10,000.
        for opts in [
            TextOptions::json(Some(0)),
            TextOptions::json(Some(10_000)),
            TextOptions::report(Some(10_000)),
        ] {
            assert_eq!(write_json(&v, opts), Err("allocation-exceeded"));
        }
        assert_eq!(format!("{:?}", D(&v, 1_000_000)), "{...}");
        // A map that fits is written in code point order.
        let small = Two("a".into(), "b".into());
        let v = from_view(crate::host::Host::view(&small));
        assert_eq!(
            write_json(&v, TextOptions::json(Some(0))).unwrap(),
            r#"{"a":1,"b":1}"#
        );
        assert_eq!(format!("{v:?}"), r#"{"a": 1, "b": 1}"#);
    }

    /// Second review, finding 1: a string and a key are shown as `Debug` of
    /// a `str` shows them, across the pieces they are written in.
    #[test]
    fn debug_shows_a_string_as_str_does() {
        let samples = [
            "can't".to_string(),
            "a\"b\\c\n\t\r\u{0}\u{7f}\u{1b}".to_string(),
            "\u{301}e\u{301} \u{200b}\u{feff}\u{fffd}é😀".to_string(),
            "x".repeat(239) + "é😀'\u{301}" + &"'".repeat(300),
        ];
        for t in samples {
            let v = Value::from_data(&Data::Str(t.clone()));
            assert_eq!(format!("{v:?}"), format!("{t:?}"));
            let m = Value::from_data(&Data::Map([(t.clone(), Data::Null)].into()));
            assert_eq!(format!("{m:?}"), format!("{{{t:?}: null}}"));
        }
    }

    /// Second review, finding 2: the count of a copy stops at the copy's
    /// depth cutoff, as the copy does. 1,025 lists around a string of size
    /// 1: the copy holds the lists, 1,025 * 2 units, and null for the string.
    #[test]
    fn the_count_of_a_copy_has_the_copy_cutoff() {
        let mut d = Data::Str("a".repeat(64));
        for _ in 0..=crate::value::COPY_DEPTH {
            d = Data::List(vec![d]);
        }
        let v = Value::from_data(&d);
        let opts = |limit| crate::decode::DecodeOptions { limit: Some(limit) };
        let copy = v.to_data_with(&opts(2050)).unwrap();
        let mut x = &copy;
        let mut levels = 0;
        while let Data::List(l) = x {
            x = &l[0];
            levels += 1;
        }
        assert_eq!((levels, x), (1025, &Data::Null));
        assert!(v.to_data_with(&opts(2049)).is_err());
        // One level less: the string is copied and counted.
        let Data::List(inner) = &d else {
            unreachable!()
        };
        let v = Value::from_data(&inner[0]);
        assert!(v.to_data_with(&opts(2049)).is_ok());
        assert!(v.to_data_with(&opts(2048)).is_err());
    }

    /// `Debug` with a budget of `.1` bytes.
    struct D<'a>(&'a Value<'a>, u64);

    impl std::fmt::Debug for D<'_> {
        fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
            debug(self.0, f, self.1)
        }
    }

    /// Finding 3: `Debug` charges every byte it writes, the markers and keys
    /// included, cuts a long string, and stops where the budget ends.
    #[test]
    fn debug_is_bounded_by_its_budget() {
        let small = Value::from_data(&Data::List(vec![
            Data::Int(1),
            Data::Str("a\"b".into()),
            Data::Map([("k".to_string(), Data::Null)].into()),
        ]));
        assert_eq!(format!("{small:?}"), r#"[1, "a\"b", {"k": null}]"#);
        assert_eq!(format!("{:?}", D(&small, 12)), r#"[1, "a\"b", ..."#);
        // A list that cannot show 3 bytes for each entry is cut at once.
        assert_eq!(format!("{:?}", D(&small, 9)), "[...]");
        // A long string is cut, not copied.
        let long = Value::from_data(&Data::Str("x".repeat(10_000_000)));
        let t = format!("{:?}", D(&long, 100));
        assert_eq!(t, format!("\"{}...", "x".repeat(99)));
        // A long key is charged.
        let m = Value::from_data(&Data::Map([("k".repeat(1000), Data::Int(1))].into()));
        assert_eq!(format!("{:?}", D(&m, 50)).len(), 53);
        // A wide list past the depth limit, shared at 30 levels above it:
        // each cut part is charged, and the text ends at the budget.
        let list = |xs: Vec<Value<'static>>| {
            Value(ValueInner::List(std::rc::Rc::new(crate::value::ListVal(
                xs,
            ))))
        };
        let mut deep = Data::List(vec![Data::Int(1), Data::Int(2), Data::Int(3)]);
        for _ in 0..70 {
            deep = Data::List(vec![deep]);
        }
        let mut v = Value::from_data(&deep);
        for _ in 0..=30 {
            v = list(vec![v.dup(), v.dup()]);
        }
        let t = std::time::Instant::now();
        let text = format!("{v:?}");
        assert_eq!(text.len() as u64, DEBUG_TEXT + 3);
        assert!(text.ends_with("..."));
        let p = shared(30);
        let wide = p.run(&crate::host::NoVars).unwrap();
        assert_eq!(format!("{wide:?}").len() as u64, DEBUG_TEXT + 3);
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
