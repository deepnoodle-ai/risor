//! The links of the chains of a tree (`01-language.md` 13.3): a chain has at
//! most 256 links, counted in the tree once the text has parsed.
//!
//! Three kinds of chain, each a run of nodes:
//!
//! - the operators of one level of 3.3, 2 to 8: a `Binary`, then the
//!   `Binary` of the same level that is its `x`, and so on; an `As` (F4 2)
//!   is a link of level 6. Counted from the innermost.
//! - the steps: a `Member`, an `Index`, a `MethodCall` or an `Each` with an
//!   `x` (F7 2.5 item 5), then the step that is its `x`, and so on. An
//!   `Each` counts one link, then one for each of its reads in order; a
//!   later star among them counts one, and its own reads are a chain of
//!   their own. Counted from the innermost.
//! - the conditionals: a `Cond`, then the `Cond` that is its `else`, and so
//!   on. Counted from the outermost.
//!
//! The count walks the tree with a stack of its own, in a fixed number of
//! passes over the nodes, so a chain of any length within the size of a
//! source text costs no stack (13.2 item 6, 13.3 item 8).

use super::ast::{Ast, BinaryOp, NodeId, NodeKind, TemplatePart};
use crate::source::Range;

/// A chain has at most this many links (13.3 item 1).
pub const MAX_LINKS: u32 = 256;

/// The level of 3.3 of an operator of a chain, 2 to 8; `None` for `**`.
fn level(op: BinaryOp) -> Option<u8> {
    Some(match op {
        BinaryOp::Coalesce => 2,
        BinaryOp::Or => 3,
        BinaryOp::And => 4,
        BinaryOp::Eq | BinaryOp::Ne => 5,
        BinaryOp::Lt
        | BinaryOp::Le
        | BinaryOp::Gt
        | BinaryOp::Ge
        | BinaryOp::In
        | BinaryOp::NotIn => 6,
        BinaryOp::Add | BinaryOp::Sub => 7,
        BinaryOp::Mul | BinaryOp::Div | BinaryOp::Rem => 8,
        BinaryOp::Pow => return None,
    })
}

/// The level of a node that is a link of a chain of operators.
fn op_level(k: &NodeKind) -> Option<u8> {
    match k {
        NodeKind::Binary { op, .. } => level(*op),
        // F4 2.8 item 4: an `As` is a link of level 6.
        NodeKind::As { .. } => Some(6),
        _ => None,
    }
}

/// The nodes a node holds.
fn children(k: &NodeKind, out: &mut Vec<NodeId>) {
    match k {
        NodeKind::Program { consts, result, .. } => {
            out.extend(consts.iter().copied());
            out.extend(result.iter().copied());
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
            if let super::ast::EntryKey::Computed(k) = key {
                out.push(*k);
            }
            out.push(*value);
        }
        NodeKind::Spread { value } => out.push(*value),
        NodeKind::Unary { x, .. } | NodeKind::OptChain { x } | NodeKind::As { x, .. } => {
            out.push(*x)
        }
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

/// The span of the node that is link `max + 1` of a chain of the trees
/// under `roots`, when a chain has more than `max` links: of those nodes,
/// the one whose span starts first, then the one that ends first (13.3
/// item 2). The parse gives [`MAX_LINKS`]; the check a host's lower limit
/// (`05-types.md` 20.9).
pub(crate) fn too_long(ast: &Ast, roots: &[NodeId], max: u32) -> Option<Range> {
    // The nodes in an order where each comes after the nodes it holds, each
    // once: a read of a projection is held both by its `Each` and, as its
    // `x`, by the read after it, so a walk that went down each child it
    // met would grow as the square of the reads.
    let mut seen = vec![false; ast.nodes.len()];
    let mut order: Vec<NodeId> = Vec::new();
    let mut stack: Vec<(NodeId, bool)> = roots.iter().rev().map(|&r| (r, false)).collect();
    let mut kids = Vec::new();
    while let Some((n, held)) = stack.pop() {
        if held {
            order.push(n);
            continue;
        }
        if std::mem::replace(&mut seen[n.index()], true) {
            continue;
        }
        stack.push((n, true));
        kids.clear();
        children(ast.kind(n), &mut kids);
        stack.extend(
            kids.iter()
                .rev()
                .filter(|c| !seen[c.index()])
                .map(|&c| (c, false)),
        );
    }
    // `link[n]`: the place of n in its chain, 0 for a node of none.
    // `end[n]`: for a step, the place a step that has n as its `x` takes
    // after: n's own, or for an `Each` that of its last read.
    let mut link = vec![0u32; ast.nodes.len()];
    let mut end = vec![0u32; ast.nodes.len()];
    // Operators and steps, from the innermost: each node after the nodes it
    // holds. A read of a projection is given its place by its `Each`, which
    // comes after it.
    for &n in &order {
        let i = n.index();
        match ast.kind(n) {
            k @ (NodeKind::Binary { x, .. } | NodeKind::As { x, .. }) => {
                if let Some(l) = op_level(k) {
                    let before = if op_level(ast.kind(*x)) == Some(l) {
                        link[x.index()]
                    } else {
                        0
                    };
                    link[i] = before.saturating_add(1);
                }
            }
            NodeKind::Member { x, .. }
            | NodeKind::Index { x, .. }
            | NodeKind::MethodCall { x, .. } => {
                // The first read of a level of a projection has the element
                // in hand as its `x`, and a later read the read before it.
                // The place of every read is set again by its `Each`.
                if !matches!(ast.kind(*x), NodeKind::Elem) {
                    link[i] = end[x.index()].saturating_add(1);
                    end[i] = link[i];
                }
            }
            NodeKind::Each {
                x: Some(x), reads, ..
            } => {
                // F7 2.5 item 5: one link for the `Each`, then one for each
                // read in order, a later star among them one.
                let mut at = end[x.index()].saturating_add(1);
                link[i] = at;
                for r in reads {
                    at = at.saturating_add(1);
                    link[r.index()] = at;
                }
                end[i] = at;
            }
            NodeKind::Each { x: None, reads, .. } => {
                // A later star: its place is given by the level before it,
                // and its own reads are a chain of their own.
                for (j, r) in reads.iter().enumerate() {
                    link[r.index()] = (j as u32).saturating_add(1);
                }
            }
            _ => {}
        }
    }
    // Conditionals, from the outermost: each node before the nodes it holds.
    for &n in order.iter().rev() {
        if let NodeKind::Cond { else_, .. } = ast.kind(n) {
            let i = n.index();
            if link[i] == 0 {
                link[i] = 1;
            }
            if matches!(ast.kind(*else_), NodeKind::Cond { .. }) {
                link[else_.index()] = link[i].saturating_add(1);
            }
        }
    }
    order
        .iter()
        .filter(|n| link[n.index()] == max.saturating_add(1))
        .map(|&n| ast.span(n))
        .min_by_key(|s| (s.start, s.end))
}
