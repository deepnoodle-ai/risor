//! Package F12: the assist stage, completion and hover (`f12-tools.md` 3).
//!
//! The text before the cut is lexed, the hole put in place of the prefix,
//! and the tokens repaired into a program by inserting tokens at the end
//! (3.3). The repaired program is checked for the types of its nodes and of
//! the names in scope at the hole; its diagnostics are not kept.

use crate::check::ty::{from_text, join, print, print_limit, Put, Strs, Text, Ty, TypeNames};
use crate::check::{check_probe, Probe, Want};
use crate::compile::Res;
use crate::describe::{print_sig, print_sig_limit};
use crate::env::Env;
use crate::library;
use crate::source::{Range, Source, Span};
use crate::syntax::ast::{Ast, EntryKey, Lit, NodeId, NodeKind, PPrim, PType};
use crate::syntax::lexer::{lex_cut, CUT_OPEN};
use crate::syntax::parser::{parse_repair, ParseOptions, HOLE};
use crate::syntax::token::{StrForm, Tok, Token, P};
use crate::syntax::Expr;
use crate::value::Kind;
use std::collections::HashSet;

/// A candidate of a completion (3.12).
#[derive(Clone, Debug, PartialEq)]
pub struct Candidate {
    /// Display label of the candidate.
    pub label: String,
    /// Candidate kind: `name`, `lambda`, `variable`, `function`, `namespace`,
    /// `field`, `method`, `constant`, `key`, `literal` or `type`.
    pub kind: &'static str,
    /// Printed type or signature, or `None` when the kind has none.
    pub detail: Option<String>,
    /// Text to insert in place of [`Completion::span`].
    pub insert: String,
}

/// A completion: the prefix span and the candidates (3.5 item 3).
#[derive(Clone, Debug, PartialEq)]
pub struct Completion {
    /// Source span of the prefix to replace.
    pub span: Span,
    /// Candidates in display order.
    pub items: Vec<Candidate>,
}

/// A hover record (3.13).
#[derive(Clone, Debug, PartialEq)]
pub struct Hover {
    /// Symbol kind: `name`, `lambda`, `variable`, `function`, `namespace`,
    /// `field`, `method`, `constant` or `type`.
    pub kind: &'static str,
    /// Source span of the hovered word or token.
    pub span: Span,
    /// Printed type text, or `None` when not applicable.
    pub ty: Option<String>,
    /// Printed signature for a function or method, or `None`.
    pub signature: Option<String>,
    /// Documentation text, or `None` when none.
    pub doc: Option<String>,
    /// Span of the local binding or type line, or `None`.
    pub declaration: Option<Span>,
}

impl RawCompletion {
    pub(crate) fn public(self, src: &Source) -> Completion {
        Completion {
            span: src.line_span(self.span),
            items: self.items,
        }
    }
}

impl RawHover {
    pub(crate) fn public(self, src: &Source) -> Hover {
        Hover {
            kind: self.kind,
            span: src.line_span(self.span),
            ty: self.ty,
            signature: self.signature,
            doc: self.doc,
            declaration: self.declaration.map(|d| src.line_span(d)),
        }
    }
}

/// A completion in code-point offsets.
#[derive(Clone, Debug, PartialEq)]
pub(crate) struct RawCompletion {
    pub span: Range,
    pub items: Vec<Candidate>,
}

/// A hover record in code-point offsets.
#[derive(Clone, Debug, PartialEq)]
pub(crate) struct RawHover {
    pub kind: &'static str,
    pub span: Range,
    pub ty: Option<String>,
    pub signature: Option<String>,
    pub doc: Option<String>,
    pub declaration: Option<Range>,
}

fn is_word_char(c: char) -> bool {
    c.is_ascii_alphanumeric() || c == '_'
}

/// A word of `01-language.md` 2.4 rule 1.
fn is_word(s: &str) -> bool {
    let mut cs = s.chars();
    cs.next()
        .is_some_and(|c| c.is_ascii_alphabetic() || c == '_')
        && cs.all(is_word_char)
}

fn mk(tok: Tok, at: usize) -> Token {
    let span = Range::new(at, at);
    Token {
        tok,
        span,
        diag: span,
        code: None,
        doc: None,
    }
}

/// The text before a cut, lexed (3.2 item 4).
enum Lexed {
    /// The tokens, with no `Eof`, and the tokens that close the
    /// interpolations the cut left open.
    Ok(Vec<Token>, Vec<Token>),
    /// The cut is inside a one-line string that starts at the offset, with
    /// its quote; the tokens are those before it.
    InString(usize, char, Vec<Token>, Vec<Token>),
    Fail,
}

fn lex_before(ch: &[char], cut: usize, strings: bool) -> Lexed {
    let text: String = ch[..cut].iter().collect();
    let src = Source::raw(&text);
    let r = lex_cut(&src);
    let closers = |open: &[bool]| -> Vec<Token> {
        open.iter()
            .map(|_| mk(Tok::TmplTail(String::new()), cut))
            .collect()
    };
    match r.error {
        None => {
            // A line comment that runs to the cut holds it (3.2 item 5).
            if r.comments
                .iter()
                .any(|c| c.end as usize == cut && ch.get(c.start as usize + 1) == Some(&'/'))
            {
                return Lexed::Fail;
            }
            let mut toks = r.tokens;
            toks.retain(|t| !matches!(t.tok, Tok::Eof));
            Lexed::Ok(toks, Vec::new())
        }
        Some(d) if d.code == CUT_OPEN => Lexed::Ok(r.tokens, closers(&r.open)),
        Some(d) if d.code == crate::diag::code::UNTERMINATED_STRING && strings => {
            let s = d.range().map(|s| s.start as usize).unwrap_or(0);
            let q = ch.get(s).copied().unwrap_or(' ');
            let triple = ch.get(s + 1) == Some(&q) && ch.get(s + 2) == Some(&q);
            if !(q == '"' || q == '\'') || triple || d.range().is_none_or(|r| r.end as usize != cut)
            {
                return Lexed::Fail;
            }
            match lex_before(ch, s, false) {
                Lexed::Ok(t, p) => Lexed::InString(s, q, t, p),
                _ => Lexed::Fail,
            }
        }
        Some(_) => Lexed::Fail,
    }
}

/// Whether the cut stands inside a comment or a literal.
fn inside_literal(ch: &[char], cut: usize) -> bool {
    let text: String = ch[..cut].iter().collect();
    let r = lex_cut(&Source::raw(&text));
    match r.error {
        None => r
            .comments
            .iter()
            .any(|c| c.end as usize == cut && ch.get(c.start as usize + 1) == Some(&'/')),
        Some(d) => {
            matches!(
                d.code,
                crate::diag::code::UNTERMINATED_STRING | crate::diag::code::UNTERMINATED_COMMENT
            ) && d.range().is_some_and(|r| r.end as usize == cut)
        }
    }
}

/// The tokens the repair may insert, in order (3.3 item 1).
fn insert_list() -> Vec<Tok> {
    vec![
        Tok::Word("null".into()),
        Tok::Punct(P::RParen),
        Tok::Punct(P::RBracket),
        Tok::Punct(P::RBrace),
        Tok::Punct(P::Semi),
        Tok::Punct(P::Colon),
        Tok::Punct(P::Arrow),
        Tok::Punct(P::Assign),
        Tok::Punct(P::LBrace),
        Tok::Word("else".into()),
        Tok::Word("catch".into()),
        Tok::Punct(P::Gt),
    ]
}

