//! Package F12: completion and hover beyond the suite's cases.

use crate::assist::{complete, hover};
use crate::check::Want as Expected;
use crate::Env;
use crate::ParseOptions;

fn env() -> Env {
    Env::builder()
        .var_record("{user: {name: string}, n: int}")
        .build()
        .unwrap()
}

fn labels(text: &str) -> Vec<String> {
    let at = text.chars().position(|c| c == '‸').unwrap();
    let src = text.replace('‸', "");
    complete(
        &env(),
        &src,
        &Expected::Nothing,
        at,
        ParseOptions::default(),
    )
    .items
    .into_iter()
    .map(|c| c.label)
    .collect()
}

#[test]
fn a_text_block_interpolation_left_open() {
    assert_eq!(labels("const s = \"\"\"\n  a ${us‸"), ["user"]);
    assert_eq!(labels("`${user.na‸"), ["name"]);
}

/// The cut is in a template that is the argument of a call left open. The
/// repair closes the template and then fails at the closer of the outer
/// interpolation, where the call still needs its `)`. No token inserted
/// before the inner closer can mend that, so the repair fails at once, and
/// completion gives the fallback (3.5 item 1): the environment's names, as
/// if the program bound none, so `xy` is not listed.
#[test]
fn a_failure_after_a_template_closer_ends_the_repair() {
    assert_eq!(labels("`${f(`${us‸"), ["user"]);
    assert!(labels("const xy = 1; `${f(`${x‸").is_empty());
    // With no call left open, the same cut is repaired.
    assert_eq!(labels("const xy = 1; `${xy + `${x‸"), ["xy"]);
}

#[test]
fn the_repair_closes_what_is_open() {
    assert_eq!(labels("if (us‸"), ["user"]);
    assert_eq!(labels("match n { 1 => us‸"), ["user"]);
    assert_eq!(labels("try { 1 } catch (e) { e.co‸"), ["code"]);
    assert_eq!(labels("[1, 2].map((x, i) => x + i‸"), ["i", "int"]);
}

/// F12 3.6 item 1 (R255): the own name of a `const`-bound lambda is listed
/// with the names of its `const` line's scope, at its place in the order
/// bound, typed or not.
#[test]
fn a_lambda_own_name_is_in_the_scope_of_its_line() {
    assert_eq!(
        labels("const qg = 1; const qf = (qn: int): int => { const qh = 2; q‸"),
        ["qh", "qn", "qg", "qf"]
    );
    assert_eq!(
        labels("const qg = 1; const qf = qn => 1; const qh = 2; const qk = qx => q‸"),
        ["qx", "qg", "qf", "qh", "qk"]
    );
}

#[test]
fn positions_outside_the_text() {
    let c = complete(&env(), "us", &Expected::Nothing, 9, ParseOptions::default());
    assert!(c.items.is_empty());
    assert!(hover(&env(), "us", &Expected::Nothing, 9, ParseOptions::default()).is_none());
}

/// A long text is helped. One chain of 2,001 `+` links is not: its repaired
/// program has a chain of more than 256 links (`01-language.md` 13.3), so
/// completion gives the empty result, not the fallback (F12 3.3).
#[test]
fn a_long_text_is_helped() {
    let at = |text: &str| {
        complete(
            &env(),
            text,
            &Expected::Nothing,
            text.chars().count(),
            ParseOptions::default(),
        )
    };
    let text = format!("[{}us", "n + n, ".repeat(2000));
    assert_eq!(at(&text).items.len(), 1);
    let text = format!("{}us", "n + ".repeat(2000));
    assert!(at(&text).items.is_empty());
}

/// F12 3.12: a lambda checked more than once, as a `const` lambda is at
/// each use, gives a parameter the type of the first check that reaches the
/// position. Completion never reads past the cut, so this is tested on the
/// check that assist reads.
#[test]
fn a_parameter_takes_the_first_check() {
    use crate::compile::Res;
    use crate::syntax::ast::NodeKind;
    let p = crate::parse("const f = x => x;\n[f(1), f(\"a\")]").unwrap();
    // The `x` of the body: the second `Ident` named x.
    let id = p
        .ast
        .nodes
        .iter()
        .enumerate()
        .filter(|(_, n)| matches!(&n.kind, NodeKind::Ident { name } if name == "x"))
        .map(|(i, _)| crate::syntax::ast::NodeId(i as u32))
        .next_back()
        .unwrap();
    let pr = crate::check::check_probe(&env(), &p, &Expected::Nothing, Some(id));
    let Res::Slot(s) = pr.res[id.index()] else {
        panic!("x reads a slot");
    };
    let at = pr.at.expect("the check reached x");
    assert_eq!(crate::check::ty::print(&at[s as usize]), "int");
    assert_eq!(crate::check::ty::print(&pr.slots[s as usize]), "\"a\"");
}

