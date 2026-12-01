//! A compiled form of the hot node kinds: a tree of closures, built once
//! when a program is compiled.
//!
//! The walk in `mod.rs` stays the definition of every form. A closure here
//! does what the walk does for its node, in the same order and with the same
//! charges, but reaches its children directly instead of through the arena
//! and the resolution. A node of another kind has no closure, and the walk
//! evaluates it; `Run::eval` tries the closure of a node first.
//!
//! **Stack.** What opens no level (`01-language.md` 13.1) costs no stack in a
//! closure either, as in the walk: a closure runs the steps of a chain, the
//! `else` chain of a conditional, and a spine of three or more operators,
//! `as` and `is` (the left operands, which open no level) in a loop. A node
//! such a loop passes through gets no closure of its own. Every other child
//! is a call, so a node gets a closure only when the depth of its subtree is
//! at most [`MAX_DEPTH`]; above it, the walk runs the node as before, and
//! the closures it reaches below are bounded by that depth.
//!
//! A closure that recursed through what opens no level would cost a native
//! frame for each link of such a chain, at each call of a recursive lambda,
//! and the depth count does not see those links: 48 conditionals in the body
//! of a lambda that calls itself 200 times needed 1.3 MiB, and 25 pairs of
//! `as` and `in` 3 MiB, where 1 MiB is stated (`DESIGN.md`, Stack).

use super::{Arg, Run, R};
use crate::compile::{Place, Res};
use crate::source::Range;
use crate::syntax::ast::{Ast, BinaryOp, NodeId, NodeKind, TemplatePart};
use crate::value::{release, Str, Value, ValueInner};
use std::sync::Arc;

/// The closure of a node.
pub(crate) type Code =
    Arc<dyn for<'h> Fn(&mut Run<'h>) -> R<'h, Value<'h>> + Send + Sync + 'static>;

/// The greatest depth of a subtree that has closures.
const MAX_DEPTH: u32 = 48;

fn mk<F>(f: F) -> Code
where
    F: for<'h> Fn(&mut Run<'h>) -> R<'h, Value<'h>> + Send + Sync + 'static,
{
    Arc::new(f)
}

/// The children of a node, as the walk reaches them.
fn children(kind: &NodeKind, out: &mut Vec<NodeId>) {
    out.clear();
    match kind {
        NodeKind::Program { consts, result, .. } => {
            out.extend(consts.iter().copied());
            if let Some(r) = result {
                out.push(*r);
            }
        }
        NodeKind::Block { consts, result } => {
            out.extend(consts.iter().copied());
            out.push(*result);
        }
        NodeKind::Const { pattern, value, .. } => out.extend([*pattern, *value]),
        NodeKind::Template { parts } => out.extend(parts.iter().filter_map(|p| match p {
            TemplatePart::Expr(e) => Some(*e),
            TemplatePart::Text(_) => None,
        })),
        NodeKind::List { items } => out.extend(items.iter().copied()),
        NodeKind::Map { entries } => out.extend(entries.iter().copied()),
        NodeKind::Entry { key, value, .. } => {
            if let crate::syntax::ast::EntryKey::Computed(k) = key {
                out.push(*k);
            }
            out.push(*value);
        }
        NodeKind::Spread { value } => out.push(*value),
        NodeKind::Unary { x, .. } => out.push(*x),
        NodeKind::Binary { x, y, .. } => out.extend([*x, *y]),
        NodeKind::Cond {
            test, then, else_, ..
        } => out.extend([*test, *then, *else_]),
        NodeKind::Member { x, .. } => out.push(*x),
        NodeKind::Index { x, index, .. } => out.extend([*x, *index]),
        NodeKind::Call { args, .. } => out.extend(args.iter().copied()),
        NodeKind::MethodCall { x, args, .. } => {
            out.push(*x);
            out.extend(args.iter().copied());
        }
        NodeKind::OptChain { x } => out.push(*x),
        NodeKind::Lambda { params, body, .. } => {
            out.extend(params.iter().copied());
            out.push(*body);
        }
        NodeKind::Param {
            pattern, default, ..
        } => {
            out.push(*pattern);
            out.extend(default.iter().copied());
        }
        NodeKind::Match { subject, arms } => {
            out.push(*subject);
            out.extend(arms.iter().copied());
        }
        NodeKind::Arm { guard, result, .. } => {
            out.extend(guard.iter().copied());
            out.push(*result);
        }
        NodeKind::Try { body, handler, .. } => out.extend([*body, *handler]),
        NodeKind::MapPat { fields, .. } => out.extend(fields.iter().filter_map(|f| f.default)),
        NodeKind::ListPat { elems, .. } => {
            for e in elems {
                out.push(e.pat);
                out.extend(e.default.iter().copied());
            }
        }
        NodeKind::As { x, .. } => out.push(*x),
        NodeKind::Each { x, reads, .. } => {
            out.extend(x.iter().copied());
            out.extend(reads.iter().copied());
        }
        NodeKind::Ident { .. }
        | NodeKind::Number { .. }
        | NodeKind::String { .. }
        | NodeKind::Bool { .. }
        | NodeKind::Null
        | NodeKind::NamePat { .. }
        | NodeKind::Elem
        | NodeKind::Bad => {}
    }
}

