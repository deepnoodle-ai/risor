//! The three counts a host may lower (`03-host.md` 3.6.1 item 7,
//! `05-types.md` 20.9, F5 2.6): chain length, union variants and map
//! merges. The suite's cases are in `suite/core-check/check-host-caps.json`;
//! these test the API around them.

use crate::{json_text, parse, CompileOptions, Env, Error, Expected, Limits, NoVars, Phase, Pos};

fn with(f: impl FnOnce(&mut Limits)) -> Limits {
    let mut l = Limits {
        check_deadline: None,
        ..Limits::default()
    };
    f(&mut l);
    l
}

fn env(l: Limits) -> Env {
    Env::builder()
        .var("u", r#"{k: "a"} | {k: "b"} | {k: "c"}"#)
        .var("m", "map<int>")
        .limits(l)
        .build()
        .unwrap()
}

/// The one diagnostic of a failed check: its code and message.
fn check_fails(env: &Env, src: &str) -> (&'static str, String) {
    let e: Error = env
        .check(&parse(src).unwrap(), &Expected::None)
        .err()
        .unwrap_or_else(|| panic!("{src}: the check passed"));
    assert_eq!(e.phase, Phase::Check);
    assert_eq!(e.diagnostics.len(), 1, "{src}: {:?}", e.diagnostics);
    (e.first().code, e.first().message.clone())
}

#[test]
fn the_defaults_are_the_most() {
    let l = Limits::default();
    assert_eq!((l.chain, l.variants, l.merges), (256, 256, 32));
    assert_eq!(
        (Limits::MAX_CHAIN, Limits::MAX_VARIANTS, Limits::MAX_MERGES),
        (256, 256, 32)
    );
    assert_eq!(Env::default().limits().chain, 256);
}

/// `03-host.md` 3.3.4: a chain length or variant limit outside 1 to 256,
/// or a merge limit outside 0 to 32, is `bad-limit`, phase `declare`.
#[test]
fn out_of_range_counts_are_bad_limit() {
    let bad = [
        with(|l| l.chain = 0),
        with(|l| l.chain = 257),
        with(|l| l.variants = 0),
        with(|l| l.variants = 257),
        with(|l| l.variants = u32::MAX),
        with(|l| l.merges = 33),
    ];
    for l in bad {
        let e = Env::builder().limits(l).build().err().expect("refused");
        assert_eq!(e.phase, Phase::Declare);
        assert_eq!(e.first().code, "bad-limit", "{l:?}");
    }
    let good = [
        with(|l| l.chain = 1),
        with(|l| l.chain = 256),
        with(|l| l.variants = 1),
        with(|l| l.variants = 256),
        with(|l| l.merges = 0),
        with(|l| l.merges = 32),
    ];
    for l in good {
        assert!(Env::builder().limits(l).build().is_ok(), "{l:?}");
    }
    // A child's own limits are tested too.
    let parent = Env::default();
    let e = parent.with().limits(with(|l| l.merges = 40)).build();
    assert_eq!(e.err().unwrap().first().code, "bad-limit");
}

/// A lower chain length is the check's; a compile without the check is
/// held to the parse's 256 (3.6.1 item 7).
#[test]
fn a_lower_chain_length_is_the_checks() {
    let e = env(with(|l| l.chain = 2));
    assert_eq!(
        check_fails(&e, "1 + 2 + 3 + 4"),
        ("check-limit", "this chain has more than 2 links".into())
    );
    assert!(e
        .check(&parse("1 + 2 + 3").unwrap(), &Expected::None)
        .is_ok());
    let unchecked = CompileOptions {
        check: false,
        ..CompileOptions::default()
    };
    let p = e
        .compile(&parse("1 + 2 + 3 + 4").unwrap(), unchecked)
        .unwrap();
    assert_eq!(json_text(&p.run(&NoVars).unwrap()).unwrap(), "10");
    // A compile with the check fails as the check does.
    let err = e
        .compile(&parse("1 + 2 + 3 + 4").unwrap(), CompileOptions::default())
        .err()
        .unwrap();
    assert_eq!(err.first().code, "check-limit");
}

#[test]
fn a_lower_merge_limit() {
    let e = env(with(|l| l.merges = 1));
    assert_eq!(
        check_fails(&e, "{...m, ...m}"),
        (
            "check-limit",
            "this map literal has more than 1 spreads and computed keys".into()
        )
    );
    let unchecked = CompileOptions {
        check: false,
        ..CompileOptions::default()
    };
    assert!(e
        .compile(&parse("{...m, ...m}").unwrap(), unchecked)
        .is_ok());
}

/// A lower variant limit holds for program types only: a variable's
/// declared type is held to 256.
#[test]
fn a_lower_variant_limit_holds_for_program_types() {
    let e = env(with(|l| l.variants = 2));
    let ok = e.check(&parse("u").unwrap(), &Expected::None).unwrap();
    assert_eq!(ok.ty.to_string(), r#"{k: "a"} | {k: "b"} | {k: "c"}"#);
    assert_eq!(
        check_fails(&e, r#"u as {k: "a"} | {k: "b"} | {k: "c"}"#),
        (
            "check-limit",
            "the union here has more than 2 variants".into()
        )
    );
    // A host may declare a union past the program's limit, never past 256.
    let wide = (0..257)
        .map(|i| format!("{{k: \"v{i}\"}}"))
        .collect::<Vec<_>>()
        .join(" | ");
    let refused = Env::builder()
        .var("w", &wide)
        .limits(with(|l| l.variants = 2))
        .build();
    assert_eq!(refused.err().unwrap().first().code, "bad-type");
}

/// A child keeps its parent's counts unless it gives its own.
#[test]
fn a_child_keeps_its_parents_counts() {
    let parent = env(with(|l| {
        l.chain = 3;
        l.variants = 4;
        l.merges = 5;
    }));
    let child = parent.with().build().unwrap();
    let l = child.limits();
    assert_eq!((l.chain, l.variants, l.merges), (3, 4, 5));
}

/// Completion and hover read the defaults (`05-types.md` 20.9 item 6): a
/// chain past a lower limit still completes.
#[test]
fn completion_reads_the_defaults() {
    let e = Env::builder()
        .var("r", "{a: {a: {a: int}}}")
        .limits(with(|l| l.chain = 1))
        .build()
        .unwrap();
    let text = "r.a.a.";
    let c = e.complete(text, Pos { line: 1, column: 7 }, &Expected::None);
    assert!(c.items.iter().any(|i| i.label == "a"), "{:?}", c.items);
}

/// A template's program is checked as any program is: the parts' chains
/// count, and a template of text alone has none.
#[test]
fn a_template_is_held_to_a_lower_chain_length() {
    use crate::{parse_template, TemplateMode};
    let e = env(with(|l| l.chain = 1));
    let t = parse_template("total: ${{ 1 + 2 + 3 }}").unwrap();
    let r = e.check(&t.program(TemplateMode::String), &Expected::None);
    assert_eq!(r.err().unwrap().first().code, "check-limit");
    let t = parse_template("plain text").unwrap();
    assert!(e
        .check(&t.program(TemplateMode::String), &Expected::None)
        .is_ok());
}
