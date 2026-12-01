//! The Core checker (`05-types.md` sections 4 to 18).
//!
//! The static rules (section 22) run first, in `compile::resolve`, which also
//! gives every binding a fixed slot. The type rules walk the tree with a type
//! for each slot, the facts in force, and the sites and diagnostics found.
//! What opens no level is walked by a loop (20.6): a left-associative chain
//! of operators, the value of an `as` or `is`, the steps of a chain with its
//! projections, the `else` of `? :` and of `if`, and `const` lines.
//! Recursion follows the source nesting, and through the
//! uses of `const`-bound lambdas, which the limits of 20.2 and 20.3 bound.

pub mod clock;
mod facts;
pub mod list;
pub mod ty;

use crate::compile::{resolve, sort_diagnostics, Program, Res};
use crate::diag::{Diagnostic, Error, Phase};
use crate::env::Env;
use crate::library::{self, Record};
use crate::source::{Range, Source};
use crate::syntax::ast::{Ast, BinaryOp, EntryKey, Lit, NodeId, NodeKind, PType, UnaryOp};
use crate::syntax::Expr;
use crate::types::text::{self, Bound, ParamType, Sig};
use facts::{in_all, inter, union_all, At, Facts};
use std::cell::RefCell;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::sync::atomic::AtomicBool;
use std::sync::Arc;
use ty::*;

/// A place where a checked program can still fail on a value (18.3).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Site {
    pub class: &'static str,
    pub span: Range,
}

/// The expected result of a check (`03-host.md` 3.2.3).
#[derive(Clone, Debug, PartialEq)]
pub enum Want {
    Nothing,
    Type(Ty),
    Condition,
}

/// What a check gives: the program's type and its sites when it checks, and
/// its diagnostics, ordered by 6.1.
#[derive(Clone, Debug)]
pub struct Checked {
    pub ty: Option<Ty>,
    pub sites: Vec<Site>,
    pub diagnostics: Vec<Diagnostic>,
    /// F16 12.6: compiled entry points with checked result types, in text order.
    pub entries: Vec<crate::compile::CompiledEntry>,
}

/// Read the text of an expected result: `condition` or a type.
pub fn expected(env: &Env, text: Option<&str>) -> Result<Want, Diagnostic> {
    let bad = |m: String| Diagnostic::bare(Phase::Declare, crate::diag::code::BAD_TYPE, m);
    match text {
        None => Ok(Want::Nothing),
        Some("condition") => Ok(Want::Condition),
        Some(t) => {
            let parsed = text::parse_type(t).map_err(|e| bad(e.message))?;
            let ty = from_text(&parsed, &env.data().names, None).map_err(bad)?;
            Ok(Want::Type(ty))
        }
    }
}

/// Read the text of a type expected of an entry point (`f16-entry-points.md`
/// 12.3 item 5). `condition` is not accepted here.
pub fn expected_type(env: &Env, text: &str) -> Result<Ty, Diagnostic> {
    let bad = |m: String| Diagnostic::bare(Phase::Declare, crate::diag::code::BAD_TYPE, m);
    let parsed = text::parse_type(text).map_err(|e| bad(e.message))?;
    from_text(&parsed, &env.data().names, None).map_err(bad)
}

/// An expected result by JSON Schema (`f10-config.md` 2.1): the type the
/// schema maps to with the options given. Only `closed` is accepted; every
/// error is the `declare` error `bad-type`.
pub fn expected_schema(
    schema: &crate::json::Json,
    opts: crate::schema::SchemaOptions,
) -> Result<Want, Diagnostic> {
    let bad = |m: String| Diagnostic::bare(Phase::Declare, crate::diag::code::BAD_TYPE, m);
    if opts.absent_is_null || opts.defaults_applied {
        return Err(bad(
            "an expected result takes only the option closed: nobody supplies a result".into(),
        ));
    }
    let ty = crate::schema::ty_schema(schema, opts).map_err(bad)?;
    Ok(Want::Type(ty))
}

/// Check a program against an environment (`03-host.md` 3.2.1).
#[cfg(test)]
pub fn check(env: &Env, parsed: &Expr, expected: &Want) -> Checked {
    check_with_entries(env, parsed, expected, &BTreeMap::new(), None)
}

/// The outcome of a check that passed its check deadline or was cancelled
/// (20.8 item 4): `check-limit` alone, with no span.
fn stopped(why: clock::Stop) -> Checked {
    let msg = crate::messages::build("check-limit", why.template(), &[]);
    Checked {
        ty: None,
        sites: Vec::new(),
        diagnostics: vec![Diagnostic::bare(Phase::Check, "check-limit", msg)],
        entries: Vec::new(),
    }
}

/// Check a program with optional per-entry expected result types
/// (`f16-entry-points.md` 12.3 item 5), under the environment's check
/// deadline and the host's signal (20.8).
pub fn check_with_entries(
    env: &Env,
    parsed: &Expr,
    expected: &Want,
    entry_expected: &BTreeMap<String, Ty>,
    cancel: Option<&Arc<AtomicBool>>,
) -> Checked {
    // 20.8 item 3: the first test is at the start, so a deadline of zero
    // fails every check.
    let clock = clock::start(env.data().limits.check_deadline, cancel);
    // The unions a check narrows keep what their narrowings share for as
    // long as it runs (`ty::fold`).
    let _unions = ty::scope();
    // `03-host.md` 3.6.1 item 7: the host's limits of variants and merges
    // hold for this check alone.
    let limits = &env.data().limits;
    let _caps = ty::caps(limits.variants as usize, limits.merges as usize);
    let r = if clock::read() {
        None
    } else {
        Some(
            chain_over(env, parsed)
                .unwrap_or_else(|| check_timed(env, parsed, expected, entry_expected)),
        )
    };
    // 20.8 item 4: a stop that came while the result was made, or after the
    // last test, still fails the check.
    match (clock.finish(), r) {
        (None, Some(r)) => r,
        (why, _) => stopped(why.unwrap_or(clock::Stop::Deadline)),
    }
}

/// 20.9: a chain past the host's lower chain length is `check-limit`,
/// template `chain`, at the node that is the link one past the limit,
/// picked as `01-language.md` 13.3 item 2 picks. It is tested before any
/// other rule of the check and is its only diagnostic: no site, no type.
fn chain_over(env: &Env, parsed: &Expr) -> Option<Checked> {
    let max = env.data().limits.chain;
    if max >= crate::syntax::chains::MAX_LINKS {
        // The parse has applied 256 (13.3).
        return None;
    }
    let span = crate::syntax::chains::too_long(&parsed.ast, &[parsed.ast.root], max)?;
    let msg = crate::messages::build("check-limit", "chain", &[("limit", max.to_string())]);
    Some(Checked {
        ty: None,
        sites: Vec::new(),
        diagnostics: vec![Diagnostic::at(
            Phase::Check,
            "check-limit",
            &parsed.source,
            span,
            msg,
        )],
        entries: Vec::new(),
    })
}

fn check_timed(
    env: &Env,
    parsed: &Expr,
    expected: &Want,
    entry_expected: &BTreeMap<String, Ty>,
) -> Checked {
    let r = resolve(env, parsed);
    let w = watch();
    let mut c = Checker::new(env, parsed, &r, entry_expected);
    let t = c.program(expected);
    // F17 12.5 item 7: past the bound of pairs the check ends, with one
    // `check-limit` on the innermost node in progress; the diagnostics of
    // the static rules stand. So it does past the lambda text of 20.3: a
    // check that ended there counts no pair after (`Checker::add_text`).
    let ended = match c.text_end {
        Some(span) => Some((span, "text")),
        None if w.passed() => Some((
            c.limit_at
                .unwrap_or_else(|| parsed.ast.span(parsed.ast.root)),
            "pairs",
        )),
        None => None,
    };
    if let Some((span, template)) = ended {
        let msg = crate::messages::build("check-limit", template, &[]);
        let mut diags = r.diags.clone();
        diags.push(Diagnostic::at(
            Phase::Check,
            "check-limit",
            &parsed.source,
            span,
            msg,
        ));
        sort_diagnostics(&mut diags);
        return Checked {
            ty: None,
            sites: Vec::new(),
            diagnostics: diags,
            entries: Vec::new(),
        };
    }
    drop(w);
    let mut diags = r.diags.clone();
    diags.append(&mut c.diags);
    let mut sites = Vec::new();
    for s in std::mem::take(&mut c.sites) {
        // 20.8 item 3: a stop here fails the check (`Clock::finish`).
        if clock::tick() {
            break;
        }
        if c.rejects(s.class) {
            let code = if s.class == "dynamic" {
                "unchecked"
            } else {
                "may-fail"
            };
            let msg = c.site_message(code, s.class, s.span);
            let mut d = Diagnostic::at(Phase::Check, code, &parsed.source, s.span, msg);
            d.class = Some(s.class);
            diags.push(d);
        } else {
            sites.push(s);
        }
    }
    sort_diagnostics(&mut diags);
    sites.sort_by_key(|s| (s.span.start, s.span.end, s.class));
    sites.dedup();
    if diags.is_empty() {
        let entries = crate::compile::build_entries(
            &parsed.ast,
            &r.res,
            &r.annots,
            Some(&c.once_result),
            false,
        );
        Checked {
            // F17 12: the type outlives the program's tables.
            ty: Some(strengthen(&t)),
            sites,
            diagnostics: diags,
            entries,
        }
    } else {
        Checked {
            ty: None,
            sites: Vec::new(),
            diagnostics: diags,
            entries: Vec::new(),
        }
    }
}

/// F12 3.3 item 4: what assist reads from a check. Its diagnostics are not
/// kept.
pub struct Probe {
    /// The type of each node.
    pub types: Vec<Ty>,
    /// The type of each slot at the end of the check.
    pub slots: Vec<Ty>,
    /// The type of each slot where the check first reached the probe node.
    pub at: Option<Vec<Ty>>,
    pub res: Vec<Res>,
    /// F16 7.3: the type names that resolved.
    pub type_refs: Vec<crate::compile::TypeRef>,
    /// F17 12: the tables of the program's recursive types, which the types
    /// above reach. Held, not read.
    #[allow(dead_code)]
    pub tables: Vec<std::sync::Arc<Table>>,
    /// F17 13.7: each annotation's type, for the printed function type.
    pub annots: HashMap<u32, Option<Ty>>,
}

/// Check a program for assist, recording the types of the slots where the
/// node `probe` is checked. The caller arms the check deadline (20.8 item
/// 6) and reads [`clock::stopped`] after.
pub fn check_probe(env: &Env, parsed: &Expr, expected: &Want, probe: Option<NodeId>) -> Probe {
    let r = resolve(env, parsed);
    let _w = watch();
    let empty = BTreeMap::new();
    let mut c = Checker::new(env, parsed, &r, &empty);
    c.probe = probe;
    c.program(expected);
    Probe {
        types: std::mem::take(&mut c.types),
        slots: std::mem::take(&mut c.slots),
        at: c.probe_slots.take(),
        res: r.res.clone(),
        type_refs: r.type_refs.clone(),
        tables: r.tables.clone(),
        annots: r.annots.clone(),
    }
}

/// Compile with a check: the program fails to compile exactly when the
/// check reports a diagnostic (`03-host.md` 3.2.1 item 3).
pub fn compile_checked(
    env: &Env,
    parsed: Expr,
    expected: &Want,
    cancel: Option<&Arc<AtomicBool>>,
) -> Result<(Program, Checked), Error> {
    compile_checked_with_entries(env, parsed, expected, &BTreeMap::new(), cancel)
}

/// Compile with a check and per-entry expected result types
/// (`f16-entry-points.md` 12.3 item 5).
pub fn compile_checked_with_entries(
    env: &Env,
    parsed: Expr,
    expected: &Want,
    entry_expected: &BTreeMap<String, Ty>,
    cancel: Option<&Arc<AtomicBool>>,
) -> Result<(Program, Checked), Error> {
    let result = check_with_entries(env, &parsed, expected, entry_expected, cancel);
    if !result.diagnostics.is_empty() {
        return Err(Error {
            phase: Phase::Check,
            diagnostics: result.diagnostics,
        });
    }
    let mut p = crate::compile::compile_unchecked(env, parsed)?;
    p.sites = Some(result.sites.clone());
    p.ty = result.ty.clone();
    // Attach checked result types to the compiled entries (keeping `needs`).
    for (pe, ce) in p.entries.iter_mut().zip(&result.entries) {
        pe.result_type = ce.result_type.clone();
    }
    p.public_entries = p
        .entries
        .iter()
        .map(crate::compile::CompiledEntry::to_public)
        .collect();
    Ok((p, result))
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
enum Root {
    Slot(u32),
    Var(u32),
}

/// A path (10.3): a binding and field keys. As a fact (10.4) it says the
/// value at the path is not null and present, or, with F4 (6.4), that it
/// conforms or does not conform to a type.
#[derive(Clone, Debug, PartialEq)]
struct Path {
    root: Root,
    keys: Vec<String>,
    kind: FactKind,
}

#[derive(Clone, Debug, PartialEq)]
enum FactKind {
    NonNull,
    /// F14 4.1: null(p), about a member path only.
    Null,
    /// {p: T}. `true` when a test of a field gave it (F5 5.2, 5.3).
    Is(Ty, bool),
    /// {p: not T}
    IsNot(Ty, bool),
}

#[derive(Clone, Copy, PartialEq)]
enum Fit {
    Result,
    Arg,
}

enum Callee<'r> {
    Lib(&'r Record),
    /// A host function or method: its signature, whether it can fail, and
    /// the type names its signature is resolved against (`HostFn::names`).
    Host(&'r Sig, bool, &'r Names),
}

struct Checker<'a> {
    env: &'a Env,
    ast: &'a Ast,
    src: &'a Source,
    res: &'a [Res],
    slots: Vec<Ty>,
    facts: Facts,
    /// The facts that a test of a field sees in force (F5 5.2 item 3): those
    /// below this place. A chain of `&&` or `||` keeps the facts it carries
    /// in force from one operand to the next, and hides them from the facts
    /// of an operand, which are read as if they were gone.
    visible: usize,
    /// F4 6.4: what the facts about a path made of a type, by path, for the
    /// last facts each type met (`type_facts`).
    facts_memo: RefCell<HashMap<PathKey, Vec<Replay>>>,
    diags: Vec<Diagnostic>,
    sites: Vec<Site>,
    types: Vec<Ty>,
    /// F5 5.2 item 3: the nodes whose type a fact of a test of a field
    /// narrowed where they stand.
    field_narrowed: std::collections::HashSet<u32>,
    /// The first call or conversion node with each span, for the messages
    /// of rejected sites; made when the first is needed.
    call_spans: std::cell::OnceCell<HashMap<Range, NodeId>>,
    /// For each node, whether it is the last step of a coalesced read under
    /// `??` (`01-language.md` 6.6), read by the column of 9.2 for one.
    coalesced: Vec<bool>,
    lambda_facts: HashMap<u32, Vec<Path>>,
    uses: HashMap<u32, usize>,
    body_checks: usize,
    /// 20.3, the lambda text: the code points of lambda text counted.
    text: u64,
    /// 20.3 item 5: where the event that took the text past its limit is.
    /// The check has then ended.
    text_end: Option<Range>,
    offset: i32,
    error_ty: Ty,
    /// How many places whose sites are dropped (a `try` body, the check of
    /// an unused lambda) the walk is inside. There a site is no finding, so
    /// a rejected class does not make its node `never`.
    dropping: u32,
    /// F12: the node whose slots assist reads, and the slots there.
    probe: Option<NodeId>,
    probe_slots: Option<Vec<Ty>>,
    /// F16: each annotation's program type, by the start of its span.
    annots: &'a HashMap<u32, Option<Ty>>,
    /// F16 3.3: a fit at an annotation, where a fit that uses `any` does
    /// not hold.
    strict: bool,
    /// F16 3.4: the result type of each lambda checked once.
    once_result: HashMap<u32, Ty>,
    /// F17 12.5 item 7: the innermost node in progress when a computation
    /// passed the bound of pairs.
    limit_at: Option<Range>,
    /// F17 13.2 item 4: the slots of the parameters written as a name with
    /// no default and no function type.
    plain_params: &'a std::collections::HashSet<u32>,
    /// F16 12.3: the `Lambda` nodes of top-level `export const` entry points.
    exported_lambdas: std::collections::HashSet<u32>,
    /// F16 12.3 item 5: per-entry expected result types.
    entry_expected: &'a BTreeMap<String, Ty>,
}

/// What step 3 of 13.5 checks at an `Fn`: a lambda, written there (`false`)
/// or named (`true`), or, with F17 (13.3), a function parameter given on, by
/// its `Param`.
#[derive(Clone, Copy)]
enum Cb {
    Lambda(NodeId, bool),
    Fn(NodeId),
}

/// F17 13.3: the result of a function type, `unknown` or a program type.
enum FnResult {
    Unknown,
    /// A program type; `None` when a static rule refused it.
    Type(Option<Ty>),
}

/// Whether a type is `any`, read through its unfolding (F17 12.5): a
/// reference whose definition takes `any` is `any`.
fn takes_any(t: &Ty) -> bool {
    t.any || (!t.refs.is_empty() && t.view().any)
}

/// 20.3: the code points of lambda text a program may check.
const TEXT_LIMIT: u64 = 4_194_304;

fn whole(v: f64) -> bool {
    crate::value::is_whole(v)
}