/// Whether a node is a step of a chain, as `Run::chain` collects them.
fn is_step(ast: &Ast, res: &[Res], n: NodeId) -> Option<NodeId> {
    match ast.kind(n) {
        NodeKind::Member { .. } if matches!(res[n.index()], Res::Constant(_)) => None,
        NodeKind::Each { x: Some(x), .. } => Some(*x),
        NodeKind::Member { x, .. } | NodeKind::Index { x, .. } => Some(*x),
        NodeKind::MethodCall { x, .. }
            if !matches!(res[n.index()], Res::CallHost(_) | Res::CallLib(_)) =>
        {
            Some(*x)
        }
        _ => None,
    }
}

/// A step of a chain: a field read, compiled; a method call or an index,
/// by its node, called directly; or another step by its node.
enum Step {
    Member {
        name: Box<str>,
        optional: bool,
        /// The last step of a coalesced read under `??`.
        coalesced: bool,
        span: Range,
    },
    Method(NodeId),
    Index(NodeId),
    Node(NodeId),
}

/// The closures of a program's nodes, indexed by node.
pub(crate) fn build(
    ast: &Ast,
    res: &[Res],
    place: &[Place],
    var_index: &[u32],
    coalesced: &[bool],
) -> Vec<Option<Code>> {
    let n = ast.nodes.len();
    // The depth of each node's subtree; `u32::MAX` while unknown, so that a
    // child built after its parent counts as too deep.
    let mut depth = vec![u32::MAX; n];
    let mut kids = Vec::new();
    for i in 0..n {
        children(&ast.nodes[i].kind, &mut kids);
        let mut d = 1u32;
        for k in &kids {
            d = d.max(
                depth
                    .get(k.index())
                    .copied()
                    .unwrap_or(u32::MAX)
                    .saturating_add(1),
            );
        }
        depth[i] = d;
    }
    // The nodes a chain reads as its steps: the walk never evaluates them on
    // their own.
    let mut inner = vec![false; n];
    for i in 0..n {
        let id = NodeId(i as u32);
        let x = match ast.kind(id) {
            NodeKind::OptChain { x } => Some(*x),
            _ => is_step(ast, res, id),
        };
        // The start of a chain is evaluated on its own; a step is not.
        if let Some(x) = x {
            if is_step(ast, res, x).is_some() {
                inner[x.index()] = true;
            }
        }
    }
    // The nodes below a closure that loops over a chain that opens no level:
    // its loop runs them. A child comes before its parent, so this pass goes
    // from the last node to the first, and meets the top of a chain first.
    for i in (0..n).rev() {
        let id = NodeId(i as u32);
        if depth[i] > MAX_DEPTH || inner[i] || !loops(ast, id) {
            continue;
        }
        let mut below = link_below(ast, id);
        while let Some(b) = below {
            inner[b.index()] = true;
            below = link_below(ast, b);
        }
    }
    let mut code: Vec<Option<Code>> = Vec::with_capacity(n);
    for i in 0..n {
        let id = NodeId(i as u32);
        let c = if depth[i] <= MAX_DEPTH && !inner[i] {
            node(ast, res, place, var_index, coalesced, id, &code)
        } else {
            None
        };
        code.push(c);
    }
    code
}

/// Whether a node is on a spine: an operator, an `as` or an `is`.
fn on_spine(ast: &Ast, n: NodeId) -> bool {
    matches!(ast.kind(n), NodeKind::Binary { .. } | NodeKind::As { .. })
}

/// The next link of a chain that opens no level, below a node: the `else`
/// of a conditional when it is a conditional, or the left operand of a node
/// of a spine when it is one too.
fn link_below(ast: &Ast, n: NodeId) -> Option<NodeId> {
    match ast.kind(n) {
        NodeKind::Cond { else_, .. } if matches!(ast.kind(*else_), NodeKind::Cond { .. }) => {
            Some(*else_)
        }
        NodeKind::Binary { x, .. } | NodeKind::As { x, .. } if on_spine(ast, *x) => Some(*x),
        _ => None,
    }
}

/// Whether the closure of a node loops over a chain that opens no level: a
/// conditional whose `else` is a conditional, or a spine of three nodes or
/// more. Two nodes of a spine keep a closure each, the upper calling the
/// lower: one frame more, and the commonest spine (`x * 2 + 1`) makes no
/// call it did not make before.
fn loops(ast: &Ast, n: NodeId) -> bool {
    match ast.kind(n) {
        NodeKind::Cond { .. } => link_below(ast, n).is_some(),
        _ => link_below(ast, n).is_some_and(|x| link_below(ast, x).is_some()),
    }
}

