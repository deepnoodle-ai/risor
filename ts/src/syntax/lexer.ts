// The lexer (01 section 2).
//
// The whole text is read into tokens before it is parsed (01 2.11). The first
// lexical diagnostic is thrown as a ParseError at the place the lexer meets
// it. Templates nest, and their interpolations hold tokens, so the lexer keeps
// an explicit stack of frames rather than recursing: a template nested
// 100,000 deep must reach the parser's nesting limit, not the host's stack.

import { ParseError } from "./diagnostic.ts";
import { END, parseMessage } from "./messages.ts";
import type { Source, Span } from "./source.ts";
import { fromCodePoints } from "./source.ts";
import { PUNCT, REJECTED_PUNCT, isReserved } from "./token.ts";
import type { TemplatePart, Token } from "./token.ts";
import { MAX_WHOLE, parseDecimal } from "../value/number.ts";

const LF = 0x0a;
const CR = 0x0d;
const TAB = 0x09;
const SPACE = 0x20;
const DQ = 0x22; // "
const SQ = 0x27; // '
const BT = 0x60; // `
const BS = 0x5c; // \
const DOLLAR = 0x24;
const LBRACE = 0x7b;
const RBRACE = 0x7d;

function isDigit(c: number): boolean {
  return c >= 0x30 && c <= 0x39;
}
function isHex(c: number): boolean {
  return isDigit(c) || (c >= 0x41 && c <= 0x46) || (c >= 0x61 && c <= 0x66);
}
function isLetter(c: number): boolean {
  return (c >= 0x41 && c <= 0x5a) || (c >= 0x61 && c <= 0x7a);
}
function isWordStart(c: number): boolean {
  return isLetter(c) || c === 0x5f;
}
function isWordPart(c: number): boolean {
  return isWordStart(c) || isDigit(c);
}
function isSpace(c: number): boolean {
  return c === SPACE || c === TAB || c === LF || c === CR;
}
function hexValue(c: number): number {
  if (isDigit(c)) return c - 0x30;
  if (c >= 0x61) return c - 0x61 + 10;
  return c - 0x41 + 10;
}

/** An item of a content line of a text block (f03 4.3): a code point, an escape, or an interpolation. */
type BlockItem =
  | { k: "c"; cp: number; off: number }
  | { k: "e"; cps: number[]; off: number }
  | { k: "i"; part: Extract<TemplatePart, { kind: "interp" }> };

type Frame =
  | { t: "top"; tokens: Token[] }
  | { t: "interp"; tokens: Token[]; depth: number }
  | { t: "tmpl"; token: Token; parts: TemplatePart[]; text: number[] }
  | { t: "block"; token: Token; raw: boolean; lines: BlockItem[][]; cur: BlockItem[] };

/** Read the whole source into tokens. Throws ParseError on the first lexical diagnostic. */
export function lex(src: Source): Token[] {
  return new Lexer(src).run();
}

/**
 * Lex up to the first lexical error, returning the valid top-level tokens
 * completed before it, the error offset (at the outermost unclosed template or
 * text block when the error is inside one), and how many code points were
 * scanned. Used by syntax colouring (`src/tools/tokens.ts`) so hostile
 * unclosed multiline constructs never trigger quadratic or cubic retries.
 */
export function lexPrefix(src: Source): { tokens: Token[]; error: number | null; scanned: number } {
  const l = new Lexer(src);
  return l.runPrefix();
}

/**
 * Package F12 (f12 3.2 item 4): read the text before a cut. An interpolation
 * left open by the end of the text ends there: it gets an `interpEnd` token
 * marked `cut`, and the literal around it ends too.
 */
export function lexCut(src: Source): Token[] {
  const l = new Lexer(src);
  l.cut = true;
  return l.run();
}

/**
 * Lex the part of a template that starts at `start`, after its `${{`, whose
 * `$` is at `dollar` (f02 2.2). The tokens end with an `interpEnd` token at
 * the closing brace. Throws ParseError on a lexical diagnostic, and
 * `unterminated-string` from the `$` when the text ends first.
 */