impl<'a> Checker<'a> {
    fn new(
        env: &'a Env,
        parsed: &'a Expr,
        r: &'a crate::compile::Resolution,
        entry_expected: &'a BTreeMap<String, Ty>,
    ) -> Checker<'a> {
        let (res, annots) = (&r.res[..], &r.annots);
        let mut exported_lambdas = std::collections::HashSet::new();
        if let NodeKind::Program { consts, .. } = parsed.ast.kind(parsed.ast.root) {
            for &c in consts {
                if let NodeKind::Const {
                    pattern,
                    value,
                    ty: None,
                    exported: true,
                    ..
                } = parsed.ast.kind(c)
                {
                    if matches!(
                        parsed.ast.kind(*pattern),
                        NodeKind::NamePat { name: Some(_) }
                    ) && matches!(parsed.ast.kind(*value), NodeKind::Lambda { .. })
                    {
                        exported_lambdas.insert(value.0);
                    }
                }
            }
        }
        let mut uses = HashMap::new();
        let mut slots_n = 0;
        for r in res {
            match r {
                Res::CallLambda(l) | Res::LambdaRef(l) => *uses.entry(l.0).or_insert(0) += 1,
                Res::Slot(s) | Res::Bind(s) => slots_n = slots_n.max(*s as usize + 1),
                Res::PatSlots { fields, rest } => {
                    for s in fields.iter().flatten().chain(rest.iter()) {
                        slots_n = slots_n.max(*s as usize + 1);
                    }
                }
                Res::Catch(Some(s)) => slots_n = slots_n.max(*s as usize + 1),
                _ => {}
            }
        }
        // 14.2: the error value.
        let codes = crate::messages::catalog()
            .entries
            .iter()
            .filter(|e| e.phase == "run" && e.caught)
            .map(|e| e.code.as_str());
        let mut fields = BTreeMap::new();
        fields.insert(
            "code".to_string(),
            Field {
                ty: Ty::lits(codes),
                optional: false,
                doc: Default::default(),
            },
        );
        fields.insert(
            "data".to_string(),
            Field {
                ty: Ty::any(),
                optional: false,
                doc: Default::default(),
            },
        );
        fields.insert(
            "message".to_string(),
            Field {
                ty: Ty::string(),
                optional: false,
                doc: Default::default(),
            },
        );
        let mut path_elem = Ty::int();
        path_elem.str = Some(Strs::All);
        fields.insert(
            "path".to_string(),
            Field {
                ty: Ty::list(path_elem).with_null(),
                optional: false,
                doc: Default::default(),
            },
        );
        Checker {
            env,
            ast: &parsed.ast,
            src: &parsed.source,
            res,
            slots: vec![Ty::never(); slots_n],
            facts: Facts::default(),
            visible: usize::MAX,
            facts_memo: RefCell::default(),
            diags: Vec::new(),
            sites: Vec::new(),
            types: vec![Ty::never(); parsed.ast.nodes.len()],
            field_narrowed: std::collections::HashSet::new(),
            call_spans: std::cell::OnceCell::new(),
            coalesced: parsed.ast.coalesced_reads(),
            lambda_facts: HashMap::new(),
            uses,
            body_checks: 0,
            text: 0,
            text_end: None,
            offset: 0,
            error_ty: Ty::rec(Rec {
                fields: fields.into(),
                rest: Ty::never(),
                closable: false,
                cache: Default::default(),
                fills: Default::default(),
            }),
            dropping: 0,
            probe: None,
            probe_slots: None,
            annots,
            strict: false,
            once_result: HashMap::new(),
            limit_at: None,
            plain_params: &r.plain_params,
            exported_lambdas,
            entry_expected,
        }
    }

    /// F17 12.5 item 7: a computation passed the bound while the check of
    /// the node at `span` was in progress, and no inner node took it.
    fn mark(&mut self, span: Range) {
        if self.limit_at.is_none() && passed() {
            self.limit_at = Some(span);
        }
    }

    /// Whether the check has ended: past the bound of pairs (F17 12.5 item
    /// 7), past the lambda text (20.3 item 5), or past the check deadline or
    /// cancelled (20.8).
    fn ended(&self) -> bool {
        self.text_end.is_some() || passed() || clock::stopped()
    }

    /// 20.3, the lambda text: an event that checks the body of the lambda
    /// `l` adds its length, the code points in the span of its `Lambda`
    /// node (item 1; a `Range` counts code points). `false` when the body
    /// is not to be checked: the check has ended, or this event takes the
    /// sum past the limit, which is then `check-limit` on `at` and ends the
    /// check (item 5).
    fn add_text(&mut self, l: NodeId, at: Range) -> bool {
        if self.ended() {
            return false;
        }
        let s = self.span(l);
        self.text += u64::from(s.end - s.start);
        if self.text > TEXT_LIMIT {
            self.text_end = Some(at);
            return false;
        }
        true
    }

    fn rejects(&self, class: &str) -> bool {
        self.env.data().reject.iter().any(|c| c == class)
    }

    fn span(&self, id: NodeId) -> Range {
        self.ast.span(id)
    }

    fn kind(&self, id: NodeId) -> &'a NodeKind {
        &self.ast.nodes[id.index()].kind
    }

    /// A diagnostic, with its message from the catalog (`f08-errors.md` 3.5).
    fn diag(&mut self, code: &'static str, span: Range, template: &str, params: &[(&str, String)]) {
        let msg = crate::messages::build(code, template, params);
        self.diags
            .push(Diagnostic::at(Phase::Check, code, self.src, span, msg));
    }

    fn diag_class(
        &mut self,
        code: &'static str,
        span: Range,
        class: &'static str,
        template: &str,
        params: &[(&str, String)],
    ) {
        let msg = crate::messages::build(code, template, params);
        let mut d = Diagnostic::at(Phase::Check, code, self.src, span, msg);
        d.class = Some(class);
        self.diags.push(d);
    }

    /// The source text at a span, as visible text (`f08-errors.md` 3.2).
    fn text(&self, span: Range) -> String {
        self.src.param_text(span)
    }

    /// `maybe-null` at a span whose type is `t` (`f08-errors.md` 3.5 item 3).
    fn null_at(&mut self, span: Range, t: &Ty) {
        let params = [("text", self.text(span)), ("type", print_short(t))];
        self.diag("maybe-null", span, "default", &params);
    }

    /// `kind` with one type.
    fn kind_at(&mut self, span: Range, template: &str, t: &Ty) {
        self.diag("kind", span, template, &[("type", print_short(t))]);
    }

    /// `kind` on an operand of an operator.
    fn kind_op(&mut self, span: Range, template: &str, op: BinaryOp, t: &Ty) {
        let params = [("op", op_text(op).to_string()), ("type", print_short(t))];
        self.diag("kind", span, template, &params);
    }

    /// The message of `unchecked` or `may-fail` at a rejected site
    /// (`f08-errors.md` 3.5 item 7).
    fn site_message(&self, code: &str, class: &str, span: Range) -> String {
        if code == "unchecked" {
            return crate::messages::build(code, "default", &[("text", self.text(span))]);
        }
        // The first call or conversion with the span, found in a table of
        // them made once: a scan of every node for each site was quadratic
        // when many sites are rejected (review of #766).
        let calls = self.call_spans.get_or_init(|| {
            let mut m: HashMap<Range, NodeId> = HashMap::new();
            for (i, n) in self.ast.nodes.iter().enumerate() {
                if matches!(
                    n.kind,
                    NodeKind::Call { .. } | NodeKind::MethodCall { .. } | NodeKind::As { .. }
                ) {
                    m.entry(n.span).or_insert(NodeId(i as u32));
                }
            }
            m
        });
        let node = calls.get(&span).copied();
        let template = match class {
            "value" if node.is_some_and(|n| matches!(self.kind(n), NodeKind::As { .. })) => "test",
            c => c,
        };
        let name = node.map(|n| self.call_name(n)).unwrap_or_default();
        crate::messages::build(code, template, &[("name", name)])
    }

    /// `no-field` or `maybe-absent` (template `field`) at a key of a record.
    fn field_diag(&mut self, code: &'static str, span: Range, key: &str, t: &Ty) {
        let template = if code == "no-field" {
            "default"
        } else {
            "field"
        };
        let params = [
            ("type", print_short(t)),
            ("key", crate::messages::json_string(key)),
        ];
        self.diag(code, span, template, &params);
    }

    /// `maybe-absent` at a field of a map pattern with no default: template
    /// `pattern` (`f19-author-feedback.md` 2).
    fn pattern_absent(&mut self, span: Range, key: &str, t: &Ty) {
        let params = [
            ("type", print_short(t)),
            ("key", crate::messages::json_string(key)),
        ];
        self.diag("maybe-absent", span, "pattern", &params);
    }

    /// The name of a call as written: the namespace, `.` and the name, or
    /// the name (`f08-errors.md` 3.2 item 3).
    fn call_name(&self, id: NodeId) -> String {
        match self.kind(id) {
            NodeKind::Call {
                namespace, name, ..
            } => match namespace {
                Some(n) => format!("{}.{}", n.name, name.name),
                None => name.name.clone(),
            },
            NodeKind::MethodCall { x, name, .. } => match self.res[id.index()] {
                Res::CallHost(_) | Res::CallLib(_) => match self.kind(*x) {
                    NodeKind::Ident { name: ns } => format!("{ns}.{}", name.name),
                    _ => name.name.clone(),
                },
                _ => name.name.clone(),
            },
            NodeKind::Ident { name } => name.clone(),
            _ => String::new(),
        }
    }

    fn site(&mut self, class: &'static str, span: Range) {
        self.sites.push(Site { class, span });
    }

    /// A `dynamic` site. Returns whether the class is rejected: then the
    /// node takes the type `never` (17).
    fn dyn_site(&mut self, span: Range) -> bool {
        self.site("dynamic", span);
        self.dropping == 0 && self.rejects("dynamic")
    }

    fn opaque(&self) -> &'a Names {
        &self.env.data().names
    }

    // ---- facts --------------------------------------------------------------

    /// The path an expression is, if it is one (10.3). By a loop.
    fn path_of(&self, id: NodeId) -> Option<Path> {
        let mut keys = Vec::new();
        let mut n = id;
        loop {
            match self.kind(n) {
                NodeKind::Ident { .. } => {
                    let root = match &self.res[n.index()] {
                        Res::Slot(s) => Root::Slot(*s),
                        Res::Var(v) => Root::Var(*v),
                        _ => return None,
                    };
                    keys.reverse();
                    return Some(Path {
                        root,
                        keys,
                        kind: FactKind::NonNull,
                    });
                }
                NodeKind::Member { x, name, .. } => {
                    keys.push(name.clone());
                    n = *x;
                }
                NodeKind::Index { x, index, .. } => match self.kind(*index) {
                    NodeKind::String { value, .. } => {
                        keys.push(value.clone());
                        n = *x;
                    }
                    _ => return None,
                },
                NodeKind::OptChain { x } => n = *x,
                _ => return None,
            }
        }
    }

    /// F14 4.1: a path with no step whose root is a variable that is a
    /// member of some host fact.
    fn member_path(&self, p: &Path) -> bool {
        match p.root {
            Root::Var(v) => p.keys.is_empty() && self.env.is_member(v),
            Root::Slot(_) => false,
        }
    }

    /// The member path an expression is, if it is one.
    fn member_of(&self, id: NodeId) -> Option<Path> {
        if !matches!(self.kind(id), NodeKind::Ident { .. }) {
            return None;
        }
        self.path_of(id).filter(|p| self.member_path(p))
    }

    /// F14 4.4: N(e), the null facts where the left operand e of `??` gave
    /// null. By a work list over nested `??`.
    fn null_facts(&self, e: NodeId) -> Vec<Path> {
        let mut out: Vec<Path> = Vec::new();
        let mut work = vec![e];
        while let Some(n) = work.pop() {
            match self.kind(n) {
                NodeKind::Binary {
                    op: BinaryOp::Coalesce,
                    x,
                    y,
                } => {
                    work.push(*y);
                    work.push(*x);
                }
                _ => {
                    if let Some(p) = self.member_of(n) {
                        let f = Path {
                            kind: FactKind::Null,
                            ..p
                        };
                        if !out.contains(&f) {
                            out.push(f);
                        }
                    }
                }
            }
        }
        out
    }

    /// F14 5.1: whether some host fact with the variable `v` has every other
    /// member under a null fact in force.
    fn effect(&self, v: u32) -> bool {
        let is_null = |q: u32| {
            self.facts
                .about(&Root::Var(q), &[])
                .any(|(_, f)| f.kind == FactKind::Null)
        };
        self.env
            .facts_of_var(v)
            .any(|f| f.iter().all(|&q| q == v || is_null(q)))
    }

    fn covered(&self, p: &Path) -> bool {
        self.facts.covered(&p.root, &p.keys)
    }

    /// F4 6.4: the facts of `is` about exactly this path, in the order of
    /// their tests. The facts a type met at the path last are kept, with
    /// what some of them made of it, so a read under facts that changed
    /// only at their end since applies the facts after the change alone
    /// (issue #752). The outcome depends on the type and the facts alone: a
    /// rule of facts never ends the check (F17 12.5 item 10).
    fn type_facts(&self, p: &Path, t: Ty) -> Ty {
        self.type_facts_at(p, self.facts.at(&p.root, &p.keys), t)
    }

    /// `type_facts`, with the node of the path in the facts' trie.
    fn type_facts_at(&self, p: &Path, at: Option<At>, t: Ty) -> Ty {
        let places = self.facts.typed_at(at);
        if places.is_empty() {
            return t;
        }
        let mut memo = self.facts_memo.borrow_mut();
        let replays = memo.entry((p.root.clone(), p.keys.clone())).or_default();
        let i = match replays.iter().position(|r| r.start == t) {
            Some(i) => i,
            None => {
                // A few types for each path: most paths are read as one
                // type, or as it and its non-null part.
                if replays.len() >= 8 {
                    replays.remove(0);
                }
                replays.push(Replay {
                    start: t.clone(),
                    steps: Vec::new(),
                    kept: Vec::new(),
                });
                replays.len() - 1
            }
        };
        let r = &mut replays[i];
        // The facts the two share. A step met the fact now at its place when
        // their serials are equal; the facts are a stack, so such a fact has
        // below it the facts it had when the step met it, and the steps that
        // met the facts now in force are a prefix, found by bisection.
        // Beyond it, a fact pushed again with the kind its step met is
        // shared too, and the step takes its serial.
        let (mut same, mut hi) = (0, r.steps.len().min(places.len()));
        while same < hi {
            let mid = same + (hi - same) / 2;
            if r.steps[mid].0 == self.facts.serial(places[mid]) {
                same = mid + 1;
            } else {
                hi = mid;
            }
        }
        while same < r.steps.len().min(places.len()) && !clock::tick() {
            let i = places[same];
            if r.steps[same].1 != self.facts.list()[i].kind {
                break;
            }
            r.steps[same].0 = self.facts.serial(i);
            same += 1;
        }
        r.steps.truncate(same);
        r.kept.retain(|(j, _)| *j < same);
        // The type after the facts the two share: from the last type kept
        // among them, with the facts after it applied again.
        let (from, mut t) = match r.kept.last() {
            Some((j, kt)) => (j + 1, kt.clone()),
            None => (0, t),
        };
        let n = places.len();
        for (j, &place) in places.iter().enumerate().skip(from) {
            let k = &self.facts.list()[place].kind;
            // 20.8 item 3: a test in each loop over the parts of a type.
            // Past the deadline the check ends, and the facts replayed so
            // far stay consistent.
            if clock::tick() {
                r.steps.truncate(j);
                return t;
            }
            t = match k {
                FactKind::NonNull | FactKind::Null => t,
                FactKind::Is(c, _) => {
                    if of_facts(|| fits(&t, c)) == Some(Some(false)) {
                        t
                    } else {
                        c.clone()
                    }
                }
                FactKind::IsNot(c, _) => without(&t, c),
            };
            if j >= same {
                let serial = self.facts.serial(place);
                r.steps.push((serial, k.clone()));
            }
            if Replay::keeps(j, n) {
                r.kept.push((j, t.clone()));
            }
        }
        // The types kept before the facts replayed, by the same rule for the
        // facts as they are now.
        r.kept.retain(|(j, _)| *j >= from || Replay::keeps(*j, n));
        t
    }

    /// The true and false facts of a tested expression (10.5).
    fn facts_of(&self, id: NodeId) -> (Vec<Path>, Vec<Path>) {
        if let Some(p) = self.path_of(id) {
            return (vec![p], vec![]);
        }
        match self.kind(id) {
            NodeKind::Unary {
                op: UnaryOp::Not,
                x,
            } => {
                let (t, f) = self.facts_of(*x);
                (f, t)
            }
            // F4 6.4: the facts of `p is T`.
            NodeKind::As {
                form: crate::syntax::ast::AsForm::Is,
                x,
                ..
            } => {
                let (Some(p), Res::As(Some(t))) = (self.path_of(*x), &self.res[id.index()]) else {
                    return (vec![], vec![]);
                };
                let t = t.as_ref().clone();
                let fact = |k: FactKind| Path {
                    root: p.root.clone(),
                    keys: p.keys.clone(),
                    kind: k,
                };
                let mut tf = vec![fact(FactKind::Is(t.clone(), false))];
                let mut ff = vec![fact(FactKind::IsNot(t.clone(), false))];
                // A reference whose definition takes `any` rules out
                // nothing (F17 12.5: its unfolding is read).
                if !t.nullable() && !t.view().any {
                    tf.push(fact(FactKind::NonNull));
                }
                if t.nullable() {
                    ff.push(fact(FactKind::NonNull));
                }
                // F14 4.2: `p is null` gives null(p) beside them.
                if t.is_exactly_null() && self.member_path(&p) {
                    tf.push(fact(FactKind::Null));
                }
                (tf, ff)
            }
            // F5 5.2: a test of a field, `q == L` or `q in [L1, ...]`.
            NodeKind::Binary {
                op: op @ (BinaryOp::Eq | BinaryOp::Ne),
                x,
                y,
            } if self.field_test_of(*x, *y).is_some() => {
                let (q, set) = self.field_test_of(*x, *y).expect("a field test");
                self.field_facts(q, &set, *op == BinaryOp::Eq)
            }
            NodeKind::Binary {
                op: op @ (BinaryOp::In | BinaryOp::NotIn),
                x,
                y,
            } => match self.in_list(*y) {
                Some(set) if self.field_step(*x).is_some() => {
                    self.field_facts(*x, &set, *op == BinaryOp::In)
                }
                _ => (vec![], vec![]),
            },
            NodeKind::Binary {
                op: op @ (BinaryOp::Eq | BinaryOp::Ne),
                x,
                y,
            } => {
                let p = match (self.kind(*x), self.kind(*y)) {
                    (_, NodeKind::Null) => self.path_of(*x),
                    (NodeKind::Null, _) => self.path_of(*y),
                    _ => None,
                };
                // F14 4.2: null(p) on the other side, for a member path.
                let null = |p: &Path| -> Vec<Path> {
                    if self.member_path(p) {
                        vec![Path {
                            kind: FactKind::Null,
                            ..p.clone()
                        }]
                    } else {
                        vec![]
                    }
                };
                match (p, op) {
                    (Some(p), BinaryOp::Ne) => (vec![p.clone()], null(&p)),
                    (Some(p), _) => (null(&p), vec![p]),
                    _ => (vec![], vec![]),
                }
            }
            NodeKind::Binary {
                op: op @ (BinaryOp::And | BinaryOp::Or),
                ..
            } => {
                // A chain of one operator along its left operands, by a loop.
                let op = *op;
                let mut operands = Vec::new();
                let mut n = id;
                while let NodeKind::Binary { op: o, x, y } = self.kind(n) {
                    if *o != op {
                        break;
                    }
                    operands.push(*y);
                    n = *x;
                }
                operands.push(n);
                // Source order: the facts of one path apply in the order of
                // their tests.
                operands.reverse();
                let all: Vec<(Vec<Path>, Vec<Path>)> =
                    operands.iter().map(|&o| self.facts_of(o)).collect();
                let (ts, fs): (Vec<_>, Vec<_>) = all.into_iter().unzip();
                let union = union_all;
                let inter = |v: Vec<Vec<Path>>| {
                    let mut it = v.into_iter();
                    let first = it.next().unwrap_or_default();
                    in_all(first, it.collect(), |_| true)
                };
                if op == BinaryOp::And {
                    (union(ts), inter(fs))
                } else {
                    (or_true(ts), union(fs))
                }
            }
            _ => (vec![], vec![]),
        }
    }

    /// F5 5.2 item 1: `q == L` or `L == q`, with q a path of at least one
    /// step and L a `String` node: q and {L}.
    fn field_test_of(&self, x: NodeId, y: NodeId) -> Option<(NodeId, BTreeSet<String>)> {
        let lit = |n: NodeId| match self.kind(n) {
            NodeKind::String { value, .. } => Some(value.clone()),
            _ => None,
        };
        if let (Some(l), Some(_)) = (lit(y), self.field_step(x)) {
            return Some((x, [l].into()));
        }
        if let (Some(l), Some(_)) = (lit(x), self.field_step(y)) {
            return Some((y, [l].into()));
        }
        None
    }

    /// The strings of the right side of `in`: a `List` of one or more `String`
    /// nodes with no spread (F5 5.2 item 1).
    fn in_list(&self, y: NodeId) -> Option<BTreeSet<String>> {
        let NodeKind::List { items } = self.kind(y) else {
            return None;
        };
        if items.is_empty() {
            return None;
        }
        items
            .iter()
            .map(|&i| match self.kind(i) {
                NodeKind::String { value, .. } => Some(value.clone()),
                _ => None,
            })
            .collect()
    }

    /// The receiver p, its path, and the key f of a path q with at least one
    /// step whose last names a key.
    fn field_step(&self, q: NodeId) -> Option<(NodeId, Path, String)> {
        let mut n = q;
        if let NodeKind::OptChain { x } = self.kind(n) {
            n = *x;
        }
        let (x, f) = match self.kind(n) {
            NodeKind::Member { x, name, .. } => (*x, name.clone()),
            NodeKind::Index { x, index, .. } => match self.kind(*index) {
                NodeKind::String { value, .. } => (*x, value.clone()),
                _ => return None,
            },
            _ => return None,
        };
        let p = self.path_of(x)?;
        Some((x, p, f))
    }

    /// F5 5.2: the facts of a test of a field q against the strings S, when
    /// p's map alternative is a union, or a record a field fact narrowed.
    /// `eq` is `==` or `in`; `!=` and `not in` swap the sides.
    fn field_facts(&self, q: NodeId, set: &BTreeSet<String>, eq: bool) -> (Vec<Path>, Vec<Path>) {
        let Some((x, _, _)) = self.field_step(q) else {
            return (vec![], vec![]);
        };
        let t = self.types[x.index()].clone();
        self.field_facts_on(q, &t, set, eq)
    }

    fn field_facts_on(
        &self,
        q: NodeId,
        t: &Ty,
        set: &BTreeSet<String>,
        eq: bool,
    ) -> (Vec<Path>, Vec<Path>) {
        let Some((_, p, f)) = self.field_step(q) else {
            return (vec![], vec![]);
        };
        let t = t.view().into_owned();
        let narrowed = self.has_field_fact(&p)
            || self
                .field_step(q)
                .is_some_and(|(x, _, _)| self.field_narrowed.contains(&x.0));
        if t.map.is_none() || (t.variants.is_none() && !narrowed) {
            return (vec![], vec![]);
        }
        let fact = |k: FactKind| Path {
            root: p.root.clone(),
            keys: p.keys.clone(),
            kind: k,
        };
        // F17 12.5 item 10: a rule of facts never ends the check. Where a
        // test of hit or all, or the flat of the variants either leaves,
        // passes the bound, the test of the field gives no fact about the
        // path, true or false.
        let Some((held_ty, failed_ty)) = of_facts(|| {
            let h = hit(&t, &f, set);
            let a = all_of(&t, &f, set);
            let held = (!h.is_empty()).then(|| variants_ty(h));
            let failed = (!a.is_empty()).then(|| variants_ty(a));
            (held, failed)
        }) else {
            return (vec![], vec![]);
        };
        let mut held = Vec::new();
        if let Some(v) = held_ty {
            held.push(fact(FactKind::Is(v, true)));
            held.push(fact(FactKind::NonNull));
        }
        let mut failed = Vec::new();
        if let Some(v) = failed_ty {
            failed.push(fact(FactKind::IsNot(v, true)));
        }
        if eq {
            (held, failed)
        } else {
            (failed, held)
        }
    }

    /// F5 5.3: the facts of an arm of a `match` on a field q, with the map
    /// alternative of p as the facts in force leave it.
    fn match_facts(&self, q: NodeId, set: &BTreeSet<String>) -> (Vec<Path>, Vec<Path>) {
        let Some((x, p, _)) = self.field_step(q) else {
            return (vec![], vec![]);
        };
        let saved = self.types[x.index()].clone();
        let now = self.type_facts(&p, saved);
        self.field_facts_on(q, &now, set, true)
    }

    /// A tested position (10.1, 10.2).
    fn tested(&mut self, id: NodeId, t: &Ty) {
        if !self.rejects("constant-condition") || takes_any(t) || t.is_never() {
            return;
        }
        let span = self.span(id);
        let code = if falsy(t).is_never() {
            "always-truthy"
        } else if truthy(t).is_never() {
            "always-falsy"
        } else {
            return;
        };
        let params = [("text", self.text(span)), ("type", print_short(t))];
        self.diag_class(code, span, "constant-condition", "default", &params);
    }

    // ---- the walk ---------------------------------------------------------------

    fn program(&mut self, expected: &Want) -> Ty {
        let NodeKind::Program { consts, result, .. } = self.kind(self.ast.root) else {
            return Ty::never();
        };
        for &c in consts {
            self.const_line(c);
        }
        match *result {
            Some(r) => {
                let t = self.synth(r);
                match expected {
                    Want::Nothing => {}
                    Want::Type(e) => self.fit_form(r, e, Fit::Result),
                    Want::Condition => self.tested(r, &t),
                }
                let rs = self.span(r);
                self.mark(rs);
                t
            }
            None => Ty::never(),
        }
    }

    /// F12 3.12: the first check that reaches the probe.
    fn reach(&mut self, id: NodeId) {
        if self.probe == Some(id) && self.probe_slots.is_none() {
            self.probe_slots = Some(self.slots.clone());
        }
    }

    fn synth(&mut self, id: NodeId) -> Ty {
        // F17 12.5 item 7: past the bound of pairs the check ends; so it
        // does past the lambda text (20.3 item 5). 20.8 item 3: each node
        // is a test of the check deadline and the signal.
        if clock::node() || self.ended() {
            return Ty::never();
        }
        self.reach(id);
        let t = self.synth_inner(id);
        let s = self.span(id);
        self.mark(s);
        self.types[id.index()] = t.clone();
        t
    }

    fn synth_inner(&mut self, id: NodeId) -> Ty {
        let span = self.span(id);
        match self.kind(id) {
            NodeKind::Program { .. } => Ty::never(),
            NodeKind::Block { consts, result } => {
                for &c in consts {
                    self.const_line(c);
                }
                self.synth(*result)
            }
            NodeKind::Ident { .. } => self.ident(id),
            NodeKind::Number { value } => {
                if whole(*value) {
                    Ty::int()
                } else {
                    Ty::float()
                }
            }
            NodeKind::String { value, .. } => Ty::lit(value),
            NodeKind::Bool { .. } => Ty::boolean(),
            NodeKind::Null => Ty::null(),
            NodeKind::Template { parts } => {
                for p in parts {
                    if let crate::syntax::ast::TemplatePart::Expr(e) = p {
                        let t = self.synth(*e);
                        self.rendered(*e, &t);
                    }
                }
                Ty::string()
            }
            NodeKind::List { items } => self.list(id, items),
            NodeKind::Map { entries } => self.map(id, entries),
            NodeKind::Unary { op, x } => {
                let t = self.synth(*x);
                match op {
                    UnaryOp::Not => {
                        self.tested(*x, &t);
                        Ty::boolean()
                    }
                    UnaryOp::Neg => {
                        let xs = self.span(*x);
                        let mut t = t;
                        if t.nullable() {
                            self.null_at(xs, &t);
                            t = t.nonnull();
                        }
                        if takes_any(&t) {
                            if self.dyn_site(xs) {
                                return Ty::never();
                            }
                            return Ty::any();
                        }
                        if fits(&t, &Ty::float()).is_none() {
                            let params = [("op", "-".to_string()), ("type", print_short(&t))];
                            self.diag("kind", xs, "operand", &params);
                            return Ty::never();
                        }
                        t
                    }
                }
            }
            NodeKind::Binary { .. } | NodeKind::As { .. } => self.spine(id),
            NodeKind::Cond { .. } => self.cond(id),
            // F6 10 item 2: a constant is a `float`.
            NodeKind::Member { .. } if matches!(self.res[id.index()], Res::Constant(_)) => {
                Ty::float()
            }
            NodeKind::Member { .. }
            | NodeKind::Index { .. }
            | NodeKind::OptChain { .. }
            | NodeKind::Each { .. } => self.chain(id),
            NodeKind::MethodCall { args, .. } => match self.res[id.index()] {
                Res::CallHost(i) => {
                    let d = self.env.data();
                    let f = &d.functions[i as usize];
                    let callee = Callee::Host(&f.sig, f.sig.fails, f.names(&d.names));
                    self.call(callee, None, args, id, false)
                }
                // F6 2.4: an entry of a group, called through its namespace.
                Res::CallLib(i) => self.call(
                    Callee::Lib(&library::records()[i as usize]),
                    None,
                    args,
                    id,
                    false,
                ),
                _ => self.chain(id),
            },
            NodeKind::Call { args, .. } => match self.res[id.index()] {
                Res::CallLambda(l) => self.use_lambda(l, args, id),
                Res::CallFn(_, p) => self.call_fn(p, args),
                Res::CallLib(i) => self.call(
                    Callee::Lib(&library::records()[i as usize]),
                    None,
                    args,
                    id,
                    false,
                ),
                Res::CallHost(i) => {
                    let d = self.env.data();
                    let f = &d.functions[i as usize];
                    let callee = Callee::Host(&f.sig, f.sig.fails, f.names(&d.names));
                    self.call(callee, None, args, id, false)
                }
                _ => {
                    self.plain_args(args);
                    Ty::never()
                }
            },
            NodeKind::Match { subject, arms } => {
                let t = self.match_(id, *subject, arms);
                self.size_check(span, t)
            }
            NodeKind::Try { body, handler, .. } => {
                let n = self.sites.len();
                self.dropping += 1;
                let b = self.synth(*body);
                self.dropping -= 1;
                self.sites.truncate(n);
                if let Res::Catch(Some(s)) = self.res[id.index()] {
                    self.slots[s as usize] = self.error_ty.clone();
                }
                let h = self.synth(*handler);
                let t = join(&b, &h);
                self.size_check(span, t)
            }
            NodeKind::Spread { value } => self.synth(*value),
            _ => {
                let _ = span;
                Ty::never()
            }
        }
    }

    /// F4 6.3: the node `As`, given the type `s` of its value.
    fn as_step(&mut self, id: NodeId, form: crate::syntax::ast::AsForm, s: Ty) -> Ty {
        use crate::syntax::ast::AsForm;
        let span = self.span(id);
        let Res::As(Some(t)) = &self.res[id.index()] else {
            return if form == AsForm::As {
                Ty::never()
            } else {
                Ty::boolean()
            };
        };
        let t = t.as_ref().clone();
        if s.is_never() {
            return if form == AsForm::As { t } else { Ty::boolean() };
        }
        let params = || [("text", self.text(span)), ("type", print_short(&s))];
        if fits(&s, &t) == Some(false) {
            if form == AsForm::Is && self.rejects("constant-condition") {
                let p = params();
                self.diag_class("always-truthy", span, "constant-condition", "test", &p);
            }
            return if form == AsForm::As { t } else { Ty::boolean() };
        }
        if disjoint(&s, &t) {
            if form == AsForm::As {
                let p = [("expected", print_short(&t)), ("found", print_short(&s))];
                self.diag("never-conforms", span, "default", &p);
                return t;
            }
            if self.rejects("constant-condition") {
                let p = params();
                self.diag_class("always-falsy", span, "constant-condition", "test", &p);
            }
            return Ty::boolean();
        }
        if form == AsForm::As {
            self.site("value", span);
            t
        } else {
            Ty::boolean()
        }
    }

    fn const_line(&mut self, c: NodeId) {
        // 20.8 item 3: each `const` line is a node checked here.
        if clock::node() {
            return;
        }
        let NodeKind::Const {
            pattern,
            value,
            ty,
            exported,
            ..
        } = self.kind(c)
        else {
            return;
        };
        if let (
            NodeKind::Lambda {
                params,
                body,
                result,
            },
            NodeKind::NamePat { name: Some(name) },
        ) = (self.kind(*value), self.kind(*pattern))
        {
            self.lambda_facts
                .insert(value.0, self.facts.list().to_vec());
            if self.checked_once(*value) {
                self.check_once(*value, name);
                // F16 12.3 item 5: per-entry expected result.
                if *exported {
                    if let Some(want) = self.entry_expected.get(name.as_str()).cloned() {
                        let bs = self.span(*body);
                        self.mark(bs);
                        if result.is_none() {
                            self.fit_form(*body, &want, Fit::Result);
                        } else {
                            let rt = self.once_result.get(&value.0).cloned().unwrap_or_default();
                            match fits(&rt, &want) {
                                Some(false) => {}
                                Some(true) => {
                                    self.dyn_site(bs);
                                }
                                None => {
                                    self.report(bs, &rt, &want, Fit::Result, Why::Fit);
                                }
                            }
                        }
                    }
                }
            } else if self.uses.get(&value.0).copied().unwrap_or(0) == 0 {
                // 13.9: an unused lambda is checked once, with every
                // parameter `any`. Its sites are dropped. F16 3.4: an
                // annotated parameter is bound to its annotation, and its
                // default and the result annotation are fitted by Fits.
                // The sites of the defaults are dropped too, so a dropped
                // site there leaves its node's type (18.3).
                let n = self.sites.len();
                self.dropping += 1;
                for &p in params {
                    if let NodeKind::Param {
                        pattern, default, ..
                    } = self.kind(p)
                    {
                        let t = match (self.param_annot(p), default) {
                            (Some(a), d) => {
                                if let Some(d) = d {
                                    self.synth(*d);
                                    if let Some(x) = self.param_type(p) {
                                        self.fit_form(*d, &x, Fit::Result);
                                    }
                                }
                                a
                            }
                            (None, Some(d)) => {
                                let dt = self.synth(*d);
                                join(&Ty::any(), &dt)
                            }
                            (None, None) => Ty::any(),
                        };
                        let s = self.span(*pattern);
                        self.bind_pattern(*pattern, t, s);
                    }
                }
                self.synth(*body);
                if let Some(r) = result.as_deref().and_then(|r| self.annot(r)) {
                    self.fit_form(*body, &r, Fit::Result);
                }
                self.dropping -= 1;
                self.sites.truncate(n);
            }
            let vs = self.span(*value);
            self.mark(vs);
            return;
        }
        let v = self.synth(*value);
        let s = self.span(*value);
        // F16 3.3: the value is fitted to the annotation, and the name is
        // bound to it; to `never` when a static rule refused it.
        let v = match ty {
            Some(pt) => match self.annot(pt) {
                Some(t) => {
                    self.fit_strict(*value, &t, Fit::Result);
                    t
                }
                None => Ty::never(),
            },
            None => v,
        };
        self.bind_pattern(*pattern, v, s);
        self.mark(s);
    }

    // ---- annotations (F16) ----------------------------------------------------------

    /// An annotation's type, or `None` when a static rule refused it (3.3
    /// item 2).
    fn annot(&self, pt: &PType) -> Option<Ty> {
        self.annots.get(&pt.span.start).cloned().flatten()
    }

    /// The program type of a parameter's annotation, when it has one and a
    /// static rule did not refuse it.
    fn param_type(&self, p: NodeId) -> Option<Ty> {
        match self.kind(p) {
            NodeKind::Param { ty: Some(pt), .. } => self.annot(pt),
            _ => None,
        }
    }

    /// What an annotated parameter is bound to (3.4): its annotation, or
    /// `never` for a function type or an annotation a static rule refused.
    /// `None` for a parameter with no annotation.
    fn param_annot(&self, p: NodeId) -> Option<Ty> {
        match self.kind(p) {
            NodeKind::Param { ty: Some(pt), .. } => Some(self.annot(pt).unwrap_or_else(Ty::never)),
            NodeKind::Param { fn_: Some(_), .. } => Some(Ty::never()),
            _ => None,
        }
    }

    /// 3.4: a `const`-bound lambda with at least one annotation, and every
    /// parameter annotated, is checked once. A lambda with no parameter and
    /// no annotation is not (3.4 item 3), except an `export const` entry point
    /// (F16 12.3), which is always checked once when every parameter has a
    /// program type annotation.
    fn checked_once(&self, l: NodeId) -> bool {
        let NodeKind::Lambda { params, result, .. } = self.kind(l) else {
            return false;
        };
        let annotated = |p: &NodeId| {
            matches!(
                self.kind(*p),
                NodeKind::Param { ty: Some(_), .. } | NodeKind::Param { fn_: Some(_), .. }
            )
        };
        let is_entry = self.exported_lambdas.contains(&l.0)
            && params
                .iter()
                .all(|p| matches!(self.kind(*p), NodeKind::Param { ty: Some(_), .. }));
        is_entry
            || ((result.is_some() || params.iter().any(annotated)) && params.iter().all(annotated))
    }

    /// The fit of a value against an annotation (3.3): through its form,
    /// and a fit that uses `any` does not hold.
    fn fit_strict(&mut self, e: NodeId, t: &Ty, mode: Fit) {
        let old = std::mem::replace(&mut self.strict, true);
        self.fit_form(e, t, mode);
        self.strict = old;
    }

    /// A body's fit to a result annotation (3.3), and the type it stands
    /// for: the annotation, or `never` when a static rule refused it.
    fn fit_result(&mut self, body: NodeId, r: &PType) -> Ty {
        match self.annot(r) {
            Some(t) => {
                self.fit_strict(body, &t, Fit::Result);
                t
            }
            None => Ty::never(),
        }
    }

    /// A default's fit to its parameter's annotation (3.3).
    fn fit_default(&mut self, p: NodeId) {
        if let NodeKind::Param {
            default: Some(d), ..
        } = self.kind(p)
        {
            self.synth(*d);
            if let Some(t) = self.param_type(p) {
                self.fit_strict(*d, &t, Fit::Result);
            }
        }
    }

    /// 3.4: a lambda checked once, where it is written.
    fn check_once(&mut self, l: NodeId, name: &str) {
        let NodeKind::Lambda {
            params,
            body,
            result,
        } = self.kind(l)
        else {
            return;
        };
        // 20.2: its nesting where it is written; 20.3: one check.
        let lvl = self.ast.node(l).level as i32;
        let d = self.ast.lambda_levels.get(&l.0).map_or(lvl, |m| *m as i32) - lvl;
        let span = self.span(l);
        if self.expanded(l) + d > 100 {
            let p = [("name", name.to_string())];
            self.diag("check-limit", span, "nesting", &p);
            self.once_result.insert(l.0, Ty::never());
            return;
        }
        self.body_checks += 1;
        if self.body_checks > 1000 {
            self.diag("check-limit", span, "bodies", &[]);
            self.once_result.insert(l.0, Ty::never());
            return;
        }
        // 20.3, the lambda text: the one check adds the lambda's length.
        if !self.add_text(l, span) {
            self.once_result.insert(l.0, Ty::never());
            return;
        }
        // F17 11.3: a typed lambda's result type is its result annotation,
        // known before the body is checked, so a self-reference in its
        // defaults or its body has it; `never` when a static rule refused
        // the annotation.
        if let Some(r) = result {
            let rt = self.annot(r).unwrap_or_else(Ty::never);
            self.once_result.insert(l.0, rt);
        }
        for &p in params {
            if let NodeKind::Param { pattern, .. } = self.kind(p) {
                let t = self.param_annot(p).unwrap_or_else(Ty::never);
                self.fit_default(p);
                let s = self.span(*pattern);
                self.bind_pattern(*pattern, t, s);
            }
        }
        let b = self.synth(*body);
        let rt = match result {
            Some(r) => self.fit_result(*body, r),
            None => b,
        };
        self.once_result.insert(l.0, rt);
    }

    /// 3.3: the plain arguments of a call by name, each fitted to its
    /// parameter's annotation. A value at a function parameter is a static
    /// rule (F17 13.2 rule 3).
    fn fit_args(&mut self, params: &[NodeId], args: &'a [NodeId]) {
        for (&a, &p) in args.iter().zip(params) {
            if self.is_lambda_arg(a) {
                continue;
            }
            if let NodeKind::Param {
                ty: Some(_),
                default,
                ..
            } = self.kind(p)
            {
                if let Some(t) = self.param_type(p) {
                    let t = if default.is_some() { t.with_null() } else { t };
                    self.fit_strict(a, &t, Fit::Arg);
                }
            }
        }
    }

    /// 3.3: a value Q the library passes to an annotated parameter must
    /// surely fit the annotation. No lambda with a function parameter is
    /// passed (F17 13.2 rule 8).
    fn fit_passed(&mut self, p: NodeId, q: &Ty) {
        if let NodeKind::Param { ty: Some(pt), .. } = self.kind(p) {
            self.fit_listed(q, pt);
        }
    }

    /// A type passed, which must surely fit a program type written in the
    /// text, else `arg-mismatch` `argument` there. A type with a static
    /// diagnostic is fitted by nothing (F16 3.3 item 2).
    fn fit_listed(&mut self, q: &Ty, pt: &PType) {
        if let Some(t) = self.annot(pt) {
            if fits(q, &t) != Some(false) {
                let pa = [("expected", print_short(&t)), ("found", print_short(q))];
                self.diag("arg-mismatch", pt.span, "argument", &pa);
            }
        }
    }

    // ---- function parameters (F17 13) -------------------------------------------

    /// The function type of a function parameter's `Param`.
    fn pfn(&self, p: NodeId) -> Option<&'a crate::syntax::ast::PFn> {
        match self.kind(p) {
            NodeKind::Param { fn_: Some(f), .. } => Some(f),
            _ => None,
        }
    }

    /// The type a function type lists at a position: `never` for a type
    /// with a static diagnostic (13.3).
    fn listed(&self, f: &crate::syntax::ast::PFn, i: usize) -> Ty {
        f.params
            .get(i)
            .and_then(|(_, _, t)| self.annot(t))
            .unwrap_or_else(Ty::never)
    }

    fn fn_result(&self, f: &crate::syntax::ast::PFn) -> FnResult {
        match &f.result {
            None => FnResult::Unknown,
            Some(r) => FnResult::Type(self.annot(r)),
        }
    }

    /// The type of a call of a function type, and B where a function
    /// parameter is given on: the result, `any` for `unknown`, `never` for a
    /// result with a static diagnostic (13.3).
    fn result_ty(&self, f: &crate::syntax::ast::PFn) -> Ty {
        match self.fn_result(f) {
            FnResult::Unknown => Ty::any(),
            FnResult::Type(t) => t.unwrap_or_else(Ty::never),
        }
    }

    /// The `Param` of a function parameter given as an argument.
    fn fn_ref(&self, a: NodeId) -> Option<NodeId> {
        match self.res[a.index()] {
            Res::FnRef(_, p) => Some(p),
            _ => None,
        }
    }

    /// A lambda argument (22.4, F17 13.1), a function parameter's name
    /// among them.
    fn is_lambda_arg(&self, a: NodeId) -> bool {
        self.lambda_of(a).is_some() || self.fn_ref(a).is_some()
    }

    /// 13.2 rule 8: a lambda argument that is a higher-order lambda, which
    /// the static rules report and nothing checks.
    fn is_higher_order(&self, a: NodeId) -> bool {
        self.lambda_of(a)
            .is_some_and(|(l, _)| crate::compile::is_higher_order(self.ast, l))
    }

    /// 13.3: a call of a function parameter. Each plain argument is fitted
    /// to the type listed at its position by F16 3.3; the call has the
    /// result's type and records no site of its own.
    fn call_fn(&mut self, p: NodeId, args: &'a [NodeId]) -> Ty {
        let Some(f) = self.pfn(p) else {
            self.plain_args(args);
            return Ty::never();
        };
        if args.len() != f.params.len() {
            self.plain_args(args);
            return Ty::never();
        }
        for (i, &a) in args.iter().enumerate() {
            // A lambda argument there is `not-a-value` (rule 7).
            if self.is_lambda_arg(a) {
                continue;
            }
            self.synth(a);
            if let Some(t) = self.annot(&f.params[i].2) {
                self.fit_strict(a, &t, Fit::Arg);
            }
        }
        self.result_ty(f)
    }

    /// 13.3: a lambda argument at a function parameter of a `const`-bound
    /// lambda, checked against its function type `f`. A lambda argument
    /// that a static rule reports (rules 2, 8 and 9), and a reference of a
    /// lambda to its own name that is not typed (`05-types.md` 13.9), are
    /// not checked.
    fn lambda_at_fn(&mut self, a: NodeId, f: &'a crate::syntax::ast::PFn, call: NodeId) {
        let n = f.params.len();
        let qs: Vec<Ty> = (0..n).map(|i| self.listed(f, i)).collect();
        let name = self.call_name(call);
        let want = self.fn_result(f);
        // A function parameter given on: fitted, with no body to check.
        if let Some(g) = self.fn_ref(a).and_then(|p| self.pfn(p)) {
            if g.params.len() > n {
                return;
            }
            for (i, (_, _, pt)) in g.params.iter().enumerate() {
                self.fit_listed(&qs[i], pt);
            }
            if let FnResult::Type(Some(r)) = want {
                let b = self.result_ty(g);
                if fits(&b, &r) != Some(false) {
                    let s = self.span(a);
                    let p = [
                        ("name", name),
                        ("found", print_short(&b)),
                        ("expected", print_short(&r)),
                    ];
                    self.diag("arg-mismatch", s, "body", &p);
                }
            }
            return;
        }
        let Some((l, named)) = self.lambda_of(a) else {
            return;
        };
        if matches!(self.res[a.index()], Res::SelfRef(_))
            || crate::compile::is_higher_order(self.ast, l)
        {
            return;
        }
        let NodeKind::Lambda { params, body, .. } = self.kind(l) else {
            return;
        };
        if params.len() > n {
            return;
        }
        let b = self.check_lambda(l, named, a, &qs);
        match want {
            // 13.7: a predicate's body is a tested position.
            FnResult::Unknown => self.tested(*body, &b),
            FnResult::Type(None) => {}
            FnResult::Type(Some(r)) => {
                if fits(&b, &r) != Some(false) {
                    let s = self.span(*body);
                    let p = [
                        ("name", name),
                        ("found", print_short(&b)),
                        ("expected", print_short(&r)),
                    ];
                    self.diag("arg-mismatch", s, "body", &p);
                }
            }
        }
    }

    /// Step 3's check of what stands at an `Fn`: a lambda's body, or a
    /// function parameter's listed types (13.3). Returns B.
    fn check_cb(&mut self, cb: Cb, at: NodeId, qs: &[Ty]) -> Ty {
        match cb {
            Cb::Lambda(l, named) => self.check_lambda(l, named, at, qs),
            Cb::Fn(p) => self.check_fn(p, qs),
        }
    }

    /// 13.3: a function parameter given to a library entry, checked as step
    /// 3 checks a lambda: each Q must surely fit the type listed at its
    /// position. B is the function type's result.
    fn check_fn(&mut self, p: NodeId, qs: &[Ty]) -> Ty {
        let Some(g) = self.pfn(p) else {
            return Ty::never();
        };
        for (i, (_, _, pt)) in g.params.iter().enumerate() {
            let q = qs.get(i).cloned().unwrap_or_default();
            self.fit_listed(&q, pt);
        }
        self.result_ty(g)
    }

    fn ident(&mut self, id: NodeId) -> Ty {
        let (root, t) = match &self.res[id.index()] {
            Res::Slot(s) => (Root::Slot(*s), self.slots[*s as usize].clone()),
            Res::Var(v) => (
                Root::Var(*v),
                self.env.data().var_types[*v as usize].clone(),
            ),
            _ => return Ty::never(),
        };
        let p = Path {
            root,
            keys: vec![],
            kind: FactKind::NonNull,
        };
        let t = if self.covered(&p) { t.nonnull() } else { t };
        if self.has_field_fact(&p) {
            self.field_narrowed.insert(id.0);
        }
        let t = self.type_facts(&p, t);
        // F14 5.1: the effect, after the facts of Core, F4 and F5.
        match p.root {
            Root::Var(v) if self.effect(v) => t.nonnull(),
            _ => t,
        }
    }

    /// Whether a fact of a test of a field about exactly this path is in
    /// force (F5 5.2 item 3).
    fn has_field_fact(&self, p: &Path) -> bool {
        self.has_field_fact_at(self.facts.at(&p.root, &p.keys))
    }

    /// `has_field_fact`, with the node of the path in the facts' trie.
    fn has_field_fact_at(&self, at: Option<At>) -> bool {
        // The places are in order: one is visible when the first is.
        self.facts
            .first_field_at(at)
            .is_some_and(|i| i < self.visible)
    }

    /// A rendered expression (7.3): has-opaque is `kind`, has-any a
    /// `dynamic` site; null is accepted.
    fn rendered(&mut self, e: NodeId, t: &Ty) {
        let s = self.span(e);
        if has_opaque(t) {
            self.kind_at(s, "rendered", t);
        } else if has_any(t) {
            self.dyn_site(s);
        }
    }

    /// An operand that must fit a type, with the null rule (1.3, 8.3). `None`
    /// after `kind`.
    fn operand(&mut self, id: NodeId, t: Ty, target: &Ty, template: &str) -> Option<Ty> {
        let s = self.span(id);
        let mut t = t;
        if t.nullable() {
            self.null_at(s, &t);
            t = t.nonnull();
        }
        match fits(&t, target) {
            None => {
                self.kind_at(s, template, &t);
                None
            }
            Some(used) => {
                if used && self.dyn_site(s) {
                    return Some(Ty::never());
                }
                Some(t)
            }
        }
    }

    /// The limits on a type that a node makes (20.5 and 20.7): its size,
    /// tested first and in constant work, then its depth.
    fn depth_check(&mut self, id: NodeId, t: Ty) -> Ty {
        let s = self.span(id);
        let t = self.size_check(s, t);
        if t.depth() > 64 {
            let s = self.span(id);
            self.diag("check-limit", s, "depth", &[]);
            return Ty::never();
        }
        t
    }

    /// The type size limit (20.7): a type over it is
    /// `check-limit` at `span`, and `never` afterwards.
    fn size_check(&mut self, span: Range, t: Ty) -> Ty {
        if t.too_big() {
            self.diag("check-limit", span, "size", &[]);
            return Ty::never();
        }
        t
    }

    fn list(&mut self, id: NodeId, items: &'a [NodeId]) -> Ty {
        let mut j = Ty::never();
        for &item in items {
            // 20.8 item 3: past the check deadline the walk ends.
            if clock::tick() {
                break;
            }
            if let NodeKind::Spread { value } = self.kind(item) {
                let mut t = self.synth(*value);
                let vs = self.span(*value);
                if t.nullable() {
                    self.null_at(vs, &t);
                    t = t.nonnull();
                }
                let tv = t.view().into_owned();
                if takes_any(&t) {
                    if !self.dyn_site(vs) {
                        j = join(&j, &Ty::any());
                    }
                } else if t.is_never() {
                } else if let (1, Some(e)) = (tv.kinds(), &tv.list) {
                    j = join(&j, e);
                } else {
                    self.kind_at(vs, "spread-list", &t);
                }
                self.types[item.index()] = t;
            } else {
                let t = self.synth(item);
                j = join(&j, &t);
            }
        }
        self.depth_check(id, Ty::list(j))
    }

    fn map(&mut self, id: NodeId, entries: &'a [NodeId]) -> Ty {
        // 20.9: at most 32 entries that are a spread or a computed key, or
        // the host's lower limit, as
        // written, counted before any entry is checked. Over the count the
        // map has type `never` and nothing inside it is checked.
        let merges = entries
            .iter()
            .filter(|&&e| {
                matches!(
                    self.kind(e),
                    NodeKind::Spread { .. }
                        | NodeKind::Entry {
                            key: EntryKey::Computed(_),
                            ..
                        }
                )
            })
            .count();
        let cap = ty::merge_cap();
        if merges > cap {
            let s = self.span(id);
            self.diag("check-limit", s, "merges", &[("limit", cap.to_string())]);
            return Ty::never();
        }
        let mut rec = Rec {
            fields: Fields::new(),
            rest: Ty::never(),
            closable: false,
            cache: Default::default(),
            fills: Default::default(),
        };
        for &e in entries {
            if clock::tick() {
                break;
            }
            match self.kind(e) {
                NodeKind::Entry { key, value, .. } => match key {
                    EntryKey::Word(k) | EntryKey::Str(k) => {
                        let t = self.synth(*value);
                        rec.fields.insert(
                            k.clone(),
                            Field {
                                ty: t,
                                optional: false,
                                doc: Default::default(),
                            },
                        );
                    }
                    EntryKey::Computed(k) => {
                        let kt = self.synth(*k);
                        self.operand(*k, kt, &Ty::string(), "key");
                        let v = self.synth(*value);
                        rec = merge(&rec, Ty::map_of(v).record());
                    }
                },
                NodeKind::Spread { value } => {
                    let mut t = self.synth(*value);
                    let vs = self.span(*value);
                    if t.nullable() {
                        self.null_at(vs, &t);
                        t = t.nonnull();
                    }
                    let tv = t.view().into_owned();
                    if takes_any(&t) {
                        if !self.dyn_site(vs) {
                            rec = merge(&rec, None);
                        }
                    } else if t.is_never() {
                    } else if tv.kinds() == 1 && tv.map.is_some() {
                        rec = merge(&rec, tv.record());
                    } else {
                        self.kind_at(vs, "spread-map", &t);
                    }
                    self.types[e.index()] = t;
                }
                _ => {}
            }
        }
        self.depth_check(id, Ty::rec(rec))
    }

    // ---- operators --------------------------------------------------------------

    /// A spine: the left operands of operators and the values of `as` and
    /// `is`. They open no level (13.1, F4 2.8), so a loop goes down the
    /// spine and comes back up, and a long one costs no stack.
    fn spine(&mut self, id: NodeId) -> Ty {
        let mut stack = Vec::new();
        let mut n = id;
        loop {
            let (x, is_as) = match self.kind(n) {
                NodeKind::Binary { x, .. } => (*x, false),
                NodeKind::As { x, .. } => (*x, true),
                _ => break,
            };
            stack.push(n);
            // F12 3.12: the probe is a node of the spine where the value of
            // an `as` or `is` starts, or where an `as` or `is` is a left
            // operand. Every other node is checked through `synth`.
            let reached = match self.kind(x) {
                NodeKind::As { .. } => true,
                NodeKind::Binary { .. } => is_as,
                _ => false,
            };
            if reached {
                self.reach(x);
            }
            n = x;
        }
        let mut cur = self.synth(n);
        // F14 4.4: N of the left operand, carried along a chain of `??`.
        let mut nleft: Vec<Path> = self.null_facts(n);
        // The facts of the left operand, carried along a chain of `&&` and
        // `||` so that a long chain costs no more than its length (20.6).
        let mut carried: Option<(TrueFacts, Vec<Path>)> = None;
        // The facts that a step of `&&`, `||` or `??` put in force for its
        // right operand, and the place below them. They stay in force while
        // the next operator is of the same kind, which only adds the facts
        // its left operand gained: a long chain costs no more than its
        // length (issue #752).
        let mut held: Option<(BinaryOp, usize)> = None;
        while let Some(b) = stack.pop() {
            // 20.8 item 3: each operator is a node checked here.
            if clock::node() {
                break;
            }
            let (op, x, y) = match self.kind(b) {
                NodeKind::Binary { op, x, y } => (op, *x, *y),
                NodeKind::As { form, .. } => {
                    if let Some((_, k)) = held.take() {
                        self.facts.truncate(k);
                    }
                    // What a run of `??`, `&&` or `||` carries ends at an
                    // `as` or `is`: the operator above it reads the facts
                    // of its left operand anew.
                    cur = self.as_step(b, *form, cur);
                    let bs = self.span(b);
                    self.mark(bs);
                    self.types[b.index()] = cur.clone();
                    nleft.clear();
                    carried = None;
                    continue;
                }
                _ => continue,
            };
            if held.is_some_and(|(o, _)| o != *op) {
                if let Some((_, k)) = held.take() {
                    self.facts.truncate(k);
                }
            }
            let left = carried.take();
            cur = match op {
                BinaryOp::And | BinaryOp::Or => {
                    self.tested(x, &cur);
                    let (t, f) = left.unwrap_or_else(|| {
                        let (t, f) = self.facts_of(x);
                        (TrueFacts::Facts(t), f)
                    });
                    // Held, the facts this step puts in force are those the
                    // last step left there.
                    let k = held.map_or(self.facts.len(), |(_, k)| k);
                    let t = if *op == BinaryOp::And {
                        let t = t.facts();
                        if held.is_none() {
                            self.facts.extend(t.iter().cloned());
                        }
                        TrueFacts::Facts(t)
                    } else {
                        if held.is_none() {
                            self.facts.extend(f.iter().cloned());
                        }
                        t
                    };
                    let bt = self.synth(y);
                    // The facts of y are read as if the facts above k were
                    // gone.
                    let seen = std::mem::replace(&mut self.visible, k);
                    let (ty, fy) = self.facts_of(y);
                    self.visible = seen;
                    carried = Some(if *op == BinaryOp::And {
                        let t = self.held_union(k, t.facts(), ty);
                        (TrueFacts::Facts(t), inter(f, fy))
                    } else {
                        let mut sides = t.sides();
                        sides.push(ty);
                        (TrueFacts::Sides(sides), self.held_union(k, f, fy))
                    });
                    held = Some((*op, k));
                    if *op == BinaryOp::And {
                        join(&falsy(&cur), &bt)
                    } else {
                        join(&truthy(&cur), &bt)
                    }
                }
                BinaryOp::Coalesce => {
                    let k = match held {
                        Some((_, k)) => k,
                        None => {
                            let k = self.facts.len();
                            self.facts.extend(nleft.iter().cloned());
                            k
                        }
                    };
                    let bt = self.synth(y);
                    let n = std::mem::take(&mut nleft);
                    let ny = self.null_facts(y);
                    nleft = self.held_union(k, n, ny);
                    held = Some((BinaryOp::Coalesce, k));
                    join(&cur.nonnull(), &bt)
                }
                BinaryOp::Eq | BinaryOp::Ne => {
                    let bt = self.synth(y);
                    // 8.2: not when a side is `never`.
                    if !overlap(&cur, &bt)
                        && !cur.is_never()
                        && !bt.is_never()
                        && !cur.is_exactly_null()
                        && !bt.is_exactly_null()
                    {
                        let s = self.span(b);
                        let p = [("left", print_short(&cur)), ("right", print_short(&bt))];
                        self.diag("never-equal", s, "equality", &p);
                    }
                    Ty::boolean()
                }
                BinaryOp::In | BinaryOp::NotIn => {
                    let bt = self.synth(y);
                    self.in_op(b, x, cur, y, bt)
                }
                _ => {
                    let bt = self.synth(y);
                    self.arith(*op, b, x, cur, y, bt)
                }
            };
            if *op != BinaryOp::Coalesce {
                nleft.clear();
            }
            // 20.7: `??`, `&&` and `||` join their operands.
            let bs = self.span(b);
            self.mark(bs);
            if matches!(op, BinaryOp::And | BinaryOp::Or | BinaryOp::Coalesce) {
                cur = self.size_check(bs, cur);
            }
            self.types[b.index()] = cur.clone();
        }
        if let Some((_, k)) = held {
            self.facts.truncate(k);
        }
        cur
    }

    /// `union(a, b)` for facts `a` held in force above the place `k`: each
    /// fact of `b` that `a` lacks is put in force above them, and the work
    /// follows `b` and the facts about its paths, not `a`.
    fn held_union(&mut self, k: usize, mut a: Vec<Path>, b: Vec<Path>) -> Vec<Path> {
        debug_assert_eq!(self.facts.len(), k + a.len());
        for p in b {
            if !self.facts.held_above(k, &p) {
                self.facts.push(p.clone());
                a.push(p);
            }
        }
        a
    }

    fn number_node(&self, id: NodeId) -> Option<f64> {
        match self.kind(id) {
            NodeKind::Number { value } => Some(*value),
            _ => None,
        }
    }

    fn arith(&mut self, op: BinaryOp, node: NodeId, x: NodeId, a: Ty, y: NodeId, b: Ty) -> Ty {
        let (xs, ys, ns) = (self.span(x), self.span(y), self.span(node));
        let (mut a, mut b) = (a, b);
        if a.nullable() {
            self.null_at(xs, &a);
            a = a.nonnull();
        }
        if b.nullable() {
            self.null_at(ys, &b);
            b = b.nonnull();
        }
        let mut any = false;
        if takes_any(&a) {
            any = true;
            if self.dyn_site(xs) {
                a = Ty::never();
            }
        }
        if takes_any(&b) {
            any = true;
            if self.dyn_site(ys) {
                b = Ty::never();
            }
        }
        any = any && (takes_any(&a) || takes_any(&b));
        let fit = |t: &Ty, target: Ty| fits(t, &target).is_some();
        let order = matches!(
            op,
            BinaryOp::Lt | BinaryOp::Le | BinaryOp::Gt | BinaryOp::Ge
        );
        match op {
            BinaryOp::Add | BinaryOp::Lt | BinaryOp::Le | BinaryOp::Gt | BinaryOp::Ge => {
                let (af, as_) = (fit(&a, Ty::float()), fit(&a, Ty::string()));
                let (bf, bs) = (fit(&b, Ty::float()), fit(&b, Ty::string()));
                let mut kinded = false;
                if !af && !as_ {
                    self.kind_op(xs, "operand", op, &a);
                    kinded = true;
                }
                if !bf && !bs {
                    self.kind_op(ys, "operand", op, &b);
                    kinded = true;
                }
                if !kinded && ((af && !as_ && bs && !bf) || (as_ && !af && bf && !bs)) {
                    let p = [
                        ("op", op_text(op).to_string()),
                        ("left", print_short(&a)),
                        ("right", print_short(&b)),
                    ];
                    self.diag("kind", ns, "operands", &p);
                    kinded = true;
                }
                if order {
                    return Ty::boolean();
                }
                if kinded {
                    return Ty::never();
                }
                if any {
                    return Ty::any();
                }
                if fit(&a, Ty::int()) && fit(&b, Ty::int()) {
                    Ty::int()
                } else if af && bf {
                    Ty::float()
                } else {
                    Ty::string()
                }
            }
            BinaryOp::Sub | BinaryOp::Mul | BinaryOp::Rem | BinaryOp::Div => {
                let mut kinded = false;
                if !fit(&a, Ty::float()) {
                    self.kind_op(xs, "operand", op, &a);
                    kinded = true;
                }
                if !fit(&b, Ty::float()) {
                    self.kind_op(ys, "operand", op, &b);
                    kinded = true;
                }
                let lit = self.number_node(y);
                if op == BinaryOp::Div && lit == Some(0.0) {
                    self.diag("zero-divisor", ys, "default", &[]);
                }
                if matches!(op, BinaryOp::Rem | BinaryOp::Div) && !lit.is_some_and(|v| v != 0.0) {
                    self.site("divide", ns);
                }
                if kinded {
                    return Ty::never();
                }
                if any {
                    return Ty::any();
                }
                if op != BinaryOp::Div && fit(&a, Ty::int()) && fit(&b, Ty::int()) {
                    Ty::int()
                } else {
                    Ty::float()
                }
            }
            BinaryOp::Pow => {
                let mut kinded = false;
                if !fit(&a, Ty::float()) {
                    self.kind_op(xs, "operand", op, &a);
                    kinded = true;
                }
                if !fit(&b, Ty::int()) {
                    self.kind_at(ys, "exponent", &b);
                    kinded = true;
                }
                let yl = self.number_node(y);
                let xl = self.number_node(x);
                if yl.is_none() && !xl.is_some_and(|v| v != 0.0) {
                    self.site("divide", ns);
                }
                if kinded {
                    return Ty::never();
                }
                if any {
                    return Ty::any();
                }
                if fit(&a, Ty::int()) && yl.is_some() {
                    Ty::int()
                } else {
                    Ty::float()
                }
            }
            _ => Ty::never(),
        }
    }

    fn in_op(&mut self, node: NodeId, x: NodeId, a: Ty, y: NodeId, b: Ty) -> Ty {
        let (xs, ys) = (self.span(x), self.span(y));
        let op = match self.kind(node) {
            NodeKind::Binary { op, .. } => *op,
            _ => BinaryOp::In,
        };
        let mut b = b;
        if b.nullable() {
            self.null_at(ys, &b);
            b = b.nonnull();
        }
        if takes_any(&b) {
            self.dyn_site(ys);
            return Ty::boolean();
        }
        if b.is_never() {
            return Ty::boolean();
        }
        let bv = b.view().into_owned();
        if let (1, Some(e)) = (bv.kinds(), &bv.list) {
            if !overlap(&a, e)
                && !a.is_never()
                && !e.is_never()
                && !a.is_exactly_null()
                && !e.is_exactly_null()
            {
                let s = self.span(node);
                let p = [("left", print_short(&a)), ("right", print_short(&b))];
                self.diag("never-equal", s, "in", &p);
            }
            return Ty::boolean();
        }
        if bv.kinds() == 1 && (bv.str.is_some() || bv.map.is_some()) {
            let mut a = a;
            if a.nullable() {
                self.null_at(xs, &a);
                a = a.nonnull();
            }
            match fits(&a, &Ty::string()) {
                None => self.kind_op(xs, "in-left", op, &a),
                Some(true) => {
                    self.dyn_site(xs);
                }
                Some(false) => {}
            }
            return Ty::boolean();
        }
        self.kind_op(ys, "in-right", op, &b);
        Ty::boolean()
    }

    // ---- choice -----------------------------------------------------------------

    fn cond(&mut self, id: NodeId) -> Ty {
        let k = self.facts.len();
        let mut n = id;
        let mut chain: Vec<(NodeId, Ty)> = Vec::new();
        while let NodeKind::Cond {
            test, then, else_, ..
        } = self.kind(n)
        {
            // 20.8 item 3: each `Cond` is a node checked here.
            if clock::node() {
                break;
            }
            let t = self.synth(*test);
            self.tested(*test, &t);
            let (tf, ff) = self.facts_of(*test);
            let k2 = self.facts.len();
            self.facts.extend(tf);
            let bt = self.synth(*then);
            self.facts.truncate(k2);
            self.facts.extend(ff);
            chain.push((n, bt));
            n = *else_;
        }
        let et = self.synth(n);
        self.facts.truncate(k);
        let mut below = et;
        for (c, bt) in chain.into_iter().rev() {
            if clock::tick() {
                break;
            }
            // 11.1: the type of `c ? a : b` is Join(A, B), which with
            // references is not symmetric (F17 12.5 item 4, R310). With
            // none, 20.7: in place, so a long chain of literals is n log n.
            if has_refs_deep(&bt) || has_refs_deep(&below) {
                below = join(&bt, &below);
            } else {
                join_into(&mut below, &bt);
            }
            // 20.7: each `Cond` is tested; the innermost over the limit is
            // reported, and the ones around it see `never`.
            let cs = self.span(c);
            self.mark(cs);
            below = self.size_check(cs, below);
            self.types[c.index()] = below.clone();
        }
        // The type of each `Cond` of the chain is the Join from it down; the
        // outer one is what the walk returns.
        below
    }

    fn lit_ty(l: &Lit) -> Ty {
        match l {
            Lit::Number(v) => {
                if whole(*v) {
                    Ty::int()
                } else {
                    Ty::float()
                }
            }
            Lit::Str(s) => Ty::lit(s),
            Lit::Bool(_) => Ty::boolean(),
            Lit::Null => Ty::null(),
        }
    }

    /// A `match` (11.2), with the guards of F17 4.2 and 4.3: a guard is a
    /// tested position, checked under the facts of its arm, and its true
    /// facts hold in the arm's result. A guarded arm gives later arms no
    /// fact and covers nothing, and only a literal that is `duplicate-case`
    /// by F17 4.1 is ignored.
    fn match_(&mut self, id: NodeId, subject: NodeId, arms: &'a [NodeId]) -> Ty {
        use crate::compile::{lit_key, LitKey};
        let s = self.synth(subject);
        let p = self.path_of(subject);
        let k = self.facts.len();
        let mut acc = Ty::never();
        let mut default = false;
        // The literals of the earlier plain arms: those a later literal is
        // compared with, and those that cover.
        let mut lits: std::collections::HashSet<LitKey> = std::collections::HashSet::new();
        for &a in arms {
            // 20.8 item 3: each arm is a node checked here.
            if clock::node() {
                break;
            }
            let NodeKind::Arm {
                literals,
                guard,
                result,
            } = self.kind(a)
            else {
                continue;
            };
            let plain = guard.is_none();
            let mut has_null = false;
            // F14 4.3: the literals of this arm that 11.2 does not ignore.
            let mut kept: Vec<&Lit> = Vec::new();
            // The literals of this arm, so far.
            let mut own: std::collections::HashSet<LitKey> = std::collections::HashSet::new();
            // F5 5.3: the strings of this arm, and whether every literal of
            // it is a string.
            let mut strs: BTreeSet<String> = BTreeSet::new();
            let mut all_strings = literals.is_some();
            match literals {
                None => default |= plain,
                Some(ls) => {
                    for l in ls {
                        let key = lit_key(&l.lit);
                        let dup = lits.contains(&key) || own.contains(&key);
                        match &l.lit {
                            Lit::Str(x) => {
                                if !dup {
                                    strs.insert(x.clone());
                                }
                            }
                            _ => all_strings = false,
                        }
                        // 11.2: a literal that is `duplicate-case` is
                        // ignored here.
                        if dup {
                            continue;
                        }
                        own.insert(key);
                        kept.push(&l.lit);
                        // 11.2: the conditions of `==` (8.2).
                        if !matches!(l.lit, Lit::Null)
                            && !s.is_never()
                            && !s.is_exactly_null()
                            && !overlap(&Self::lit_ty(&l.lit), &s)
                        {
                            let p = [("type", print_short(&s)), ("text", self.text(l.span))];
                            self.diag("never-equal", l.span, "match", &p);
                        }
                        has_null |= matches!(l.lit, Lit::Null);
                    }
                }
            }
            let arm_start = self.facts.len();
            let (held, failed) = if strs.is_empty() {
                (vec![], vec![])
            } else {
                self.match_facts(subject, &strs)
            };
            if all_strings {
                self.facts.extend(held);
            }
            // F14 4.3: the arm of `null` alone, on a member path.
            if matches!(kept.as_slice(), [Lit::Null]) {
                if let Some(m) = self.member_of(subject) {
                    self.facts.push(Path {
                        kind: FactKind::Null,
                        ..m
                    });
                }
            }
            // F17 4.2: the guard, under the facts of its arm; its true
            // facts hold in the result. Its false facts hold nowhere.
            if let Some(g) = guard {
                let gt = self.synth(*g);
                self.tested(*g, &gt);
                let (tf, _) = self.facts_of(*g);
                self.facts.extend(tf);
            }
            let rt = self.synth(*result);
            self.facts.truncate(arm_start);
            join_into(&mut acc, &rt);
            // F17 4.3: a guarded arm gives later arms nothing.
            if plain {
                // Every later arm, `_` included, under {p: not all(Mi, f, S)}.
                self.facts.extend(failed);
                if has_null {
                    if let Some(p) = &p {
                        self.facts.push(p.clone());
                    }
                }
                lits.extend(own);
            }
        }
        self.facts.truncate(k);
        if !default && !s.is_never() {
            let covered = finite_values(&s).is_some_and(|vals| {
                vals.iter().all(|v| {
                    lits.contains(&match v {
                        FiniteValue::Null => LitKey::Null,
                        FiniteValue::Bool(b) => LitKey::Bool(*b),
                        FiniteValue::Str(s) => LitKey::Str(s.clone()),
                    })
                })
            });
            if !covered {
                let sp = self.span(id);
                self.diag(
                    "non-exhaustive",
                    sp,
                    "default",
                    &[("type", print_short(&s))],
                );
            }
        }
        acc
    }

    // ---- patterns -----------------------------------------------------------------

    fn set_names(&mut self, pat: NodeId, t: &Ty) {
        match &self.res[pat.index()] {
            Res::Bind(s) => self.slots[*s as usize] = t.clone(),
            Res::PatSlots { fields, rest } => {
                for s in fields.iter().flatten().chain(rest.iter()) {
                    self.slots[*s as usize] = t.clone();
                }
                if let NodeKind::ListPat { elems, .. } = self.kind(pat) {
                    for e in elems {
                        self.set_names(e.pat, t);
                    }
                }
            }
            _ => {}
        }
    }

    /// Bind a pattern against a type (12.2). `bound` is the span of the
    /// value bound (12.3).
    fn bind_pattern(&mut self, pat: NodeId, v: Ty, bound: Range) {
        match self.kind(pat) {
            NodeKind::NamePat { .. } => self.set_names(pat, &v),
            NodeKind::MapPat { fields, rest } => {
                let mut v = v;
                if v.nullable() {
                    self.null_at(bound, &v);
                    v = v.nonnull();
                }
                if takes_any(&v) {
                    let t = if self.dyn_site(bound) {
                        Ty::never()
                    } else {
                        Ty::any()
                    };
                    self.set_names(pat, &t);
                    for f in fields {
                        if let Some(d) = f.default {
                            self.synth(d);
                        }
                    }
                    return;
                }
                let vv = v.view().into_owned();
                if v.is_never() || !(vv.kinds() == 1 && vv.map.is_some()) {
                    if !v.is_never() {
                        self.kind_at(bound, "pattern-map", &v);
                    }
                    self.set_names(pat, &Ty::never());
                    // 12.2: a default is always checked.
                    for f in fields {
                        if let Some(d) = f.default {
                            self.synth(d);
                        }
                    }
                    return;
                }
                let Some(rec) = vv.map.as_deref().cloned() else {
                    return;
                };
                // The record read: flat(U) for a union (F5 2.3); a
                // reference prints by its name (F17 12.6 item 4).
                let flat_v = if v.is_one_ref() {
                    v.clone()
                } else {
                    Ty::rec(rec.clone())
                };
                let slots = match &self.res[pat.index()] {
                    Res::PatSlots { fields, rest } => (fields.clone(), *rest),
                    _ => (Vec::new(), None),
                };
                for (i, f) in fields.iter().enumerate() {
                    let t = match f.default {
                        Some(d) => {
                            let read = match rec.fields.get(&f.key) {
                                Some(fl) if !fl.optional => fl.ty.clone(),
                                Some(fl) => fl.ty.clone().with_null(),
                                None if rec.rest.view().any => Ty::any(),
                                None if rec.rest.is_never() => {
                                    self.field_diag("no-field", f.key_span, &f.key, &flat_v);
                                    Ty::never()
                                }
                                None => rec.rest.clone().with_null(),
                            };
                            let dt = self.synth(d);
                            // 20.7: on the value bound.
                            let t = join(&read.nonnull(), &dt);
                            self.size_check(bound, t)
                        }
                        None => match rec.fields.get(&f.key) {
                            Some(fl) if !fl.optional => fl.ty.clone(),
                            Some(fl) => {
                                self.pattern_absent(f.key_span, &f.key, &flat_v);
                                fl.ty.clone()
                            }
                            None if rec.rest.view().any => {
                                // 18.3: the site is on the key.
                                if self.dyn_site(f.key_span) {
                                    Ty::never()
                                } else {
                                    Ty::any()
                                }
                            }
                            None if rec.rest.is_never() => {
                                self.field_diag("no-field", f.key_span, &f.key, &flat_v);
                                Ty::never()
                            }
                            None => {
                                self.pattern_absent(f.key_span, &f.key, &flat_v);
                                rec.rest.clone()
                            }
                        },
                    };
                    if let Some(Some(s)) = slots.0.get(i) {
                        self.slots[*s as usize] = t;
                    }
                }
                if rest.is_some() {
                    let mut r = rec.clone();
                    for f in fields {
                        r.fields.remove(&f.key);
                    }
                    if let Some(s) = slots.1 {
                        self.slots[s as usize] = Ty::rec(r);
                    }
                }
            }
            NodeKind::ListPat { elems, rest } => {
                let mut v = v;
                if v.nullable() {
                    self.null_at(bound, &v);
                    v = v.nonnull();
                }
                if takes_any(&v) {
                    let t = if self.dyn_site(bound) {
                        Ty::never()
                    } else {
                        Ty::any()
                    };
                    self.set_names(pat, &t);
                    for e in elems {
                        match e.default {
                            Some(d) => {
                                self.synth(d);
                            }
                            None => {
                                // 18.3.
                                let s = self.span(e.pat);
                                self.site("index", s);
                            }
                        }
                    }
                    return;
                }
                let vv = v.view().into_owned();
                if v.is_never() || !(vv.kinds() == 1 && vv.list.is_some()) {
                    if !v.is_never() {
                        self.kind_at(bound, "pattern-list", &v);
                    }
                    self.set_names(pat, &Ty::never());
                    // 12.2: a default is always checked.
                    for e in elems {
                        if let Some(d) = e.default {
                            self.synth(d);
                        }
                    }
                    return;
                }
                let Some(e) = vv.list.as_deref().cloned() else {
                    return;
                };
                for el in elems {
                    let t = match el.default {
                        Some(d) => {
                            let dt = self.synth(d);
                            let t = join(&e.nonnull(), &dt);
                            self.size_check(bound, t)
                        }
                        None => {
                            let s = self.span(el.pat);
                            self.site("index", s);
                            e.clone()
                        }
                    };
                    self.set_names(el.pat, &t);
                }
                if rest.is_some() {
                    if let Res::PatSlots { rest: Some(s), .. } = self.res[pat.index()] {
                        self.slots[s as usize] = v.clone();
                    }
                }
            }
            _ => {}
        }
    }

    // ---- chains -------------------------------------------------------------------

    fn chain(&mut self, top: NodeId) -> Ty {
        let inner = match self.kind(top) {
            NodeKind::OptChain { x } => *x,
            _ => top,
        };
        let mut steps = Vec::new();
        let mut n = inner;
        loop {
            match self.kind(n) {
                NodeKind::Member { .. } if matches!(self.res[n.index()], Res::Constant(_)) => break,
                NodeKind::Member { x, .. } | NodeKind::Index { x, .. } => {
                    steps.push(n);
                    n = *x;
                }
                NodeKind::MethodCall { x, .. }
                    if !matches!(self.res[n.index()], Res::CallHost(_) | Res::CallLib(_)) =>
                {
                    steps.push(n);
                    n = *x;
                }
                NodeKind::Each { x: Some(x), .. } => {
                    steps.push(n);
                    n = *x;
                }
                _ => break,
            }
        }
        let mut cur = self.synth(n);
        let mut path = match self.kind(n) {
            NodeKind::Ident { .. } => self.path_of(n),
            _ => None,
        };
        // The node of the path in the facts' trie, walked a key at a time.
        let mut at = path.as_ref().and_then(|p| self.facts.at(&p.root, &p.keys));
        let mut skipped = false;
        let mut recv = n;
        for &s in steps.iter().rev() {
            // 20.8 item 3: each step is a node checked here.
            if clock::node() {
                break;
            }
            let rs = self.span(recv);
            let optional = match self.kind(s) {
                NodeKind::Member { optional, .. }
                | NodeKind::Index { optional, .. }
                | NodeKind::MethodCall { optional, .. }
                | NodeKind::Each { optional, .. } => *optional,
                _ => false,
            };
            if cur.nullable() {
                if optional {
                    skipped = true;
                } else {
                    self.null_at(rs, &cur);
                }
                cur = cur.nonnull();
            }
            // F7 5.1: a projection.
            if let NodeKind::Each { reads, star, .. } = self.kind(s) {
                let (t, skip) = self.projection(cur, reads, rs, *star, optional);
                skipped |= skip;
                cur = t;
                path = None;
                self.types[s.index()] = cur.clone();
                recv = s;
                continue;
            }
            if !(takes_any(&cur) || cur.is_never() || cur.view().kinds() == 1) {
                self.kind_at(rs, "receiver", &cur);
                cur = Ty::never();
            }
            let key: Option<(String, Range)> = match self.kind(s) {
                NodeKind::Member {
                    name, name_span, ..
                } => Some((name.clone(), *name_span)),
                NodeKind::Index { index, .. } => match self.kind(*index) {
                    // A `String` key reads a field of a record (9.2). On any
                    // other receiver it is an index like any other.
                    NodeKind::String { value, .. }
                        if cur.view().map.is_some() || takes_any(&cur) || cur.is_never() =>
                    {
                        Some((value.clone(), self.span(*index)))
                    }
                    _ => None,
                },
                _ => None,
            };
            // The path grows in place: a copy at each step would make a
            // long chain cost the square of its length.
            let (next_path, next_at) = match (path.take(), &key) {
                (Some(mut p), Some((k, _))) => {
                    p.keys.push(k.clone());
                    (Some(p), self.facts.child(at, k))
                }
                _ => (None, None),
            };
            cur = if takes_any(&cur) {
                let rejected = self.dyn_site(rs);
                match self.kind(s) {
                    NodeKind::Index { index, .. } => {
                        self.synth(*index);
                        // 9.3: a plain index step on an `any`
                        // receiver is an `index` site too.
                        // A rejected `dynamic` site makes the receiver
                        // `never`, which records nothing more.
                        if !optional && !rejected {
                            let ss = self.span(s);
                            self.site("index", ss);
                        }
                    }
                    NodeKind::MethodCall { args, name, .. } => {
                        self.any_args(args);
                        // 13.3: the call may fail as a library
                        // method marked `!` (not a removed one, `03-host.md` 3.3.1) or an
                        // opaque type's method marked `!` would.
                        if !rejected {
                            let ss = self.span(s);
                            let lib = library::records().iter().enumerate().any(|(i, r)| {
                                r.receiver.is_some()
                                    && r.name == name.name
                                    && r.sig.fails
                                    && !self.env.data().removed.contains(&i)
                            });
                            if lib {
                                self.site("value", ss);
                            }
                            let host = self
                                .env
                                .data()
                                .methods
                                .iter()
                                .any(|m| m.name == name.name && m.sig.fails);
                            if host {
                                self.site("host", ss);
                            }
                        }
                    }
                    _ => {}
                }
                if rejected {
                    Ty::never()
                } else {
                    Ty::any()
                }
            } else if cur.is_never() {
                match self.kind(s) {
                    NodeKind::Index { index, .. } => {
                        self.synth(*index);
                    }
                    NodeKind::MethodCall { args, .. } => self.plain_args(args),
                    _ => {}
                }
                Ty::never()
            } else {
                match self.kind(s) {
                    NodeKind::MethodCall { name, args, x, .. } => {
                        self.method(s, *x, cur, &name.name, name.span, args)
                    }
                    NodeKind::Index { index, .. } if key.is_none() => {
                        self.index(s, rs, cur, *index, optional)
                    }
                    _ => {
                        let (k, ks) = key.clone().unwrap_or_default();
                        if let NodeKind::Index { index, .. } = self.kind(s) {
                            self.types[index.index()] = Ty::lit(&k);
                        }
                        let present = next_path.is_some() && self.facts.covered_at(next_at);
                        // 9.2: the last step of a coalesced read is read by
                        // its own column, which on a record is the column
                        // "Optional". The null step before it stays plain.
                        let coalesced = self.coalesced[s.index()];
                        self.read_field(&cur, &k, ks, rs, optional || coalesced, present)
                    }
                }
            };
            path = next_path;
            at = next_at;
            let ss = self.span(s);
            self.mark(ss);
            if path.is_some() && self.facts.covered_at(at) {
                cur = cur.nonnull();
            }
            if let Some(p) = &path {
                if self.has_field_fact_at(at) {
                    self.field_narrowed.insert(s.0);
                }
                cur = self.type_facts_at(p, at, cur);
            }
            self.types[s.index()] = cur.clone();
            recv = s;
        }
        if skipped {
            cur = cur.with_null();
        }
        cur
    }

    /// F7 5.1, 5.2: the type of a projection whose first star's receiver
    /// has the type `cur` after the null step; and whether a `?.[*]` on
    /// `any` makes the chain's type take null.
    fn projection(
        &mut self,
        cur: Ty,
        reads: &'a [NodeId],
        rs: Range,
        star: Range,
        optional: bool,
    ) -> (Ty, bool) {
        let elem = if takes_any(&cur) {
            if self.dyn_site(rs) {
                self.synth_indexes(reads);
                return (Ty::never(), false);
            }
            Ty::any()
        } else if cur.is_never() {
            self.synth_indexes(reads);
            return (Ty::never(), false);
        } else if let (1, Some(e)) = (cur.view().kinds(), &cur.view().list) {
            e.as_ref().clone()
        } else {
            // A receiver of two kinds or more takes the rule of 9.1 step 4.
            let t = if cur.view().kinds() > 1 {
                "receiver"
            } else {
                "star"
            };
            self.kind_at(rs, t, &cur);
            self.synth_indexes(reads);
            return (Ty::never(), false);
        };
        let mut skipped_elem = false;
        let mut failed = false;
        let u = self.proj_level(elem, reads, Some(star), &mut skipped_elem, &mut failed);
        if failed {
            return (Ty::never(), false);
        }
        let u = if skipped_elem { u.with_null() } else { u };
        (Ty::list(u), optional && takes_any(&cur))
    }

    /// The reads of one level of a projection, from the element type.
    /// `star`: the star span of the level, the receiver of its first read;
    /// `None` takes it from the `Each` that holds the reads.
    fn proj_level(
        &mut self,
        elem: Ty,
        reads: &'a [NodeId],
        star: Option<Range>,
        skipped_elem: &mut bool,
        failed: &mut bool,
    ) -> Ty {
        let mut cur = elem;
        let mut rs = star.unwrap_or_else(|| {
            reads
                .first()
                .map(|&r| match self.kind(r) {
                    NodeKind::Member { x, .. } | NodeKind::Index { x, .. } => self.span(*x),
                    _ => self.span(r),
                })
                .unwrap_or_default()
        });
        for &r in reads {
            if let NodeKind::Each {
                reads: inner,
                optional,
                star,
                ..
            } = self.kind(r)
            {
                if cur.nullable() {
                    if *optional {
                        *skipped_elem = true;
                    } else {
                        self.null_at(rs, &cur);
                    }
                    cur = cur.nonnull();
                }
                let e = if takes_any(&cur) {
                    if self.dyn_site(rs) {
                        *failed = true;
                        return Ty::never();
                    }
                    if *optional {
                        *skipped_elem = true;
                    }
                    Ty::any()
                } else if cur.is_never() {
                    Ty::never()
                } else if let (1, Some(e)) = (cur.view().kinds(), &cur.view().list) {
                    e.as_ref().clone()
                } else {
                    let t = if cur.view().kinds() > 1 {
                        "receiver"
                    } else {
                        "star"
                    };
                    self.kind_at(rs, t, &cur);
                    *failed = true;
                    self.synth_indexes(inner);
                    return Ty::never();
                };
                let t = self.proj_level(e, inner, Some(*star), skipped_elem, failed);
                self.types[r.index()] = t.clone();
                return t;
            }
            let optional = match self.kind(r) {
                NodeKind::Member { optional, .. } | NodeKind::Index { optional, .. } => *optional,
                _ => false,
            };
            if cur.nullable() {
                if optional {
                    *skipped_elem = true;
                } else {
                    self.null_at(rs, &cur);
                }
                cur = cur.nonnull();
            }
            let before = self.diags.len();
            if !(takes_any(&cur) || cur.is_never() || cur.view().kinds() == 1) {
                self.kind_at(rs, "receiver", &cur);
                cur = Ty::never();
            }
            cur = if takes_any(&cur) {
                let rejected = self.dyn_site(rs);
                if let NodeKind::Index { index, .. } = self.kind(r) {
                    self.synth(*index);
                    if !optional && !rejected {
                        let ss = self.span(r);
                        self.site("index", ss);
                    }
                }
                if rejected {
                    *failed = true;
                    Ty::never()
                } else {
                    Ty::any()
                }
            } else if cur.is_never() {
                if let NodeKind::Index { index, .. } = self.kind(r) {
                    self.synth(*index);
                }
                Ty::never()
            } else {
                match self.kind(r) {
                    NodeKind::Member {
                        name, name_span, ..
                    } => self.read_field(&cur, name, *name_span, rs, optional, false),
                    NodeKind::Index { index, .. } => match self.kind(*index) {
                        NodeKind::String { value, .. } if cur.view().map.is_some() => {
                            let is = self.span(*index);
                            self.types[index.index()] = Ty::lit(value);
                            self.read_field(&cur, value, is, rs, optional, false)
                        }
                        _ => self.index(r, rs, cur, *index, optional),
                    },
                    _ => Ty::never(),
                }
            };
            if cur.is_never() && self.diags.len() > before {
                *failed = true;
            }
            self.types[r.index()] = cur.clone();
            rs = self.span(r);
        }
        cur
    }

    /// The index expressions of a projection's reads, synthesized where the
    /// reads report nothing (`05-types.md` 9.4).
    fn synth_indexes(&mut self, reads: &'a [NodeId]) {
        for &r in reads {
            match self.kind(r) {
                NodeKind::Index { index, .. } => {
                    self.synth(*index);
                }
                NodeKind::Each { reads, .. } => self.synth_indexes(reads),
                _ => {}
            }
        }
    }

    /// A read of a field (9.2).
    fn read_field(
        &mut self,
        cur: &Ty,
        key: &str,
        ks: Range,
        rs: Range,
        optional: bool,
        present: bool,
    ) -> Ty {
        let view = cur.view();
        let Some(rec) = view.record() else {
            // F19 3.4 row 5: a field named in the `wrong` list of a function.
            match crate::feedback::field_read_fix(self.env, key) {
                Some(fix) => {
                    let p = [("type", print_short(cur)), ("fix", fix)];
                    self.diag("kind", rs, "field-read-hint", &p);
                }
                None => self.kind_at(rs, "field-read", cur),
            }
            return Ty::never();
        };
        // The record read: flat(U) for a union (F5 2.3). A receiver that is
        // a reference prints by its name (F17 12.6 item 4).
        let flat = if cur.is_one_ref() {
            cur.clone()
        } else {
            Ty::rec(rec.clone())
        };
        let cur = &flat;
        match rec.fields.get(key) {
            Some(f) if !f.optional || present => f.ty.clone(),
            Some(f) => {
                if optional {
                    f.ty.clone().with_null()
                } else {
                    self.field_diag("maybe-absent", ks, key, cur);
                    f.ty.clone()
                }
            }
            None if rec.rest.view().any => {
                // 10.4: under a fact the read cannot fail.
                if !optional && !present && self.dyn_site(rs) {
                    return Ty::never();
                }
                Ty::any()
            }
            None if rec.rest.is_never() => {
                self.field_diag("no-field", ks, key, cur);
                Ty::never()
            }
            None => {
                if present {
                    rec.rest.clone()
                } else if optional {
                    rec.rest.clone().with_null()
                } else {
                    self.field_diag("maybe-absent", ks, key, cur);
                    rec.rest.clone()
                }
            }
        }
    }

    /// An index read with an expression that is not a `String` node (9.2).
    fn index(&mut self, s: NodeId, rs: Range, cur: Ty, index: NodeId, optional: bool) -> Ty {
        let it = self.synth(index);
        let ss = self.span(s);
        let view = cur.view().into_owned();
        if let Some(rec) = view.record() {
            let any_rest = rec.rest.view().any;
            // One mistake, one diagnostic.
            if self.operand(index, it, &Ty::string(), "key").is_none() {
                return Ty::never();
            }
            // 20.7: V, the Join of every field type and the rest, is tested
            // at the `Index`. The Join stops once it passes the limit, so no
            // work is done past it; over it the read has type `never`, and
            // its other diagnostics are reported as before.
            let mut v = Ty::never();
            for t in rec
                .fields
                .values()
                .map(|f| &f.ty)
                .chain(std::iter::once(&rec.rest))
            {
                if clock::tick() || v.too_big() {
                    break;
                }
                join_into(&mut v, t);
            }
            let over = v.too_big();
            let v = self.size_check(ss, v);
            if optional {
                return if over { v } else { v.with_null() };
            }
            if any_rest {
                if self.dyn_site(rs) {
                    return Ty::never();
                }
            } else {
                let is = self.span(index);
                self.diag("maybe-absent", is, "index", &[("type", print_short(&cur))]);
            }
            return v;
        }
        let elem = if let Some(e) = &view.list {
            e.as_ref().clone()
        } else if view.str.is_some() {
            Ty::string()
        } else {
            self.kind_at(rs, "index-read", &cur);
            return Ty::never();
        };
        self.operand(index, it, &Ty::int(), "index");
        if optional {
            elem.with_null()
        } else {
            self.site("index", ss);
            elem
        }
    }

    // ---- calls --------------------------------------------------------------------

    /// The lambda of a lambda argument (13.2).
    fn lambda_of(&self, a: NodeId) -> Option<(NodeId, bool)> {
        match (self.kind(a), &self.res[a.index()]) {
            (NodeKind::Lambda { .. }, _) => Some((a, false)),
            (_, Res::LambdaRef(l)) => Some((*l, true)),
            // 13.9: a reference of a lambda to its own name is a lambda
            // argument that is not checked. Only the bare name is one (13.2):
            // a call of the name is a plain argument.
            (NodeKind::Ident { .. }, Res::SelfRef(l)) => Some((*l, true)),
            _ => None,
        }
    }

    fn plain_args(&mut self, args: &'a [NodeId]) {
        for &a in args {
            if !self.is_lambda_arg(a) {
                self.synth(a);
            }
        }
    }

    /// The arguments of a method call on `any` (13.3): plain arguments are
    /// synthesized, and each lambda is checked with `any` parameters.
    fn any_args(&mut self, args: &'a [NodeId]) {
        for &a in args {
            // F17 13.3: each value passed to a function parameter is `any`,
            // which surely fits only `any`.
            if let Some(g) = self.fn_ref(a).and_then(|p| self.pfn(p)) {
                for (_, _, pt) in &g.params {
                    self.fit_listed(&Ty::any(), pt);
                }
                continue;
            }
            match self.lambda_of(a) {
                None => {
                    self.synth(a);
                }
                Some(_) if matches!(self.res[a.index()], Res::SelfRef(_)) => {}
                // 13.2 rule 8: not checked.
                Some(_) if self.is_higher_order(a) => {}
                Some((l, named)) => {
                    let n = match self.kind(l) {
                        NodeKind::Lambda { params, .. } => params.len(),
                        _ => 0,
                    };
                    self.check_lambda(l, named, a, &vec![Ty::any(); n]);
                }
            }
        }
    }

    fn method(
        &mut self,
        s: NodeId,
        x: NodeId,
        cur: Ty,
        name: &str,
        name_span: Range,
        args: &'a [NodeId],
    ) -> Ty {
        // The receiver, as argument zero, is fitted with its type after the
        // null step of 9.1, not as the chain before it gave it.
        self.types[x.index()] = cur.clone();
        let view = cur.view().into_owned();
        let kind = if view.str.is_some() {
            Some(crate::value::Kind::String)
        } else if view.list.is_some() {
            Some(crate::value::Kind::List)
        } else if view.map.is_some() {
            Some(crate::value::Kind::Map)
        } else {
            None
        };
        if let Some(k) = kind {
            if let Some(i) = self.env.lib_method(k, name) {
                let rec = &library::records()[i];
                return self.call(Callee::Lib(rec), Some((x, cur)), args, s, true);
            }
        } else if let Some(t) = view.opaque.iter().next() {
            if let Some(mi) = self.env.method(t, name) {
                let d = self.env.data();
                let m = &d.methods[mi];
                let callee = Callee::Host(&m.sig, m.sig.fails, m.names(&d.names));
                return self.call(callee, None, args, s, true);
            }
        }
        // F19 3.4 rows 1 and 4: the one kind of the receiver, null left out.
        let one = {
            let kinds = [
                (view.num.is_some(), "number"),
                (view.str.is_some(), "string"),
                (view.list.is_some(), "list"),
                (view.map.is_some(), "map"),
                (view.boolean, "bool"),
                (
                    !view.opaque.is_empty() || !view.refs.is_empty() || view.any,
                    "other",
                ),
            ];
            let mut on = kinds.iter().filter(|(b, _)| *b);
            match (on.next(), on.next()) {
                (Some((_, k)), None) => Some(*k),
                _ => None,
            }
        };
        match crate::feedback::method_fix(self.env, one, name) {
            Some(fix) => {
                let p = [
                    ("type", print_short(&cur)),
                    ("name", name.to_string()),
                    ("fix", fix),
                ];
                self.diag("no-method", name_span, "hint", &p);
            }
            None => {
                let p = [("type", print_short(&cur)), ("name", name.to_string())];
                self.diag("no-method", name_span, "default", &p);
            }
        }
        self.plain_args(args);
        Ty::never()
    }

    /// Solve one call of a library entry, a host function or a host method
    /// (13.5).
    fn call(
        &mut self,
        callee: Callee<'_>,
        recv: Option<(NodeId, Ty)>,
        args: &'a [NodeId],
        call: NodeId,
        method: bool,
    ) -> Ty {
        let cs = self.span(call);
        // A host signature's names are those of the environment that
        // declared it (F4 3.4 item 1).
        let names: &Names = match &callee {
            Callee::Host(_, _, n) => n,
            Callee::Lib(_) => self.opaque(),
        };
        let (sig, recv_text, narrows, tested, renders, site) = match &callee {
            Callee::Lib(r) => (
                &r.sig,
                r.recv.as_ref(),
                r.narrows,
                r.tested.clone(),
                r.renders.clone(),
                if r.sig.fails { Some("value") } else { None },
            ),
            Callee::Host(s, f, _) => (
                *s,
                None,
                false,
                Vec::new(),
                Vec::new(),
                if *f { Some("host") } else { None },
            ),
        };
        let list_index_of = matches!(
            &callee,
            Callee::Lib(r)
                if r.name == "indexOf"
                    && r.receiver == Some(crate::value::Kind::List)
                    && r.group.is_none()
        );
        let sig: Sig = sig.clone();
        let recv_text = recv_text.cloned();
        let name = self.call_name(call);
        // 1. Count.
        let n = args.len();
        if n < sig.required() || sig.at_most().is_some_and(|m| n > m) {
            if method {
                // `f08-errors.md` 3.5 item 5: argument zero is not counted.
                let template = match sig.at_most() {
                    None => "at-least",
                    Some(m) if m == sig.required() => "exact",
                    Some(_) => "range",
                };
                let p = [
                    ("name", name.clone()),
                    ("count", n.to_string()),
                    ("required", sig.required().to_string()),
                    ("most", sig.at_most().unwrap_or_default().to_string()),
                ];
                self.diag("arity", cs, template, &p);
            }
            self.plain_args(args);
            return Ty::never();
        }
        let mut sol = Solutions::new();
        // 2. Plain arguments, the receiver first.
        if let (Some(rt), Some((_, rty))) = (&recv_text, &recv) {
            bind(rt, rty, &mut sol);
        }
        let mut plain: Vec<(NodeId, text::Type, Ty)> = Vec::new();
        let mut lambdas: Vec<(NodeId, Cb, text::FnType)> = Vec::new();
        for (i, &a) in args.iter().enumerate() {
            let Some(p) = sig.param_at(i) else { continue };
            // F17 13.2 rule 8: a higher-order lambda is reported by the
            // static rules alone, and not checked.
            if self.is_higher_order(a) {
                continue;
            }
            // F17 13.3: a function parameter given on stands for a lambda.
            if let Some(fp) = self.fn_ref(a) {
                match &p.ty {
                    ParamType::Fn(f) => lambdas.push((a, Cb::Fn(fp), f.clone())),
                    ParamType::Type(_) => {
                        if method {
                            let s = self.span(a);
                            let pa = [("param", p.name.clone()), ("name", name.clone())];
                            self.diag("not-a-value", s, "argument", &pa);
                        }
                    }
                }
                continue;
            }
            match (&p.ty, self.lambda_of(a)) {
                (ParamType::Fn(_), None) => {
                    self.synth(a);
                    let s = self.span(a);
                    // F17 13.3: the hint for a parameter written as a name.
                    let plain_param = matches!(
                        (self.kind(a), &self.res[a.index()]),
                        (NodeKind::Ident { .. }, Res::Slot(s)) if self.plain_params.contains(s)
                    );
                    if plain_param {
                        let pa = [("name", self.text(s))];
                        self.diag("arg-mismatch", s, "parameter-at-fn", &pa);
                    } else {
                        let pa = [("param", p.name.clone()), ("name", name.clone())];
                        self.diag("arg-mismatch", s, "function", &pa);
                    }
                }
                (ParamType::Type(_), Some(_)) => {
                    if method {
                        let s = self.span(a);
                        let pa = [("param", p.name.clone()), ("name", name.clone())];
                        self.diag("not-a-value", s, "argument", &pa);
                    }
                }
                (ParamType::Type(t), None) => {
                    let at = self.synth(a);
                    if tested.contains(&i) {
                        self.tested(a, &at);
                    }
                    if renders.contains(&p.name) {
                        self.rendered(a, &at);
                    }
                    let pt = match (p.rest, t) {
                        (true, text::Type::List(e)) => e.as_ref().clone(),
                        _ => t.clone(),
                    };
                    bind(&pt, &at, &mut sol);
                    plain.push((a, pt, at));
                }
                // 13.9: a reference of a lambda to its own name is not
                // checked.
                (ParamType::Fn(_), Some(_)) if matches!(self.res[a.index()], Res::SelfRef(_)) => {}
                (ParamType::Fn(f), Some((l, named))) => {
                    lambdas.push((a, Cb::Lambda(l, named), f.clone()))
                }
            }
        }
        // 20.7: each solution is tested when it is made; over the limit, the
        // call is not checked further.
        if sol.values().any(|t| t.too_big()) {
            self.diag("check-limit", cs, "size", &[]);
            return Ty::never();
        }
        // 3. Lambda arguments.
        let mut narrowed: Option<Ty> = None;
        for (a, cb, f) in lambdas {
            let as_ = self.span(a);
            // The parameters the lambda declares; for a function parameter,
            // its listed count (F17 13.3).
            let declared = match cb {
                Cb::Lambda(l, _) => match self.kind(l) {
                    NodeKind::Lambda { params, .. } => params.len(),
                    _ => continue,
                },
                Cb::Fn(p) => crate::compile::listed_count(self.ast, p),
            };
            if declared > f.params.len() {
                if method {
                    let p = [("name", name.clone()), ("most", f.params.len().to_string())];
                    self.diag("arity", as_, "parameters", &p);
                }
                continue;
            }
            // 13.5 step 3: only the parameters the lambda declares.
            if f.params
                .iter()
                .take(declared)
                .any(|(_, q)| vars(q).iter().any(|v| !sol.contains_key(v)))
            {
                self.diag("cannot-infer", as_, "default", &[("name", name.clone())]);
                continue;
            }
            let qs: Vec<Ty> = f
                .params
                .iter()
                .map(|(_, q)| substitute(q, names, &sol))
                .collect();
            let (dn, sn) = (self.diags.len(), self.sites.len());
            let before = sol.clone();
            let b = self.check_cb(cb, a, &qs);
            // The body; for a function parameter, the argument (F17 13.3).
            let body = match cb {
                Cb::Lambda(l, _) => match self.kind(l) {
                    NodeKind::Lambda { body, .. } => *body,
                    _ => l,
                },
                Cb::Fn(_) => a,
            };
            let bs = self.span(body);
            match &f.result {
                // F17 13.3: with R `unknown`, nothing more is done for a
                // function parameter: there is no body to test, and it
                // narrows nothing.
                None if matches!(cb, Cb::Fn(_)) => {}
                None => {
                    // 13.7: a predicate.
                    self.tested(body, &b);
                    if let (true, Cb::Lambda(l, _)) = (narrows, cb) {
                        narrowed = Some(self.narrow(l, &qs));
                    }
                }
                Some(r) => {
                    let rv = vars(r);
                    // 3a, as F17 5.6 reads it for an R that is not the
                    // `Var` itself: it fires when B does not fit R with the
                    // `Var` replaced by A0, or fits it only by a fit that
                    // used any. For `reduce`, R is the `Var`, and R so
                    // replaced is A0.
                    let seed = rv
                        .iter()
                        .find(|x| {
                            f.params.iter().any(|(_, q)| vars(q).contains(x))
                                && before.contains_key(x)
                        })
                        .filter(|_| {
                            let r0 = substitute(r, names, &before);
                            fits(&b, &r0) != Some(false)
                        });
                    if let Some(&x) = seed {
                        // 3a. The seed rule.
                        self.diags.truncate(dn);
                        self.sites.truncate(sn);
                        let a0 = before.get(&x).cloned().unwrap_or_default();
                        // The new solution: the Join of A0 and what bind(R,
                        // B) gathers for the `Var`, or A0 when it gathers
                        // nothing. For R the `Var`, that is B.
                        let mut gathered = Solutions::new();
                        bind(r, &b, &mut gathered);
                        let t = match gathered.get(&x) {
                            Some(g) => join(&a0, g),
                            None => a0,
                        };
                        sol.insert(x, t);
                        let qs: Vec<Ty> = f
                            .params
                            .iter()
                            .map(|(_, q)| substitute(q, names, &sol))
                            .collect();
                        // 20.3, the lambda text: the second check adds the
                        // length of a lambda written here. A named lambda's
                        // check is a use, which adds it once (`begin_use`).
                        // Past the limit, `check-limit` on the lambda
                        // argument, and the check ends.
                        if let Cb::Lambda(l, false) = cb {
                            if !self.add_text(l, as_) {
                                return Ty::never();
                            }
                        }
                        let b2 = self.check_cb(cb, a, &qs);
                        let rt = substitute(r, names, &sol);
                        match fits(&b2, &rt) {
                            None => {
                                let p = [
                                    ("name", name.clone()),
                                    ("found", print_short(&b2)),
                                    ("expected", print_short(&rt)),
                                ];
                                self.diag("arg-mismatch", bs, "body", &p)
                            }
                            Some(true) => {
                                self.dyn_site(bs);
                            }
                            _ => {}
                        }
                    } else {
                        // 13.5: the body is always fitted, after bind.
                        bind(r, &b, &mut sol);
                        let rt = substitute(r, names, &sol);
                        match fits(&b, &rt) {
                            None => {
                                let p = [
                                    ("name", name.clone()),
                                    ("found", print_short(&b)),
                                    ("expected", print_short(&rt)),
                                ];
                                self.diag("arg-mismatch", bs, "body", &p)
                            }
                            Some(true) => {
                                self.dyn_site(bs);
                            }
                            _ => {}
                        }
                    }
                }
            }
        }
        if sol.values().any(|t| t.too_big()) {
            self.diag("check-limit", cs, "size", &[]);
            return Ty::never();
        }
        // 4. Bounds.
        for (v, bound) in &sig.bounds {
            let s = sol.get(v).cloned().unwrap_or_default();
            let held = match bound {
                Bound::Ordered => fits(&s, &Ty::float()).or_else(|| fits(&s, &Ty::string())),
                Bound::Number => fits(&s, &Ty::float()),
            };
            match held {
                None => {
                    let template = match bound {
                        Bound::Ordered => "ordered",
                        Bound::Number => "number",
                    };
                    let p = [("name", name.clone()), ("found", print_short(&s))];
                    self.diag("arg-mismatch", cs, template, &p)
                }
                Some(true) => {
                    self.dyn_site(cs);
                }
                _ => {}
            }
        }
        // 5. Fit, through the form.
        if let (Some(rt), Some((rn, _))) = (&recv_text, &recv) {
            let t = substitute(rt, names, &sol);
            self.fit_form(*rn, &t, Fit::Arg);
        }
        for (a, pt, _) in &plain {
            let t = substitute(pt, names, &sol);
            self.fit_form(*a, &t, Fit::Arg);
        }
        // 13.11: Core's list method `indexOf` compares its plain argument with
        // the receiver's element type as by `==` (8.2, 8.4).
        if list_index_of {
            if let (Some((_, rty)), Some((_, _, at))) = (&recv, plain.first()) {
                let rv = rty.view();
                if let (1, Some(e)) = (rv.kinds(), &rv.list) {
                    if !overlap(at, e)
                        && !at.is_never()
                        && !e.is_never()
                        && !at.is_exactly_null()
                        && !e.is_exactly_null()
                    {
                        let p = [("left", print_short(at)), ("right", print_short(rty))];
                        self.diag("never-equal", cs, "in", &p);
                    }
                }
            }
        }
        // 6. Result.
        if let (Some(nt), Some(text::Type::List(e))) = (&narrowed, &recv_text) {
            if let text::Type::Var(c) = e.as_ref() {
                sol.insert(*c, nt.clone());
            }
        }
        let result = substitute(&sig.result, names, &sol);
        if let Some(class) = site {
            self.site(class, cs);
        }
        self.depth_check(call, result)
    }

    /// 13.8: the type the element parameter has under the body's true facts.
    fn narrow(&mut self, l: NodeId, qs: &[Ty]) -> Ty {
        let elem = qs.first().cloned().unwrap_or_default();
        let NodeKind::Lambda { params, body, .. } = self.kind(l) else {
            return elem;
        };
        let Some(&p) = params.first() else {
            return elem;
        };
        // A default takes the place of a null element (12.4), so the body
        // tests the default: nothing is narrowed.
        let NodeKind::Param {
            pattern,
            default: None,
            ..
        } = self.kind(p)
        else {
            return elem;
        };
        let Res::Bind(slot) = self.res[pattern.index()] else {
            return elem;
        };
        let (t, _) = self.facts_of(*body);
        let mut elem = if t
            .iter()
            .any(|f| f.kind == FactKind::NonNull && f.root == Root::Slot(slot))
        {
            elem.nonnull()
        } else {
            elem
        };
        // F4 6.5: the facts of `is` about the parameter.
        for f in &t {
            if f.root != Root::Slot(slot) || !f.keys.is_empty() {
                continue;
            }
            elem = match &f.kind {
                FactKind::NonNull | FactKind::Null => elem,
                FactKind::Is(c, _) => {
                    if of_facts(|| fits(&elem, c)) == Some(Some(false)) {
                        elem
                    } else {
                        c.clone()
                    }
                }
                FactKind::IsNot(c, _) => without(&elem, c),
            };
        }
        elem
    }

    /// The expanded nesting of a node (20.2).
    fn expanded(&self, id: NodeId) -> i32 {
        self.ast.node(id).level as i32 + self.offset
    }

    /// Begin a use of a `const`-bound lambda (13.9, 20.2, 20.3): `None` and
    /// `check-limit` when a limit is passed; else the state to restore.
    fn begin_use(&mut self, l: NodeId, at: NodeId) -> Option<(Facts, i32)> {
        let lvl = self.ast.node(l).level as i32;
        let exp = self.expanded(at);
        // 20.2: E(U) + 1 + d(L) > 100, where d(L) is the greatest
        // level open inside L less n(L). A use that is not checked is not
        // counted (20.3).
        let d = self.ast.lambda_levels.get(&l.0).map_or(lvl, |m| *m as i32) - lvl;
        if exp + 1 + d > 100 {
            let s = self.span(at);
            let name = self.call_name(at);
            self.diag("check-limit", s, "nesting", &[("name", name)]);
            return None;
        }
        self.body_checks += 1;
        if self.body_checks > 1000 {
            let s = self.span(at);
            self.diag("check-limit", s, "bodies", &[]);
            return None;
        }
        // 20.3, the lambda text: a use that counts adds its lambda's length.
        let s = self.span(at);
        if !self.add_text(l, s) {
            return None;
        }
        let facts = std::mem::replace(
            &mut self.facts,
            Facts::from_list(self.lambda_facts.get(&l.0).cloned().unwrap_or_default()),
        );
        let offset = self.offset;
        self.offset = exp + 1 - lvl;
        Some((facts, offset))
    }

    fn end_use(&mut self, saved: (Facts, i32)) {
        self.facts = saved.0;
        self.offset = saved.1;
    }

    /// Check a lambda against parameter types (13.5 step 3), written in place
    /// or named. Returns the body's type.
    fn check_lambda(&mut self, l: NodeId, named: bool, at: NodeId, qs: &[Ty]) -> Ty {
        let NodeKind::Lambda {
            params,
            body,
            result,
        } = self.kind(l)
        else {
            return Ty::never();
        };
        // F16 3.4: a lambda checked once is not checked again. Each value
        // passed is fitted, and its result type stands for the body's.
        if named && self.checked_once(l) {
            for (i, &p) in params.iter().enumerate() {
                let q = qs.get(i).cloned().unwrap_or_default();
                self.fit_passed(p, &q);
            }
            return self.once_result.get(&l.0).cloned().unwrap_or_default();
        }
        let saved = if named {
            match self.begin_use(l, at) {
                Some(s) => Some(s),
                None => return Ty::never(),
            }
        } else {
            None
        };
        for (i, &p) in params.iter().enumerate() {
            if let NodeKind::Param {
                pattern, default, ..
            } = self.kind(p)
            {
                let a = qs.get(i).cloned().unwrap_or_default();
                let t = if let Some(x) = self.param_annot(p) {
                    // F16 3.4: the value passed must surely fit the
                    // annotation, and the parameter is bound to it.
                    self.fit_passed(p, &a);
                    self.fit_default(p);
                    x
                } else {
                    match default {
                        Some(d) => {
                            let dt = self.synth(*d);
                            let t = join(&a.nonnull(), &dt);
                            let ps = self.span(*pattern);
                            self.size_check(ps, t)
                        }
                        None => a,
                    }
                };
                let s = self.span(*pattern);
                self.bind_pattern(*pattern, t, s);
            }
        }
        let b = self.synth(*body);
        let b = match result {
            Some(r) => self.fit_result(*body, r),
            None => b,
        };
        if let Some(s) = saved {
            self.end_use(s);
        }
        b
    }

    /// A call of a `const`-bound lambda by name (13.9).
    fn use_lambda(&mut self, l: NodeId, args: &'a [NodeId], call: NodeId) -> Ty {
        let NodeKind::Lambda {
            params,
            body,
            result,
        } = self.kind(l)
        else {
            return Ty::never();
        };
        let required = params
            .iter()
            .rposition(|p| matches!(self.kind(*p), NodeKind::Param { default: None, .. }))
            .map_or(0, |i| i + 1);
        if args.len() < required || args.len() > params.len() {
            self.plain_args(args);
            return Ty::never();
        }
        let mut ats = Vec::new();
        for &a in args {
            ats.push(if self.is_lambda_arg(a) {
                Ty::never()
            } else {
                self.synth(a)
            });
        }
        // F16 3.3: each plain argument at an annotated parameter.
        self.fit_args(params, args);
        // F17 13.3: each lambda argument at a function parameter, checked
        // against its function type where the call stands.
        for (&a, &p) in args.iter().zip(params) {
            if let Some(f) = self.pfn(p) {
                self.lambda_at_fn(a, f, call);
            }
        }
        // F16 3.4: the body of a lambda checked once is not checked again.
        if self.checked_once(l) {
            return self.once_result.get(&l.0).cloned().unwrap_or_default();
        }
        let Some(saved) = self.begin_use(l, call) else {
            return Ty::never();
        };
        for (i, &p) in params.iter().enumerate() {
            if let NodeKind::Param {
                pattern, default, ..
            } = self.kind(p)
            {
                let t = if let Some(x) = self.param_annot(p) {
                    self.fit_default(p);
                    x
                } else {
                    match (ats.get(i), default) {
                        (Some(a), Some(d)) => {
                            let dt = self.synth(*d);
                            let t = join(&a.nonnull(), &dt);
                            let ps = self.span(*pattern);
                            self.size_check(ps, t)
                        }
                        (None, Some(d)) => self.synth(*d),
                        (Some(a), None) => a.clone(),
                        (None, None) => Ty::never(),
                    }
                };
                let s = self.span(*pattern);
                self.bind_pattern(*pattern, t, s);
            }
        }
        let b = self.synth(*body);
        let b = match result {
            Some(r) => self.fit_result(*body, r),
            None => b,
        };
        self.end_use(saved);
        b
    }

    // ---- through the form (15.1) ------------------------------------------------------

    /// A place of failure (15.1), with the template of `f08-errors.md` 3.5
    /// that `why` names.
    fn report(&mut self, span: Range, at: &Ty, target: &Ty, mode: Fit, why: Why) {
        let code = match mode {
            Fit::Result => "result-mismatch",
            Fit::Arg => "arg-mismatch",
        };
        match why {
            Why::Missing(k) => {
                let p = [("key", crate::messages::json_string(&k))];
                self.diag(code, span, "missing", &p);
            }
            Why::Extra(k, rec) => {
                let p = [
                    ("expected", print_short(&rec)),
                    ("key", crate::messages::json_string(&k)),
                ];
                self.diag(code, span, "extra", &p);
            }
            Why::Fit => {
                let but_null = match fits(&at.nonnull(), target) {
                    Some(used) => !(self.strict && used),
                    None => false,
                };
                if mode == Fit::Arg && at.nullable() && !at.nonnull().is_never() && but_null {
                    self.null_at(span, at);
                } else {
                    let template = match mode {
                        Fit::Result => "result",
                        Fit::Arg => "argument",
                    };
                    let p = [
                        ("expected", print_short(target)),
                        ("found", print_short(at)),
                    ];
                    self.diag(code, span, template, &p);
                }
            }
        }
    }

    fn fit_form(&mut self, e: NodeId, t: &Ty, mode: Fit) {
        let mut e = e;
        loop {
            let et = self.types[e.index()].clone();
            let es = self.span(e);
            match fits(&et, t) {
                Some(false) => return,
                // F16 3.3: at an annotation, a fit that uses `any` is
                // followed through the form to its places of failure.
                Some(true) if self.strict => {}
                Some(true) => {
                    self.dyn_site(es);
                    return;
                }
                None => {}
            }
            let tv = t.view();
            match self.kind(e) {
                NodeKind::List { items } if tv.list.is_some() => {
                    let Some(elem) = tv.list.as_deref().cloned() else {
                        return;
                    };
                    for &item in items {
                        if let NodeKind::Spread { value } = self.kind(item) {
                            let vt = self.types[value.index()].clone();
                            let lt = Ty::list(elem.clone());
                            match fits(&vt, &lt) {
                                None => {
                                    let vs = self.span(*value);
                                    self.report(vs, &vt, &lt, mode, Why::Fit);
                                }
                                Some(true) if self.strict => {
                                    let vs = self.span(*value);
                                    self.report(vs, &vt, &lt, mode, Why::Fit);
                                }
                                Some(true) => {
                                    let vs = self.span(*value);
                                    self.dyn_site(vs);
                                }
                                _ => {}
                            }
                        } else {
                            self.fit_form(item, &elem, mode);
                        }
                    }
                    return;
                }
                NodeKind::Map { entries } if tv.map.is_some() && self.plain_map(entries) => {
                    let Some(r) = tv.map.as_deref().cloned() else {
                        return;
                    };
                    let tv = tv.into_owned();
                    self.fit_map(e, &et, entries, &r, t, &tv, mode);
                    return;
                }
                NodeKind::Cond { then, else_, .. } => {
                    self.fit_form(*then, t, mode);
                    e = *else_;
                }
                NodeKind::Match { arms, .. } => {
                    for &a in arms {
                        if let NodeKind::Arm { result, .. } = self.kind(a) {
                            self.fit_form(*result, t, mode);
                        }
                    }
                    return;
                }
                NodeKind::Block { result, .. } => e = *result,
                _ => {
                    self.report(es, &et, t, mode, Why::Fit);
                    return;
                }
            }
        }
    }

    /// A map with no computed key: spreads are followed (15.1).
    fn plain_map(&self, entries: &[NodeId]) -> bool {
        entries.iter().all(|&e| {
            matches!(
                self.kind(e),
                NodeKind::Entry {
                    key: EntryKey::Word(_) | EntryKey::Str(_),
                    ..
                } | NodeKind::Spread { .. }
            )
        })
    }

    /// 15.1, "A map literal against a record": each key's contributors are
    /// the last entry that surely gives it and every later entry that may
    /// give it; each contributor is fitted.
    /// `t` is the type fitted to, and `tv` its unfolding (F17 12.5).
    #[allow(clippy::too_many_arguments)]
    fn fit_map(
        &mut self,
        e: NodeId,
        et: &Ty,
        entries: &'a [NodeId],
        r: &Rec,
        t: &Ty,
        tv: &Ty,
        mode: Fit,
    ) {
        enum Ent<'b> {
            Written {
                key: String,
                key_span: Range,
                value: NodeId,
            },
            Spread {
                operand: NodeId,
                /// `None`: `any`, which may give every key.
                rec: Option<&'b Rec>,
            },
            Nothing,
        }
        let tys: Vec<Ty> = entries
            .iter()
            .map(|&en| match self.kind(en) {
                NodeKind::Spread { value } => {
                    self.types[value.index()].nonnull().view().into_owned()
                }
                _ => Ty::never(),
            })
            .collect();
        let mut ents: Vec<Ent> = Vec::new();
        for (i, &en) in entries.iter().enumerate() {
            if clock::tick() {
                return;
            }
            ents.push(match self.kind(en) {
                NodeKind::Entry {
                    key: EntryKey::Word(k) | EntryKey::Str(k),
                    key_span,
                    value,
                    ..
                } => Ent::Written {
                    key: k.clone(),
                    key_span: *key_span,
                    value: *value,
                },
                NodeKind::Spread { value } => {
                    let m = &tys[i];
                    if m.any {
                        Ent::Spread {
                            operand: *value,
                            rec: None,
                        }
                    } else if m.kinds() == 1 && m.map.is_some() {
                        Ent::Spread {
                            operand: *value,
                            rec: m.map.as_deref(),
                        }
                    } else {
                        Ent::Nothing
                    }
                }
                _ => Ent::Nothing,
            });
        }
        // What an entry gives for a key (`None`: the other key): its type,
        // and whether surely.
        let gives = |en: &Ent, k: Option<&str>| -> Option<(Ty, bool)> {
            match en {
                Ent::Written { key, value, .. } => match k {
                    Some(k) if k == key => Some((self.types[value.index()].clone(), true)),
                    _ => None,
                },
                Ent::Spread { rec: None, .. } => Some((Ty::any(), false)),
                Ent::Spread { rec: Some(m), .. } => {
                    if let Some(f) = k.and_then(|k| m.fields.get(k)) {
                        Some((f.ty.clone(), !f.optional))
                    } else if !m.rest.is_never() {
                        Some((m.rest.clone(), false))
                    } else {
                        None
                    }
                }
                Ent::Nothing => None,
            }
        };
        // F5 6: against a union, the variant is chosen by the contributors of
        // its tag; the map is then fitted to that variant.
        let chosen: Rec;
        let r: &Rec = if tv.variants.is_some() {
            let tag = tv.tag().unwrap_or_default();
            let g: Vec<Option<(Ty, bool)>> = ents.iter().map(|en| gives(en, Some(&tag))).collect();
            let Some(start) = g
                .iter()
                .rposition(|x| x.as_ref().is_some_and(|(_, sure)| *sure))
            else {
                // F5 6 (R319): no entry surely gives the tag; `missing`, the
                // tag as its key.
                let es = self.span(e);
                self.report(es, et, t, mode, Why::Missing(tag));
                return;
            };
            let mut joined = Ty::never();
            let mut contributors = Vec::new();
            for (i, x) in g.iter().enumerate().skip(start) {
                if clock::tick() {
                    break;
                }
                if let Some((ty, _)) = x {
                    join_into(&mut joined, ty);
                    contributors.push(i);
                }
            }
            let var = match (&joined.str, joined.kinds()) {
                (Some(Strs::Lits(l)), 1) => tv.variants().into_iter().find(|v| {
                    matches!(v.fields.get(&tag).and_then(|f| f.ty.str.as_ref()), Some(Strs::Lits(vs)) if l.is_subset(vs))
                }),
                _ => None,
            };
            match var {
                Some(v) => {
                    chosen = v.clone();
                    &chosen
                }
                None => {
                    let mut tag_ty = Ty::never();
                    for v in tv.variants() {
                        if clock::tick() {
                            break;
                        }
                        if let Some(f) = v.fields.get(&tag) {
                            join_into(&mut tag_ty, &f.ty);
                        }
                    }
                    for i in contributors {
                        match &ents[i] {
                            Ent::Written {
                                key_span, value, ..
                            } => {
                                let vs = if matches!(
                                    self.kind(entries[i]),
                                    NodeKind::Entry {
                                        shorthand: true,
                                        ..
                                    }
                                ) {
                                    *key_span
                                } else {
                                    self.span(*value)
                                };
                                let vt = self.types[value.index()].clone();
                                self.report(vs, &vt, &tag_ty, mode, Why::Fit);
                            }
                            Ent::Spread { operand, .. } => {
                                let vs = self.span(*operand);
                                let at = g[i]
                                    .as_ref()
                                    .map(|(ty, _)| ty.clone())
                                    .unwrap_or_else(|| self.types[operand.index()].clone());
                                self.report(vs, &at, &tag_ty, mode, Why::Fit);
                            }
                            Ent::Nothing => {}
                        }
                    }
                    return;
                }
            }
        } else {
            r
        };
        // 20.8 item 3: each loop below tests the clock, and a stop ends the
        // fit; the check then fails with `check-limit` alone.
        let mut keys: Vec<&str> = Vec::new();
        for k in r.fields.keys() {
            if clock::tick() {
                return;
            }
            keys.push(k);
        }
        // The entries that give a key by its name, in order, and those that
        // may give every other key: a spread of `any`, or of a record with a
        // rest. So each key meets its own entries and those alone, not every
        // entry (review of #766).
        let mut by_key: HashMap<&str, Vec<usize>> = HashMap::new();
        let mut wild: Vec<usize> = Vec::new();
        for (i, en) in ents.iter().enumerate() {
            if clock::tick() {
                return;
            }
            match en {
                Ent::Written { key, .. } => {
                    keys.push(key);
                    by_key.entry(key).or_default().push(i);
                }
                Ent::Spread { rec: None, .. } => wild.push(i),
                Ent::Spread { rec: Some(m), .. } => {
                    for k in m.fields.keys() {
                        if clock::tick() {
                            return;
                        }
                        keys.push(k);
                        by_key.entry(k).or_default().push(i);
                    }
                    if !m.rest.is_never() {
                        wild.push(i);
                    }
                }
                Ent::Nothing => {}
            }
        }
        keys.sort_unstable();
        keys.dedup();
        let mut failed: Vec<Option<(Ty, Ty, Why)>> = vec![None; ents.len()];
        let mut used_any: Vec<usize> = Vec::new();
        let mut written: Vec<usize> = Vec::new();
        let mut surely: HashSet<&str> = HashSet::new();
        let extra_shown = || {
            // F17 12.6: a record a reference stands for prints by
            // the reference's name; a variant chosen prints whole.
            match t
                .refs
                .iter()
                .find(|x| x.unfolding().is_some_and(|u| u.map.is_some()))
            {
                Some(x) if t.map.is_none() && tv.variants.is_none() => Ty {
                    refs: [x.clone()].into(),
                    ..Ty::default()
                },
                _ => Ty::rec(r.clone()),
            }
        };
        let none: Vec<usize> = Vec::new();
        // The others not yet judged against the record's rest. For a key the
        // record does not list each gives the same type against the same
        // rest at every key, and only the first outcome counts, so each is
        // judged once, at the first such key it contributes to.
        let mut unjudged: BTreeSet<usize> = wild.iter().copied().collect();
        let all = keys.iter().map(|k| Some(*k)).chain(std::iter::once(None));
        for k in all {
            if clock::tick() {
                return;
            }
            let named = k.and_then(|k| by_key.get(k)).unwrap_or(&none);
            // The last entry that surely gives the key; a spread that may
            // give every key never surely does.
            let mut start = None;
            for &i in named.iter().rev() {
                if clock::tick() {
                    return;
                }
                if gives(&ents[i], k).is_some_and(|(_, sure)| sure) {
                    start = Some(i);
                    break;
                }
            }
            if let (Some(k), Some(_)) = (k, start) {
                surely.insert(k);
            }
            let start = start.unwrap_or(0);
            let want = match k.and_then(|k| r.fields.get(k)) {
                Some(f) => f.ty.clone(),
                None => r.rest.clone(),
            };
            // The contributors: the named entries from `start`, and the
            // others from it that give the key by their rest or as `any`.
            // Their order does not matter: each is judged alone.
            let named_here = |i: usize| {
                matches!(&ents[i], Ent::Spread { rec: Some(m), .. }
                    if k.is_some_and(|k| m.fields.contains_key(k)))
            };
            let mut others: Vec<usize> = Vec::new();
            if k.is_none_or(|k| !r.fields.contains_key(k)) {
                for &i in unjudged.range(start..) {
                    if clock::tick() {
                        return;
                    }
                    if !named_here(i) {
                        others.push(i);
                    }
                }
                for i in &others {
                    unjudged.remove(i);
                }
            } else {
                for &i in &wild[wild.partition_point(|&i| i < start)..] {
                    if clock::tick() {
                        return;
                    }
                    if !named_here(i) {
                        others.push(i);
                    }
                }
            }
            let mine = named.iter().copied().filter(|&i| i >= start);
            for i in mine.chain(others) {
                if clock::tick() {
                    return;
                }
                let Some((ty, _)) = gives(&ents[i], k) else {
                    continue;
                };
                let ty = &ty;
                match &ents[i] {
                    Ent::Written { .. } => written.push(i),
                    Ent::Spread { .. } => {
                        let fit = fits(ty, &want);
                        if fit.is_none() || (fit == Some(true) && self.strict) {
                            if failed[i].is_none() {
                                let why = match k {
                                    Some(key)
                                        if !r.fields.contains_key(key) && r.rest.is_never() =>
                                    {
                                        Why::Extra(key.to_string(), extra_shown())
                                    }
                                    _ => Why::Fit,
                                };
                                failed[i] = Some((ty.clone(), want.clone(), why));
                            }
                        } else if fit == Some(true) {
                            used_any.push(i);
                        }
                    }
                    Ent::Nothing => {}
                }
            }
        }
        written.sort_unstable();
        written.dedup();
        for i in written {
            if clock::tick() {
                return;
            }
            if let Ent::Written {
                key,
                key_span,
                value,
            } = &ents[i]
            {
                match r.fields.get(key) {
                    Some(f) => self.fit_form(*value, &f.ty, mode),
                    None if r.rest.is_never() => {
                        let vt = self.types[value.index()].clone();
                        let why = Why::Extra(key.clone(), extra_shown());
                        self.report(*key_span, &vt, &Ty::never(), mode, why);
                    }
                    None => self.fit_form(*value, &r.rest, mode),
                }
            }
        }
        let has_failed: Vec<bool> = failed.iter().map(Option::is_some).collect();
        used_any.sort_unstable();
        used_any.dedup();
        for (i, f) in failed.into_iter().enumerate() {
            let Some((ty, want, why)) = f else { continue };
            if let Ent::Spread { operand, .. } = &ents[i] {
                let vs = self.span(*operand);
                self.report(vs, &ty, &want, mode, why);
            }
        }
        for i in used_any {
            if has_failed[i] {
                continue;
            }
            if let Ent::Spread { operand, rec } = &ents[i] {
                // An `any` operand's site was recorded by 7.7.
                if rec.is_some() {
                    let vs = self.span(*operand);
                    self.dyn_site(vs);
                }
            }
        }
        if let Some((k, _)) = r
            .fields
            .iter()
            .take_while(|_| !clock::tick())
            .find(|(k, f)| !f.optional && !surely.contains(k.as_str()))
        {
            let es = self.span(e);
            self.report(es, et, t, mode, Why::Missing(k.clone()));
        }
    }
}