/// The closure of a child: its own, or the walk.
fn child(code: &[Option<Code>], c: NodeId) -> Code {
    match code.get(c.index()) {
        Some(Some(k)) => k.clone(),
        _ => mk(move |r| r.eval(c)),
    }
}

fn node(
    ast: &Ast,
    res: &[Res],
    place: &[Place],
    var_index: &[u32],
    coalesced: &[bool],
    id: NodeId,
    code: &[Option<Code>],
) -> Option<Code> {
    let span = ast.span(id);
    Some(match ast.kind(id) {
        NodeKind::Number { value } => {
            let v = *value;
            mk(move |_| Ok(Value(ValueInner::Num(v))))
        }
        NodeKind::Bool { value } => {
            let v = *value;
            mk(move |_| Ok(Value(ValueInner::Bool(v))))
        }
        NodeKind::Null => mk(|_| Ok(Value(ValueInner::Null))),
        NodeKind::String { .. } => mk(move |r| match r.ast.kind(id) {
            NodeKind::String { value, .. } => Ok(Value(ValueInner::Str(Str::Lent(value)))),
            _ => Err(r.internal(span)),
        }),
        NodeKind::Ident { .. } => match res[id.index()] {
            Res::Slot(s) => {
                let p = place[s as usize];
                mk(move |r| Ok(r.slots[r.at(p)].dup()))
            }
            Res::Var(v) => {
                let v = var_index[v as usize] as usize;
                mk(move |r| r.var(v, id))
            }
            _ => return None,
        },
        NodeKind::Unary { op, x } => {
            let (op, x) = (*op, child(code, *x));
            mk(move |r| {
                let v = x(r)?;
                r.unary(op, v, span)
            })
        }
        // A spine of three nodes or more: its left operands in a loop.
        NodeKind::Binary { .. } | NodeKind::As { .. } if loops(ast, id) => {
            spine(ast, res, place, code, id)
        }
        NodeKind::Binary { op, x, y } => binary(ast, res, place, code, *op, *x, *y, span),
        NodeKind::Cond {
            test, then, else_, ..
        } if !loops(ast, id) => {
            let (t, a, b) = (child(code, *test), child(code, *then), child(code, *else_));
            mk(move |r| {
                let v = t(r)?;
                let truthy = v.truthy();
                release(v);
                if truthy {
                    a(r)
                } else {
                    b(r)
                }
            })
        }
        // A conditional and the conditionals of its `else` chain, in a loop.
        NodeKind::Cond { .. } => {
            let mut arms = Vec::new();
            let mut n = id;
            while let NodeKind::Cond {
                test, then, else_, ..
            } = ast.kind(n)
            {
                arms.push((child(code, *test), child(code, *then)));
                n = *else_;
            }
            let arms: Box<[(Code, Code)]> = arms.into();
            let last = child(code, n);
            mk(move |r| {
                for (t, a) in arms.iter() {
                    let v = t(r)?;
                    let truthy = v.truthy();
                    release(v);
                    if truthy {
                        return a(r);
                    }
                }
                last(r)
            })
        }
        NodeKind::Member { .. } if matches!(res[id.index()], Res::Constant(_)) => {
            let Res::Constant(v) = res[id.index()] else {
                return None;
            };
            mk(move |_| Ok(Value(ValueInner::Num(v))))
        }
        NodeKind::Member { .. }
        | NodeKind::Index { .. }
        | NodeKind::MethodCall { .. }
        | NodeKind::OptChain { .. }
        | NodeKind::Each { x: Some(_), .. } => {
            if matches!(ast.kind(id), NodeKind::MethodCall { .. })
                && matches!(res[id.index()], Res::CallHost(_) | Res::CallLib(_))
            {
                return None;
            }
            // As `Run::chain`: the steps from the start outward.
            let top = match ast.kind(id) {
                NodeKind::OptChain { x } => *x,
                _ => id,
            };
            let mut steps = Vec::new();
            let mut n = top;
            while let Some(x) = is_step(ast, res, n) {
                steps.push(n);
                n = x;
            }
            steps.reverse();
            let start = child(code, n);
            let steps: Box<[Step]> = steps
                .into_iter()
                .map(|s| match ast.kind(s) {
                    NodeKind::Member { name, optional, .. } => Step::Member {
                        name: name.as_str().into(),
                        optional: *optional,
                        coalesced: coalesced[s.index()],
                        span: ast.span(s),
                    },
                    NodeKind::MethodCall { .. } => Step::Method(s),
                    NodeKind::Index { .. } => Step::Index(s),
                    _ => Step::Node(s),
                })
                .collect();
            mk(move |r| {
                let mut v = start(r)?;
                for s in steps.iter() {
                    // One result for every kind of step: in an unoptimized
                    // build each would take a slot of this frame, which is
                    // live while a method's lambda runs.
                    let next = match s {
                        Step::Member {
                            name,
                            optional,
                            coalesced,
                            span,
                        } => r.member(v, name, *optional, *coalesced, *span),
                        Step::Method(s) => r.method(*s, v),
                        Step::Index(s) => r.index_step(*s, v),
                        Step::Node(s) => r.step(*s, v),
                    };
                    match next {
                        Ok(Some(nv)) => v = nv,
                        Ok(None) => return Ok(Value(ValueInner::Null)),
                        Err(f) => return Err(f),
                    }
                }
                Ok(v)
            })
        }
        NodeKind::Program {
            consts,
            result: Some(result),
            ..
        }
        | NodeKind::Block { consts, result } => {
            let lines: Box<[Line]> = consts
                .iter()
                .map(|&c| match ast.kind(c) {
                    NodeKind::Const { value, .. }
                        if matches!(ast.kind(*value), NodeKind::Lambda { .. }) =>
                    {
                        Line::Lambda
                    }
                    NodeKind::Const { pattern, value, .. }
                        if matches!(ast.kind(*pattern), NodeKind::NamePat { .. }) =>
                    {
                        Line::Name {
                            value: child(code, *value),
                            slot: match res[pattern.index()] {
                                Res::Bind(s) => Some(place[s as usize]),
                                _ => None,
                            },
                        }
                    }
                    _ => Line::Node(c),
                })
                .collect();
            let result = child(code, *result);
            mk(move |r| {
                for l in lines.iter() {
                    match l {
                        // A lambda evaluated: 1 step, nothing bound.
                        Line::Lambda => r.charge(1)?,
                        Line::Name { value, slot } => {
                            let v = value(r)?;
                            match slot {
                                Some(p) => {
                                    let i = r.at(*p);
                                    crate::value::put(&mut r.slots[i], v)
                                }
                                None => crate::value::release(v),
                            }
                        }
                        Line::Node(c) => r.const_line(*c)?,
                    }
                }
                result(r)
            })
        }
        NodeKind::Template { parts } => {
            let parts: Box<[Part]> = parts
                .iter()
                .map(|p| match p {
                    TemplatePart::Text(t) => Part::Text(t.as_str().into()),
                    TemplatePart::Expr(e) => Part::Expr(child(code, *e)),
                })
                .collect();
            mk(move |r| {
                let mut out = super::Rendering::new(r.take_scratch());
                let mut vals = std::mem::take(&mut r.parts_buf);
                for p in parts.iter() {
                    match p {
                        Part::Text(t) => out.push(t),
                        Part::Expr(e) => {
                            let v = e(r)?;
                            r.render(&v, &mut out, true, span)?;
                            vals.push(v);
                        }
                    }
                }
                let texts = parts.iter().map(|p| match p {
                    Part::Text(t) => Some(&**t),
                    Part::Expr(_) => None,
                });
                r.template_done(out, vals, texts, span)
            })
        }
        // A call of a library function whose arguments are all values.
        NodeKind::Call { args, .. } if matches!(res[id.index()], Res::CallLib(_)) => {
            let Res::CallLib(i) = res[id.index()] else {
                return None;
            };
            let i = i as usize;
            if args.iter().any(|a| {
                matches!(ast.kind(*a), NodeKind::Lambda { .. })
                    || matches!(res[a.index()], Res::LambdaRef(_) | Res::FnRef(..))
            }) {
                return None;
            }
            match **args {
                [a] => {
                    let a = child(code, a);
                    mk(move |r| {
                        let v = [Arg::Val(a(r)?)];
                        let out = r.lib_function(i, &v, span, 0);
                        let [Arg::Val(x)] = v else { return out };
                        release(x);
                        out
                    })
                }
                [a, b] => {
                    let (a, b) = (child(code, a), child(code, b));
                    mk(move |r| {
                        let x = a(r)?;
                        let v = [Arg::Val(x), Arg::Val(b(r)?)];
                        let out = r.lib_function(i, &v, span, 0);
                        let [Arg::Val(x), Arg::Val(y)] = v else {
                            return out;
                        };
                        release(x);
                        release(y);
                        out
                    })
                }
                _ => return None,
            }
        }
        NodeKind::List { items } => {
            if items
                .iter()
                .any(|i| matches!(ast.kind(*i), NodeKind::Spread { .. }))
            {
                return None;
            }
            let items: Box<[Code]> = items.iter().map(|&i| child(code, i)).collect();
            mk(move |r| {
                let mut out = Vec::with_capacity(items.len());
                for i in items.iter() {
                    out.push(i(r)?);
                }
                r.alloc(1 + out.len() as u64)?;
                Ok(Value::list(out))
            })
        }
        _ => return None,
    })
}

