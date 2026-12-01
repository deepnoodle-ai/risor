//! The check deadline's default (`05-types.md` 20.8 items 1 and 6,
//! `03-host.md` 3.6.1): one second in an environment that gives none, read
//! by every call that checks. The clock is made late (`clock::late`), so
//! each test is the same on a fast machine and a slow one.

use crate::check::clock::late;
use crate::{
    load_value, parse, parse_template, CompileOptions, Data, Env, Expected, Limits, LoadOptions,
    Pos, TemplateMode,
};
use std::collections::BTreeMap;
use std::time::Duration;

const SOURCE: &str = "const total = [1, 2].map(x => x + 1);\nlen(total)";

fn env(limits: Option<Limits>) -> Env {
    let mut b = Env::builder().var("n", "int");
    if let Some(l) = limits {
        b = b.limits(l);
    }
    b.build().unwrap()
}

fn with_deadline(d: Option<Duration>) -> Env {
    env(Some(Limits {
        check_deadline: d,
        ..Limits::default()
    }))
}

/// The check of `SOURCE` when the clock reads `by` past its start: `None`
/// when it passes, or the template of its `check-limit`, which must be the
/// one diagnostic, with no span (20.8 item 4).
fn after(env: &Env, by: Duration) -> Option<&'static str> {
    let _late = late(by);
    let r = env.check(&parse(SOURCE).unwrap(), &Expected::None);
    let e = r.err()?;
    assert_eq!(e.diagnostics.len(), 1, "{:?}", e.diagnostics);
    let d = &e.diagnostics[0];
    assert_eq!(d.code, "check-limit");
    assert!(d.span.is_none());
    Some(match d.message.as_str() {
        "the check passed its deadline" => "deadline",
        m => panic!("another check-limit: {m}"),
    })
}

const MS: fn(u64) -> Duration = Duration::from_millis;

/// An environment that gives no check deadline has one of one second.
#[test]
fn the_default_is_one_second() {
    let second = Some(Duration::from_secs(1));
    for e in [Env::default(), env(None), env(Some(Limits::default()))] {
        assert_eq!(e.limits().check_deadline, second);
        assert_eq!(after(&e, MS(0)), None);
        assert_eq!(after(&e, MS(500)), None);
        assert_eq!(after(&e, MS(1_001)), Some("deadline"));
    }
}

/// A host sets another duration, sets zero, or turns it off.
#[test]
fn a_set_deadline_zero_and_off() {
    let five = with_deadline(Some(Duration::from_secs(5)));
    assert_eq!(after(&five, MS(1_001)), None);
    assert_eq!(after(&five, MS(5_001)), Some("deadline"));
    let short = with_deadline(Some(MS(10)));
    assert_eq!(after(&short, MS(11)), Some("deadline"));
    // 20.8 item 5: zero fails every check at its first test.
    let zero = with_deadline(Some(Duration::ZERO));
    assert_eq!(after(&zero, MS(0)), Some("deadline"));
    let off = with_deadline(None);
    assert_eq!(after(&off, Duration::from_secs(3_600)), None);
}

/// A child keeps its parent's check deadline unless it gives limits.
#[test]
fn a_child_keeps_its_parents_deadline() {
    for parent_deadline in [Some(Duration::from_secs(5)), None] {
        let parent = with_deadline(parent_deadline);
        let child = parent.with().var("m", "int").build().unwrap();
        assert_eq!(child.limits().check_deadline, parent_deadline);
        assert_eq!(after(&child, MS(1_001)), None);
        let grandchild = child.with().build().unwrap();
        assert_eq!(grandchild.limits().check_deadline, parent_deadline);
    }
    let parent = with_deadline(None);
    let child = parent
        .with()
        .limits(Limits {
            check_deadline: Some(MS(100)),
            ..parent.limits()
        })
        .build()
        .unwrap();
    assert_eq!(after(&child, MS(101)), Some("deadline"));
    assert_eq!(after(&parent, MS(101)), None);
    // A child that gives limits from the defaults has the default.
    let child = parent.with().limits(Limits::default()).build().unwrap();
    assert_eq!(after(&child, MS(1_001)), Some("deadline"));
}

/// 20.8 item 6: compile, a template's check, a load, completion and hover
/// read the default too; completion and hover give their empty result.
#[test]
fn every_call_that_checks_reads_the_default() {
    let e = env(None);
    let x = parse(SOURCE).unwrap();
    for (by, refused) in [(MS(500), false), (MS(1_001), true)] {
        let _late = late(by);
        let r = e.compile(&x, CompileOptions::default());
        assert_eq!(r.is_err(), refused, "compile at {by:?}");
        let opts = CompileOptions::default();
        assert_eq!(
            e.check_with(&x, &opts).is_err(),
            refused,
            "check_with at {by:?}"
        );
        let t = parse_template("total: ${{ n + 1 }}").unwrap();
        let r = e.check(&t.program(TemplateMode::String), &Expected::None);
        assert_eq!(r.is_err(), refused, "a template at {by:?}");
        let vars: BTreeMap<String, Data> = [("n".to_string(), Data::Int(2))].into();
        let r = load_value(&e, "{a: n}", &vars, LoadOptions::default());
        match &r {
            Ok(_) => assert!(!refused, "load at {by:?}"),
            Err(l) => {
                assert!(refused, "load at {by:?}: {l}");
                assert_eq!(l.diagnostics[0].code, "check-limit");
            }
        }
        let at = Pos { line: 1, column: 2 };
        let c = e.complete("n", at, &Expected::None);
        assert_eq!(c.items.is_empty(), refused, "completion at {by:?}");
        let h = e.hover("n", Pos { line: 1, column: 1 }, &Expected::None);
        assert_eq!(h.is_none(), refused, "hover at {by:?}");
    }
}

/// 20.8 item 5: a runner of cases turns the check deadline off in every
/// environment it builds, so a case does not depend on the machine.
#[test]
fn a_runner_of_cases_turns_it_off() {
    let text = r#"[{"name": "a sum", "source": "n + 1", "env": "{n: int}",
        "vars": {"n": 1}, "expect": {"type": "int", "value": 2}}]"#;
    let file = crate::testing::from_text(text, false, &Env::default()).unwrap();
    let _late = late(Duration::from_secs(3_600));
    for case in file.cases() {
        assert_eq!(
            crate::testing::run_case(case),
            crate::testing::Verdict::Pass
        );
        let env = crate::testing::case_env(case).unwrap();
        assert_eq!(env.limits().check_deadline, None);
    }
    let v = crate::testing::program::program_value("{cases: []}").unwrap();
    assert!(matches!(v, crate::json::Json::Obj(_)));
}