export function lexPart(src: Source, start: number, dollar: number): Token[] {
  return new Lexer(src).runPart(start, dollar);
}

/**
 * Package F16 slice D3: the text of a doc comment (f16 11.2), the code points
 * after its opening `/**` and before its closing star and slash; undefined when the text is empty.
 */
function docText(cps: Uint32Array, from: number, to: number): string | undefined {
  const lines: string[] = [];
  let cur: number[] = [];
  const flush = () => {
    let i = 0;
    while (i < cur.length && (cur[i] === 0x20 || cur[i] === 0x09)) i++;
    if (i < cur.length && cur[i] === 0x2a) {
      i++;
      if (i < cur.length && cur[i] === 0x20) i++;
    }
    let j = cur.length;
    while (j > i && (cur[j - 1] === 0x20 || cur[j - 1] === 0x09)) j--;
    lines.push(fromCodePoints(cur, i, j));
    cur = [];
  };
  for (let k = from; k < to; k++) {
    const c = cps[k];
    if (c === LF || c === CR) {
      if (c === CR && k + 1 < to && cps[k + 1] === LF) k++;
      flush();
      continue;
    }
    cur.push(c);
  }
  flush();
  let a = 0;
  let b = lines.length;
  while (a < b && lines[a] === "") a++;
  while (b > a && lines[b - 1] === "") b--;
  const text = lines.slice(a, b).join("\n");
  return text === "" ? undefined : text;
}

class Lexer {
  /** Package F12: an interpolation left open at the end of the text ends there. */
  cut = false;
  private readonly cps: Uint32Array;
  private pos = 0;
  /** Furthest code-point index inspected, including local-index scans in templateText/blockText. */
  private maxPos = 0;
  private gap = false;
  /** Package F16 slice D3: the text of the doc comment that the next token takes, when one attaches (f16 11.2). */
  private doc: string | undefined = undefined;
  private readonly stack: Frame[] = [];
  /** The `$` of a template part being lexed, or -1 (f02 2.2 item 6). */
  private partDollar = -1;

  constructor(src: Source) {
    this.cps = src.cps;
  }

  private at(i: number): number {
    return i < this.cps.length ? this.cps[i] : -1;
  }

  /** A lexical diagnostic, with its message from the catalog (f08 3.4); `token` is the text of the span. */
  private fail(code: string, start: number, end: number, template = "default", params: Record<string, unknown> = {}): never {
    if (end > this.maxPos) this.maxPos = end;
    const ps = { token: start === end && start >= this.cps.length ? END : fromCodePoints(this.cps, start, end), ...params };
    throw new ParseError(code, { start, end }, parseMessage(code, template, ps));
  }

  /**
   * `unexpected-character` at a code point, with the rows of f08 2.3: a `#`
   * before a quote or after the word `r`, a `#`, a `$` before a quote or a
   * backtick, a `$` not before `{`, and `&`.
   */
  private badCharacter(start: number, c: number): never {
    const next = this.at(start + 1);
    const prevWordR = start >= 1 && this.cps[start - 1] === 0x72 && !(start >= 2 && isWordPart(this.cps[start - 2]));
    if (c === 0x23 && (next === DQ || next === SQ || prevWordR)) this.fail("string-prefix", start, start + 1, "guard");
    if (c === 0x23) this.fail("hash-comment", start, start + 1);
    if (c === 0x24 && (next === DQ || next === SQ || next === BT)) this.fail("string-prefix", start, start + 1, "prefix");
    if (c === 0x24 && next !== 0x7b) this.fail("context-symbol", start, start + 1);
    if (c === 0x26) this.fail("bitwise-operator", start, start + 1, "and");
    this.fail("unexpected-character", start, start + 1, "default", { char: c });
  }