/// The closer of the innermost bracket still open in the current
/// interpolation.
fn innermost(toks: &[Token]) -> Option<Tok> {
    let mut st: Vec<Option<P>> = Vec::new();
    for t in toks {
        match &t.tok {
            Tok::Punct(P::LParen) => st.push(Some(P::RParen)),
            Tok::Punct(P::LBracket | P::QDotBracket) => st.push(Some(P::RBracket)),
            Tok::Punct(P::LBrace) => st.push(Some(P::RBrace)),
            Tok::Punct(P::RParen | P::RBracket | P::RBrace) => {
                if matches!(st.last(), Some(Some(_))) {
                    st.pop();
                }
            }
            Tok::TmplHead(_) => st.push(None),
            Tok::TmplMiddle(_) => {
                while let Some(Some(_)) = st.last() {
                    st.pop();
                }
            }
            Tok::TmplTail(_) => {
                while let Some(Some(_)) = st.last() {
                    st.pop();
                }
                st.pop();
            }
            _ => {}
        }
    }
    st.last().copied().flatten().map(Tok::Punct)
}

/// Why the repair gives no program (3.3).
enum NoRepair {
    /// The repair failed (3.3 items 2 and 3): completion gives the fallback
    /// (3.5 item 1), hover nothing.
    Failed,
    /// The repaired program has a chain of more than 256 links
    /// (`01-language.md` 13.3): it is not a program, and completion and
    /// hover give their empty result, with no fallback.
    Chain,
}

/// The repair (3.3): tokens inserted at the end until the program is
/// complete. *post* is the closers of the interpolations the cut left open,
/// from `lex_before`, and nothing else.
fn repair(src: &Source, pre: &[Token], post: &[Token], at: usize) -> Result<Ast, NoRepair> {
    let a = repair_tree(src, pre, post, at).ok_or(NoRepair::Failed)?;
    if crate::syntax::chains::too_long(&a, &[a.root], crate::syntax::chains::MAX_LINKS).is_some() {
        return Err(NoRepair::Chain);
    }
    Ok(a)
}

fn repair_tree(src: &Source, pre: &[Token], post: &[Token], at: usize) -> Option<Ast> {
    debug_assert!(post.iter().all(|t| matches!(t.tok, Tok::TmplTail(_))));
    let limit = pre.len();
    let mut ins: Vec<Token> = Vec::new();
    let build = |ins: &[Token]| -> Vec<Token> {
        let mut v: Vec<Token> = pre.to_vec();
        v.extend(ins.iter().cloned());
        v.extend(post.iter().cloned());
        v.push(mk(Tok::Eof, at));
        v
    };
    for _ in 0..(4 * limit + 64) {
        // `05-types.md` 20.8 item 6: completion and hover are under the check
        // deadline, and each try parses the whole text, so the clock is read
        // before each; past it the repair fails and they give their empty
        // result.
        if crate::check::clock::node() {
            return None;
        }
        let k = limit + ins.len();
        match parse_repair(src, &build(&ins), limit) {
            Ok(a) => return Some(a),
            Err(pos) if pos < limit => return None,
            // A failure past the place of the insertions is a failure after a
            // closer: the tokens after the insertions are only the closers of
            // the interpolations the cut left open (3.2 item 4) and then the
            // end, and with no closer the end is at k itself. So the parser
            // closed the innermost template and failed after it. The repair
            // inserts no template token, so each closer still closes the
            // same template, and what follows a template's closer does not
            // depend on what its interpolation holds: no insertion can mend
            // the failure, and the repair fails. Inserting on to the bound
            // gave the same failure, at the cost of a parse of the whole text
            // for each token tried.
            Err(pos) if pos > k => return None,
            Err(_) => {}
        }
        let mut all: Vec<Token> = pre.to_vec();
        all.extend(ins.iter().cloned());
        let mut cands: Vec<Tok> = innermost(&all).into_iter().collect();
        cands.extend(insert_list());
        let mut accepted = false;
        for c in cands {
            if crate::check::clock::node() {
                return None;
            }
            ins.push(mk(c, at));
            match parse_repair(src, &build(&ins), limit) {
                Ok(a) => return Some(a),
                Err(pos) if pos > k => {
                    accepted = true;
                    break;
                }
                Err(_) => {
                    ins.pop();
                }
            }
        }
        if !accepted {
            return None;
        }
    }
    None
}

// ---- the tree ------------------------------------------------------------------

fn children(k: &NodeKind) -> Vec<NodeId> {
    let mut v = Vec::new();
    match k {
        NodeKind::Program { consts, result, .. } => {
            v.extend(consts);
            if let Some(r) = result {
                v.push(*r);
            }
        }
        NodeKind::Block { consts, result } => {
            v.extend(consts);
            v.push(*result);
        }
        NodeKind::Const { pattern, value, .. } => v.extend([*pattern, *value]),
        NodeKind::Template { parts } => {
            for p in parts {
                if let crate::syntax::ast::TemplatePart::Expr(e) = p {
                    v.push(*e);
                }
            }
        }
        NodeKind::List { items } => v.extend(items),
        NodeKind::Map { entries } => v.extend(entries),
        NodeKind::Entry { key, value, .. } => {
            if let EntryKey::Computed(k) = key {
                v.push(*k);
            }
            v.push(*value);
        }
        NodeKind::Spread { value } => v.push(*value),
        NodeKind::Unary { x, .. } => v.push(*x),
        NodeKind::Binary { x, y, .. } => v.extend([*x, *y]),
        NodeKind::Cond {
            test, then, else_, ..
        } => v.extend([*test, *then, *else_]),
        NodeKind::Member { x, .. } | NodeKind::OptChain { x } | NodeKind::As { x, .. } => {
            v.push(*x)
        }
        NodeKind::Index { x, index, .. } => v.extend([*x, *index]),
        NodeKind::Call { args, .. } => v.extend(args),
        NodeKind::MethodCall { x, args, .. } => {
            v.push(*x);
            v.extend(args);
        }
        NodeKind::Lambda { params, body, .. } => {
            v.extend(params);
            v.push(*body);
        }
        NodeKind::Param {
            pattern, default, ..
        } => {
            v.push(*pattern);
            v.extend(default);
        }
        NodeKind::Match { subject, arms } => {
            v.push(*subject);
            v.extend(arms);
        }
        NodeKind::Arm { guard, result, .. } => {
            v.extend(guard);
            v.push(*result);
        }
        NodeKind::Try { body, handler, .. } => v.extend([*body, *handler]),
        NodeKind::MapPat { fields, .. } => v.extend(fields.iter().filter_map(|f| f.default)),
        NodeKind::ListPat { elems, .. } => {
            for e in elems {
                v.push(e.pat);
                v.extend(e.default);
            }
        }
        NodeKind::Each { x, reads, .. } => {
            v.extend(x);
            v.extend(reads);
        }
        _ => {}
    }
    v
}

struct Tree<'a> {
    env: &'a Env,
    ast: &'a Ast,
    parent: Vec<Option<NodeId>>,
    probe: Probe,
    expected: &'a Want,
}

impl<'a> Tree<'a> {
    fn new(env: &'a Env, parsed: &'a Expr, expected: &'a Want, probe: Option<NodeId>) -> Tree<'a> {
        let ast = &parsed.ast;
        let mut parent = vec![None; ast.nodes.len()];
        for (i, n) in ast.nodes.iter().enumerate() {
            for c in children(&n.kind) {
                if let Some(p) = parent.get_mut(c.index()) {
                    *p = Some(NodeId(i as u32));
                }
            }
        }
        let probe = check_probe(env, parsed, expected, probe);
        Tree {
            env,
            ast,
            parent,
            probe,
            expected,
        }
    }

    fn kind(&self, id: NodeId) -> &'a NodeKind {
        &self.ast.nodes[id.index()].kind
    }

    fn res(&self, id: NodeId) -> &Res {
        &self.probe.res[id.index()]
    }

    fn ty(&self, id: NodeId) -> Ty {
        self.probe
            .types
            .get(id.index())
            .cloned()
            .unwrap_or_default()
    }

