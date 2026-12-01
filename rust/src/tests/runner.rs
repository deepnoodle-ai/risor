//! The case-file runner: validation (`03-host.md` 3.10.10) and verdicts.

use crate::json;
use crate::testing::{load_doc, run_case, Verdict};
use std::path::Path;

fn verdicts(text: &str) -> Result<Vec<Verdict>, String> {
    let doc = json::parse(text)?;
    let cases = load_doc(&doc, Path::new("."))?;
    Ok(cases.iter().map(run_case).collect())
}

fn invalid(text: &str) {
    assert!(verdicts(text).is_err(), "should be invalid: {text}");
}

/// The example file of 3.10.12.
const EXAMPLE: &str = r#"{
  "env": "{order: {total: float, coupon: string | null}, d: int}",
  "functions": {
    "rate": {"type": "(code: string) => float !",
             "calls": [{"args": ["SAVE10"], "result": 0.1},
                       {"error": "unknown coupon"}]}
  },
  "returns": "float",
  "cases": [
    {"name": "a known coupon gives its rate",
     "source": "order.total * (1 - rate(order.coupon ?? \"none\"))",
     "vars": {"order": {"total": 200, "coupon": "SAVE10"}, "d": 1},
     "expect": {"type": "float", "value": 180}},
    {"name": "an unknown coupon fails the run with the stub's text",
     "source": "order.total * (1 - rate(order.coupon ?? \"none\"))",
     "vars": {"order": {"total": 200, "coupon": "NOPE"}, "d": 1},
     "expect": {"phase": "run",
                "diagnostics": [{"code": "function-error", "class": "host",
                                 "message": "unknown coupon"}]}},
    {"name": "a caught error is charged for its value and its message",
     "source": "try { 1 / d } catch (err) { err.message }",
     "returns": "float | string",
     "vars": {"d": 0},
     "expect": {"type": "float | string",
                "value": "the divisor of / is zero",
                "steps": 3, "allocated": 10}},
    {"name": "a misspelled field is a check error",
     "source": "order.totl * 2",
     "expect": {"phase": "check",
                "diagnostics": [{"code": "no-field", "span": [1, 7, 1, 11]}]}},
    {"name": "a reserved word cannot be bound",
     "source": "const match = 1; match",
     "returns": "int",
     "expect": {"phase": "parse",
                "diagnostics": [{"code": "reserved-word",
                                 "span": [1, 7, 1, 12]}]}}
  ]
}"#;

#[test]
fn the_example_of_3_10_12() {
    let v = verdicts(EXAMPLE).unwrap();
    assert_eq!(v.len(), 5);
    // With the checker every case of the example is judged.
    assert_eq!(v, vec![Verdict::Pass; 5]);
}

#[test]
fn parse_verdicts() {
    let v = verdicts(
        r#"[
        {"name": "a", "source": "1 +", "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token", "span": [1, 4, 1, 4]}]}},
        {"name": "b", "source": "1 +", "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token", "span": [1, 1, 1, 2]}]}},
        {"name": "c", "source": "1 + 2", "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token"}]}},
        {"name": "d", "source": "1 +", "expect": {}},
        {"name": "e", "source": "1 + 2", "expect": {}},
        {"name": "f", "source": "1 + 2", "expect": {"value": 3}},
        {"name": "g", "source": "1 +", "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token"}]}, "skip": "not now"},
        {"name": "h", "source": "1 +", "expect": {"phase": "run", "diagnostics": [{"code": "wrong-kind"}]}}
    ]"#,
    )
    .unwrap();
    assert_eq!(v[0], Verdict::Pass);
    assert!(matches!(&v[1], Verdict::Fail(d) if d[0].name == "diagnostics"));
    assert!(matches!(&v[2], Verdict::Fail(d) if d[0].name == "outcome"));
    assert!(matches!(&v[3], Verdict::Fail(d) if d[0].name == "outcome"));
    assert_eq!(v[4], Verdict::Pass);
    assert_eq!(v[5], Verdict::Pass);
    assert!(matches!(v[6], Verdict::Skip(_)));
    assert!(matches!(&v[7], Verdict::Fail(d) if d[0].name == "outcome"));
}