  runPart(start: number, dollar: number): Token[] {
    const part: Frame = { t: "interp", tokens: [], depth: 0 };
    this.pos = start;
    this.partDollar = dollar;
    this.stack.push(part);
    this.run(false);
    return part.tokens;
  }

  runPrefix(): { tokens: Token[]; error: number | null; scanned: number } {
    try {
      const tokens = this.run();
      return { tokens, error: null, scanned: this.pos };
    } catch (e) {
      if (!(e instanceof ParseError)) throw e;
      const top = this.stack[0];
      const tokens = top !== undefined && top.t === "top" ? top.tokens : [];
      let at = e.diagnostic.span?.start ?? 0;
      if (this.stack.length > 1) {
        const outer = this.stack[1];
        if (outer.t === "tmpl" || outer.t === "block") at = outer.token.start;
      }
      return { tokens, error: at, scanned: Math.max(this.pos, this.maxPos, at) };
    }
  }

  run(top = true): Token[] {
    if (top) this.stack.push({ t: "top", tokens: [] });
    for (;;) {
      if (this.stack.length === 0) return [];
      const f = this.stack[this.stack.length - 1];
      if (f.t === "tmpl") {
        this.templateText(f);
        continue;
      }
      if (f.t === "block") {
        this.blockText(f);
        continue;
      }
      this.skipTrivia();
      if (this.pos >= this.cps.length) {
        if (f.t === "top") {
          f.tokens.push(this.tok("eof", this.pos, this.pos, ""));
          return f.tokens;
        }
        // End of input inside an interpolation: the innermost open template.
        if (this.cut && f.t === "interp") {
          this.closeAtCut(f);
          continue;
        }
        this.unterminatedTemplate();
      }
      const c = this.cps[this.pos];
      // A text block or a raw text block (f03 2, rows 1 and 6).
      if (c === DQ && this.at(this.pos + 1) === DQ && this.at(this.pos + 2) === DQ) {
        this.startBlock(f.tokens, 3, false);
        continue;
      }
      if (c === 0x72 && this.at(this.pos + 1) === DQ && this.at(this.pos + 2) === DQ && this.at(this.pos + 3) === DQ) {
        this.startBlock(f.tokens, 4, true);
        continue;
      }
      if (c === BT) {
        const token = this.tok("template", this.pos, this.pos, "`");
        token.parts = [];
        this.pos++;
        this.stack.push({ t: "tmpl", token, parts: token.parts, text: [] });
        continue;
      }
      if (f.t === "interp") {
        if (c === LBRACE) f.depth++;
        else if (c === RBRACE) {
          if (f.depth === 0) {
            f.tokens.push(this.tok("interpEnd", this.pos, this.pos + 1, "}"));
            this.pos++;
            this.stack.pop();
            continue;
          }
          f.depth--;
        }
      }
      f.tokens.push(this.next());
    }
  }

  /** f12 3.2 item 4: the interpolation and the literal around it end at the cut. */
  private closeAtCut(f: Extract<Frame, { t: "interp" }>): void {
    const end = this.tok("interpEnd", this.pos, this.pos, "}");
    end.cut = true;
    f.tokens.push(end);
    this.stack.pop();
    const p = this.stack[this.stack.length - 1];
    if (p === undefined) return;
    if (p.t === "tmpl") {
      if (p.text.length > 0) p.parts.push({ kind: "text", value: fromCodePoints(p.text) });
      p.text = [];
      p.token.end = this.pos;
      this.stack.pop();
      this.parentTokens().push(p.token);
    } else if (p.t === "block") {
      const parts: TemplatePart[] = [];
      for (const line of [...p.lines, p.cur]) for (const x of line) if (x.k === "i") parts.push(x.part);
      p.token.parts = parts.length > 0 ? parts : [{ kind: "text", value: "" }];
      p.token.end = this.pos;
      this.stack.pop();
      this.parentTokens().push(p.token);
    }
  }