    /// F17 13.1: the printed function type of a function parameter's
    /// `Param`: each listed parameter as its word, `: ` and its type, then
    /// `) => ` and the result, or `unknown`. A type with a static diagnostic
    /// prints as `never`.
    fn write_fn_type(&self, p: NodeId, out: &mut Text) -> Option<()> {
        let NodeKind::Param { fn_: Some(f), .. } = self.kind(p) else {
            return None;
        };
        let _ = (|| -> Put {
            out.put("(")?;
            for (i, (w, _, t)) in f.params.iter().enumerate() {
                if i > 0 {
                    out.put(", ")?;
                }
                out.put(w)?;
                out.put(": ")?;
                let r = self.probe.annots.get(&t.span.start).cloned().flatten();
                out.ty(&r.unwrap_or_else(Ty::never))?;
            }
            out.put(") => ")?;
            match &f.result {
                Some(r) => {
                    let rt = self.probe.annots.get(&r.span.start).cloned().flatten();
                    out.ty(&rt.unwrap_or_else(Ty::never))?;
                }
                None => out.put("unknown")?,
            }
            Ok(())
        })();
        Some(())
    }

    fn fn_type_text(&self, p: NodeId) -> Option<String> {
        let mut out = Text::unlimited();
        self.write_fn_type(p, &mut out)?;
        Some(out.finish())
    }

    fn fn_type_detail(&self, p: NodeId) -> Option<String> {
        let mut out = Text::limited(DETAIL_LIMIT + 1);
        self.write_fn_type(p, &mut out)?;
        Some(cut_detail(out.finish()))
    }

    /// The span of the name of a function parameter's `Param`.
    fn param_name_span(&self, p: NodeId) -> Option<Range> {
        match self.kind(p) {
            NodeKind::Param { pattern, .. } => Some(self.ast.span(*pattern)),
            _ => None,
        }
    }

    /// The `Param` of a function parameter whose name is the `NamePat`
    /// `pat`.
    fn fn_param_of(&self, pat: NodeId) -> Option<NodeId> {
        let p = self.parent.get(pat.index()).copied().flatten()?;
        match self.kind(p) {
            NodeKind::Param {
                pattern,
                fn_: Some(_),
                ..
            } if *pattern == pat => Some(p),
            _ => None,
        }
    }

    fn slot_ty(&self, s: u32, at: bool) -> Ty {
        let slots = match (&self.probe.at, at) {
            (Some(a), true) => a,
            _ => &self.probe.slots,
        };
        slots.get(s as usize).cloned().unwrap_or_default()
    }

    /// The path from the root to a node.
    fn path(&self, id: NodeId) -> Vec<NodeId> {
        let mut v = vec![id];
        let mut n = id;
        while let Some(p) = self.parent[n.index()] {
            v.push(p);
            n = p;
        }
        v.reverse();
        v
    }

    /// The names a pattern binds, in order, with their slots and spans.
    fn pattern_names(&self, pat: NodeId) -> Vec<(String, Option<u32>, Range)> {
        let mut out = Vec::new();
        match self.kind(pat) {
            NodeKind::NamePat { name: Some(n) } if n != "_" => {
                let s = match self.res(pat) {
                    Res::Bind(s) => Some(*s),
                    _ => None,
                };
                out.push((n.clone(), s, self.ast.span(pat)));
            }
            NodeKind::MapPat { fields, rest } => {
                let (fs, r) = match self.res(pat) {
                    Res::PatSlots { fields, rest } => (fields.clone(), *rest),
                    _ => (Vec::new(), None),
                };
                for (i, f) in fields.iter().enumerate() {
                    if f.name.name != "_" {
                        out.push((
                            f.name.name.clone(),
                            fs.get(i).copied().flatten(),
                            f.name.span,
                        ));
                    }
                }
                if let Some(rn) = rest {
                    out.push((rn.name.clone(), r, rn.span));
                }
            }
            NodeKind::ListPat { elems, rest } => {
                for e in elems {
                    out.extend(self.pattern_names(e.pat));
                }
                if let Some(rn) = rest {
                    let r = match self.res(pat) {
                        Res::PatSlots { rest, .. } => *rest,
                        _ => None,
                    };
                    out.push((rn.name.clone(), r, rn.span));
                }
            }
            _ => {}
        }
        out
    }

    /// 3.6 items 1 to 3: the names in scope at a node, innermost first.
    /// F12 3.12 item 1 (R440): filter by `prefix` before formatting any
    /// `detail`, and cut each `detail` to at most 256 code points.
    fn scope_names(&self, id: NodeId, prefix: &str, seen: &mut HashSet<String>) -> Vec<Candidate> {
        struct Entry {
            name: String,
            slot: Option<u32>,
            lambda: bool,
            fn_param: Option<NodeId>,
        }
        let path = self.path(id);
        let mut scopes: Vec<Vec<Entry>> = Vec::new();
        for w in path.windows(2) {
            let (a, c) = (w[0], w[1]);
            let mut names: Vec<Entry> = Vec::new();
            match self.kind(a) {
                NodeKind::Program { consts, .. } | NodeKind::Block { consts, .. } => {
                    for &k in consts {
                        if k == c {
                            // F16 7.2 item 5, F12 3.6 item 1 (R255): in its
                            // body and defaults, the name of a `const`-bound
                            // lambda is a name of this scope, after the names
                            // bound before its line.
                            if let NodeKind::Const { pattern, value, .. } = self.kind(k) {
                                if let (
                                    NodeKind::NamePat { name: Some(n) },
                                    NodeKind::Lambda { .. },
                                ) = (self.kind(*pattern), self.kind(*value))
                                {
                                    if path.contains(value) {
                                        names.push(Entry {
                                            name: n.clone(),
                                            slot: None,
                                            lambda: true,
                                            fn_param: None,
                                        });
                                    }
                                }
                            }
                            break;
                        }
                        if let NodeKind::Const { pattern, value, .. } = self.kind(k) {
                            let lambda = matches!(self.kind(*value), NodeKind::Lambda { .. })
                                && matches!(self.kind(*pattern), NodeKind::NamePat { .. });
                            for (name, slot, _) in self.pattern_names(*pattern) {
                                names.push(Entry {
                                    name,
                                    slot,
                                    lambda,
                                    fn_param: None,
                                });
                            }
                        }
                    }
                }
                NodeKind::Lambda { params, body, .. } => {
                    for &p in params {
                        if p == c {
                            break;
                        }
                        if let NodeKind::Param { pattern, fn_, .. } = self.kind(p) {
                            // F17 13.7 item 2: a function parameter carries
                            // its `Param` node so its function type is printed
                            // only if the label matches `prefix`.
                            let fn_param = fn_.as_ref().map(|_| p);
                            for (name, slot, _) in self.pattern_names(*pattern) {
                                names.push(Entry {
                                    name,
                                    slot,
                                    lambda: false,
                                    fn_param,
                                });
                            }
                        }
                    }
                    let _ = body;
                }
                NodeKind::MapPat { fields, .. } => {
                    let all = self.pattern_names(a);
                    for (i, f) in fields.iter().enumerate() {
                        if f.default == Some(c) {
                            for (n, s, _) in all.iter().take(i) {
                                names.push(Entry {
                                    name: n.clone(),
                                    slot: *s,
                                    lambda: false,
                                    fn_param: None,
                                });
                            }
                            break;
                        }
                    }
                }
                NodeKind::ListPat { elems, .. } => {
                    for (i, e) in elems.iter().enumerate() {
                        if e.default == Some(c) {
                            for e2 in &elems[..i] {
                                for (name, slot, _) in self.pattern_names(e2.pat) {
                                    names.push(Entry {
                                        name,
                                        slot,
                                        lambda: false,
                                        fn_param: None,
                                    });
                                }
                            }
                            break;
                        }
                    }
                }
                NodeKind::Try {
                    name: Some(n),
                    handler,
                    ..
                } if *handler == c => {
                    let slot = match self.res(a) {
                        Res::Catch(s) => *s,
                        _ => None,
                    };
                    names.push(Entry {
                        name: n.name.clone(),
                        slot,
                        lambda: false,
                        fn_param: None,
                    });
                }
                _ => {}
            }
            scopes.push(names);
        }
        let mut out: Vec<Candidate> = Vec::new();
        for scope in scopes.into_iter().rev() {
            for e in scope {
                if !e.name.starts_with(prefix) || !seen.insert(e.name.clone()) {
                    continue;
                }
                // F17 13.7 item 2: a function parameter is a candidate of kind
                // `lambda`, its detail its printed function type.
                let detail = if e.lambda {
                    None
                } else if let Some(p) = e.fn_param {
                    self.fn_type_detail(p)
                } else {
                    e.slot.map(|s| print_detail(&self.slot_ty(s, true)))
                };
                out.push(Candidate {
                    insert: e.name.clone(),
                    label: e.name,
                    kind: if e.lambda || e.fn_param.is_some() {
                        "lambda"
                    } else {
                        "name"
                    },
                    detail,
                });
            }
        }
        out
    }