#[test]
fn source_from_a_file_and_the_header_rule() {
    let v = verdicts(
        r#"{"source": "1 +", "cases": [
        {"name": "a", "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token"}]}},
        {"name": "b", "source": "2", "expect": {}},
        {"name": "c", "precondition": false, "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token"}]}}
    ]}"#,
    )
    .unwrap();
    assert_eq!(v, vec![Verdict::Pass, Verdict::Pass, Verdict::Pass]);
    let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests");
    let doc = json::parse(r#"[{"name": "a", "file": "data/program.risor", "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token", "span": [2, 3, 2, 4]}]}}]"#).unwrap();
    let cases = load_doc(&doc, &dir).unwrap();
    assert_eq!(run_case(&cases[0]), Verdict::Pass);
    let doc = json::parse(r#"[{"name": "a", "file": "data/none.risor", "expect": {}}]"#).unwrap();
    assert!(load_doc(&doc, &dir).is_err());
}

#[test]
fn a_declare_failure_of_the_grammar() {
    let v = verdicts(
        r#"[
        {"name": "a", "env": "{x: number}", "source": "1", "expect": {}},
        {"name": "b", "functions": {"f": "(g: (x: int) => int) => int"}, "source": "1", "expect": {}},
        {"name": "c", "returns": "condition", "source": "1", "expect": {}},
        {"name": "d", "reject": ["bogus"], "source": "1", "expect": {}}
    ]"#,
    )
    .unwrap();
    assert!(matches!(&v[0], Verdict::Fail(d) if d[0].found.contains("bad-type")));
    assert!(matches!(&v[1], Verdict::Fail(d) if d[0].found.contains("bad-signature")));
    assert_eq!(v[2], Verdict::Pass);
    assert!(matches!(&v[3], Verdict::Fail(d) if d[0].found.contains("bad-class")));
}