/// The closure of an operator that reaches its left operand by that
/// operand's closure: every operator but those of a spine that loops
/// (`loops`), and the one at the bottom of such a spine.
#[allow(clippy::too_many_arguments)]
fn binary(
    ast: &Ast,
    res: &[Res],
    place: &[Place],
    code: &[Option<Code>],
    op: BinaryOp,
    x: NodeId,
    y: NodeId,
    span: Range,
) -> Code {
    let (x_id, y_id) = (x, y);
    let (x, y) = (child(code, x), child(code, y));
    match op {
        BinaryOp::And => mk(move |r| {
            let v = x(r)?;
            if v.truthy() {
                release(v);
                y(r)
            } else {
                Ok(v)
            }
        }),
        BinaryOp::Or => mk(move |r| {
            let v = x(r)?;
            if v.truthy() {
                Ok(v)
            } else {
                release(v);
                y(r)
            }
        }),
        BinaryOp::Coalesce => mk(move |r| {
            let v = x(r)?;
            if v.is_null() {
                std::mem::forget(v);
                y(r)
            } else {
                Ok(v)
            }
        }),
        // `x in [a, b, ...]`: the list's elements are tested where
        // they are, and the list itself is never built. Its charge
        // stands where the literal makes it.
        // Every item a scalar written in place: evaluating them
        // charges nothing and cannot fail, so each is tested where it
        // is written.
        op @ (BinaryOp::In | BinaryOp::NotIn)
            if literal_list(ast, y_id)
                .is_some_and(|items| items.iter().all(|i| scalar(ast, *i).is_some())) =>
        {
            let items: Box<[Scalar]> = literal_list(ast, y_id)
                .unwrap_or_default()
                .iter()
                .filter_map(|&i| scalar(ast, i))
                .collect();
            let units = 1 + items.len() as u64;
            mk(move |r| {
                let v = x(r)?;
                let found = r.in_scalars(&v, &items, units);
                release(v);
                Ok(Value(ValueInner::Bool(found? == (op == BinaryOp::In))))
            })
        }
        op @ (BinaryOp::In | BinaryOp::NotIn) if literal_list(ast, y_id).is_some() => {
            let items: Box<[Code]> = literal_list(ast, y_id)
                .unwrap_or_default()
                .iter()
                .map(|&i| child(code, i))
                .collect();
            mk(move |r| {
                let v = x(r)?;
                let found = r.in_literal(&v, &items, span);
                release(v);
                let found = found?;
                Ok(Value(ValueInner::Bool(found == (op == BinaryOp::In))))
            })
        }
        op => operator(ast, res, place, code, op, x_id, y_id, span),
    }
}