    /// The expected type of a node (3.9).
    fn expected_of(&self, id: NodeId) -> Option<Ty> {
        let path = self.path(id);
        let mut e: Option<Ty> = match self.expected {
            Want::Type(t) => Some(t.clone()),
            _ => None,
        };
        for w in path.windows(2) {
            let (a, c) = (w[0], w[1]);
            e = match self.kind(a) {
                NodeKind::Program { result, .. } => {
                    (*result == Some(c)).then(|| e.clone()).flatten()
                }
                NodeKind::Block { result, .. } => (*result == c).then(|| e.clone()).flatten(),
                NodeKind::Cond { test, .. } => (*test != c).then(|| e.clone()).flatten(),
                NodeKind::Match { subject, .. } => (*subject != c).then(|| e.clone()).flatten(),
                NodeKind::Arm { result, .. } => (*result == c).then(|| e.clone()).flatten(),
                NodeKind::Try { .. } => e.clone(),
                NodeKind::List { .. } => {
                    if matches!(self.kind(c), NodeKind::Spread { .. }) {
                        None
                    } else {
                        e.as_ref()
                            .and_then(|t| t.view().list.as_ref().map(|x| x.as_ref().clone()))
                    }
                }
                NodeKind::Map { .. } => match self.kind(c) {
                    NodeKind::Entry { key, .. } => {
                        let k = match key {
                            EntryKey::Word(k) | EntryKey::Str(k) => Some(k.clone()),
                            EntryKey::Computed(_) => None,
                        };
                        match (k, &e) {
                            (Some(k), Some(t)) => {
                                let mut acc: Option<Ty> = None;
                                let t = t.view().into_owned();
                                for r in t.variants() {
                                    let ft = match r.fields.get(&k) {
                                        Some(f) => Some(f.ty.clone()),
                                        None if !r.rest.is_never() => Some(r.rest.clone()),
                                        None => None,
                                    };
                                    if let Some(ft) = ft {
                                        acc = Some(match acc {
                                            Some(x) => join(&x, &ft),
                                            None => ft,
                                        });
                                    }
                                }
                                acc
                            }
                            _ => None,
                        }
                    }
                    _ => None,
                },
                NodeKind::Entry { value, .. } => (*value == c).then(|| e.clone()).flatten(),
                NodeKind::Call { args, .. } | NodeKind::MethodCall { args, .. } => {
                    match self.res(a) {
                        Res::CallHost(i) => {
                            let f = &self.env.data().functions[*i as usize];
                            args.iter().position(|x| *x == c).and_then(|k| {
                                let p = f.sig.params.get(k)?;
                                match &p.ty {
                                    crate::types::text::ParamType::Type(t) => {
                                        from_text(t, f.names(&self.env.data().names), None).ok()
                                    }
                                    _ => None,
                                }
                            })
                        }
                        _ => None,
                    }
                }
                _ => None,
            };
        }
        e
    }
}

// ---- completion ----------------------------------------------------------------

/// F12 3.12 item 1 (R440): a completion `detail` is at most 256 code points;
/// longer text is cut to its first 253 code points followed by `...`.
const DETAIL_LIMIT: usize = 256;
const DETAIL_KEEP: usize = 253;

fn cut_detail(s: String) -> String {
    if s.chars().count() > DETAIL_LIMIT {
        let mut t: String = s.chars().take(DETAIL_KEEP).collect();
        t.push_str("...");
        t
    } else {
        s
    }
}

fn print_detail(t: &Ty) -> String {
    cut_detail(print_limit(t, DETAIL_LIMIT + 1))
}

fn print_sig_detail<N: TypeNames + ?Sized>(sig: &crate::types::text::Sig, opaque: &N) -> String {
    cut_detail(print_sig_limit(sig, opaque, DETAIL_LIMIT + 1))
}

enum FnCand<'a> {
    Lib(&'a str, &'a str),
    Host(&'a str, usize),
}

impl<'a> FnCand<'a> {
    fn name(&self) -> &'a str {
        match *self {
            FnCand::Lib(n, _) | FnCand::Host(n, _) => n,
        }
    }
}

fn env_names(env: &Env, prefix: &str, seen: &mut HashSet<String>) -> Vec<Candidate> {
    let d = env.data();
    let mut out: Vec<Candidate> = Vec::new();
    let mut vars: Vec<(&str, &Ty)> = d
        .vars
        .iter()
        .zip(&d.var_types)
        .filter(|(n, _)| n.starts_with(prefix) && !seen.contains(n.as_str()))
        .map(|(n, t)| (n.as_str(), t))
        .collect();
    vars.sort_by_key(|(n, _)| *n);
    for (n, t) in vars {
        if seen.insert(n.to_string()) {
            out.push(cand(n, "variable", Some(print_detail(t))));
        }
    }
    let mut fns: Vec<FnCand<'_>> = Vec::new();
    for (i, r) in library::records().iter().enumerate() {
        if r.receiver.is_none()
            && r.group.is_none()
            && r.name.starts_with(prefix)
            && !seen.contains(&r.name)
            && env.lib_function(&r.name) == Some(i)
        {
            fns.push(FnCand::Lib(&r.name, &r.signature));
        }
    }
    for (i, f) in d.functions.iter().enumerate() {
        if f.namespace.is_none() && f.name.starts_with(prefix) && !seen.contains(&f.name) {
            fns.push(FnCand::Host(&f.name, i));
        }
    }
    fns.sort_by_key(FnCand::name);
    for f in fns {
        let name = f.name();
        if !seen.insert(name.to_string()) {
            continue;
        }
        let detail = match f {
            FnCand::Lib(_, sig) => cut_detail(sig.to_string()),
            FnCand::Host(_, idx) => {
                let hf = &d.functions[idx];
                print_sig_detail(&hf.sig, hf.names(&d.names))
            }
        };
        out.push(cand(name, "function", Some(detail)));
    }
    let mut ns: Vec<&str> = d
        .groups
        .iter()
        .map(String::as_str)
        .chain(d.functions.iter().filter_map(|f| f.namespace.as_deref()))
        .filter(|n| n.starts_with(prefix) && !seen.contains(*n))
        .collect();
    ns.sort_unstable();
    ns.dedup();
    for n in ns {
        if seen.insert(n.to_string()) {
            out.push(cand(n, "namespace", None));
        }
    }
    out
}

fn cand(label: &str, kind: &'static str, detail: Option<String>) -> Candidate {
    Candidate {
        label: label.to_string(),
        kind,
        detail,
        insert: label.to_string(),
    }
}