/// A path without its fact.
type PathKey = (Root, Vec<String>);

/// What the facts about a path made of a type that met them, one fact at a
/// time (`Checker::type_facts`).
struct Replay {
    start: Ty,
    /// Each fact, by its serial and its kind.
    steps: Vec<(u64, FactKind)>,
    /// What the facts up to the fact at an index made of the type, at the
    /// indexes `Replay::keeps` names, in order.
    kept: Vec<(usize, Ty)>,
}

impl Replay {
    /// Whether the type after fact `j` of `n` is kept: when its distance
    /// from the last fact is less than four times the largest power of two
    /// that divides `j + 1`. So the last four are kept, and at each distance
    /// d from the end one is kept within 2d + 2 facts before it: a read
    /// under facts that differ from these d facts from the end replays at
    /// most about 2d of them, whatever the order of reads, and O(log n)
    /// types are kept (issue #752).
    fn keeps(j: usize, n: usize) -> bool {
        let low = (j + 1) & (j + 1).wrapping_neg();
        4 * low > n - 1 - j
    }
}

/// Which template a place of failure takes (`f08-errors.md` 3.5 item 2).
#[derive(Clone)]
enum Why {
    Fit,
    /// The least required key with no entry.
    Missing(String),
    /// A key the record does not list, and the record.
    Extra(String, Ty),
}