/// An operand of an operator, as its closure reaches it: a number written
/// in place, a slot, or another closure.
enum Operand {
    Num(f64),
    Slot(Place),
    Code(Code),
}

fn operand(ast: &Ast, res: &[Res], place: &[Place], code: &[Option<Code>], n: NodeId) -> Operand {
    match (ast.kind(n), &res[n.index()]) {
        (NodeKind::Number { value }, _) => Operand::Num(*value),
        (NodeKind::Ident { .. }, Res::Slot(s)) => Operand::Slot(place[*s as usize]),
        _ => Operand::Code(child(code, n)),
    }
}

/// The operators with a case for two numbers, each with that case, given to
/// the macro `$on`; `$other` for every other operator.
macro_rules! numeric_ops {
    ($op:expr, $on:ident, $other:expr) => {{
        use crate::number;
        match $op {
            BinaryOp::Add => $on!(|p, q| number::add(p, q).ok().map(|x| Value(ValueInner::Num(x)))),
            BinaryOp::Sub => $on!(|p, q| number::sub(p, q).ok().map(|x| Value(ValueInner::Num(x)))),
            BinaryOp::Mul => $on!(|p, q| number::mul(p, q).ok().map(|x| Value(ValueInner::Num(x)))),
            BinaryOp::Div => $on!(|p, q| number::div(p, q).ok().map(|x| Value(ValueInner::Num(x)))),
            BinaryOp::Rem => $on!(|p, q| number::rem(p, q).ok().map(|x| Value(ValueInner::Num(x)))),
            BinaryOp::Lt => $on!(|p, q| Some(Value(ValueInner::Bool(p < q)))),
            BinaryOp::Le => $on!(|p, q| Some(Value(ValueInner::Bool(p <= q)))),
            BinaryOp::Gt => $on!(|p, q| Some(Value(ValueInner::Bool(p > q)))),
            BinaryOp::Ge => $on!(|p, q| Some(Value(ValueInner::Bool(p >= q)))),
            BinaryOp::Eq => $on!(|p, q| Some(Value(ValueInner::Bool(p == q)))),
            BinaryOp::Ne => $on!(|p, q| Some(Value(ValueInner::Bool(p != q)))),
            _ => $other,
        }
    }};
}