  private unterminatedTemplate(): never {
    for (let i = this.stack.length - 1; i >= 0; i--) {
      const f = this.stack[i];
      if (f.t === "tmpl" || f.t === "block") {
        this.fail("unterminated-string", f.token.start, this.cps.length, f.t === "tmpl" ? "template" : "text-block");
      }
    }
    if (this.partDollar >= 0) this.fail("unterminated-string", this.partDollar, this.cps.length, "part");
    throw new Error("unreachable");
  }

  private tok(kind: Token["kind"], start: number, end: number, text: string): Token {
    const t: Token = { kind, start, end, text, gap: this.gap };
    this.gap = false;
    if (this.doc !== undefined) {
      t.doc = this.doc;
      this.doc = undefined;
    }
    return t;
  }

  private parentTokens(): Token[] {
    const f = this.stack[this.stack.length - 1];
    if (f.t === "tmpl" || f.t === "block") throw new Error("unreachable");
    return f.tokens;
  }

  // White space and comments (01 2.2).
  private skipTrivia(): void {
    const cps = this.cps;
    for (;;) {
      const c = this.at(this.pos);
      if (c >= 0 && isSpace(c)) {
        this.pos++;
        this.gap = true;
        continue;
      }
      if (c === 0x2f && this.at(this.pos + 1) === 0x2f) {
        this.pos += 2;
        while (this.pos < cps.length && cps[this.pos] !== LF && cps[this.pos] !== CR) this.pos++;
        this.gap = true;
        // f16 11.2: a line comment between a doc comment and its token: the doc comment does not attach.
        this.doc = undefined;
        continue;
      }
      if (c === 0x2f && this.at(this.pos + 1) === 0x2a) {
        const start = this.pos;
        this.pos += 2;
        for (;;) {
          if (this.pos >= cps.length) {
            this.fail("unterminated-comment", start, start + 2);
          }
          if (cps[this.pos] === 0x2a && this.at(this.pos + 1) === 0x2f) {
            this.pos += 2;
            break;
          }
          this.pos++;
        }
        this.gap = true;
        // f16 11.2: a doc comment begins `/**` and is not `/**/`; of two in a row the last attaches, and any
        // other comment between a doc comment and its token keeps it from attaching.
        const isDoc = this.pos - start >= 5 && cps[start + 2] === 0x2a;
        this.doc = isDoc ? docText(cps, start + 3, this.pos - 2) : undefined;
        continue;
      }
      return;
    }
  }

  // One token outside a template's text. The caller handles ` and the
  // braces of an interpolation's depth.
  private next(): Token {
    const cps = this.cps;
    const start = this.pos;
    const c = cps[start];

    // The block token (01 2.3 rule 7).
    if ((c === DQ || c === SQ) && this.at(start + 1) === c && this.at(start + 2) === c) {
      let i = start + 3;
      let end = cps.length;
      for (; i + 2 < cps.length + 0; i++) {
        if (cps[i] === c && cps[i + 1] === c && cps[i + 2] === c) {
          end = i + 3;
          break;
        }
      }
      this.pos = end;
      const t = this.tok("reject", start, end, "a text block");
      t.report = { start, end: start + 3 };
      return t;
    }
    if (c === DQ || c === SQ) return this.oneLineString();
    if (isDigit(c) || (c === 0x2e && isDigit(this.at(start + 1)))) return this.number();
    if (isWordStart(c)) return this.word();

    for (const p of PUNCT) {
      if (this.matches(start, p)) {
        this.pos = start + p.length;
        return this.tok(REJECTED_PUNCT.has(p) ? "reject" : "punct", start, this.pos, p);
      }
    }
    this.badCharacter(start, c);
  }

  private matches(at: number, p: string): boolean {
    for (let k = 0; k < p.length; k++) {
      if (this.at(at + k) !== p.charCodeAt(k)) return false;
    }
    return true;
  }