/// An operator in its canonical text (`03-host.md` 3.8.3).
fn op_text(op: BinaryOp) -> &'static str {
    match op {
        BinaryOp::NotIn => "not in",
        _ => op.as_str(),
    }
}

/// A computation that a rule of facts makes (F17 12.5 item 10): `None` when
/// it passed the bound. It never ends the check.
fn of_facts<T>(f: impl FnOnce() -> T) -> Option<T> {
    let w = watch();
    let t = f();
    if w.passed() {
        None
    } else {
        Some(t)
    }
}

/// The true facts of a left operand that a chain of `&&` and `||` carries.
/// T(d || e) unites the conforms facts of its sides, as `facts_of` does (F4
/// 6.4 item 4); a run of `||` keeps its sides, and unites them only when a
/// `&&` above it reads them, so a chain of `||` that nothing narrows by
/// makes no Unite.
enum TrueFacts {
    Facts(Vec<Path>),
    Sides(Vec<Vec<Path>>),
}

impl TrueFacts {
    fn facts(self) -> Vec<Path> {
        match self {
            TrueFacts::Facts(v) => v,
            TrueFacts::Sides(s) => or_true(s),
        }
    }

    fn sides(self) -> Vec<Vec<Path>> {
        match self {
            TrueFacts::Facts(v) => vec![v],
            TrueFacts::Sides(s) => s,
        }
    }
}