/// An operator that is not `&&`, `||` or `??`: a closure for each operator
/// and each form of its operands, with the case of two numbers in place.
/// Every other case goes to `Run::operate`, as before.
#[allow(clippy::too_many_arguments)]
fn operator(
    ast: &Ast,
    res: &[Res],
    place: &[Place],
    code: &[Option<Code>],
    op: BinaryOp,
    x: NodeId,
    y: NodeId,
    span: Range,
) -> Code {
    let (a, b) = (
        operand(ast, res, place, code, x),
        operand(ast, res, place, code, y),
    );
    // `==` and `!=` against a string written in place.
    if let (BinaryOp::Eq | BinaryOp::Ne, NodeKind::String { value, .. }) = (op, ast.kind(y)) {
        let lit = Lit::new(op, value.as_str());
        let x = child(code, x);
        return mk(move |r| {
            let v = x(r)?;
            lit.test(r, op, v, y, span)
        });
    }
    macro_rules! num {
        ($f:expr) => {
            numeric(op, a, b, span, $f)
        };
    }
    numeric_ops!(op, num, {
        let (x, y) = (child(code, x), child(code, y));
        mk(move |r| {
            let v = x(r)?;
            let w = y(r)?;
            r.operate(op, v, w, span)
        })
    })
}

/// `==` or `!=` against a string written in place.
struct Lit {
    text: Box<str>,
    eq: bool,
    /// A common prefix of fewer than 64 code points has size 0.
    short: bool,
}

impl Lit {
    fn new(op: BinaryOp, text: &str) -> Lit {
        Lit {
            text: text.into(),
            eq: op == BinaryOp::Eq,
            short: text.len() < 64,
        }
    }

    /// The comparison with the left operand `v`; `y` is the literal's node.
    #[inline(always)]
    fn test<'h>(
        &self,
        r: &mut Run<'h>,
        op: BinaryOp,
        v: Value<'h>,
        y: NodeId,
        span: Range,
    ) -> R<'h, Value<'h>> {
        if let Value(ValueInner::Str(s)) = &v {
            let s = s.as_str();
            let sz = if self.short {
                0
            } else {
                crate::value::lcp_size(s, &self.text)
            };
            let charged = r.charge(1 + sz);
            let equal = crate::value::str_eq(s, &self.text);
            release(v);
            charged?;
            return Ok(Value(ValueInner::Bool(equal == self.eq)));
        }
        let NodeKind::String { value, .. } = r.ast.kind(y) else {
            return Err(r.internal(span));
        };
        r.operate(op, v, Value(ValueInner::Str(Str::Lent(value))), span)
    }
}

/// What one node of a spine below its top does with the value of its left
/// operand.
type Link =
    Arc<dyn for<'h> Fn(&mut Run<'h>, Value<'h>) -> R<'h, Value<'h>> + Send + Sync + 'static>;

/// What `link` makes of the work of one node of a spine, given as a closure
/// of the node's left value: a [`Link`], or the closure of the whole spine
/// with the work of its top node in place.
trait Wrap {
    type Out;
    fn wrap<F>(self, f: F) -> Self::Out
    where
        F: for<'h> Fn(&mut Run<'h>, Value<'h>) -> R<'h, Value<'h>> + Send + Sync + 'static;
}

/// A node of a spine below its top.
struct ToLink;

impl Wrap for ToLink {
    type Out = Link;
    fn wrap<F>(self, f: F) -> Link
    where
        F: for<'h> Fn(&mut Run<'h>, Value<'h>) -> R<'h, Value<'h>> + Send + Sync + 'static,
    {
        Arc::new(f)
    }
}

/// The top of a spine: its closure evaluates the left value in a loop
/// ([`Left`]), then does the top node's work in place. So a spine of `k`
/// nodes calls `k - 1` links, as `k` nested closures made `k - 1` calls.
struct ToTop(Left);

impl Wrap for ToTop {
    type Out = Code;
    fn wrap<F>(self, f: F) -> Code
    where
        F: for<'h> Fn(&mut Run<'h>, Value<'h>) -> R<'h, Value<'h>> + Send + Sync + 'static,
    {
        let left = self.0;
        mk(move |r| {
            let v = left.eval(r)?;
            f(r, v)
        })
    }
}

/// The left value of a spine's top node: the operand at the bottom, then
/// each node below the top, from the bottom up.
struct Left {
    start: Operand,
    links: Box<[Link]>,
}

impl Left {
    #[inline(always)]
    fn eval<'h>(&self, r: &mut Run<'h>) -> R<'h, Value<'h>> {
        let mut v = match &self.start {
            Operand::Num(c) => Value(ValueInner::Num(*c)),
            Operand::Slot(s) => r.slots[r.at(*s)].dup(),
            Operand::Code(x) => x(r)?,
        };
        for l in self.links.iter() {
            v = l(r, v)?;
        }
        Ok(v)
    }
}