  private word(): Token {
    const cps = this.cps;
    const start = this.pos;
    let i = start + 1;
    while (i < cps.length && isWordPart(cps[i])) i++;
    const text = fromCodePoints(cps, start, i);
    const q = this.at(i);
    // A raw string (f03 2 row 3, 3). `r'''` stays the prefixed literal (row 2).
    if (text === "r" && (q === DQ || (q === SQ && !(this.at(i + 1) === SQ && this.at(i + 2) === SQ)))) {
      let j = i + 1;
      for (;;) {
        if (j >= cps.length) this.fail("unterminated-string", start, cps.length, "string");
        const d = cps[j];
        if (d === q) break;
        if (d === LF || d === CR) this.fail("unterminated-string", start, j, "string");
        j++;
      }
      this.pos = j + 1;
      const t = this.tok("string", start, j + 1, q === DQ ? '"' : "'");
      t.str = fromCodePoints(cps, i + 1, j);
      t.quote = q === DQ ? '"' : "'";
      t.form = q === DQ ? 'r"' : "r'";
      return t;
    }
    // The prefixed literal (01 2.3 rule 9, 2.9 rule 1).
    if ((q === DQ || q === SQ || q === BT) && !isReserved(text)) {
      let j = i + 1;
      let end = cps.length;
      for (; j < cps.length; j++) {
        const d = cps[j];
        if (d === q) {
          end = j + 1;
          break;
        }
        if (q !== BT && (d === LF || d === CR)) {
          end = j;
          break;
        }
      }
      this.pos = end;
      const t = this.tok("reject", start, end, "a prefixed literal");
      t.report = { start, end: i };
      t.prefix = { word: text, quote: String.fromCodePoint(q), triple: q === SQ && this.at(i + 1) === SQ && this.at(i + 2) === SQ };
      return t;
    }
    this.pos = i;
    return this.tok("word", start, i, text);
  }

  // Number tokens (01 2.5).
  private number(): Token {
    const cps = this.cps;
    const start = this.pos;
    const hex = cps[start] === 0x30 && (this.at(start + 1) === 0x78 || this.at(start + 1) === 0x58);
    let i = start;
    for (;;) {
      const d = this.at(i);
      if (d < 0) break;
      if (isLetter(d) || isDigit(d) || d === 0x5f) {
        i++;
        continue;
      }
      if ((d === 0x2b || d === 0x2d) && !hex && i > start && (cps[i - 1] === 0x65 || cps[i - 1] === 0x45)) {
        i++;
        continue;
      }
      if (d === 0x2e) {
        const n = this.at(i + 1);
        if (n < 0 || isDigit(n) || !(isLetter(n) || n === 0x5f)) {
          i++;
          continue;
        }
      }
      break;
    }
    this.pos = i;
    const text = fromCodePoints(cps, start, i);
    const value = numberValue(text);
    if (value === "bad") this.fail("bad-number", start, i);
    // f08 3.4: `whole` for a number with no fraction and no exponent, or a hex number.
    if (value === "range") this.fail("literal-range", start, i, hex || !/[.eE]/.test(text) ? "whole" : "finite");
    const t = this.tok("number", start, i, text);
    t.num = value;
    return t;
  }

  // One-line strings (01 2.6).
  private oneLineString(): Token {
    const cps = this.cps;
    const start = this.pos;
    const quote = cps[start];
    // The code points of the value, made at the first escape: a string with none is a range of the text.
    let out: number[] | null = null;
    let i = start + 1;
    for (;;) {
      if (i >= cps.length) {
        this.fail("unterminated-string", start, cps.length, "string");
      }
      const c = cps[i];
      if (c === quote) {
        i++;
        break;
      }
      if (c === LF || c === CR) {
        this.fail("unterminated-string", start, i, "string");
      }
      if (c === BS) {
        const n = this.at(i + 1);
        if (n < 0) this.fail("unterminated-string", start, cps.length, "string");
        if (n === LF || n === CR) {
          this.fail("unterminated-string", start, i + 1, "string");
        }
        if (out === null) {
          out = [];
          for (let k = start + 1; k < i; k++) out.push(cps[k]);
        }
        i = this.escape(i, false, out);
        continue;
      }
      if (out !== null) out.push(c);
      i++;
    }
    this.pos = i;
    const t = this.tok("string", start, i, quote === DQ ? '"' : "'");
    t.str = out === null ? fromCodePoints(cps, start + 1, i - 1) : fromCodePoints(out);
    t.quote = quote === DQ ? '"' : "'";
    return t;
  }