/// T(d || e) over the sides of a chain of `||` (10.5): the facts that every
/// side has. Two facts are one when identical as written, so the ∩ makes no
/// computation (F17 12.5 item 10). One conforms fact about a path on each
/// side gives one, of the Unite of their types, folded from the left (F4 6.4
/// item 4, F5 5.4). Unite is a rule of facts: where it passes the bound
/// there is no conforms fact about the path, and the check goes on.
fn or_true(ts: Vec<Vec<Path>>) -> Vec<Path> {
    let mut joined: Vec<Path> = Vec::new();
    let is = |p: &Path| matches!(p.kind, FactKind::Is(..));
    if let Some(first) = ts.first().filter(|f| f.iter().any(is)) {
        // The conforms facts of each side by their path, with how many each
        // path has: a fact of the first side looks its path up on each side
        // rather than scanning it, so the work is the facts, not their
        // square (review of #766).
        type ByPath<'p> = HashMap<(&'p Root, &'p [String]), (usize, &'p Path)>;
        let mut sides: Vec<ByPath> = Vec::with_capacity(ts.len());
        for side in &ts {
            let mut m: ByPath = HashMap::new();
            for g in side {
                // 20.8 item 3; past the deadline the facts are not read.
                if clock::tick() {
                    return Vec::new();
                }
                if is(g) {
                    m.entry((&g.root, g.keys.as_slice()))
                        .and_modify(|e| e.0 += 1)
                        .or_insert((1, g));
                }
            }
            sides.push(m);
        }
        for f in first {
            let FactKind::Is(_, field) = f.kind else {
                continue;
            };
            let mut acc: Option<Ty> = None;
            for (i, side) in sides.iter().enumerate() {
                // Past the deadline the facts are not read: no fact made
                // of part of the sides, and no more work.
                if clock::tick() {
                    return Vec::new();
                }
                acc = match (side.get(&(&f.root, f.keys.as_slice())), acc) {
                    (Some(&(1, g)), acc) => match (&g.kind, acc) {
                        (FactKind::Is(t, _), _) if i == 0 => Some(t.clone()),
                        // F4 6.4 item 4, F5 5.4 (R435): Unite, not Join; drop
                        // facts that differ in whether they came from a test
                        // of a field.
                        (FactKind::Is(t, g_field), Some(a)) if *g_field == field => unite(&a, t),
                        _ => None,
                    },
                    _ => None,
                };
                if acc.is_none() {
                    break;
                }
            }
            if let Some(t) = acc {
                joined.push(Path {
                    root: f.root.clone(),
                    keys: f.keys.clone(),
                    kind: FactKind::Is(t, field),
                });
            }
        }
    }
    // A Unite that met the stop has no test after it.
    if clock::stopped() {
        return Vec::new();
    }
    let mut it = ts.into_iter();
    let first = it.next().unwrap_or_default();
    let t: Vec<Path> = in_all(first, it.collect(), |p| !is(p));
    // Each fact joined is about a path no other one joined is about (its
    // path has one conforms fact on the first side), and `t` holds no
    // conforms fact: each goes before `t`, the last joined first, as an
    // insertion of each at the front gives.
    joined.into_iter().rev().chain(t).collect()
}