fn members(env: &Env, r: &Ty, prefix: &str) -> Vec<Candidate> {
    // F17 12.5: the members of a recursive type are its unfolding's.
    let r = r.nonnull().view().into_owned();
    if r.any || r.is_never() {
        return Vec::new();
    }
    let mut fields: std::collections::BTreeMap<String, Ty> = Default::default();
    for rec in r.variants() {
        for (k, f) in &rec.fields {
            if is_word(k) && k.starts_with(prefix) {
                let t = match fields.get(k) {
                    Some(x) => join(x, &f.ty),
                    None => f.ty.clone(),
                };
                fields.insert(k.clone(), t);
            }
        }
    }
    let mut out: Vec<Candidate> = fields
        .iter()
        .map(|(k, t)| cand(k, "field", Some(print_detail(t))))
        .collect();
    let mut methods: std::collections::BTreeMap<String, String> = Default::default();
    let kinds = [
        (r.str.is_some(), Kind::String),
        (r.list.is_some(), Kind::List),
        (r.map.is_some(), Kind::Map),
    ];
    for (has, kind) in kinds {
        if !has {
            continue;
        }
        for (i, rec) in library::records().iter().enumerate() {
            if rec.receiver == Some(kind)
                && rec.name.starts_with(prefix)
                && env.lib_method(kind, &rec.name) == Some(i)
            {
                methods
                    .entry(rec.name.clone())
                    .or_insert_with(|| cut_detail(rec.signature.clone()));
            }
        }
    }
    let d = env.data();
    for o in &r.opaque {
        for m in d
            .methods
            .iter()
            .filter(|m| m.type_name == *o && m.name.starts_with(prefix))
        {
            methods
                .entry(m.name.clone())
                .or_insert_with(|| print_sig_detail(&m.sig, m.names(&d.names)));
        }
    }
    out.extend(
        methods
            .into_iter()
            .map(|(k, s)| cand(&k, "method", Some(s))),
    );
    out
}