  /**
   * Read the escape whose `\` is at `i`, push its code point, and return the
   * offset after it (01 2.7).
   */
  private escape(i: number, inTemplate: boolean, out: number[]): number {
    const cps = this.cps;
    const n = this.at(i + 1);
    const simple: Record<number, number> = {
      0x22: 0x22, 0x27: 0x27, 0x5c: 0x5c, 0x2f: 0x2f,
      0x62: 0x08, 0x66: 0x0c, 0x6e: 0x0a, 0x72: 0x0d, 0x74: 0x09,
    };
    if (n in simple) {
      out.push(simple[n]);
      return i + 2;
    }
    if (inTemplate && (n === BT || n === DOLLAR)) {
      out.push(n);
      return i + 2;
    }
    if (n !== 0x75) {
      this.fail("bad-escape", i, i + 2, "unknown");
    }
    // \u
    if (this.at(i + 2) === LBRACE) {
      let j = i + 3;
      let v = 0;
      while (j < cps.length && isHex(cps[j])) {
        v = Math.min(v * 16 + hexValue(cps[j]), 0x7fffffff);
        j++;
      }
      const digits = j - (i + 3);
      if (digits === 0) this.fail("bad-escape", i, i + 3, "unicode");
      if (digits > 6 || this.at(j) !== RBRACE) {
        this.fail("bad-escape", i, j, "unicode");
      }
      if (v > 0x10ffff || (v >= 0xd800 && v <= 0xdfff)) {
        this.fail("bad-escape", i, j + 1, "range");
      }
      out.push(v);
      return j + 1;
    }
    const v = this.hex4(i);
    if (v === null) {
      let j = i + 2;
      while (j < i + 6 && j < cps.length && isHex(cps[j])) j++;
      this.fail("bad-escape", i, j, "unicode");
    }
    if (v >= 0xdc00 && v <= 0xdfff) {
      this.fail("bad-escape", i, i + 6, "surrogate");
    }
    if (v >= 0xd800 && v <= 0xdbff) {
      const w = this.at(i + 6) === BS && this.at(i + 7) === 0x75 ? this.hex4(i + 6) : null;
      if (w === null || w < 0xdc00 || w > 0xdfff) {
        this.fail("bad-escape", i, i + 6, "surrogate");
      }
      out.push(((v - 0xd800) << 10) + (w - 0xdc00) + 0x10000);
      return i + 12;
    }
    out.push(v);
    return i + 6;
  }

  /** The value of `\uXXXX` at i, or null if four hex digits do not follow. */
  private hex4(i: number): number | null {
    let v = 0;
    for (let k = 2; k < 6; k++) {
      const d = this.at(i + k);
      if (d < 0 || !isHex(d)) return null;
      v = v * 16 + hexValue(d);
    }
    return v;
  }