/// The closure of a spine: the operators, `as` and `is` from `top` down
/// through their left operands, which open no level (`01-language.md` 13.1,
/// F4 2.8). It evaluates the operand at the bottom, then each node from the
/// bottom up, as `Run::spine` does, in a loop.
fn spine(ast: &Ast, res: &[Res], place: &[Place], code: &[Option<Code>], top: NodeId) -> Code {
    let mut nodes = Vec::new();
    let mut n = top;
    while let NodeKind::Binary { x, .. } | NodeKind::As { x, .. } = ast.kind(n) {
        nodes.push(n);
        n = *x;
    }
    // An operator at the bottom keeps the closure it would have alone, with
    // its operands in place; an `as` or an `is` there is a link.
    let (start, middle) = match nodes.last().map(|&b| (b, ast.kind(b))) {
        Some((b, NodeKind::Binary { op, x, y })) => (
            Operand::Code(binary(ast, res, place, code, *op, *x, *y, ast.span(b))),
            &nodes[1..nodes.len() - 1],
        ),
        _ => (operand(ast, res, place, code, n), &nodes[1..]),
    };
    let links: Box<[Link]> = middle
        .iter()
        .rev()
        .map(|&b| link(ast, res, place, code, b, ToLink))
        .collect();
    link(ast, res, place, code, top, ToTop(Left { start, links }))
}

/// The work of one node of a spine on its left value, as the closure of
/// that node does it after its left operand.
fn link<W: Wrap>(
    ast: &Ast,
    res: &[Res],
    place: &[Place],
    code: &[Option<Code>],
    b: NodeId,
    w: W,
) -> W::Out {
    let span = ast.span(b);
    let (op, y_id) = match ast.kind(b) {
        NodeKind::Binary { op, y, .. } => (*op, *y),
        NodeKind::As { form, .. } => {
            let form = *form;
            return w.wrap(move |r, v| r.as_step(b, form, v));
        }
        _ => return w.wrap(move |r, _| Err(r.internal(span))),
    };
    match op {
        BinaryOp::And => {
            let y = child(code, y_id);
            w.wrap(move |r, v| {
                if v.truthy() {
                    release(v);
                    y(r)
                } else {
                    Ok(v)
                }
            })
        }
        BinaryOp::Or => {
            let y = child(code, y_id);
            w.wrap(move |r, v| {
                if v.truthy() {
                    Ok(v)
                } else {
                    release(v);
                    y(r)
                }
            })
        }
        BinaryOp::Coalesce => {
            let y = child(code, y_id);
            w.wrap(move |r, v| {
                if v.is_null() {
                    std::mem::forget(v);
                    y(r)
                } else {
                    Ok(v)
                }
            })
        }
        // As the closures of `x in [a, b, ...]` in `node`.
        op @ (BinaryOp::In | BinaryOp::NotIn)
            if literal_list(ast, y_id)
                .is_some_and(|items| items.iter().all(|i| scalar(ast, *i).is_some())) =>
        {
            let items: Box<[Scalar]> = literal_list(ast, y_id)
                .unwrap_or_default()
                .iter()
                .filter_map(|&i| scalar(ast, i))
                .collect();
            let units = 1 + items.len() as u64;
            w.wrap(move |r, v| {
                let found = r.in_scalars(&v, &items, units);
                release(v);
                Ok(Value(ValueInner::Bool(found? == (op == BinaryOp::In))))
            })
        }
        op @ (BinaryOp::In | BinaryOp::NotIn) if literal_list(ast, y_id).is_some() => {
            let items: Box<[Code]> = literal_list(ast, y_id)
                .unwrap_or_default()
                .iter()
                .map(|&i| child(code, i))
                .collect();
            w.wrap(move |r, v| {
                let found = r.in_literal(&v, &items, span);
                release(v);
                let found = found?;
                Ok(Value(ValueInner::Bool(found == (op == BinaryOp::In))))
            })
        }
        op => {
            if let (BinaryOp::Eq | BinaryOp::Ne, NodeKind::String { value, .. }) =
                (op, ast.kind(y_id))
            {
                let lit = Lit::new(op, value.as_str());
                return w.wrap(move |r, v| lit.test(r, op, v, y_id, span));
            }
            let b = operand(ast, res, place, code, y_id);
            macro_rules! num {
                ($f:expr) => {
                    numeric_link(op, b, span, $f, w)
                };
            }
            numeric_ops!(op, num, {
                let y = into_code(b);
                w.wrap(move |r, v| {
                    let w = y(r)?;
                    r.operate(op, v, w, span)
                })
            })
        }
    }
}

/// The work of a numeric operator on its left value, as `numeric` does it.
fn numeric_link<W: Wrap, F>(op: BinaryOp, b: Operand, span: Range, f: F, w: W) -> W::Out
where
    F: Fn(f64, f64) -> Option<Value<'static>> + Copy + Send + Sync + 'static,
{
    macro_rules! body {
        ($r:ident, $w:expr) => {
            w.wrap(move |$r, v| {
                let w = $w;
                if let (Value(ValueInner::Num(p)), Value(ValueInner::Num(q))) = (&v, &w) {
                    if let Some(z) = f(*p, *q) {
                        std::mem::forget(v);
                        std::mem::forget(w);
                        $r.charge(1)?;
                        return Ok(z);
                    }
                }
                $r.operate(op, v, w, span)
            })
        };
    }
    match b {
        Operand::Num(c) => body!(r, Value(ValueInner::Num(c))),
        Operand::Slot(t) => body!(r, r.slots[r.at(t)].dup()),
        Operand::Code(y) => body!(r, y(r)?),
    }
}