fn namespace_entries(env: &Env, ns: &str, prefix: &str) -> Vec<Candidate> {
    let mut v: Vec<(String, &'static str, Option<String>)> = Vec::new();
    let pre = format!("{ns}.");
    if env.group_on(ns) {
        for r in library::records() {
            if r.group.as_deref() == Some(ns) && env.lib_function(&r.name).is_some() {
                if let Some(b) = r.name.strip_prefix(&pre) {
                    if b.starts_with(prefix) {
                        v.push((
                            b.to_string(),
                            "function",
                            Some(cut_detail(r.signature.clone())),
                        ));
                    }
                }
            }
        }
        for c in library::constants() {
            if c.group == ns {
                if let Some(b) = c.name.strip_prefix(&pre) {
                    if b.starts_with(prefix) && env.constant(ns, b).is_some() {
                        v.push((b.to_string(), "constant", Some(cut_detail(c.ty.clone()))));
                    }
                }
            }
        }
    }
    let d = env.data();
    for f in &d.functions {
        if f.namespace.as_deref() == Some(ns) && f.base.starts_with(prefix) {
            v.push((
                f.base.clone(),
                "function",
                Some(print_sig_detail(&f.sig, f.names(&d.names))),
            ));
        }
    }
    v.sort_by(|a, b| a.0.cmp(&b.0));
    v.into_iter().map(|(l, k, d)| cand(&l, k, d)).collect()
}

fn type_words(env: &Env, prefix: &str) -> Vec<Candidate> {
    let d = env.data();
    let mut v: Vec<&str> = [
        "any", "bool", "float", "int", "map", "never", "null", "string",
    ]
    .into_iter()
    .chain(d.names.named.iter().map(|(n, _)| n.as_str()))
    .chain(d.opaque.iter().map(String::as_str))
    .filter(|n| n.starts_with(prefix))
    .collect();
    v.sort_unstable();
    v.dedup();
    v.into_iter().map(|n| cand(n, "type", None)).collect()
}

/// A string written as the content of a one-line string in the quote q
/// (3.11 item 3).
fn escape(s: &str, q: char) -> String {
    let mut out = String::new();
    for c in s.chars() {
        match c {
            '\\' => out.push_str("\\\\"),
            c if c == q => {
                out.push('\\');
                out.push(c);
            }
            '\u{8}' => out.push_str("\\b"),
            '\u{c}' => out.push_str("\\f"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out
}

fn has_type_hole(t: &PType) -> bool {
    t.alts.iter().any(|a| match &a.prim {
        PPrim::Name(n, _) => n == HOLE,
        PPrim::Map(x) | PPrim::Paren(x) => has_type_hole(x),
        PPrim::Record { fields, rest } => {
            fields.iter().any(|f| has_type_hole(&f.ty))
                || matches!(rest, Some(Some(x)) if has_type_hole(x))
        }
        _ => false,
    })
}

/// RawCompletion at `offset`, a count of code points of `text` after a U+FEFF
/// at its start (3.5). A text the options do not admit gives an empty list
/// at the position, and nothing of it is read but its length (3.1 item 5).
pub(crate) fn complete(
    env: &Env,
    text: &str,
    expected: &Want,
    offset: usize,
    opts: ParseOptions,
) -> RawCompletion {
    // `05-types.md` 20.8 item 6: completion never fails. Past the check
    // deadline it gives its empty result: no items, at the position.
    let clock = crate::check::clock::start(env.data().limits.check_deadline, None);
    let _unions = crate::check::ty::scope();
    let out =
        (!crate::check::clock::read()).then(|| complete_timed(env, text, expected, offset, opts));
    // A stop that came while the result was made, or after the last test,
    // still gives the empty result.
    match out {
        Some(out) if clock.finish().is_none() => out,
        _ => RawCompletion {
            span: Range::new(offset, offset),
            items: Vec::new(),
        },
    }
}

fn complete_timed(
    env: &Env,
    text: &str,
    expected: &Want,
    offset: usize,
    opts: ParseOptions,
) -> RawCompletion {
    let at = Range::new(offset, offset);
    let empty = |span: Range| RawCompletion {
        span,
        items: Vec::new(),
    };
    if !opts.admits(text) {
        return empty(at);
    }
    let src = Source::new(text);
    let ch = src.chars();
    if offset > ch.len() {
        return empty(at);
    }
    let mut p = offset;
    while p > 0 && is_word_char(ch[p - 1]) {
        p -= 1;
    }
    if p < offset && ch[p].is_ascii_digit() {
        return empty(at);
    }
    let pspan = Range::new(p, offset);
    let prefix: String = ch[p..offset].iter().collect();
    let cut_src = Source::raw(&ch[..offset].iter().collect::<String>());
    match lex_before(ch, p, true) {
        // A cut inside a comment or a literal has no prefix (3.2 item 2).
        Lexed::Fail if inside_literal(ch, offset) => empty(at),
        Lexed::Fail => empty(pspan),
        Lexed::InString(s, q, pre, post) => {
            let value: String = ch[s + 1..offset].iter().collect();
            let sspan = Range::new(s + 1, offset);
            let form = if q == '"' {
                StrForm::Double
            } else {
                StrForm::Single
            };
            let hole_span = Range::new(s, offset);
            let mut toks = pre;
            let mut hole = mk(Tok::Str(value.clone(), form), s);
            hole.span = hole_span;
            hole.diag = hole_span;
            toks.push(hole);
            let Ok(ast) = repair(&cut_src, &toks, &post, offset) else {
                return empty(sspan);
            };
            let parsed = Expr {
                source: cut_src.clone(),
                ast,
            };
            let items = strings_at(env, &parsed, expected, hole_span, q, &value);
            RawCompletion { span: sspan, items }
        }
        Lexed::Ok(pre, post) => {
            let fallback = |pre: &[Token]| {
                if pre
                    .last()
                    .is_some_and(|t| t.is_punct(P::Dot) || t.is_punct(P::QDot))
                {
                    Vec::new()
                } else {
                    env_names(env, &prefix, &mut HashSet::new())
                }
            };
            let mut toks = pre.clone();
            let mut hole = mk(Tok::Word(HOLE.into()), p);
            hole.span = pspan;
            hole.diag = pspan;
            toks.push(hole);
            let ast = match repair(&cut_src, &toks, &post, offset) {
                Ok(ast) => ast,
                // 3.3: a repaired program with a chain too long gives the
                // empty result, not the fallback.
                Err(NoRepair::Chain) => return empty(pspan),
                Err(NoRepair::Failed) => {
                    return RawCompletion {
                        span: pspan,
                        items: fallback(&pre),
                    }
                }
            };
            let parsed = Expr {
                source: cut_src.clone(),
                ast,
            };
            let items = word_hole(env, &parsed, expected, &prefix);
            RawCompletion { span: pspan, items }
        }
    }
}

/// The candidates where the hole is a word (3.5).
fn word_hole(env: &Env, parsed: &Expr, expected: &Want, prefix: &str) -> Vec<Candidate> {
    let ast = &parsed.ast;
    let find = |f: &dyn Fn(&NodeKind) -> bool| {
        ast.nodes
            .iter()
            .position(|n| f(&n.kind))
            .map(|i| NodeId(i as u32))
    };
    if let Some(id) = find(&|k| matches!(k, NodeKind::Ident { name } if name == HOLE)) {
        let tree = Tree::new(env, parsed, expected, Some(id));
        // 3.5: the name of a shorthand entry of a map with an expected record.
        if let Some(e) = tree.parent[id.index()] {
            if let NodeKind::Entry {
                shorthand: true, ..
            } = tree.kind(e)
            {
                if let Some(m) = tree.parent[e.index()] {
                    if let Some(k) = keys(&tree, m, e, prefix) {
                        return k;
                    }
                }
            }
        }
        let mut seen: HashSet<String> = HashSet::new();
        let mut out = tree.scope_names(id, prefix, &mut seen);
        out.extend(env_names(env, prefix, &mut seen));
        return out;
    }
    let member = find(&|k| match k {
        NodeKind::Member { name, .. } => name == HOLE,
        NodeKind::MethodCall { name, .. } => name.name == HOLE,
        _ => false,
    });
    if let Some(id) = member {
        let tree = Tree::new(env, parsed, expected, None);
        let x = match tree.kind(id) {
            NodeKind::Member { x, .. } | NodeKind::MethodCall { x, .. } => *x,
            _ => return Vec::new(),
        };
        if let NodeKind::Ident { name } = tree.kind(x) {
            let bound = matches!(
                tree.res(x),
                Res::Slot(_) | Res::Var(_) | Res::LambdaRef(_) | Res::SelfRef(_)
            );
            if !bound && env.is_namespace(name) {
                return namespace_entries(env, name, prefix);
            }
        }
        return members(env, &tree.ty(x), prefix);
    }
    if find(&|k| matches!(k, NodeKind::As { ty, .. } if has_type_hole(ty))).is_some() {
        return type_words_at(env, ast, prefix);
    }
    // F16 7.2 item 1: an annotation, a function type or a type line's type.
    let annotated = ast.nodes.iter().any(|n| match &n.kind {
        NodeKind::Const { ty: Some(t), .. } => has_type_hole(t),
        NodeKind::Lambda {
            result: Some(t), ..
        } => has_type_hole(t),
        NodeKind::Param { ty: Some(t), .. } => has_type_hole(t),
        NodeKind::Param { fn_: Some(f), .. } => {
            f.params.iter().any(|(_, _, t)| has_type_hole(t))
                || f.result.as_ref().is_some_and(has_type_hole)
        }
        NodeKind::Program { types, .. } => types.iter().any(|t| has_type_hole(&t.ty)),
        _ => false,
    });
    if annotated {
        return type_words_at(env, ast, prefix);
    }
    Vec::new()
}

/// The types context (F12 3.10), with the names of the type lines that end
/// before the hole (F16 7.2 item 1). F17 12.8 item 3: in a type line's type,
/// every type line of the repaired program, the line's own name included;
/// the repaired program ends at the hole.
fn type_words_at(env: &Env, ast: &Ast, prefix: &str) -> Vec<Candidate> {
    let mut v = type_words(env, prefix);
    let hole = ast.nodes.iter().find_map(|n| hole_span(&n.kind));
    let Some(hole) = hole else {
        return v;
    };
    if let NodeKind::Program { types, .. } = ast.kind(ast.root) {
        let in_line = types.iter().any(|t| type_hole_span(&t.ty).is_some());
        let mut seen: HashSet<String> = v.iter().map(|c| c.label.clone()).collect();
        for t in types {
            if !t.name.starts_with(prefix) {
                continue;
            }
            let listed = if in_line {
                t.span.start <= hole.start
            } else {
                t.span.end <= hole.start && type_hole_span(&t.ty).is_none()
            };
            if listed && seen.insert(t.name.clone()) {
                v.push(cand(&t.name, "type", None));
            }
        }
    }
    v.sort_by(|a, b| a.label.cmp(&b.label));
    v
}

/// The span of the hole when it is a type name in a node's program types.
fn hole_span(k: &NodeKind) -> Option<Range> {
    let mut ts: Vec<&PType> = Vec::new();
    match k {
        NodeKind::As { ty, .. } => ts.push(ty),
        NodeKind::Const { ty: Some(t), .. } => ts.push(t),
        NodeKind::Lambda {
            result: Some(t), ..
        } => ts.push(t),
        NodeKind::Param { ty: Some(t), .. } => ts.push(t),
        NodeKind::Param { fn_: Some(f), .. } => {
            ts.extend(f.params.iter().map(|(_, _, t)| t));
            ts.extend(f.result.iter());
        }
        NodeKind::Program { types, .. } => ts.extend(types.iter().map(|t| &t.ty)),
        _ => {}
    }
    ts.into_iter().find_map(type_hole_span)
}

fn type_hole_span(t: &PType) -> Option<Range> {
    t.alts.iter().find_map(|a| match &a.prim {
        PPrim::Name(n, s) if n == HOLE => Some(*s),
        PPrim::Map(x) | PPrim::Paren(x) => type_hole_span(x),
        PPrim::Record { fields, rest } => fields
            .iter()
            .find_map(|f| type_hole_span(&f.ty))
            .or_else(|| match rest {
                Some(Some(x)) => type_hole_span(x),
                _ => None,
            }),
        _ => None,
    })
}

/// The keys context (3.9 item 1), when the map has an expected record.
fn keys(tree: &Tree<'_>, map: NodeId, hole_entry: NodeId, prefix: &str) -> Option<Vec<Candidate>> {
    let NodeKind::Map { entries } = tree.kind(map) else {
        return None;
    };
    let e = tree.expected_of(map)?;
    let recs = e.variants();
    if recs.is_empty() {
        return None;
    }
    let mut written: Vec<String> = Vec::new();
    for &x in entries {
        if x == hole_entry {
            continue;
        }
        if let NodeKind::Entry {
            key: EntryKey::Word(k) | EntryKey::Str(k),
            ..
        } = tree.kind(x)
        {
            written.push(k.clone());
        }
    }
    let mut ks: std::collections::BTreeMap<String, Ty> = Default::default();
    for r in recs {
        for (k, f) in &r.fields {
            if !k.starts_with(prefix) || written.contains(k) {
                continue;
            }
            let t = match ks.get(k) {
                Some(x) => join(x, &f.ty),
                None => f.ty.clone(),
            };
            ks.insert(k.clone(), t);
        }
    }
    Some(
        ks.into_iter()
            .map(|(k, t)| Candidate {
                insert: if is_word(&k) {
                    k.clone()
                } else {
                    crate::messages::json_string(&k)
                },
                label: k,
                kind: "key",
                detail: Some(print_detail(&t)),
            })
            .collect(),
    )
}

/// The strings context (3.11), where the hole is the string literal at
/// `span`.
fn strings_at(
    env: &Env,
    parsed: &Expr,
    expected: &Want,
    span: Range,
    q: char,
    prefix: &str,
) -> Vec<Candidate> {
    let ast = &parsed.ast;
    let tree = Tree::new(env, parsed, expected, None);
    let lits = |t: &Ty, skip: &[String]| -> Vec<Candidate> {
        match &t.str {
            Some(Strs::Lits(set)) => set
                .iter()
                .filter(|s| s.starts_with(prefix) && !skip.iter().any(|k| k == s))
                .map(|s| Candidate {
                    label: s.to_string(),
                    kind: "literal",
                    detail: None,
                    insert: escape(s, q),
                })
                .collect(),
            _ => Vec::new(),
        }
    };
    // The literal of a `match` arm.
    for (i, n) in ast.nodes.iter().enumerate() {
        if let NodeKind::Match { subject, arms } = &n.kind {
            let mut hit = false;
            let mut others: Vec<String> = Vec::new();
            for &a in arms {
                if let NodeKind::Arm {
                    literals: Some(ls),
                    guard,
                    ..
                } = tree.kind(a)
                {
                    // F12 3.11 item 1 with F17 7.2 (R231): left out are the
                    // strings another arm with no guard lists, and those the
                    // earlier literals of the hole's own arm list, guard or
                    // not, since written again they are `duplicate-case`. A
                    // guarded other arm leaves out none.
                    let at = ls.iter().position(|l| l.span == span);
                    hit |= at.is_some();
                    let listed = match at {
                        Some(i) => &ls[..i],
                        None if guard.is_some() => &ls[..0],
                        None => &ls[..],
                    };
                    for l in listed {
                        if let Lit::Str(s) = &l.lit {
                            others.push(s.clone());
                        }
                    }
                }
            }
            if hit {
                let _ = i;
                return lits(&tree.ty(*subject), &others);
            }
        }
    }
    let Some(id) = ast
        .nodes
        .iter()
        .position(|n| matches!(n.kind, NodeKind::String { .. }) && n.span == span)
        .map(|i| NodeId(i as u32))
    else {
        return Vec::new();
    };
    if let Some(p) = tree.parent[id.index()] {
        if let NodeKind::Binary {
            op: crate::syntax::ast::BinaryOp::Eq | crate::syntax::ast::BinaryOp::Ne,
            x,
            y,
        } = tree.kind(p)
        {
            let other = if *x == id { *y } else { *x };
            return lits(&tree.ty(other), &[]);
        }
    }
    match tree.expected_of(id) {
        Some(t) => lits(&t, &[]),
        None => Vec::new(),
    }
}

// ---- hover -----------------------------------------------------------------------

/// RawHover at `offset` (3.13). A text the options do not admit gives no
/// hover (3.1 item 5).
pub(crate) fn hover(
    env: &Env,
    text: &str,
    expected: &Want,
    offset: usize,
    opts: ParseOptions,
) -> Option<RawHover> {
    // `05-types.md` 20.8 item 6: hover never fails. Past the check deadline
    // it gives its empty result, no hover.
    let clock = crate::check::clock::start(env.data().limits.check_deadline, None);
    let _unions = crate::check::ty::scope();
    if crate::check::clock::read() {
        return None;
    }
    let out = hover_timed(env, text, expected, offset, opts);
    if clock.finish().is_some() {
        return None;
    }
    out
}

fn hover_timed(
    env: &Env,
    text: &str,
    expected: &Want,
    offset: usize,
    opts: ParseOptions,
) -> Option<RawHover> {
    if !opts.admits(text) {
        return None;
    }
    let src = Source::new(text);
    let ch = src.chars();
    if offset >= ch.len() || !is_word_char(ch[offset]) {
        return None;
    }
    let mut ws = offset;
    while ws > 0 && is_word_char(ch[ws - 1]) {
        ws -= 1;
    }
    let mut we = offset;
    while we < ch.len() && is_word_char(ch[we]) {
        we += 1;
    }
    if ch[ws].is_ascii_digit() {
        return None;
    }
    // The word must be a token of the text: not in a comment or a literal.
    match lex_before(ch, we, false) {
        Lexed::Ok(t, _)
            if t.last()
                .is_some_and(|l| l.span == Range::new(ws, we) && l.word().is_some()) => {}
        _ => return None,
    }
    let wspan = Range::new(ws, we);
    let parsed = match crate::syntax::parse(text) {
        Ok(p) => p,
        Err(_) => {
            let cut = if ch.get(we) == Some(&'(') { we + 1 } else { we };
            let Lexed::Ok(pre, post) = lex_before(ch, cut, false) else {
                return None;
            };
            let cut_src = Source::raw(&ch[..cut].iter().collect::<String>());
            let ast = repair(&cut_src, &pre, &post, cut).ok()?;
            // F16 7.3 item 5 (R243): a type line whose type the repair
            // supplied, whole or in part, declares nothing, so its name has
            // no hover. The cut is at the end of the word, so when the word
            // is the line's name the repair wrote all of its type. A line
            // whose name is a type of the environment is `name-clash`, and
            // the hover gives the environment's type (items 2 and 5).
            if let NodeKind::Program { types, .. } = ast.kind(ast.root) {
                if types.iter().any(|t| {
                    t.name_span == wspan
                        && t.ty.span.start as usize >= cut
                        && env.data().names.lookup(&t.name).is_none()
                }) {
                    return None;
                }
            }
            Expr {
                source: cut_src,
                ast,
            }
        }
    };
    let tree = Tree::new(env, &parsed, expected, None);
    let word: String = ch[ws..we].iter().collect();
    hover_in(&tree, wspan, &word)
}

fn hover_in(tree: &Tree<'_>, w: Range, word: &str) -> Option<RawHover> {
    let env = tree.env;
    let d = env.data();
    let rec = |kind: &'static str, ty: Option<String>| RawHover {
        kind,
        span: w,
        ty,
        signature: None,
        doc: None,
        declaration: None,
    };
    // F16 7.3: a type name, or the name of a type line.
    if let Some(r) = tree.probe.type_refs.iter().rev().find(|r| r.span == w) {
        // F17 12.8 item 2 (R306): a recursive type shows its unfolding. A
        // name that is no recursive type, an alias of one among them, shows
        // its type as printed. A recursive type is its own reference, which
        // bears its name.
        let shown = if r.ty.is_one_ref() && r.ty.refs.iter().all(|x| x.name() == word) {
            r.ty.view().into_owned()
        } else {
            r.ty.clone()
        };
        // F16 11.7: a type line's description, or an opaque type's Doc.
        let doc = match r.declaration {
            Some(sp) => type_line_doc(tree, sp),
            None => d.opaque_docs.get(word).map(|x| x.to_string()),
        };
        return Some(RawHover {
            declaration: r.declaration,
            doc,
            ..rec("type", Some(print(&shown)))
        });
    }
    for (i, n) in tree.ast.nodes.iter().enumerate() {
        let id = NodeId(i as u32);
        match &n.kind {
            NodeKind::Ident { name } if n.span == w => {
                let t = Some(print(&tree.ty(id)));
                return match tree.res(id) {
                    Res::Slot(s) => {
                        let declaration = binding_site(tree, *s);
                        Some(RawHover {
                            declaration,
                            doc: declaration.and_then(|sp| name_doc(tree, sp)),
                            ..rec("name", t)
                        })
                    }
                    Res::Var(_) => Some(rec("variable", t)),
                    // R245: a lambda argument, or a place that needs a value.
                    Res::LambdaRef(l) | Res::SelfRef(l) | Res::NotValue(l) => Some(RawHover {
                        declaration: lambda_site(tree, *l),
                        doc: lambda_doc(tree, *l),
                        ..rec("lambda", None)
                    }),
                    // F17 13.7 item 3: a function parameter's name as a
                    // lambda argument, or where a value is needed.
                    Res::FnRef(_, p) => Some(RawHover {
                        signature: tree.fn_type_text(*p),
                        declaration: tree.param_name_span(*p),
                        doc: node_doc(tree.kind(*p)),
                        ..rec("lambda", None)
                    }),
                    _ if env.is_namespace(name) => Some(rec("namespace", None)),
                    _ => None,
                };
            }
            NodeKind::Call {
                namespace, name, ..
            } => {
                if namespace.as_ref().is_some_and(|ns| ns.span == w) {
                    return Some(rec("namespace", None));
                }
                if name.span != w {
                    continue;
                }
                return call_hover(tree, id, rec("function", Some(print(&tree.ty(id)))));
            }
            NodeKind::MethodCall { x, name, .. } if name.span == w => {
                let t = Some(print(&tree.ty(id)));
                if matches!(tree.res(id), Res::CallLib(_) | Res::CallHost(_)) {
                    return call_hover(tree, id, rec("function", t));
                }
                let r = tree.ty(*x).nonnull();
                let mut h = rec("method", t);
                let kinds = [
                    (r.str.is_some(), Kind::String),
                    (r.list.is_some(), Kind::List),
                    (r.map.is_some(), Kind::Map),
                ];
                for (has, k) in kinds {
                    if has {
                        if let Some(i) = env.lib_method(k, &name.name) {
                            let r = &library::records()[i];
                            h.signature = Some(r.signature.clone());
                            h.doc = r.doc.clone();
                            return Some(h);
                        }
                    }
                }
                for o in &r.opaque {
                    if let Some(m) = env.method(o, &name.name) {
                        h.signature =
                            Some(print_sig(&d.methods[m].sig, d.methods[m].names(&d.names)));
                        h.doc = d.methods[m].doc.as_deref().map(String::from);
                        return Some(h);
                    }
                }
                return Some(h);
            }
            NodeKind::Member {
                x, name_span, name, ..
            } if *name_span == w => {
                if matches!(tree.res(id), Res::Constant(_)) {
                    let ns = match tree.kind(*x) {
                        NodeKind::Ident { name } => name.clone(),
                        _ => String::new(),
                    };
                    let full = format!("{ns}.{name}");
                    let c = library::constants().iter().find(|c| c.name == full);
                    return Some(RawHover {
                        doc: c.and_then(|c| c.doc.clone()),
                        ..rec("constant", Some(print(&tree.ty(id))))
                    });
                }
                // F16 11.7: the description of the field the check read,
                // in the receiver's record alternative, null taken out and
                // a reference unfolded.
                let recv = tree.ty(*x).nonnull();
                let doc = recv
                    .view()
                    .map
                    .as_ref()
                    .and_then(|r| r.fields.get(name.as_str()))
                    .and_then(|f| f.doc.0.as_deref().map(String::from));
                return Some(RawHover {
                    doc,
                    ..rec("field", Some(print(&tree.ty(id))))
                });
            }
            NodeKind::NamePat { .. } | NodeKind::MapPat { .. } | NodeKind::ListPat { .. } => {
                for (_, s, sp) in tree.pattern_names(id) {
                    if sp != w {
                        continue;
                    }
                    // F17 13.7 item 3: a function parameter where it is
                    // declared.
                    if let Some(p) = tree.fn_param_of(id) {
                        return Some(RawHover {
                            signature: tree.fn_type_text(p),
                            declaration: Some(w),
                            doc: node_doc(tree.kind(p)),
                            ..rec("lambda", None)
                        });
                    }
                    return Some(RawHover {
                        declaration: Some(w),
                        doc: name_doc(tree, w),
                        ..rec("name", s.map(|s| print(&tree.slot_ty(s, false))))
                    });
                }
            }
            NodeKind::Try { name: Some(nm), .. } if nm.span == w => {
                let s = match tree.res(id) {
                    Res::Catch(s) => *s,
                    _ => None,
                };
                return Some(RawHover {
                    declaration: Some(w),
                    ..rec("name", s.map(|s| print(&tree.slot_ty(s, false))))
                });
            }
            _ => {}
        }
    }
    None
}

fn call_hover(tree: &Tree<'_>, id: NodeId, mut h: RawHover) -> Option<RawHover> {
    let d = tree.env.data();
    match tree.res(id) {
        Res::CallLib(i) => {
            let r = &library::records()[*i as usize];
            h.signature = Some(r.signature.clone());
            h.doc = r.doc.clone();
        }
        Res::CallHost(i) => {
            let f = &d.functions[*i as usize];
            h.signature = Some(print_sig(&f.sig, f.names(&d.names)));
            h.doc = f.doc.as_deref().map(String::from);
        }
        Res::CallLambda(l) | Res::SelfRef(l) => {
            h.kind = "lambda";
            h.declaration = lambda_site(tree, *l);
            h.doc = lambda_doc(tree, *l);
        }
        // F17 13.7 item 3: the type of the `Call`, and the function type.
        Res::CallFn(_, p) => {
            h.kind = "lambda";
            h.signature = tree.fn_type_text(*p);
            h.declaration = tree.param_name_span(*p);
            h.doc = node_doc(tree.kind(*p));
        }
        _ => {}
    }
    Some(h)
}

/// The description of a `Const` or a `Param` node (F16 11.3).
fn node_doc(k: &NodeKind) -> Option<String> {
    match k {
        NodeKind::Const { doc, .. } | NodeKind::Param { doc, .. } => {
            doc.as_deref().map(String::from)
        }
        _ => None,
    }
}

/// F16 11.7: the description of the `const` line or parameter whose
/// pattern is the one name bound at `sp`; none for a name inside another
/// pattern.
fn name_doc(tree: &Tree<'_>, sp: Range) -> Option<String> {
    tree.ast.nodes.iter().find_map(|n| match &n.kind {
        NodeKind::Const { pattern, .. } | NodeKind::Param { pattern, .. }
            if matches!(tree.kind(*pattern), NodeKind::NamePat { name: Some(_) })
                && tree.ast.span(*pattern) == sp =>
        {
            Some(node_doc(&n.kind))
        }
        _ => None,
    })?
}

/// The description of the `const` line that binds the lambda `l`.
fn lambda_doc(tree: &Tree<'_>, l: NodeId) -> Option<String> {
    tree.ast.nodes.iter().find_map(|n| match &n.kind {
        NodeKind::Const { value, doc, .. } if *value == l => Some(doc.as_deref().map(String::from)),
        _ => None,
    })?
}

/// The description of the type line whose name is at `sp`.
fn type_line_doc(tree: &Tree<'_>, sp: Range) -> Option<String> {
    tree.ast.nodes.iter().find_map(|n| match &n.kind {
        NodeKind::Program { types, .. } => types
            .iter()
            .find(|t| t.name_span == sp)
            .map(|t| t.doc.as_deref().map(String::from)),
        _ => None,
    })?
}

/// The span of a `const`-bound lambda's name in its `const` line.
fn lambda_site(tree: &Tree<'_>, l: NodeId) -> Option<Range> {
    tree.ast.nodes.iter().find_map(|n| match &n.kind {
        NodeKind::Const { pattern, value, .. } if *value == l => Some(tree.ast.span(*pattern)),
        _ => None,
    })
}

/// The span of the name that binds a slot.
fn binding_site(tree: &Tree<'_>, s: u32) -> Option<Range> {
    for (i, n) in tree.ast.nodes.iter().enumerate() {
        let id = NodeId(i as u32);
        match &n.kind {
            NodeKind::NamePat { .. } | NodeKind::MapPat { .. } | NodeKind::ListPat { .. } => {
                for (_, slot, sp) in tree.pattern_names(id) {
                    if slot == Some(s) {
                        return Some(sp);
                    }
                }
            }
            NodeKind::Try { name: Some(nm), .. } => {
                if matches!(tree.res(id), Res::Catch(Some(x)) if *x == s) {
                    return Some(nm.span);
                }
            }
            _ => {}
        }
    }
    None
}