  /** Begin a text block at this.pos; `delim` is 3 for `"""`, 4 for `r"""` (f03 4.1). */
  private startBlock(into: Token[], delim: number, raw: boolean): void {
    const cps = this.cps;
    const start = this.pos;
    let i = start + delim;
    let blank = true;
    while (i < cps.length && cps[i] !== LF && cps[i] !== CR) {
      if (cps[i] !== SPACE && cps[i] !== TAB) blank = false;
      i++;
    }
    const form = raw ? 'r"""' : '"""';
    if (!blank) {
      // text-block-open: the literal runs raw to the end of the next `"""` (f03 4.1 item 3).
      let end = cps.length;
      for (let j = start + delim; j + 2 < cps.length; j++) {
        if (cps[j] === DQ && cps[j + 1] === DQ && cps[j + 2] === DQ) {
          end = j + 3;
          break;
        }
      }
      this.pos = end;
      const t = this.tok("template", start, end, form);
      t.parts = [];
      t.form = form;
      t.blockError = { code: "text-block-open", start, end: start + delim };
      into.push(t);
      return;
    }
    if (i >= cps.length) this.fail("unterminated-string", start, cps.length, "text-block");
    i += cps[i] === CR && this.at(i + 1) === LF ? 2 : 1;
    this.pos = i;
    const token = this.tok("template", start, start, form);
    token.parts = [];
    token.form = form;
    this.stack.push({ t: "block", token, raw, lines: [], cur: [] });
  }

  // The content of a text block, up to its closing delimiter or the next ${ (f03 4.2).
  private blockText(f: Extract<Frame, { t: "block" }>): void {
    const cps = this.cps;
    let i = this.pos;
    for (;;) {
      if (i >= cps.length) {
        if (i > this.maxPos) this.maxPos = i;
        this.fail("unterminated-string", f.token.start, cps.length, "text-block");
      }
      const c = cps[i];
      if (c === DQ && this.at(i + 1) === DQ && this.at(i + 2) === DQ) {
        this.pos = i + 3;
        this.closeBlock(f, i);
        return;
      }
      if (!f.raw && c === BS) {
        if (i > this.maxPos) this.maxPos = i;
        const n = this.at(i + 1);
        if (n === LF || n === CR) this.fail("line-continuation", i, i + 1);
        if (n < 0) this.fail("unterminated-string", f.token.start, cps.length, "text-block");
        const out: number[] = [];
        const j = this.escape(i, true, out);
        f.cur.push({ k: "e", cps: out, off: i });
        i = j;
        continue;
      }
      if (!f.raw && c === DOLLAR && this.at(i + 1) === LBRACE) {
        const tokens: Token[] = [];
        f.cur.push({ k: "i", part: { kind: "interp", open: { start: i, end: i + 2 }, tokens } });
        this.pos = i + 2;
        this.gap = false;
        this.doc = undefined;
        this.stack.push({ t: "interp", tokens, depth: 0 });
        return;
      }
      if (c === LF || c === CR) {
        f.lines.push(f.cur);
        f.cur = [];
        i += c === CR && this.at(i + 1) === LF ? 2 : 1;
        continue;
      }
      f.cur.push({ k: "c", cp: c, off: i });
      i++;
    }
  }

  /** The closing delimiter at `at`: remove the indentation and build the parts (f03 4.4 to 4.6). */
  private closeBlock(f: Extract<Frame, { t: "block" }>, at: number): void {
    this.stack.pop();
    const t = f.token;
    t.end = at + 3;
    this.parentTokens().push(t);
    const isBlank = (line: BlockItem[]) => line.every((x) => x.k === "c" && (x.cp === SPACE || x.cp === TAB));
    if (!isBlank(f.cur)) {
      t.blockError = { code: "text-block-close", start: at, end: at + 3 };
      return;
    }
    const indent = f.cur.map((x) => (x as { cp: number }).cp);
    const parts: TemplatePart[] = [];
    let text: number[] = [];
    f.lines.forEach((line, n) => {
      if (n > 0) text.push(LF);
      if (isBlank(line)) return;
      for (let j = 0; j < indent.length; j++) {
        const x = line[j];
        if (x.k !== "c" || x.cp !== indent[j]) {
          if (t.blockError === undefined) {
            const off = x.k === "i" ? x.part.open.start : x.off;
            // f08 3.4: a tab where the indentation has a space, a space where it has a tab, or anything else.
            const template = x.k === "c" && x.cp === TAB && indent[j] === SPACE ? "tab" : x.k === "c" && x.cp === SPACE && indent[j] === TAB ? "space" : "default";
            t.blockError = { code: "text-block-indent", start: off, end: off + 1, template };
          }
          return;
        }
      }
      for (let j = indent.length; j < line.length; j++) {
        const x = line[j];
        if (x.k === "c") text.push(x.cp);
        else if (x.k === "e") text.push(...x.cps);
        else {
          if (text.length > 0) parts.push({ kind: "text", value: fromCodePoints(text) });
          text = [];
          parts.push(x.part);
        }
      }
    });
    if (t.blockError !== undefined) {
      t.parts = [];
      return;
    }
    if (text.length > 0 || parts.length === 0) parts.push({ kind: "text", value: fromCodePoints(text) });
    t.parts = parts;
  }