/// The closure of a numeric operator: when both operands are numbers and
/// `f` gives a result, 1 step and the result, as `Run::operate` does it;
/// else `Run::operate`.
fn numeric<F>(op: BinaryOp, a: Operand, b: Operand, span: Range, f: F) -> Code
where
    F: Fn(f64, f64) -> Option<Value<'static>> + Copy + Send + Sync + 'static,
{
    macro_rules! body {
        ($r:ident, $v:expr, $w:expr) => {
            mk(move |$r| {
                let v = $v;
                let w = $w;
                if let (Value(ValueInner::Num(p)), Value(ValueInner::Num(q))) = (&v, &w) {
                    if let Some(z) = f(*p, *q) {
                        std::mem::forget(v);
                        std::mem::forget(w);
                        $r.charge(1)?;
                        return Ok(z);
                    }
                }
                $r.operate(op, v, w, span)
            })
        };
    }
    match (a, b) {
        (Operand::Slot(s), Operand::Num(c)) => {
            body!(r, r.slots[r.at(s)].dup(), Value(ValueInner::Num(c)))
        }
        (Operand::Slot(s), Operand::Slot(t)) => {
            body!(r, r.slots[r.at(s)].dup(), r.slots[r.at(t)].dup())
        }
        (Operand::Slot(s), Operand::Code(y)) => body!(r, r.slots[r.at(s)].dup(), y(r)?),
        (Operand::Code(x), Operand::Num(c)) => body!(r, x(r)?, Value(ValueInner::Num(c))),
        (Operand::Code(x), Operand::Slot(t)) => body!(r, x(r)?, r.slots[r.at(t)].dup()),
        (Operand::Num(c), Operand::Slot(t)) => {
            body!(r, Value(ValueInner::Num(c)), r.slots[r.at(t)].dup())
        }
        (Operand::Num(c), Operand::Code(y)) => body!(r, Value(ValueInner::Num(c)), y(r)?),
        (a, b) => {
            let x = into_code(a);
            let y = into_code(b);
            body!(r, x(r)?, y(r)?)
        }
    }
}

fn into_code(a: Operand) -> Code {
    match a {
        Operand::Num(c) => mk(move |_| Ok(Value(ValueInner::Num(c)))),
        Operand::Slot(s) => mk(move |r| Ok(r.slots[r.at(s)].dup())),
        Operand::Code(c) => c,
    }
}

/// A scalar written in place: an item of a list literal that `in` tests.
pub(crate) enum Scalar {
    Null,
    Bool(bool),
    Num(f64),
    Str(Box<str>),
}

fn scalar(ast: &Ast, n: NodeId) -> Option<Scalar> {
    Some(match ast.kind(n) {
        NodeKind::Null => Scalar::Null,
        NodeKind::Bool { value } => Scalar::Bool(*value),
        NodeKind::Number { value } => Scalar::Num(*value),
        NodeKind::String { value, .. } => Scalar::Str(value.as_str().into()),
        _ => return None,
    })
}

/// The items of a list literal with no spread.
fn literal_list(ast: &Ast, n: NodeId) -> Option<&[NodeId]> {
    match ast.kind(n) {
        NodeKind::List { items }
            if !items
                .iter()
                .any(|i| matches!(ast.kind(*i), NodeKind::Spread { .. })) =>
        {
            Some(items)
        }
        _ => None,
    }
}

/// A part of a template.
enum Part {
    Text(Box<str>),
    Expr(Code),
}

/// A `const` line of a program or a block.
enum Line {
    /// `const f = (...) => ...`.
    Lambda,
    /// `const name = value`, and the slot it binds (`None` for `_`).
    Name { value: Code, slot: Option<Place> },
    /// Another pattern, by the walk.
    Node(NodeId),
}

/// For each lambda whose parameters are all names with no default: the
/// index in the lambda's frame of the slot each binds (`None` for `_`),
/// indexed by node. A call binds them without the walk of patterns.
pub(crate) fn params(ast: &Ast, res: &[Res], place: &[Place]) -> Vec<Option<Box<[Option<u32>]>>> {
    ast.nodes
        .iter()
        .map(|n| {
            let NodeKind::Lambda { params, .. } = &n.kind else {
                return None;
            };
            let mut out = Vec::with_capacity(params.len());
            for p in params {
                let NodeKind::Param {
                    pattern,
                    default: None,
                    ..
                } = ast.kind(*p)
                else {
                    return None;
                };
                let NodeKind::NamePat { .. } = ast.kind(*pattern) else {
                    return None;
                };
                out.push(match res[pattern.index()] {
                    Res::Bind(s) => Some(place[s as usize].index),
                    _ => None,
                });
            }
            Some(out.into())
        })
        .collect()
}