/// F12 3.11 item 1 with F17 7.2 (R231): a string another arm with no guard
/// lists is left out, and so is one an earlier literal of the hole's own arm
/// lists, guard or not. A guarded other arm leaves out none, and a later
/// literal of the hole's own arm none.
#[test]
fn the_strings_of_a_match_arm() {
    let env = Env::builder()
        .var_record("{s: \"a\" | \"b\" | \"c\", c: bool}")
        .build()
        .unwrap();
    let labels = |text: &str| -> Vec<String> {
        let at = text.chars().position(|c| c == '‸').unwrap();
        let src = text.replace('‸', "");
        complete(&env, &src, &Expected::Nothing, at, ParseOptions::default())
            .items
            .into_iter()
            .map(|c| c.label)
            .collect()
    };
    assert_eq!(labels("match s { \"a\" => 1, \"‸"), ["b", "c"]);
    assert_eq!(labels("match s { \"a\" | \"‸"), ["b", "c"]);
    assert_eq!(labels("match s { \"a\" if (c) => 1, \"‸"), ["a", "b", "c"]);
    assert_eq!(
        labels("match s { \"a\" if (c) => 1, \"b\" => 2, \"‸"),
        ["a", "c"]
    );
    // The own arm's earlier literal, the arm guarded.
    assert_eq!(labels("match s { \"a\" | \"‸\" if (c) => 1 }"), ["b", "c"]);
    // A later literal of the own arm is not an earlier one.
    assert_eq!(labels("match s { \"‸\" | \"a\" => 1 }"), ["a", "b", "c"]);
}

/// F12 3.12 item 1 (R440): completion `detail` is measured in code points.
/// Exactly 256 code points is kept intact; 257+ code points is cut to the
/// first 253 code points followed by `...`, across bindings, variables, keys,
/// host functions, and function parameters.
#[test]
fn completion_detail_cut_boundary_and_kinds() {
    let make_rec = |fields: usize| -> String {
        let fs: Vec<String> = (1..=fields).map(|i| format!("f{i:02}: int")).collect();
        format!("{{{}}}", fs.join(", "))
    };
    let big_type = make_rec(30); // > 256 code points
    assert!(big_type.chars().count() > 256);

    // Build a record type with multi-byte Unicode string literals whose printed
    // length is exact 256 code points (not cut) vs 257 code points (cut).
    // `{a: "é...é", b: "é...é", c: "é...é", d: "é...é"}` where each string is
    // <= 64 code points so it stays a string literal type.
    // Overhead: `{a: "` (5) + `", b: "` (7) + `", c: "` (7) + `", d: "` (7) + `"}` (2) = 28 code points.
    // 256 - 28 = 228 = 57 * 4 code points!
    let s57 = "é".repeat(57);
    let s58 = "é".repeat(58);
    let exact_256 = format!("{{a: \"{s57}\", b: \"{s57}\", c: \"{s57}\", d: \"{s57}\"}}");
    assert_eq!(exact_256.chars().count(), 256);
    assert!(exact_256.len() > 256); // > 256 UTF-8 bytes, exactly 256 code points
    let over_257 = format!("{{a: \"{s57}\", b: \"{s57}\", c: \"{s57}\", d: \"{s58}\"}}");
    assert_eq!(over_257.chars().count(), 257);

    let env = Env::builder()
        .var("v256", &exact_256)
        .var("v257", &over_257)
        .var("vbig", &big_type)
        .function_decl("fbig", &format!("(x: {big_type}) => int"), None)
        .build()
        .unwrap();

    let comp = |text: &str, exp: &Expected| {
        let at = text.chars().position(|c| c == '‸').unwrap();
        let src = text.replace('‸', "");
        complete(&env, &src, exp, at, ParseOptions::default())
    };

    // Exactly 256 code points (even though > 256 UTF-8 bytes) is NOT cut.
    let c256 = comp("v256‸", &Expected::Nothing);
    assert_eq!(c256.items.len(), 1);
    assert_eq!(c256.items[0].detail.as_deref(), Some(exact_256.as_str()));

    // 257 code points IS cut to first 253 code points + `...`.
    let c257 = comp("v257‸", &Expected::Nothing);
    assert_eq!(c257.items.len(), 1);
    let d257 = c257.items[0].detail.as_deref().unwrap();
    assert_eq!(d257.chars().count(), 256);
    assert!(d257.ends_with("..."));
    let expected_257: String = over_257.chars().take(253).chain("...".chars()).collect();
    assert_eq!(d257, expected_257);

    // Host function signature > 256 code points is cut to 253 + `...`.
    let cf = comp("fbig‸", &Expected::Nothing);
    assert_eq!(cf.items.len(), 1);
    let df = cf.items[0].detail.as_deref().unwrap();
    assert_eq!(df.chars().count(), 256);
    assert!(df.ends_with("..."));
    assert!(df.starts_with("(x: {f01: int, "));

    // Function parameter with function type > 256 code points is cut to 253 + `...`.
    let fn_src = format!("const apply = (cb: (x: {big_type}) => int): int => cb‸");
    let cfn = comp(&fn_src, &Expected::Nothing);
    assert_eq!(cfn.items.len(), 1);
    assert_eq!(cfn.items[0].label, "cb");
    assert_eq!(cfn.items[0].kind, "lambda");
    let dfn = cfn.items[0].detail.as_deref().unwrap();
    assert_eq!(dfn.chars().count(), 256);
    assert!(dfn.ends_with("..."));
    assert!(dfn.starts_with("(x: {f01: int, "));

    // Expected record key whose type > 256 code points is cut to 253 + `...`.
    let exp_ty = env.parse_type(&format!("{{bigkey: {big_type}}}")).unwrap();
    let ck = comp("{bigk‸", &Expected::Type(exp_ty.ty().unwrap().clone()));
    assert_eq!(ck.items.len(), 1);
    assert_eq!(ck.items[0].label, "bigkey");
    assert_eq!(ck.items[0].kind, "key");
    let dk = ck.items[0].detail.as_deref().unwrap();
    assert_eq!(dk.chars().count(), 256);
    assert!(dk.ends_with("..."));
}