  // The text of a template, up to its closing ` or the next ${ (01 2.8).
  private templateText(f: Extract<Frame, { t: "tmpl" }>): void {
    const cps = this.cps;
    let i = this.pos;
    for (;;) {
      if (i >= cps.length) {
        if (i > this.maxPos) this.maxPos = i;
        this.fail("unterminated-string", f.token.start, cps.length, "template");
      }
      const c = cps[i];
      if (c === BT) {
        if (f.text.length > 0 || f.parts.length === 0) {
          f.parts.push({ kind: "text", value: fromCodePoints(f.text) });
        }
        f.text = [];
        this.pos = i + 1;
        f.token.end = this.pos;
        this.stack.pop();
        this.parentTokens().push(f.token);
        return;
      }
      if (c === DOLLAR && this.at(i + 1) === LBRACE) {
        if (f.text.length > 0) f.parts.push({ kind: "text", value: fromCodePoints(f.text) });
        f.text = [];
        const tokens: Token[] = [];
        f.parts.push({ kind: "interp", open: { start: i, end: i + 2 }, tokens });
        this.pos = i + 2;
        this.gap = false;
        this.doc = undefined;
        this.stack.push({ t: "interp", tokens, depth: 0 });
        return;
      }
      if (c === BS) {
        if (i > this.maxPos) this.maxPos = i;
        const n = this.at(i + 1);
        if (n === LF || n === CR) {
          this.fail("line-continuation", i, i + 1);
        }
        if (n < 0) this.fail("unterminated-string", f.token.start, cps.length, "template");
        i = this.escape(i, true, f.text);
        continue;
      }
      if (c === CR) {
        f.text.push(LF);
        i += this.at(i + 1) === LF ? 2 : 1;
        continue;
      }
      f.text.push(c);
      i++;
    }
  }
}

/**
 * The value of a number token's text (01 2.5), or "bad" when it does not
 * match `Number`, or "range" when it is out of range.
 */
export function numberValue(text: string): number | "bad" | "range" {
  const HEX = /^0x[0-9a-fA-F](?:_?[0-9a-fA-F])*$/;
  const DEC = /^(?:0|[1-9](?:_?[0-9])*)(\.[0-9](?:_?[0-9])*)?([eE][+-]?[0-9](?:_?[0-9])*)?$/;
  if (HEX.test(text)) {
    const v = BigInt("0x" + text.slice(2).replace(/_/g, ""));
    if (v > BigInt(MAX_WHOLE)) return "range";
    return Number(v);
  }
  const m = DEC.exec(text);
  if (m === null) return "bad";
  const clean = text.replace(/_/g, "");
  if (m[1] === undefined && m[2] === undefined) {
    const v = BigInt(clean);
    if (v > BigInt(MAX_WHOLE)) return "range";
    return Number(v);
  }
  const x = parseDecimal(clean)!;
  if (!Number.isFinite(x)) return "range";
  return x + 0;
}

function describeCp(c: number): string {
  if (c < 0) return "at the end of input";
  const hex = "U+" + c.toString(16).toUpperCase().padStart(4, "0");
  if (c > 0x20 && c < 0x7f) return `'${String.fromCodePoint(c)}'`;
  return hex;
}

export type { Span };
