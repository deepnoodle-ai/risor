// The limit on the length of a chain (01 13.3), counted in the tree when the
// text has parsed. A chain is a run of nodes: operators of one level through
// their left operands, steps through their receivers, and conditionals
// through their `else`. Parentheses have no node, so they neither add a link
// nor end a chain.
//
// The count is a loop with its own stack, as the parser's is: a chain of any
// length costs no stack (01 13.3 item 8). Each node is visited once.

import type * as A from "./ast.ts";
import { ParseError } from "./diagnostic.ts";
import { parseMessage } from "./messages.ts";

/** The most links of one chain (01 13.3). Fixed by the specification. */
export const MAX_LINKS = 256;

/** The level of 01 3.3 of each operator that makes a chain: levels 2 to 8. */
const LEVEL: Partial<Record<A.BinaryOp, number>> = {
  "??": 2,
  "||": 3,
  "&&": 4,
  "==": 5,
  "!=": 5,
  "<": 6,
  "<=": 6,
  ">": 6,
  ">=": 6,
  in: 6,
  "not-in": 6,
  "+": 7,
  "-": 7,
  "*": 8,
  "/": 8,
  "%": 8,
};

/** The level of a link of a chain of operators, or 0. An `As` is a link of level 6 (f04 2.x item 4). */
function levelOf(n: A.Node): number {
  if (n.kind === "Binary") return LEVEL[n.op] ?? 0;
  if (n.kind === "As") return 6;
  return 0;
}

/** Whether a node is a step of a chain of steps: an `Each` with an `x` among them (f07 2.5 item 5). */
function isStep(n: A.Node): n is A.Member | A.Index | A.MethodCall | A.Each {
  return n.kind === "Member" || n.kind === "Index" || n.kind === "MethodCall" || (n.kind === "Each" && n.x !== null);
}

/**
 * The node that is link 257 of a chain in the trees of `roots`, or null when
 * every chain has at most 256 links. Of several, the one whose span starts
 * first, and of those the one whose span ends first (01 13.3 item 2). A test
 * may give a lower `limit`.
 */
export function overChain(roots: readonly A.Node[], limit: number = MAX_LINKS): A.Node | null {
  let found: A.Node | null = null;
  const over = (n: A.Node): void => {
    if (found === null || n.span.start < found.span.start || (n.span.start === found.span.start && n.span.end < found.span.end)) found = n;
  };
  const stack: A.Node[] = [];
  for (let i = roots.length - 1; i >= 0; i--) stack.push(roots[i]);
  const push = (n: A.Node | null | undefined): void => {
    if (n !== null && n !== undefined) stack.push(n);
  };
  const run: A.Node[] = [];
  while (stack.length > 0) {
    const n = stack.pop()!;
    const level = levelOf(n);
    if (level > 0) {
      // Operators of one level: counted from the innermost.
      run.length = 0;
      let x: A.Node = n;
      while (levelOf(x) === level) {
        run.push(x);
        if (x.kind === "Binary") push(x.y);
        x = (x as A.Binary | A.As).x;
      }
      push(x);
      if (run.length > limit) over(run[run.length - limit - 1]);
      continue;
    }
    if (isStep(n)) {
      // Steps: counted from the innermost. An `Each` counts itself, then its reads.
      run.length = 0;
      let x: A.Node = n;
      while (isStep(x)) {
        run.push(x);
        if (x.kind === "Index") push(x.index);
        else if (x.kind === "MethodCall") for (const a of x.args) push(a);
        x = x.x!;
      }
      push(x);
      let links = 0;
      for (let k = run.length - 1; k >= 0; k--) {
        const s = run[k];
        if (++links === limit + 1) over(s);
        if (s.kind === "Each") {
          let later: A.Each | null = null;
          for (const r of s.reads) {
            if (++links === limit + 1) over(r);
            if (r.kind === "Index") push(r.index);
            else if (r.kind === "Each") later = r;
          }
          // A later star counts one; its own reads are a chain of their own.
          while (later !== null) {
            const e: A.Each = later;
            later = null;
            let own = 0;
            for (const r of e.reads) {
              if (++own === limit + 1) over(r);
              if (r.kind === "Index") push(r.index);
              else if (r.kind === "Each") later = r;
            }
          }
        }
      }
      continue;
    }
    if (n.kind === "Cond") {
      // Conditionals: counted from the outermost.
      let x: A.Node = n;
      let links = 0;
      while (x.kind === "Cond") {
        if (++links === limit + 1) over(x);
        push(x.test);
        push(x.then);
        x = x.else;
      }
      push(x);
      continue;
    }
    pushChildren(n, push);
  }
  return found;
}

/** The children of a node that is not a link of a chain. */
function pushChildren(n: A.Node, push: (n: A.Node | null | undefined) => void): void {
  switch (n.kind) {
    case "Program":
      for (const c of n.consts) push(c);
      push(n.result);
      return;
    case "Block":
      for (const c of n.consts) push(c);
      push(n.result);
      return;
    case "Const":
      push(n.pattern);
      push(n.value);
      return;
    case "Template":
      for (const p of n.parts) if (typeof p !== "string") push(p);
      return;
    case "List":
      for (const it of n.items) push(it);
      return;
    case "Map":
      for (const e of n.entries) push(e);
      return;
    case "Entry":
      if (n.key.kind === "expr") push(n.key.expr);
      push(n.value);
      return;
    case "Spread":
      push(n.value);
      return;
    case "Unary":
      push(n.x);
      return;
    case "Binary":
      // `**`, which makes no chain.
      push(n.x);
      push(n.y);
      return;
    case "Call":
      for (const a of n.args) push(a);
      return;
    case "OptChain":
      push(n.x);
      return;
    case "Lambda":
      for (const p of n.params) push(p);
      push(n.body);
      return;
    case "Param":
      push(n.pattern);
      push(n.default);
      return;
    case "Match":
      push(n.subject);
      for (const a of n.arms) push(a);
      return;
    case "Arm":
      push(n.guard);
      push(n.result);
      return;
    case "Try":
      push(n.body);
      push(n.handler);
      return;
    case "MapPat":
      for (const f of n.fields) push(f.default);
      return;
    case "ListPat":
      for (const e of n.elems) push(e.default);
      return;
    case "Each":
      // An `Each` with no `x` is reached only through the reads of another.
      return;
    default:
      return;
  }
}

/**
 * The diagnostic of a chain of more than 256 links: a text that parsed, whose
 * tree is refused. The repair of f12 3.3 tells it from any other.
 */
export class ChainError extends ParseError {}

/** Throws `nesting-exceeded`, template `chain`, when a chain of the trees has more than 256 links (01 13.3). */
export function checkChains(roots: readonly A.Node[]): void {
  const n = overChain(roots);
  if (n !== null) throw new ChainError("nesting-exceeded", { start: n.span.start, end: n.span.end }, parseMessage("nesting-exceeded", "chain"));
}