/// The type variables in a type text.
fn vars(t: &text::Type) -> Vec<char> {
    let mut out = Vec::new();
    fn go(t: &text::Type, out: &mut Vec<char>) {
        match t {
            text::Type::Var(c) => {
                if !out.contains(c) {
                    out.push(*c)
                }
            }
            text::Type::List(e) | text::Type::MapOf(e) => go(e, out),
            text::Type::Record(r) => {
                for f in &r.fields {
                    go(&f.ty, out);
                }
                if let text::Rest::Typed(t) = &r.rest {
                    go(t, out);
                }
            }
            text::Type::Union(a) => a.iter().for_each(|t| go(t, out)),
            _ => {}
        }
    }
    go(t, &mut out);
    out
}

fn gain(sol: &mut Solutions, c: char, t: &Ty) {
    let j = match sol.get(&c) {
        Some(old) => join(old, t),
        None => t.clone(),
    };
    sol.insert(c, j);
}

/// bind(P, A) (13.4).
fn bind(p: &text::Type, a: &Ty, sol: &mut Solutions) {
    if let text::Type::Var(c) = p {
        if !a.any {
            gain(sol, *c, a);
            return;
        }
    }
    let a = &*a.view();
    if a.any {
        for v in vars(p) {
            gain(sol, v, &Ty::any());
        }
        return;
    }
    match p {
        text::Type::Var(c) => gain(sol, *c, a),
        text::Type::Union(alts) if alts.iter().any(|t| matches!(t, text::Type::Null)) => {
            let rest: Vec<text::Type> = alts
                .iter()
                .filter(|t| !matches!(t, text::Type::Null))
                .cloned()
                .collect();
            let p2 = match rest.len() {
                0 => return,
                1 => rest[0].clone(),
                _ => text::Type::Union(rest),
            };
            bind(&p2, &a.nonnull(), sol);
        }
        text::Type::List(e) => {
            if let Some(ae) = &a.list {
                bind(e, ae, sol);
            }
        }
        text::Type::MapOf(e) => {
            if let Some(r) = &a.map {
                let j = join_all(
                    r.fields
                        .values()
                        .map(|f| &f.ty)
                        .chain(std::iter::once(&r.rest)),
                );
                bind(e, &j, sol);
            }
        }
        text::Type::Record(pr) => {
            if let Some(r) = &a.map {
                for f in &pr.fields {
                    if let Some(af) = r.fields.get(&f.key) {
                        bind(&f.ty, &af.ty, sol);
                    }
                }
            }
        }
        _ => {}
    }
}

#[cfg(test)]
mod review_tests {
    use super::*;

    /// A conforms fact about `m.a<i>` of type `t`.
    fn is_fact(i: usize, t: Ty) -> Path {
        Path {
            root: Root::Var(0),
            keys: vec![format!("a{i}")],
            kind: FactKind::Is(t, false),
        }
    }

    /// A stop while `||` folds the conforms facts of its sides ends it with
    /// no facts: none made of part of the sides (review of #766).
    #[test]
    fn a_stop_ends_the_facts_of_or() {
        let side = |t: Ty| (0..100).map(|i| is_fact(i, t.clone())).collect::<Vec<_>>();
        let sides = vec![side(Ty::int()), side(Ty::string())];
        assert_eq!(or_true(sides.clone()).len(), 100);
        let _c = clock::stop_after(260);
        assert!(or_true(sides).is_empty());
    }
}