#[test]
fn invalid_files() {
    let ok_case = r#""name": "a", "source": "1", "expect": {}"#;
    // Sanity: the base case is valid.
    assert!(verdicts(&format!("[{{{ok_case}}}]")).is_ok());
    // F16 11.8: a header's `docs` holds strings, even where a case
    // replaces it; a key must name a declaration of the case.
    let f = r#""functions": {"f": "() => int"}"#;
    assert!(verdicts(&format!(
        r#"{{{f}, "docs": {{"f": "F."}}, "cases": [{{{ok_case}}}]}}"#
    ))
    .is_ok());
    invalid(&format!(
        r#"{{{f}, "docs": {{"f": 1}}, "cases": [{{{ok_case}, "docs": {{"f": "F."}}}}]}}"#
    ));
    invalid(&format!(r#"[{{{ok_case}, {f}, "docs": {{"g": "G."}}}}]"#));
    invalid(&format!(
        r#"[{{"name": "a", "format": "1", {f}, "docs": {{"f": "F."}}, "expect": {{}}}}]"#
    ));
    invalid("[");
    invalid("5");
    invalid(r#"{"source": "1"}"#);
    invalid(&format!(r#"[{{{ok_case}, "name": "b"}}]"#));
    invalid(&format!(r#"[{{{ok_case}, "bogus": 1}}]"#));
    invalid(&format!(r#"{{"name": "x", "cases": [{{{ok_case}}}]}}"#));
    invalid(&format!(r#"{{"skip": "x", "cases": [{{{ok_case}}}]}}"#));
    invalid(&format!(r#"[{{{ok_case}}}, {{{ok_case}}}]"#));
    invalid(r#"[{"source": "1", "expect": {}}]"#);
    invalid(r#"[{"name": "a", "source": "1"}]"#);
    invalid(r#"[{"name": "a", "expect": {}}]"#);
    invalid(r#"[{"name": "a", "source": "1", "file": "x", "expect": {}}]"#);
    invalid(r#"[{"name": "a", "source": 1, "expect": {}}]"#);
    invalid(r#"[{"name": "a", "source": "1", "vars": {"x": 1}, "expect": {}}]"#);
    invalid(r#"[{"name": "a", "source": "1", "env": "{y: int}", "vars": {"x": 1}, "expect": {}}]"#);
    invalid(
        r#"[{"name": "a", "source": "1", "functions": {"f": {"type": "() => int", "calls": [{"result": 1, "error": "e"}]}}, "expect": {}}]"#,
    );
    invalid(
        r#"[{"name": "a", "source": "1", "functions": {"f": {"type": "() => int", "calls": [{}]}}, "expect": {}}]"#,
    );
    invalid(r#"[{"name": "a", "source": "1", "functions": {"f": {"calls": []}}, "expect": {}}]"#);
    invalid(
        r#"[{"name": "a", "source": "1", "functions": {"f": {"type": "() => int", "bogus": 1}}, "expect": {}}]"#,
    );
    invalid(
        r#"[{"name": "a", "source": "1", "expect": {"phase": "run", "value": 1, "diagnostics": [{"code": "x"}]}}]"#,
    );
    invalid(
        r#"[{"name": "a", "source": "1", "expect": {"phase": "parse", "steps": 1, "diagnostics": [{"code": "x"}]}}]"#,
    );
    invalid(
        r#"[{"name": "a", "source": "1", "expect": {"phase": "run", "steps": 1, "diagnostics": [{"code": "steps-exceeded"}]}}]"#,
    );
    invalid(r#"[{"name": "a", "source": "1", "expect": {"phase": "run", "diagnostics": []}}]"#);
    invalid(
        r#"[{"name": "a", "source": "1", "expect": {"phase": "run", "diagnostics": [{"code": "Bad"}]}}]"#,
    );
    invalid(
        r#"[{"name": "a", "source": "1", "expect": {"phase": "run", "diagnostics": [{"code": "x", "span": [1, 0, 1, 2]}]}}]"#,
    );
    invalid(
        r#"[{"name": "a", "source": "1", "expect": {"phase": "run", "diagnostics": [{"code": "x", "bogus": 1}]}}]"#,
    );
    invalid(r#"[{"name": "a", "source": "1", "expect": {"value": 1e400}}]"#);
    invalid(r#"[{"name": "a", "source": "1", "expect": {"diagnostics": []}}]"#);
    invalid(r#"[{"name": "a", "source": "1", "limits": {"depth": 0}, "expect": {}}]"#);
    invalid(r#"[{"name": "a", "source": "1", "limits": {"steps": 1.5}, "expect": {}}]"#);
    invalid(r#"[{"name": "a", "source": "1", "limits": {"time": 1}, "expect": {}}]"#);
    invalid(r#"[{"name": "a", "source": "1", "version": "3", "expect": {}}]"#);
    invalid(
        r#"[{"name": "a", "source": "1", "methods": {"time.add": "() => int"}, "expect": {}}]"#,
    );
    invalid(r#"[{"name": "a", "source": "1", "precondition": "no", "expect": {}}]"#);
    invalid(
        r#"[{"name": "a", "source": "1", "expect": {"sites": [{"class": "range", "span": [1, 1, 1, 2]}]}}]"#,
    );
}

/// `03-host.md` 3.10.3: the case field `check`, and the files it makes invalid.
#[test]
fn the_check_field() {
    let v = verdicts(
        r#"[{"name": "a", "check": false, "env": "{a: any}", "vars": {"a": 1},
             "source": "(a < 2) < 3",
             "expect": {"phase": "run", "diagnostics": [{"code": "wrong-kind", "class": "dynamic"}]}}]"#,
    )
    .unwrap();
    assert_eq!(v, vec![Verdict::Pass]);
    // Checked, the same program is a check failure.
    let v = verdicts(
        r#"[{"name": "a", "env": "{a: any}", "vars": {"a": 1}, "source": "(a < 2) < 3",
             "expect": {"phase": "run", "diagnostics": [{"code": "wrong-kind"}]}}]"#,
    )
    .unwrap();
    assert!(matches!(&v[0], Verdict::Fail(d) if d[0].name == "outcome"));
    invalid(r#"[{"name": "a", "check": false, "source": "1", "expect": {"type": "int"}}]"#);
    invalid(r#"[{"name": "a", "check": false, "source": "1", "expect": {"sites": []}}]"#);
    invalid(
        r#"[{"name": "a", "check": false, "source": "1", "expect": {"phase": "check", "diagnostics": [{"code": "kind"}]}}]"#,
    );
    invalid(r#"[{"name": "a", "check": "no", "source": "1", "expect": {}}]"#);
    assert!(verdicts(r#"{"check": false, "cases": [{"name": "a", "source": "1", "expect": {"phase": "check", "diagnostics": [{"code": "duplicate-key"}]}}]}"#).is_ok());
}

/// `f09-testing.md` 4.3: in update mode a skipped case keeps `skip` and is
/// not written, also a format, completion or hover case with no `expect`.
/// Such a case with no `skip` differs in `outcome`.
#[test]
fn update_keeps_a_skipped_tool_case() {
    let text = r#"[
  {"name": "a", "format": "1+2", "skip": "not now"},
  {"name": "b", "complete": "le‸", "skip": "not now"},
  {"name": "c", "hover": "len‸([1])", "skip": "not now"},
  {"name": "d", "format": "1+2"}
]"#;
    let cases = crate::testing::load_doc_lax(&json::parse(text).unwrap(), Path::new(".")).unwrap();
    let (results, new) = crate::testing::update::update_text(text, &cases);
    for (name, v) in &results[..3] {
        assert_eq!(v, &Verdict::Skip("not now".into()), "{name}");
    }
    assert!(matches!(&results[3].1, Verdict::Fail(d) if d[0].name == "outcome"));
    assert_eq!(new, None);
}

/// The static codes by the directory of a case file (`03-host.md` 3.10.13):
/// `untagged-union` and `check-limit` in `suite/conversion/`, `suite/unions/`
/// and `suite/entry-points/` (F4 6.1 item 4, F5 11.2 item 3), and
/// `name-clash` only in `suite/entry-points/` (F16 3.1 item 11).
#[test]
fn static_codes_by_directory() {
    use crate::testing::case::{is_static, Statics};
    let load = |dir: &str, text: &str| load_doc(&json::parse(text).unwrap(), Path::new(dir));
    for (dir, want) in [
        ("suite/core-run", Statics::Core),
        ("suite/conversion", Statics::ProgramTypes),
        ("suite/unions", Statics::ProgramTypes),
        ("suite/entry-points", Statics::EntryPoints),
        ("suite/recursion", Statics::Recursion),
    ] {
        assert_eq!(Statics::of_dir(Path::new(dir)), want, "{dir}");
    }
    for (code, core, types, entry, rec) in [
        ("arity", true, true, true, true),
        ("untagged-union", false, true, true, true),
        ("check-limit", false, true, true, true),
        ("name-clash", false, false, true, true),
        ("circular-type", false, false, false, true),
        ("arg-mismatch", false, false, false, true),
        ("kind", false, false, false, false),
    ] {
        assert_eq!(is_static(code, Statics::Core), core, "{code}");
        assert_eq!(is_static(code, Statics::ProgramTypes), types, "{code}");
        assert_eq!(is_static(code, Statics::EntryPoints), entry, "{code}");
        assert_eq!(is_static(code, Statics::Recursion), rec, "{code}");
    }

    // Validation, 3.10.10 item 17: a case with "check": false expects
    // static codes only.
    let unchecked = |code: &str| {
        format!(
            r#"[{{"name": "a", "check": false, "source": "1", "expect": {{"phase": "check", "diagnostics": [{{"code": "{code}"}}]}}}}]"#
        )
    };
    for dir in ["suite/conversion", "suite/unions", "suite/entry-points"] {
        assert!(load(dir, &unchecked("untagged-union")).is_ok(), "{dir}");
    }
    assert!(load("suite/core-run", &unchecked("untagged-union")).is_err());
    assert!(load("suite/entry-points", &unchecked("name-clash")).is_ok());
    assert!(load("suite/conversion", &unchecked("name-clash")).is_err());
    assert!(load("suite/unions", &unchecked("name-clash")).is_err());

    // Classification, 3.10.8: a case that expects a code that is not
    // static needs the checker, so a runner with none skips it.
    let clash = r#"[{"name": "a", "types": [{"name": "Order", "type": "{id: string}"}],
        "source": "type Order = int; 1",
        "expect": {"phase": "check", "diagnostics": [{"code": "name-clash", "span": [1, 6, 1, 11]}]}}]"#;
    let entry = load("suite/entry-points", clash).unwrap();
    assert_eq!(crate::testing::run_case_unchecked(&entry[0]), Verdict::Pass);
    assert_eq!(run_case(&entry[0]), Verdict::Pass);
    let conversion = load("suite/conversion", clash).unwrap();
    assert!(matches!(
        crate::testing::run_case_unchecked(&conversion[0]),
        Verdict::Skip(_)
    ));
    assert_eq!(run_case(&conversion[0]), Verdict::Pass);
}

#[test]
fn truthiness_only_case_does_not_expand_shared_dag() {
    // 30 levels of shared [prev, prev] would expand to 2^30 elements if converted to JSON/owned.
    let mut src = String::from("const a0 = [1]; ");
    for i in 1..=30 {
        src.push_str(&format!("const a{i} = [a{}, a{}]; ", i - 1, i - 1));
    }
    src.push_str("a30");
    let text = format!(
        r#"[{{"name": "dag truthy", "source": {}, "expect": {{"truthy": true}}}}]"#,
        json::to_text(&json::Json::Str(src))
    );
    let v = verdicts(&text).unwrap();
    assert_eq!(v, vec![Verdict::Pass]);
}

#[test]
fn update_mode_preserves_expect_entries() {
    let text = r#"[
  {"name": "entries mismatch", "source": "/** Add one. */\nexport const f = (/** Input. */ x: int) => x + 1;", "expect": {"entries": [{"name": "f", "doc": "Wrong", "params": [{"name": "x", "type": "int", "doc": "Wrong", "optional": false}], "result": "string"}]}},
  {"name": "no entries field", "source": "export const f = () => 1;", "expect": {"type": "int"}}
]"#;
    let cases = crate::testing::load_doc_lax(&json::parse(text).unwrap(), Path::new(".")).unwrap();
    let (results, new) = crate::testing::update::update_text(text, &cases);
    assert_eq!(results[0].1, Verdict::Updated);
    assert_eq!(results[1].1, Verdict::Updated);
    let updated = new.expect("update_text should produce updated JSON");
    assert!(
        updated.contains(r#""result":"int""#) || updated.contains(r#""result": "int""#),
        "updated expect should preserve entries with rewritten result: {updated}"
    );
    assert!(
        updated.contains("Add one."),
        "updated expect should rewrite doc: {updated}"
    );
    // Re-running the updated file must pass while still checking entries.
    let v = verdicts(&updated).unwrap();
    assert_eq!(v, vec![Verdict::Pass, Verdict::Pass]);
    // Second case did not ask for `entries`, so its rewritten expect must omit `entries`.
    let parsed = json::parse(&updated).unwrap();
    let arr = parsed.as_arr().unwrap();
    assert!(arr[0].get("expect").unwrap().get("entries").is_some());
    assert!(arr[1].get("expect").unwrap().get("entries").is_none());
}

#[test]
fn program_value_on_resultless_program_reports_no_result() {
    let err = crate::testing::program::program_value("export const f = () => 1;").unwrap_err();
    assert!(
        err.contains("no-result"),
        "expected no-result diagnostic, got: {err}"
    );
    assert!(
        !err.contains("internal-error"),
        "must not hit internal-error: {err}"
    );
}

#[test]
fn entry_span_null_allowed_only_for_run_phase() {
    invalid(
        r#"[{"name": "declare null span", "source": "export const f = (x: int) => x;", "entry": "missing",
             "expect": {"phase": "declare", "diagnostics": [{"code": "bad-name", "span": null}]}}]"#,
    );
    invalid(
        r#"[{"name": "check null span", "source": "export const f = (x: int) => x;", "entry": "f", "entryReturns": {"f": "string"},
             "expect": {"phase": "check", "diagnostics": [{"code": "result-mismatch", "span": null}]}}]"#,
    );
    let v = verdicts(
        r#"[{"name": "run null span", "source": "export const f = (x: int) => x;", "entry": "f", "args": ["bad"],
             "expect": {"phase": "run", "diagnostics": [{"code": "not-conforming", "span": null, "path": [0]}]}}]"#,
    )
    .unwrap();
    assert_eq!(v, vec![Verdict::Pass]);
}

#[test]
fn load_conformance_applies_to_entry_results() {
    // Entry f returns "x", which fails load conformance against returns: "int".
    let failing = r#"[{"name": "entry load fail", "source": "export const f = () => \"x\"; 1", "entry": "f", "load": true, "returns": "int",
        "expect": {"value": "x"}}]"#;
    let v = verdicts(failing).unwrap();
    assert!(matches!(&v[0], Verdict::Fail(d) if d[0].name == "outcome"));

    let expected_err = r#"[{"name": "entry load diag", "source": "export const f = () => \"x\"; 1", "entry": "f", "load": true, "returns": "int",
        "expect": {"phase": "run", "diagnostics": [{"code": "not-conforming", "span": null, "path": []}], "steps": 1, "allocated": 0}}]"#;
    let v = verdicts(expected_err).unwrap();
    assert_eq!(v, vec![Verdict::Pass]);

    // Outcome line also reports the load conformance failure with preserved usage.
    let cases = load_doc(&json::parse(expected_err).unwrap(), Path::new(".")).unwrap();
    let line = crate::testing::outcome_line(&cases[0]);
    assert!(
        line.contains(r#""code":"not-conforming""#) && line.contains(r#""steps":1"#),
        "{line}"
    );

    // Update mode captures the load conformance failure on entry results too.
    let (results, new) = crate::testing::update::update_text(
        failing,
        &crate::testing::load_doc_lax(&json::parse(failing).unwrap(), Path::new(".")).unwrap(),
    );
    assert_eq!(results[0].1, Verdict::Updated);
    let updated = new.unwrap();
    assert!(updated.contains("not-conforming"), "{updated}");
}

#[test]
fn expect_value_does_not_match_nested_bad_num_to_null() {
    use crate::host::Data;
    use std::collections::BTreeMap;

    let text =
        r#"[{"name": "badnum", "env": "{xs: any}", "source": "xs", "expect": {"value": [null]}}]"#;
    let cases = load_doc(&json::parse(text).unwrap(), Path::new(".")).unwrap();
    let mut vars = BTreeMap::new();
    vars.insert("xs".to_string(), Data::List(vec![Data::Float(f64::NAN)]));
    let v = crate::testing::run::run_case_ctx(
        &cases[0],
        crate::testing::run::Ctx {
            base: None,
            vars: Some(&vars),
        },
    );
    assert!(
        matches!(&v, Verdict::Fail(ds) if ds.iter().any(|d| d.name == "value")),
        "nested BadNum must not match expect.value [null], got: {v:?}"
    );
}

/// F6 11.2 items 6 and 7: the case field `jsonLimit` and the result field
/// `jsonFails`, and the files they make invalid.
#[test]
fn json_limit_and_json_fails() {
    let v = verdicts(
        r#"{"jsonLimit": 0, "cases": [
        {"name": "weight 63", "source": "\"a\".repeat(61)", "expect": {"jsonFails": "allocation-exceeded"}},
        {"name": "weight 64", "source": "\"a\".repeat(62)", "expect": {"jsonFails": "allocation-exceeded"}},
        {"name": "the case's own limit", "source": "\"a\".repeat(62)", "jsonLimit": 1, "expect": {"json": "\"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\""}},
        {"name": "another code", "source": "\"a\".repeat(62)", "expect": {"jsonFails": "wrong-kind"}},
        {"name": "depth", "source": "[[1]]", "expect": {"jsonFails": "depth-exceeded"}}
    ]}"#,
    )
    .unwrap();
    assert!(
        matches!(&v[0], Verdict::Fail(d) if d[0].name == "json" && d[0].found.starts_with(r#""\"aaa"#))
    );
    assert_eq!(v[1], Verdict::Pass);
    assert_eq!(v[2], Verdict::Pass);
    assert!(
        matches!(&v[3], Verdict::Fail(d) if d[0].expected == "\"wrong-kind\"" && d[0].found == "\"allocation-exceeded\"")
    );
    assert!(matches!(&v[4], Verdict::Fail(d) if d[0].name == "json"));
    for bad in [
        r#"[{"name": "a", "source": "1", "jsonLimit": -1, "expect": {"json": "1"}}]"#,
        r#"[{"name": "a", "source": "1", "jsonLimit": 1.5, "expect": {"json": "1"}}]"#,
        r#"[{"name": "a", "source": "1", "jsonLimit": "1", "expect": {"json": "1"}}]"#,
        r#"{"jsonLimit": -1, "cases": [{"name": "a", "source": "1", "expect": {"json": "1"}}]}"#,
        r#"[{"name": "a", "source": "1", "expect": {"jsonFails": "steps-exceeded"}}]"#,
        r#"[{"name": "a", "source": "1", "expect": {"jsonFails": "allocation-exceeded", "json": "1"}}]"#,
        r#"[{"name": "a", "source": "1", "expect": {"jsonFails": "allocation-exceeded", "value": 1}}]"#,
        r#"[{"name": "a", "source": "1", "expect": {"phase": "run", "diagnostics": [{"code": "x"}], "jsonFails": "wrong-kind"}}]"#,
    ] {
        invalid(bad);
    }
}

/// F6 11.2 item 8 and `suite/README.md` item 4: a value too large to write is
/// given to the JSON text function and to nothing else. A report and an
/// outcome line do not write it, and its case is judged at once.
#[test]
fn a_value_too_large_to_write_is_not_walked() {
    let mut src = String::from("const a0 = [1, 2];");
    for i in 1..=30 {
        src.push_str(&format!(" const a{i} = [a{}, a{}];", i - 1, i - 1));
    }
    src.push_str(" a30");
    let text = |expect: &str| {
        format!(r#"[{{"name": "shared", "source": "{src}", "jsonLimit": 10, "expect": {expect}}}]"#)
    };
    let t = std::time::Instant::now();
    let pass = text(r#"{"jsonFails": "allocation-exceeded"}"#);
    assert_eq!(verdicts(&pass).unwrap(), vec![Verdict::Pass]);
    // A case that expects another value, or a failure, reports the value as
    // too large to write.
    let v = verdicts(&text(r#"{"value": 1}"#)).unwrap();
    assert!(
        matches!(&v[0], Verdict::Fail(d) if d[0].found == "a value too large to write"),
        "{v:?}"
    );
    let v = verdicts(&text(r#"{"phase": "run", "diagnostics": [{"code": "x"}]}"#)).unwrap();
    assert!(
        matches!(&v[0], Verdict::Fail(d) if d[0].found.contains(r#""large":true"#)
            && !d[0].found.contains(r#""value""#)),
        "{v:?}"
    );
    // The outcome line has `large` and no value.
    let cases = load_doc(&json::parse(&pass).unwrap(), Path::new(".")).unwrap();
    let line = crate::testing::outcome_line(&cases[0]);
    assert!(
        line.contains(r#""phase":null,"large":true,"steps":"#),
        "{line}"
    );
    assert!(!line.contains(r#""value""#), "{line}");
    assert!(t.elapsed() < std::time::Duration::from_secs(10));
}

/// Review of PR #761, finding 4: an unmatched stub argument is measured with
/// the case's `jsonLimit`, not the default.
#[test]
fn an_unmatched_argument_has_the_cases_text_limit() {
    let text = |limit: u32| {
        format!(
            r#"[{{"name": "x", "source": "f(\"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\")",
               "jsonLimit": {limit},
               "functions": {{"f": {{"type": "(s: string) => int", "calls": [{{"args": ["b"], "result": 1}}]}}}},
               "expect": {{"value": 1}}}}]"#
        )
    };
    let found = |limit| match verdicts(&text(limit)).unwrap().remove(0) {
        Verdict::Fail(ds) => ds
            .into_iter()
            .find(|d| d.name == "functions")
            .map(|d| d.found)
            .unwrap(),
        v => panic!("{v:?}"),
    };
    assert_eq!(found(0), "no row of f matches [a value too large to write]");
    assert_eq!(
        found(1),
        format!("no row of f matches [\"{}\"]", "a".repeat(62))
    );
}

/// Finding 5 (`f09-testing.md` 4.3): update mode does not write `jsonFails`
/// beside `value`; without `value` it writes it.
#[test]
fn update_mode_does_not_write_json_fails_beside_value() {
    let case = |expect: &str| {
        format!(
            r#"[{{"name": "x", "source": "[tok]", "env": "{{tok: Token}}", "opaque": ["Token"],
               "vars": {{"tok": {{"$opaque": {{"type": "Token", "id": 1}}}}}},
               "expect": {expect}}}]"#
        )
    };
    let update = |text: &str| {
        crate::testing::update::update_text(
            text,
            &crate::testing::load_doc_lax(&json::parse(text).unwrap(), Path::new(".")).unwrap(),
        )
    };
    let both = case(r#"{"value": [1], "json": "[1]"}"#);
    let (results, new) = update(&both);
    assert!(matches!(&results[0].1, Verdict::Fail(_)), "{results:?}");
    assert!(new.is_none());
    let json_only = case(r#"{"json": "[1]"}"#);
    let (results, new) = update(&json_only);
    assert_eq!(results[0].1, Verdict::Updated);
    assert!(
        new.unwrap()
            .contains(r#""expect": {"jsonFails":"wrong-kind"}"#),
        "{results:?}"
    );
}
