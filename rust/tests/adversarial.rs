//! Adversarial regression tests for limits, the host boundary, nested runs with
//! `remaining()`, host data conformance, and editor tools (issue #704).

use risor::{
    conform, conform_all, format, json_text, list_type, load_value, parse, parse_template,
    CompileOptions, Data, Env, Error, Expected, HostList, HostMap, Limits, LoadOptions, NoVars,
    Phase, Pos, RunOptions, TemplateMode, Type, View, STEP_CHECK,
};
use std::collections::BTreeMap;
use std::sync::{
    atomic::{AtomicBool, Ordering},
    Arc,
};
use std::time::{Duration, Instant};

fn err_code<T>(res: Result<T, Error>) -> &'static str {
    res.err().expect("expected error").first().code
}

#[test]
fn limits_exponential_and_oom_before_charge() {
    let env = Env::builder()
        .groups(&["time", "json", "base64", "math"])
        .var("s", "string")
        .var("xs", "any[]")
        .build()
        .unwrap();

    let empty: BTreeMap<String, Data> = BTreeMap::new();
    let p_repeat = env
        .compile(
            &parse(r#""a".repeat(1000000000000000)"#).unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    assert_eq!(err_code(p_repeat.run(&empty)), "steps-exceeded");

    let p_range = env
        .compile(
            &parse("range(1000000000000000)").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    assert_eq!(err_code(p_range.run(&empty)), "steps-exceeded");

    let p_pow = env
        .compile(&parse("2 ** 10000").unwrap(), CompileOptions::default())
        .unwrap();
    assert_eq!(err_code(p_pow.run(&empty)), "number-range");

    // OOM-before-charge: flatMap must charge k steps and 1 + k units before flattening.
    let tiny = env
        .with()
        .limits(Limits {
            steps: Some(10_000_000),
            allocation: Some(200),
            ..Limits::default()
        })
        .build()
        .unwrap();
    let p_flat = tiny
        .compile(
            &parse("xs.flatMap(_ => xs)").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let mut vars = BTreeMap::new();
    vars.insert("s".into(), Data::Str(String::new()));
    vars.insert("xs".into(), Data::List(vec![Data::Int(1); 2_000]));
    let t0 = Instant::now();
    assert_eq!(err_code(p_flat.run(&vars)), "allocation-exceeded");
    assert!(
        t0.elapsed() < Duration::from_secs(2),
        "flatMap took {:?}",
        t0.elapsed()
    );

    // OOM-before-charge: json.parse, padStart, and list.map with tiny allocation limit.
    let tiny2 = env
        .with()
        .limits(Limits {
            steps: Some(10_000_000),
            allocation: Some(5),
            ..Limits::default()
        })
        .build()
        .unwrap();
    let p_json = tiny2
        .compile(&parse("json.parse(s)").unwrap(), CompileOptions::default())
        .unwrap();
    let mut jvars = BTreeMap::new();
    jvars.insert(
        "s".into(),
        Data::Str(format!("[{}]", vec!["1"; 50_000].join(","))),
    );
    jvars.insert("xs".into(), Data::List(vec![]));
    assert_eq!(err_code(p_json.run(&jvars)), "allocation-exceeded");

    let p_pad = tiny2
        .compile(
            &parse(r#""x".padStart(100000, s)"#).unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let mut pvars = BTreeMap::new();
    pvars.insert("s".into(), Data::Str("a".repeat(100_000)));
    pvars.insert("xs".into(), Data::List(vec![]));
    assert_eq!(err_code(p_pad.run(&pvars)), "allocation-exceeded");

    // json.parse with many duplicate keys deduplicates in place during build
    // and keeps the last value with allocation charged only for distinct keys.
    let dup_json = format!("{{{}\"a\":42}}", "\"a\":0,".repeat(20_000));
    let mut dvars = BTreeMap::new();
    dvars.insert("s".into(), Data::Str(dup_json));
    dvars.insert("xs".into(), Data::List(vec![]));
    let p_dup = env
        .compile(&parse("json.parse(s)").unwrap(), CompileOptions::default())
        .unwrap();
    let (dup_res, dup_usage) = p_dup.measure(&dvars);
    assert_eq!(
        dup_res.unwrap().to_data().unwrap(),
        Data::Map(BTreeMap::from([("a".into(), Data::Float(42.0))]))
    );
    assert_eq!(dup_usage.allocated, 3);

    // flatMap with a HostList reporting len == usize::MAX (or two lists whose
    // lengths overflow usize) fails cleanly with allocation-exceeded without
    // wrapping 1 + k or panicking in Vec::with_capacity.
    struct HugeList(usize);
    impl HostList for HugeList {
        fn len(&self) -> usize {
            self.0
        }
        fn get(&self, _index: usize) -> Option<View<'_>> {
            None
        }
    }
    struct HugeVars<'a> {
        huge: &'a HugeList,
    }
    impl risor::Vars for HugeVars<'_> {
        fn get(&self, name: &str) -> Option<View<'_>> {
            match name {
                "xs" => Some(View::List(self.huge)),
                _ => None,
            }
        }
    }
    let no_steps = Env::builder()
        .var("xs", "any[]")
        .limits(Limits {
            steps: None,
            allocation: Some(10),
            ..Limits::default()
        })
        .build()
        .unwrap();
    let p_one = no_steps
        .compile(
            &parse("[1].flatMap(_ => xs)").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let huge_max = HugeList(usize::MAX);
    assert_eq!(
        err_code(p_one.run(&HugeVars { huge: &huge_max })),
        "allocation-exceeded"
    );
    let p_two = no_steps
        .compile(
            &parse("[1, 2].flatMap(_ => xs)").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let huge_half = HugeList(usize::MAX / 2 + 1);
    assert_eq!(
        err_code(p_two.run(&HugeVars { huge: &huge_half })),
        "allocation-exceeded"
    );
}

#[test]
fn time_duration_is_linear_on_many_terms_with_long_fraction() {
    let env = Env::builder()
        .groups(&["time"])
        .var("s", "string")
        .build()
        .unwrap();
    let p = env
        .compile(
            &parse("time.duration(s)").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let mut vars = BTreeMap::new();
    vars.insert(
        "s".into(),
        Data::Str(format!("0.{}1s{}", "0".repeat(10_000), "1s".repeat(10_000))),
    );
    let t0 = Instant::now();
    let got = p.run(&vars).unwrap();
    assert_eq!(got.as_f64(), Some(10_000.0));
    assert!(
        t0.elapsed() < Duration::from_secs(2),
        "time.duration took {:?}",
        t0.elapsed()
    );

    // Huge fraction uses fixed-column scratch memory and charges 0 allocation units.
    let zero_alloc = env
        .with()
        .limits(Limits {
            steps: Some(1_000_000),
            allocation: Some(0),
            ..Limits::default()
        })
        .build()
        .unwrap();
    let p_zero = zero_alloc
        .compile(
            &parse("time.duration(s)").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let mut huge_frac = BTreeMap::new();
    huge_frac.insert(
        "s".into(),
        Data::Str(format!("1.{}5s", "0".repeat(200_000))),
    );
    let (res, usage) = p_zero.measure(&huge_frac);
    assert_eq!(res.unwrap().as_f64(), Some(1.0));
    assert_eq!(usage.allocated, 0);

    // Exact midpoint tiebreaking around 1 + 2^-53 (midpoint between 1.0 and 1.0 + 2^-52).
    let next_up = f64::from_bits(1.0f64.to_bits() + 1);
    let mid_exact = "1.00000000000000011102230246251565404236316680908203125";
    let below_mid = format!(
        "1.00000000000000011102230246251565404236316680908203124{}s",
        "9".repeat(1120 - 53)
    );
    let tiny = format!("0.{}1s", "0".repeat(1120));
    let eval_dur = |text: String| -> f64 {
        let mut m = BTreeMap::new();
        m.insert("s".into(), Data::Str(text));
        let v = p.run(&m).unwrap();
        v.as_f64()
            .unwrap_or_else(|| panic!("expected number, got {v:?}"))
    };
    assert_eq!(
        eval_dur(format!("{mid_exact}s0.{}1s", "0".repeat(200_000))),
        next_up
    );
    assert_eq!(eval_dur(format!("{below_mid}{}", tiny.repeat(9))), 1.0);
    assert_eq!(eval_dur(format!("{below_mid}{}", tiny.repeat(10))), 1.0);
    assert_eq!(eval_dur(format!("{below_mid}{}", tiny.repeat(11))), next_up);
    // Multi-window tiebreaker past column 2144.
    let nines_win = format!("0.{}{}s", "0".repeat(1120), "9".repeat(1024));
    let tiny2 = format!("0.{}1s", "0".repeat(2144));
    assert_eq!(
        eval_dur(format!("{below_mid}{nines_win}{}", tiny2.repeat(10))),
        1.0
    );
    assert_eq!(
        eval_dur(format!("{below_mid}{nines_win}{}", tiny2.repeat(11))),
        next_up
    );
}

fn count_data_nodes(d: &Data) -> usize {
    match d {
        Data::List(items) => 1 + items.iter().map(count_data_nodes).sum::<usize>(),
        Data::Map(entries) => 1 + entries.values().map(count_data_nodes).sum::<usize>(),
        _ => 1,
    }
}

#[test]
fn fail_with_shared_dag_is_bounded_inside_program_run() {
    let env = Env::builder()
        .var("xs", "any[]")
        .var("m", "map<any>")
        .build()
        .unwrap();
    let mut src = String::from("const a0 = [1, 1];\n");
    for i in 1..=30 {
        src.push_str(&format!("const a{i} = [a{}, a{}];\n", i - 1, i - 1));
    }
    src.push_str(r#"fail("boom", a30)"#);
    let p = env
        .compile(&parse(&src).unwrap(), CompileOptions::default())
        .unwrap();
    let mut empty: BTreeMap<String, Data> = BTreeMap::new();
    empty.insert("xs".into(), Data::List(vec![]));
    empty.insert("m".into(), Data::Map(BTreeMap::new()));
    let t0 = Instant::now();
    let err = p.run(&empty).expect_err("expected fail error");
    assert_eq!(err.first().code, "failed");
    assert!(
        t0.elapsed() < Duration::from_secs(2),
        "fail(DAG) took {:?}",
        t0.elapsed()
    );
    assert!(
        err.first().data.is_none(),
        "oversized fail(DAG) must drop data as a whole, got {:?}",
        err.first().data
    );

    // A container that fits within the 100,000-unit budget converts
    // completely without truncation.
    let p_big = env
        .compile(
            &parse(r#"fail("big", xs)"#).unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let mut fits_vars = BTreeMap::new();
    fits_vars.insert("xs".into(), Data::List(vec![Data::Int(1); 99_999]));
    fits_vars.insert("m".into(), Data::Map(BTreeMap::new()));
    let err_fits = p_big.run(&fits_vars).expect_err("expected fail error");
    match err_fits.first().data.as_deref() {
        Some(d @ Data::List(list)) => {
            assert_eq!(list.len(), 99_999);
            assert_eq!(list[0], Data::Float(1.0));
            assert_eq!(list[99_998], Data::Float(1.0));
            assert_eq!(count_data_nodes(d), 100_000);
        }
        other => panic!("expected complete 99,999-element Data::List, got {other:?}"),
    }

    // A container wider than the budget drops data as a whole (`None`) instead
    // of emitting >100,000 slots or collapsing to Data::Null.
    let mut over_vars = BTreeMap::new();
    over_vars.insert("xs".into(), Data::List(vec![Data::Int(1); 100_005]));
    over_vars.insert("m".into(), Data::Map(BTreeMap::new()));
    let err_over = p_big.run(&over_vars).expect_err("expected fail error");
    assert_eq!(err_over.first().code, "failed");
    assert!(err_over.first().data.is_none());

    // Shared wide-container DAG: 100 references to a 5,000-element list exceed
    // the budget and drop data as a whole rather than producing a half-Null list.
    let p_wide = env
        .compile(
            &parse(r#"const wide = range(5000); fail("wide", range(100).map(_ => wide))"#).unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let t_wide = Instant::now();
    let err_wide = p_wide.run(&empty).expect_err("expected fail error");
    assert!(t_wide.elapsed() < Duration::from_secs(2));
    assert!(err_wide.first().data.is_none());

    // Map with an expanding subtree drops data as a whole rather than
    // corrupting sibling fields to Data::Null.
    let mut map_src = String::from("const a0 = [1, 1];\n");
    for i in 1..=17 {
        map_src.push_str(&format!("const a{i} = [a{}, a{}];\n", i - 1, i - 1));
    }
    map_src.push_str(r#"fail("bigm", {a: a17, b: [1, 2]})"#);
    let p_map = env
        .compile(&parse(&map_src).unwrap(), CompileOptions::default())
        .unwrap();
    let err_map = p_map.run(&empty).expect_err("expected fail error");
    assert_eq!(err_map.first().code, "failed");
    assert!(err_map.first().data.is_none());

    // Oversized host map drops data as None without enumerating its keys.
    struct PanicKeysMap(usize);
    impl HostMap for PanicKeysMap {
        fn len(&self) -> usize {
            self.0
        }
        fn get(&self, _key: &str) -> Option<View<'_>> {
            None
        }
        fn keys(&self) -> Vec<&str> {
            panic!("oversized host map keys() should not be enumerated")
        }
    }
    struct BigMapVars<'a> {
        map: &'a PanicKeysMap,
    }
    impl risor::Vars for BigMapVars<'_> {
        fn get(&self, name: &str) -> Option<View<'_>> {
            match name {
                "m" => Some(View::Map(self.map)),
                _ => None,
            }
        }
    }
    let p_big_map = env
        .compile(
            &parse(r#"fail("bigm", m)"#).unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let big_map = PanicKeysMap(100_005);
    let err_big_map = p_big_map
        .run(&BigMapVars { map: &big_map })
        .expect_err("expected fail error");
    assert_eq!(err_big_map.first().code, "failed");
    assert!(err_big_map.first().data.is_none());
}

#[test]
fn source_size_nesting_checker_depth_and_deadline() {
    let env = Env::builder().var("a", "int").build().unwrap();
    let big = format!("1{}", " ".repeat(1_048_576));
    assert_eq!(err_code(parse(&big)), "source-too-large");
    assert_eq!(err_code(parse_template(&big)), "source-too-large");
    assert_eq!(err_code(format(&big)), "source-too-large");
    assert!(env
        .complete(&big, Pos { line: 1, column: 2 }, &Expected::default())
        .items
        .is_empty());
    assert!(env
        .hover(&big, Pos { line: 1, column: 2 }, &Expected::default())
        .is_none());

    assert_eq!(err_code(parse(&"(".repeat(500))), "nesting-exceeded");

    // 25-level DAG record type hits check-limit.
    let mut dag = String::from("const a0 = {x: 1, y: 1};\n");
    for i in 1..=25 {
        dag.push_str(&format!("const a{i} = {{x: a{}, y: a{}}};\n", i - 1, i - 1));
    }
    dag.push_str("a25");
    assert_eq!(
        err_code(env.compile(&parse(&dag).unwrap(), CompileOptions::default())),
        "check-limit"
    );

    // Depth limit across recursion and walk.
    let rec = Env::builder()
        .limits(Limits {
            depth: 20,
            ..Limits::default()
        })
        .build()
        .unwrap();
    let empty: BTreeMap<String, Data> = BTreeMap::new();
    let p_rec = rec
        .compile(
            &parse("const f = (n: int): int => n <= 0 ? 0 : f(n - 1); f(100)").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    assert_eq!(err_code(p_rec.run(&empty)), "depth-exceeded");
    let p_walk = rec
        .compile(
            &parse("walk(0, (n, d) => d < 50 ? [n + 1] : null)").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    assert_eq!(err_code(p_walk.run(&empty)), "depth-exceeded");

    // Deadline and cancellation in tight step loop.
    let dl = Env::builder()
        .limits(Limits {
            steps: None,
            allocation: None,
            deadline: Some(Duration::from_millis(25)),
            ..Limits::default()
        })
        .build()
        .unwrap();
    let p_loop = dl
        .compile(
            &parse("const xs = range(10000); xs.map(x => xs.map(y => x + y))").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let t0 = Instant::now();
    assert_eq!(err_code(p_loop.run(&empty)), "deadline-exceeded");
    assert!(t0.elapsed() < Duration::from_secs(2));

    let cancel = Arc::new(AtomicBool::new(true));
    let opts = RunOptions {
        cancel: Some(cancel),
    };
    assert_eq!(err_code(p_loop.run_with(&empty, opts)), "cancelled");
}

#[test]
fn host_boundary_conformance_and_nested_remaining() {
    let env = Env::builder().var("x", "any").build().unwrap();
    let p = env
        .compile(&parse("x").unwrap(), CompileOptions::default())
        .unwrap();
    for bad in [
        Data::Int(i64::MAX),
        Data::Float(f64::NAN),
        Data::Float(f64::INFINITY),
    ] {
        let mut vars = BTreeMap::new();
        vars.insert("x".into(), bad);
        assert_eq!(err_code(p.run(&vars)), "number-range");
    }
    let mut neg_zero = BTreeMap::new();
    neg_zero.insert("x".into(), Data::Float(-0.0));
    let v = p.run(&neg_zero).unwrap();
    assert!(matches!(v.as_f64(), Some(x) if x.to_bits() == 0.0f64.to_bits()));

    // ConformAll caps errors and enforces step limit.
    let big_bad = Data::List(vec![Data::Str("bad".into()); 10_000]);
    let val = risor::Value::from_data(&big_bad);
    let ds = conform_all(&val, &list_type(&Type::INT), 5);
    assert_eq!(ds.len(), 5);
    assert!(conform(&val, &list_type(&Type::INT)).is_err());

    // json_text enforces depth 200 on deeply nested lists.
    let mut deep = Data::Int(1);
    for _ in 0..210 {
        deep = Data::List(vec![deep]);
    }
    let deep_val = risor::Value::from_data(&deep);
    assert_eq!(err_code(json_text(&deep_val)), "depth-exceeded");

    // Nested run via remaining() cannot amplify steps even inside try/catch.
    let child_env = Env::builder().build().unwrap();
    let child_expr = parse("range(20).map(x => x + 1)").unwrap();
    let parent = Env::builder()
        .limits(Limits {
            steps: Some(100),
            allocation: Some(100),
            ..Limits::default()
        })
        .function("sub", "() => int !", move |call, _args| {
            let rem = call.remaining();
            let child = child_env
                .with()
                .limits(Limits {
                    steps: rem.steps,
                    allocation: rem.allocation,
                    ..Limits::default()
                })
                .build()
                .map_err(risor::HostError::from)?;
            let prog = child
                .compile(&child_expr, CompileOptions::default())
                .map_err(risor::HostError::from)?;
            let empty: BTreeMap<String, Data> = BTreeMap::new();
            let (res, usage) = prog.measure(&empty);
            let _ = call.charge(usage.steps);
            let _ = call.allocate(usage.allocated);
            if let Err(e) = res {
                match e.first().code {
                    "steps-exceeded" => {
                        let _ = call.charge(u64::MAX);
                    }
                    "allocation-exceeded" => {
                        let _ = call.allocate(u64::MAX);
                    }
                    _ => {}
                }
                return Err(risor::HostError::from(e));
            }
            Ok(Data::Int(1))
        })
        .build()
        .unwrap();
    let p_parent = parent
        .compile(
            &parse("try { range(10).map(_ => sub()) } catch { [] }").unwrap(),
            CompileOptions::default(),
        )
        .unwrap();
    let empty: BTreeMap<String, Data> = BTreeMap::new();
    assert_eq!(err_code(p_parent.run(&empty)), "steps-exceeded");
    let _ = Ordering::Relaxed;
}

#[test]
fn editor_tools_on_hostile_text() {
    let env = Env::builder()
        .var("a", "int")
        .var("s", "string")
        .build()
        .unwrap();
    let exp = Expected::default();
    let cases = [
        "(".repeat(5_000),
        "{".repeat(5_000),
        "[".repeat(5_000),
        "const a = ; ".repeat(5_000),
        "a + ".repeat(10_000),
        "if (1) { ".repeat(500),
        format!("\"\"\"\n{}", "a".repeat(20_000)),
        "/*\n".repeat(5_000),
        "const a = 1;\0\0\0a.".to_string(),
    ];
    for text in &cases {
        let t0 = Instant::now();
        let _ = env.complete(
            text,
            Pos {
                line: 1,
                column: (text.len() + 1) as u32,
            },
            &exp,
        );
        let _ = env.hover(text, Pos { line: 1, column: 2 }, &exp);
        let _ = format(text);
        assert!(
            t0.elapsed() < Duration::from_secs(2),
            "editor tools took {:?} on {:?}",
            t0.elapsed(),
            &text[..text.len().min(20)]
        );
    }
}

/// F12 3.3: a repaired program whose tree has a chain of more than 256
/// links (`01-language.md` 13.3) is not a program, so completion and hover
/// give their empty result there, and completion gives no fallback (3.5
/// item 1) either; one link fewer, they give theirs.
#[test]
fn completion_and_hover_past_the_limit_of_a_chain() {
    let env = Env::builder()
        .var("s", "string")
        .var("target", "string")
        .build()
        .unwrap();
    let exp = Expected::default();
    for (calls, empty) in [(255, false), (256, true)] {
        // The hole is the argument of the last call, after `(`: where the
        // repair fails, the fallback would list the names of the
        // environment.
        let text = format!("s{}.startsWith(ta", ".trim()".repeat(calls));
        let end = text.len() as u32 + 1;
        let c = env.complete(
            &text,
            Pos {
                line: 1,
                column: end,
            },
            &exp,
        );
        let labels: Vec<&str> = c.items.iter().map(|i| i.label.as_str()).collect();
        if empty {
            assert!(
                labels.is_empty(),
                "completion after {calls} calls: {labels:?}"
            );
        } else {
            assert_eq!(labels, ["target"], "completion after {calls} calls");
        }
        assert_eq!(
            (c.span.start.column, c.span.end.column),
            (end - 2, end),
            "the prefix span after {calls} calls"
        );
        // The hole after the last `.` is one step more.
        let text = format!("s{}.", ".trim()".repeat(calls));
        let at = Pos {
            line: 1,
            column: text.len() as u32 + 1,
        };
        let c = env.complete(&text, at, &exp);
        assert_eq!(c.items.is_empty(), empty, "completion after {calls} calls");
        // Hover over the word of the last call, one call more than before.
        let text = format!("s{}", ".trim()".repeat(calls + 1));
        let at = Pos {
            line: 1,
            column: text.len() as u32 - 4,
        };
        let h = env.hover(&text, at, &exp);
        assert_eq!(h.is_none(), empty, "hover after {calls} calls");
    }
}

/// A string the run made keeps its weight, a weight is found only where a
/// charge holds it, and a scan of host text stops once it passes the steps
/// that remain. Each program read 4 GB of text before: the weight of a
/// string of 1 MiB at each of 4,000 calls or elements.
#[test]
fn string_weights_are_kept_and_found_only_for_a_charge() {
    let env = Env::builder()
        .var("h", "string")
        .limits(Limits {
            steps: Some(40_000),
            allocation: Some(40_000),
            ..Limits::default()
        })
        .build()
        .unwrap();
    let mut vars = BTreeMap::new();
    vars.insert("h".into(), Data::Str("a".repeat(1 << 20)));
    let made = "const s = \"a\".repeat(1048576);";
    let lent = "const s = h;";
    let many = "const xs = range(4000).map(_ => s);";
    let cases = [
        // The run made `s`: its weight is kept, or not needed.
        (
            format!("{made} range(4000).map(_ => s.startsWith(\"b\"))[0]"),
            "false",
        ),
        (
            format!("{made} range(4000).map(_ => s.repeat(0))[0]"),
            "\"\"",
        ),
        (format!("{made} {many} xs.join(\"\")"), "steps-exceeded"),
        (format!("{made} {many} xs.sort()"), "steps-exceeded"),
        (
            format!("{made} {many} xs.groupBy(x => x)"),
            "steps-exceeded",
        ),
        (format!("{made} {many} `${{xs}}`"), "steps-exceeded"),
        // The host lent `s`: the scans stop past the steps that remain.
        (
            format!("{lent} range(4000).map(_ => s.endsWith(\"b\"))[0]"),
            "false",
        ),
        (format!("{lent} {many} xs.join(\"\")"), "steps-exceeded"),
        (format!("{lent} {many} xs.sort()"), "steps-exceeded"),
        (
            format!("{lent} {many} xs.groupBy(x => x)"),
            "steps-exceeded",
        ),
        (format!("{lent} {many} `${{xs}}`"), "steps-exceeded"),
    ];
    for (src, want) in &cases {
        let p = env
            .compile(&parse(src).unwrap(), CompileOptions::default())
            .unwrap();
        let t0 = Instant::now();
        let got = match p.run(&vars) {
            Ok(v) => format!("{v:?}"),
            Err(e) => e.first().code.to_string(),
        };
        let took = t0.elapsed();
        assert_eq!(&got, want, "{src}");
        assert!(took < Duration::from_secs(1), "{src} took {took:?}");
    }
}

// ---- the cost of a check (issue #752) ----------------------------------------
//
// No limit applies to a check, so its cost must follow the size of the
// source. Each program below took seconds, or gigabytes, to check before;
// the bound is far above what the check takes now.

/// Compiles `src` in an environment of the variables `vars` and returns how
/// long it took and the code of the first error, if any. Each test bounds
/// the time itself, far above the check deadline's default, so the check
/// deadline is off: on a slow machine the check is slow, not refused.
fn timed_check(vars: &[(&str, &str)], src: &str) -> (Duration, Option<&'static str>) {
    let mut b = Env::builder().limits(no_check_deadline());
    for (n, t) in vars {
        b = b.var(n, t);
    }
    let env = b.build().unwrap();
    let ast = parse(src).unwrap();
    let t0 = Instant::now();
    let res = env.compile(&ast, CompileOptions::default());
    (t0.elapsed(), res.err().map(|e| e.first().code))
}

/// The default limits with the check deadline off.
fn no_check_deadline() -> Limits {
    Limits {
        check_deadline: None,
        ..Limits::default()
    }
}

/// Asserts that `src` checks within `secs` seconds, with the error `want`.
fn assert_check_within(
    name: &str,
    vars: &[(&str, &str)],
    src: &str,
    want: Option<&str>,
    secs: u64,
) {
    let (took, got) = timed_check(vars, src);
    assert_eq!(got, want, "{name}");
    assert!(
        took < Duration::from_secs(secs),
        "{name}: the check took {took:?}"
    );
}

/// Asserts that `src` checks within 5 seconds, with the error `want`.
fn assert_check_fast(name: &str, vars: &[(&str, &str)], src: &str, want: Option<&str>) {
    assert_check_within(name, vars, src, want, 5);
}

/// `const a0 = {l: leaf, r: leaf}; const a1 = {l: a0, r: a0}; ...`: a record
/// type of 2^(n+1) leaves written in n + 1 lines, each level shared.
fn dag(name: &str, leaf: &str, n: usize) -> String {
    let mut s = format!("const {name}0 = {{l: {leaf}, r: {leaf}}}; ");
    for k in 1..=n {
        s.push_str(&format!(
            "const {name}{k} = {{l: {name}{p}, r: {name}{p}}}; ",
            p = k - 1
        ));
    }
    s
}

/// `type Un = {k: "a0", v: int} | ...; const u = x as Un; `
fn tagged_union(n: usize) -> String {
    let vs: Vec<String> = (0..n).map(|i| format!("{{k: \"a{i}\", v: int}}")).collect();
    format!("type Un = {}; const u = x as Un; ", vs.join(" | "))
}

fn joined(n: usize, sep: &str, f: impl Fn(usize) -> String) -> String {
    (0..n).map(f).collect::<Vec<_>>().join(sep)
}

/// The terms `f(0)` to `f(n - 1)` joined by `sep`, 250 to a chain: each
/// chain after the first is the last operand of the one before, in
/// parentheses. A chain has at most 256 links (`01-language.md` 13.3); an
/// operand starts a chain of its own, and the facts of the terms before it
/// are in force there, as they are along one chain.
fn nested(n: usize, sep: &str, f: impl Fn(usize) -> String) -> String {
    let per = 250;
    let mut s = String::new();
    let mut close = 0;
    for i in 0..n {
        if i > 0 {
            s.push_str(sep);
            if i % per == 0 {
                s.push('(');
                close += 1;
            }
        }
        s.push_str(&f(i));
    }
    s.push_str(&")".repeat(close));
    s
}

/// `const c0 = first SEP f(0) SEP ...; const c1 = c0 SEP ...; ` with 250
/// terms to a line, and the name of the last line: a chain of `n` terms
/// carried over `const` lines, as a chain has at most 256 links
/// (`01-language.md` 13.3).
fn carried(n: usize, first: &str, sep: &str, f: impl Fn(usize) -> String) -> (String, String) {
    let per = 250;
    let mut s = String::new();
    let mut prev = first.to_string();
    for (line, start) in (0..n).step_by(per).enumerate() {
        let terms = joined(per.min(n - start), sep, |i| f(start + i));
        s.push_str(&format!("const c{line} = {prev}{sep}{terms}; "));
        prev = format!("c{line}");
    }
    (s, prev)
}

/// An `if` of `n` tests, 250 to an `if`: each `if` after the first is the
/// result of a block with a `const` line, the `else` branch of the one
/// before, as a chain of conditionals has at most 256 links and a branch
/// with a `const` line ends it (`01-language.md` 13.3). The facts of the
/// tests before are in force in the block. `test(i)` and `body(i)` are the
/// test and the branch of test `i`; `last` is the final `else` branch.
fn else_ifs(
    n: usize,
    test: impl Fn(usize) -> String,
    body: impl Fn(usize) -> String,
    last: &str,
) -> String {
    let per = 250;
    let mut s = String::new();
    let mut close = 0;
    for i in 0..n {
        if i > 0 {
            if i % per == 0 {
                s.push_str(&format!(" else {{ const g{i} = 0; "));
                close += 1;
            } else {
                s.push_str(" else ");
            }
        }
        s.push_str(&format!("if ({}) {{ {} }}", test(i), body(i)));
    }
    s.push_str(&format!(" else {{ {last} }}"));
    s.push_str(&" }".repeat(close));
    s
}

/// `if (g0) { if (g1) { ... inner } else { other } } else { other }`: the
/// terms `f(0)` to `f(n - 1)` joined by `sep`, 250 to a test, each `if`
/// the `then` branch of the one before. The facts of every test before are
/// in force in a `then` branch, and each `if` opens one level (13.1), so
/// 16,000 terms are 64 levels.
fn nested_ifs(
    n: usize,
    sep: &str,
    f: impl Fn(usize) -> String,
    inner: &str,
    other: &str,
) -> String {
    let per = 250;
    let mut s = String::new();
    let mut groups = 0;
    for start in (0..n).step_by(per) {
        let g = joined(per.min(n - start), sep, |i| f(start + i));
        s.push_str(&format!("if ({g}) {{ "));
        groups += 1;
    }
    s.push_str(inner);
    s.push_str(&format!(" }} else {{ {other} }}").repeat(groups));
    s
}

/// `const l0 = f(0) SEP ...; const l1 = ...; 1`: the terms `f(0)` to
/// `f(n - 1)`, 250 to a line, each line a chain of its own.
fn lines_of(n: usize, sep: &str, f: impl Fn(usize) -> String) -> String {
    let per = 250;
    let mut s = String::new();
    for (line, start) in (0..n).step_by(per).enumerate() {
        let terms = joined(per.min(n - start), sep, |i| f(start + i));
        s.push_str(&format!("const l{line} = {terms};\n"));
    }
    s.push('1');
    s
}

/// Join, Fits and Equal of two shared record types: each computation keeps
/// what it found for a pair of records, so a record shared at many places is
/// looked at once. Before: 2 GB for `c ? a13 : b13` on 50 lines, and about
/// 7 GB for one of `try`, `match`, `??` or `&&`/`||` on 200 elements.
#[test]
fn check_cost_joins_of_shared_records() {
    let ab = format!("{}{}", dag("a", "1", 13), dag("b", "\"s\"", 13));
    let lines = joined(50, " ", |i| format!("const j{i} = c ? a13 : b13;"));
    assert_check_fast(
        "join_shared",
        &[("c", "bool")],
        &format!("{ab}{lines} 1"),
        None,
    );
    for (name, e) in [
        ("try", "try { a13 } catch { b13 }"),
        ("match", "match c { true => a13, false => b13 }"),
        ("coalesce", "(c ? a13 : null) ?? b13"),
        ("and_or", "c && a13 || b13"),
    ] {
        let src = format!("{ab}[{}]", joined(200, ", ", |_| e.to_string()));
        assert_check_fast(name, &[("c", "bool")], &src, None);
    }
    // A shared type tested against a named type of the same shape.
    let mut named = String::from("type A0 = {l: int, r: int}; ");
    for k in 1..=13 {
        named.push_str(&format!("type A{k} = {{l: A{p}, r: A{p}}}; ", p = k - 1));
    }
    named.push_str(&dag("a", "1", 13));
    let is = format!("{named}[{}]", joined(400, ", ", |_| "a13 is A13".into()));
    assert_check_fast("is_named", &[], &is, Some("always-truthy"));
}

/// A list of one shared type: the walks for `any` and opaque names, the
/// depth and the size each look at a shared record once. Before: 15 s for
/// 400 elements, and 3 s for a template of 1,600 parts.
#[test]
fn check_cost_list_of_a_shared_type() {
    let src = format!(
        "{}len([{}])",
        dag("a", "1", 14),
        joined(400, ", ", |_| "a14".into())
    );
    assert_check_fast("list_shared", &[], &src, None);
    let src = format!("{}`{}`", dag("a", "1", 13), "${a13}".repeat(1600));
    assert_check_fast("template_shared", &[], &src, None);
}

/// A diagnostic prints a type only as far as its cut at 64 code points.
/// Before: 2 GB for a type of 64 KB that is shared 4,096 times. The text of
/// a literal now counts in the size of a type (`05-types.md` 20.7): the
/// type of 64 KB shared 64 times has a size of 65,791, and shared 128 times
/// it passes the limit of 100,000.
#[test]
fn check_cost_a_diagnostic_prints_only_what_it_keeps() {
    let levels = |n: usize| {
        let mut s = format!("const a0 = {{l: \"{}\", r: 1}}; ", "x".repeat(65_536));
        for k in 1..=n {
            s.push_str(&format!("const a{k} = {{l: a{p}, r: a{p}}}; ", p = k - 1));
        }
        s
    };
    for (name, n, e, code) in [
        ("kind", 6, "a6 + 1", "kind"),
        ("list", 6, "[a6] + 1", "kind"),
        ("no_field", 6, "a6.zz", "no-field"),
        ("maybe_null", 6, "(c ? a6 : null).l", "maybe-null"),
        ("size", 12, "a12 + 1", "check-limit"),
    ] {
        let src = format!("{}{e}", levels(n));
        assert_check_fast(name, &[("c", "bool")], &src, Some(code));
    }
}

/// A literal set is shared between the types of successive nodes, not
/// copied at each. Before: 1.4 GB and 5 s for `??` on 8,000 terms, 2 GB for
/// `?:` on 8,000, 17 s for a list of 32,000 strings, and 16 GB for 16,000
/// tests of a literal union.
#[test]
fn check_cost_literal_sets() {
    // A chain has at most 256 links (`01-language.md` 13.3): the chains
    // are carried over `const` lines, or the tests nested in `if`s.
    let (lines, last) = carried(8000, "x", " ?? ", |i| format!("\"a{i}\""));
    let src = format!("{lines}{last}");
    assert_check_fast("coalesce_lits", &[("x", "\"q\" | null")], &src, None);
    let mut src = String::new();
    let mut prev = "\"z\"".to_string();
    for line in 0..64 {
        let terms = joined(250, "", |i| format!("c ? \"a{}\" : ", line * 250 + i));
        src.push_str(&format!("const t{line} = {terms}{prev}; "));
        prev = format!("t{line}");
    }
    src.push_str(&prev);
    assert_check_fast("ternary_lits", &[("c", "bool")], &src, None);
    let src = format!("[{}]", joined(32_000, ",", |i| format!("\"s{i}\"")));
    assert_check_fast("list_strs", &[], &src, None);
    let union = joined(16_000, " | ", |i| format!("\"a{i}\""));
    let src = nested_ifs(16_000, " && ", |i| format!("x != \"a{i}\""), "x", "x");
    assert_check_fast("ne_and", &[("x", &union)], &src, None);
}

/// A read of a narrowed tagged union replays the facts about its path from
/// the nearest type it kept, and a narrowed union shares the variants it
/// keeps. Before: 17 s for `match u.k` over 200 variants, 5 s for `||` over
/// 150, 6 s for `?:` over 150, and 5 s for `is` joined by `||` on 1,000
/// terms.
#[test]
fn check_cost_narrowed_tagged_unions() {
    let un = tagged_union(200);
    let arms = joined(200, ", ", |i| format!("\"a{i}\" => u.v"));
    let src = format!("{un}match u.k {{{arms}}}");
    assert_check_fast("match_tag", &[("x", "any")], &src, None);
    let tests = joined(200, " || ", |i| format!("u.k == \"a{i}\""));
    let src = format!("{un}if ({tests}) {{ u }} else {{ u }}");
    assert_check_fast("or_tag", &[("x", "any")], &src, None);
    let src = format!(
        "{un}{}0",
        joined(200, "", |i| format!("u.k == \"a{i}\" ? u.v : "))
    );
    assert_check_fast("ternary_tag", &[("x", "any")], &src, None);
    let tests = nested(1000, " || ", |i| format!("v is {{tag: \"t{i}\"}}"));
    let src = format!("if ({tests}) {{ 1 }} else {{ 2 }}");
    assert_check_fast("or_is", &[("v", "any")], &src, None);
}

/// A chain over records, each of which adds a few keys, shares the fields
/// it keeps from step to step: a Join or a Merge with a record of few keys
/// puts them in the larger record's fields, which share the rest. Before:
/// 2.5 GB for `??`, `||` or `?:` over 4,000 records of distinct keys, 3 s
/// for a list of 4,000 of them, and 24 s for a literal of 16,000 spreads.
#[test]
fn check_cost_chains_of_records() {
    // A chain has at most 256 links (`01-language.md` 13.3), and a map
    // literal at most 32 spreads (`05-types.md` 20.9): the chains are
    // carried over `const` lines, and so are the spreads.
    let x = [("x", "{q: int} | null")];
    let (lines, last) = carried(4000, "x", " ?? ", |i| format!("{{a{i}: 1}}"));
    assert_check_fast("coalesce_recs", &x, &format!("{lines}{last}"), None);
    let (lines, last) = carried(4000, "x", " || ", |i| format!("{{a{i}: 1}}"));
    assert_check_fast("or_recs", &x, &format!("{lines}{last}"), None);
    let mut src = String::new();
    let mut prev = "{z: 1}".to_string();
    for line in 0..16 {
        let terms = joined(250, "", |i| format!("c ? {{a{}: 1}} : ", line * 250 + i));
        src.push_str(&format!("const t{line} = {terms}{prev}; "));
        prev = format!("t{line}");
    }
    src.push_str(&prev);
    assert_check_fast("ternary_recs", &[("c", "bool")], &src, None);
    let src = format!("[{}]", joined(16_000, ", ", |i| format!("{{a{i}: 1}}")));
    assert_check_fast("list_recs", &[], &src, None);
    // 16,000 spreads, 32 to a literal: each line spreads the line before
    // once and `m` 31 times.
    let mut src = String::from("const r0 = m; ");
    for line in 1..=500 {
        let base = (line - 1) * 32;
        let entries = joined(32, ", ", |i| {
            let from = if i == 0 {
                format!("r{}", line - 1)
            } else {
                "m".into()
            };
            format!("...{from}, a{}: 1", base + i)
        });
        src.push_str(&format!("const r{line} = {{{entries}}}; "));
    }
    src.push_str("r500");
    assert_check_fast("spread_keys", &[("m", "{q: int}")], &src, None);
}

/// A read of a long path walks the facts by path one key at a time; a read
/// under facts that changed only at their end finds the facts it shares by
/// their place, not by comparing them; a fact already held is found by its
/// hash; whether a fact of a test of a field is in force is a look at the
/// first such fact about the path, not a scan of every fact about it; and
/// `||` keeps a literal set with no empty string as it is. Before: over 30
/// s for a read of 50,000 steps under a fact about it, 1 s for 16,000
/// branches of `else if (x is ...)`, 7 s for `is` joined by `||` on 4,000
/// terms, and 1 s for `||` over 16,000 strings. The scan for a fact of a
/// field made each read of `x` in the branches cost the branches before it:
/// 6.8 s on CI, in a build without optimization, for the 16,000 branches,
/// and 12 s here for 24,000 that read `x` in their bodies (review of #766).
#[test]
fn check_cost_facts_by_path() {
    // A chain has at most 256 links (`01-language.md` 13.3): a path of 256
    // steps, read on 200 lines; the `if` chains in blocks, the `||` chain
    // nested in parentheses, and the `||` of strings carried over `const`
    // lines. The `||` of `is` is 1,000 terms: each operand in parentheses
    // reads the facts of the operands it holds again, so its cost grows as
    // the terms times the levels of parentheses.
    let path = ".x".repeat(256);
    let src = format!(
        "{}1",
        joined(200, "", |i| format!(
            "const r{i} = b{path} != null ? b{path} : null; "
        ))
    );
    assert_check_fast("member_same_fact", &[("b", "any")], &src, None);
    let src = else_ifs(
        16_000,
        |i| format!("x is \"a{i}\""),
        |i| i.to_string(),
        "-1",
    );
    assert_check_fast("elseif_islit", &[("x", "any")], &src, None);
    let src = else_ifs(
        16_000,
        |i| format!("x is \"a{i}\""),
        |_| "[x, x, x]".into(),
        "x",
    );
    assert_check_fast("elseif_islit_reads", &[("x", "any")], &src, None);
    let tests = nested(1000, " || ", |i| format!("v is {{tag: \"t{i}\"}}"));
    let src = format!("if ({tests}) {{ v.tag }} else {{ null }}");
    assert_check_fast("or_is_read", &[("v", "any")], &src, None);
    let (lines, last) = carried(16_000, "x", " || ", |i| format!("\"a{i}\""));
    let src = format!("{lines}{last}");
    assert_check_fast(
        "or_lits",
        &[("x", "\"q\" | null")],
        &src,
        Some("always-truthy"),
    );
}

/// A union narrowed one variant at a time takes the flat of the variants it
/// keeps at once, its tag's literal set made by removing strings from the
/// union's, and finds which variants a test of the tag holds by their
/// literal sets. Before: 2 s each for `match`, `else if`, `&&` and `||` over
/// 2,000 variants, and 30 s for `match` over 1,000 variants of distinct
/// fields. A union has at most 256 variants (F5 2.6 item 3) and a chain at
/// most 256 links (`01-language.md` 13.3): each construct is over 256
/// variants, written on 8 lines, or 4 for the variants of distinct fields,
/// whose flat has a field for each.
#[test]
fn check_cost_tagged_unions_narrowed_one_at_a_time() {
    let x = [("x", "any")];
    let n = 256;
    let lines = |n: usize, line: &dyn Fn(usize) -> String| -> String {
        (0..n)
            .map(|k| format!("const m{k} = {};\n", line(k)))
            .collect::<String>()
            + "m0"
    };
    let on_lines = |line: &dyn Fn(usize) -> String| lines(8, line);
    let un = tagged_union(n);
    let arms = joined(n, ", ", |i| format!("\"a{i}\" => u.v"));
    let src = on_lines(&|_| format!("match u.k {{{arms}}}"));
    assert_check_fast("match_tag", &x, &format!("{un}{src}"), None);
    let src = on_lines(&|_| {
        format!(
            "if (u.k == \"a0\") {{ u.v }}{} else {{ u.v }}",
            joined(n - 2, "", |i| format!(
                " else if (u.k == \"a{}\") {{ u.v }}",
                i + 1
            ))
        )
    });
    assert_check_fast("elseif_tag", &x, &format!("{un}{src}"), None);
    let src = on_lines(&|_| {
        format!(
            "{} && u.v == 1",
            joined(n - 1, " && ", |i| format!("u.k != \"a{i}\""))
        )
    });
    assert_check_fast("neq_tag_and", &x, &format!("{un}{src}"), None);
    let tests = joined(n - 1, " || ", |i| format!("u.k == \"a{i}\""));
    let src = on_lines(&|_| format!("if ({tests}) {{ u.v }} else {{ u.v }}"));
    assert_check_fast("or_tag", &x, &format!("{un}{src}"), None);
    let vs = joined(n, " | ", |i| format!("{{k: \"a{i}\", v{i}: int}}"));
    let arms = joined(n, ", ", |i| format!("\"a{i}\" => u.v{i}"));
    let src = lines(4, &|_| format!("match u.k {{{arms}}}"));
    let src = format!("type Un = {vs}; const u = x as Un; {src}");
    assert_check_fast("match_tag_fields", &x, &src, None);
}

/// The facts of a spine of `&&`, `||` or `??` are carried from step to step,
/// not gathered again at each, and a test for a fact looks at the facts
/// about its path alone. Before: 23 s for `!= null` joined by `&&` on 32,000
/// terms, about 20 s for `== null` joined by `||`, 6 s for 8,000 tests each
/// followed by a read.
#[test]
fn check_cost_facts_on_a_spine() {
    // A chain has at most 256 links (`01-language.md` 13.3): each spine is
    // 250 terms on a line of its own, or the facts are carried into the
    // `then` branches of nested `if`s, 250 terms to a test.
    let m = [("m", "any")];
    let src = lines_of(16_000, "&&", |i| format!("m.a{i}!=null"));
    assert_check_fast("notnull_and", &m, &src, None);
    let src = lines_of(16_000, "||", |i| format!("m.a{i}==null"));
    assert_check_fast("null_or", &m, &src, None);
    let src = nested_ifs(16_000, "&&", |i| format!("m.a{i}!=null"), "1", "2");
    assert_check_fast("if_and", &m, &src, None);
    let read = |i: usize| {
        if i.is_multiple_of(2) {
            format!("m.a{}!=null", i / 2)
        } else {
            format!("m.a{}.b", i / 2)
        }
    };
    let src = nested_ifs(16_000, "&&", read, "1", "2");
    assert_check_fast("notnull_read", &m, &src, None);
    let src = lines_of(16_000, "&&", read);
    assert_check_fast("notnull_read_lines", &m, &src, None);
}

/// Shapes the review of #766 found to be quadratic or worse, each now near
/// linear. Before, in a release build: a map literal of 16,000 keys fitted
/// to `map<int>` or to a record type, 1.3 s, and with a spread before each
/// key, 7.4 s; 4,000 spreads of `any` with keys fitted to `map<int>`, 1.2
/// s, and 8,000 with no expected type, 2.7 s; 32,000 rejected `index` sites,
/// 3.7 s; 2,000 tests `a is T` of a record of 20,000 fields whose first key
/// T rules out, 0.6 s; `||` of two sides of 12,000 conforms facts each,
/// 1.7 s; and reads under two histories of facts in alternation, 240 and 240
/// long, 1.1 s. A debug build, which the tests use, is ten times slower or
/// more: each passed 5 s there. Since a map literal has at most 32 spreads
/// and a chain at most 256 links (`05-types.md` 20.9, `01-language.md`
/// 13.3), the spreads are 32 to a literal and the long chains are nested.
#[test]
fn check_cost_found_in_the_review_of_766() {
    let check = |name: &str, env: Env, src: &str, expected: &str, want: Option<&str>| {
        let ast = parse(src).unwrap();
        let expected = if expected.is_empty() {
            Expected::None
        } else {
            Expected::text(expected)
        };
        let t0 = Instant::now();
        let res = env.compile(
            &ast,
            CompileOptions {
                expected,
                ..CompileOptions::default()
            },
        );
        let took = t0.elapsed();
        assert_eq!(res.err().map(|e| e.first().code), want, "{name}");
        assert!(
            took < Duration::from_secs(5),
            "{name}: the check took {took:?}"
        );
    };
    let env = |vars: &[(&str, &str)]| {
        let mut b = Env::builder().limits(no_check_deadline());
        for (n, t) in vars {
            b = b.var(n, t);
        }
        b.build().unwrap()
    };
    let n = 16_000;
    let written = format!("{{{}}}", joined(n, ", ", |i| format!("a{i}: \"x\"")));
    let bad = Some("result-mismatch");
    check("fit_written", env(&[]), &written, "map<int>", bad);
    let required = format!("{{{}}}", joined(n, ", ", |i| format!("a{i}: int")));
    check("fit_required", env(&[]), &written, &required, bad);
    // A map literal has at most 32 spreads (`05-types.md` 20.9): 32 of
    // them among the 16,000 keys.
    let spread = format!(
        "{{{}}}",
        joined(n, ", ", |i| if i % 500 == 0 {
            format!("...m, a{i}: \"x\"")
        } else {
            format!("a{i}: \"x\"")
        })
    );
    check(
        "fit_spread",
        env(&[("m", "{q: string}")]),
        &spread,
        "map<int>",
        bad,
    );
    let any = format!(
        "{{{}}}",
        joined(4000, ", ", |i| if i % 125 == 0 {
            format!("...y, a{i}: \"x\"")
        } else {
            format!("a{i}: \"x\"")
        })
    );
    check(
        "fit_spread_any",
        env(&[("y", "any")]),
        &any,
        "map<int>",
        bad,
    );
    let any = format!(
        "{{{}}}",
        joined(8000, ", ", |i| if i % 250 == 0 {
            format!("...y, a{i}: 1")
        } else {
            format!("a{i}: 1")
        })
    );
    check("spread_any", env(&[("y", "any")]), &any, "", None);
    // 8,000 spreads of `any`, 32 to a literal: each line spreads the line
    // before once and `y` 31 times.
    let mut lines = String::from("const r0 = y; ");
    for line in 1..=250 {
        let entries = joined(32, ", ", |i| {
            let from = if i == 0 {
                format!("r{}", line - 1)
            } else {
                "y".into()
            };
            format!("...{from}, a{}: 1", (line - 1) * 32 + i)
        });
        lines.push_str(&format!("const r{line} = {{{entries}}}; "));
    }
    lines.push_str("r250");
    check("spread_any_lines", env(&[("y", "any")]), &lines, "", None);
    let sites = format!("[{}]", joined(32_000, ", ", |_| "xs[0]".into()));
    let rejecting = Env::builder()
        .limits(no_check_deadline())
        .var("xs", "int[]")
        .reject(&["constant-condition", "index"])
        .build()
        .unwrap();
    check("rejected_sites", rejecting, &sites, "", Some("may-fail"));
    let wide = format!("{{{}}}", joined(20_000, ", ", |i| format!("k{i}: int")));
    let is = format!(
        "type Tt = {{k0: string, ...}}; [{}]",
        joined(8000, ", ", |_| "a is Tt".into())
    );
    check(
        "is_disjoint",
        env(&[("a", &wide)]),
        &is,
        "",
        Some("always-falsy"),
    );
    // Each side is 3,000 tests in parentheses: an operand in parentheses
    // reads the facts of the operands it holds again, so its cost grows as
    // the tests times the levels of parentheses.
    let side = nested(3000, " && ", |i| format!("m.a{i} is int"));
    let or = format!("if (({side}) || ({side})) {{ 1 }} else {{ 2 }}");
    check("or_conforms", env(&[("m", "any")]), &or, "", None);
    // A union of 256 variants (F5 2.6 item 3) narrowed by 240 tests, then
    // read under two histories of four more facts each, in alternation,
    // 240 times.
    let k = 240;
    let un = tagged_union(256);
    let prefix = joined(k, " && ", |i| format!("u.k != \"a{i}\""));
    let elems = joined(k, ", ", |i| {
        let at = k + 8 * (i % 2);
        format!(
            "{} && u.v",
            joined(4, " && ", |j| format!("u.k != \"a{}\"", at + j))
        )
    });
    let alt = format!("{un}{prefix} && [{elems}] != null");
    check("facts_in_alternation", env(&[("x", "any")]), &alt, "", None);
}

/// The union of 256 variants of the corpus of issue #767: the tag `k`, and
/// `v` of one of four types in turn.
fn varied_union() -> String {
    let vt = ["int", "string", "{w: int}", "int[]"];
    let vs = joined(256, " | ", |i| format!("{{k: \"a{i}\", v: {}}}", vt[i % 4]));
    format!("type Un = {vs}; const u = x as Un; ")
}

/// The shapes of issue #767, each now near linear. Before, in a release
/// build: 0.26 s and 615 MB for 8 lines of 255 tests `s is "..."` of a union
/// of 4,001 literals (6 s and 12 GB for 170 lines); 1.3 s to 4.8 s for 64
/// to 199 lines of a `match`, an `else if` chain, `||` or `is` over a union
/// of 256 variants; and over a second for programs that a union of more
/// than 256 variants or a map literal of more than 32 merges now refuses.
/// Each takes about a fifth of a second or less in a build without
/// optimization, and took seconds there before; the bound is 3 s.
#[test]
fn check_cost_of_the_corpus_of_767() {
    // 15 lines of 255 tests of a literal union, each narrowing it by one.
    let lits = joined(4001, " | ", |i| format!("\"a{i}\""));
    let src = (0..15)
        .map(|k| {
            let tests = joined(255, "", |i| {
                let n = k * 255 + i;
                format!("s is \"a{n}\" ? {n} : ")
            });
            format!("const m{k} = {tests}-1;\n")
        })
        .collect::<String>()
        + "m0";
    assert_check_within("lit_is", &[("s", &lits)], &src, None, 3);
    // Each construct over the union of 256 variants, on 8 lines.
    let un = varied_union();
    let x = [("x", "any")];
    let on_lines = |e: &str| -> String {
        (0..8)
            .map(|k| format!("const m{k} = {e};\n"))
            .collect::<String>()
            + "m0"
    };
    let arms = joined(255, ", ", |i| format!("\"a{i}\" => u.v"));
    let src = on_lines(&format!("match u.k {{{arms}, _ => u.v}}"));
    assert_check_within("u256_match", &x, &format!("{un}{src}"), None, 3);
    let src = on_lines(&format!(
        "if (u.k == \"a0\") {{ u.v }}{} else {{ u.v }}",
        joined(254, "", |i| format!(
            " else if (u.k == \"a{}\") {{ u.v }}",
            i + 1
        ))
    ));
    assert_check_within("u256_ifchain", &x, &format!("{un}{src}"), None, 3);
    let tests = joined(256, " || ", |i| format!("u.k == \"a{i}\""));
    let src = on_lines(&format!("({tests}) ? 1 : 2"));
    assert_check_within("u256_or", &x, &format!("{un}{src}"), None, 3);
    let src = on_lines(&format!(
        "{}u.v",
        joined(255, "", |i| format!("u is {{k: \"a{i}\", ...}} ? u.v : "))
    ));
    assert_check_within("u256_is", &x, &format!("{un}{src}"), None, 3);
    // A union of 6,000 variants is refused where it is written, with the
    // `match` over it.
    let vs = joined(6000, " | ", |i| format!("{{k: \"a{i}\", v: int}}"));
    let arms = joined(6000, ", ", |i| format!("\"a{i}\" => u.v"));
    let src = format!("type Un = {vs}; const u = x as Un; match u.k {{{arms}}}");
    assert_check_within("variants", &x, &src, Some("check-limit"), 3);
    // A map literal of 33 merges among 16,000 keys is refused, and nothing
    // inside it is checked.
    let src = format!(
        "{{{}}}",
        joined(16_000, ", ", |i| if i % 485 == 0 {
            format!("...m, a{i}: m")
        } else {
            format!("a{i}: m")
        })
    );
    assert_check_within("merges", &[("m", "{q: int}")], &src, Some("check-limit"), 3);
}

// ---- the check deadline and cancellation (`05-types.md` 20.8) ---------------

/// An environment of the variables `vars` with a check deadline.
fn deadline_env(vars: &[(&str, &str)], deadline: Option<Duration>) -> Env {
    let mut b = Env::builder();
    for (n, t) in vars {
        b = b.var(n, t);
    }
    b.limits(Limits {
        check_deadline: deadline,
        ..Limits::default()
    })
    .build()
    .unwrap()
}

/// The failure of 20.8 item 4: `check-limit` of phase `check`, the message
/// of the template, no span, and nothing beside it.
fn assert_stopped(e: &Error, template: &str) {
    let message = match template {
        "deadline" => "the check passed its deadline",
        _ => "the host cancelled the check",
    };
    assert_eq!(e.phase, Phase::Check, "{e:?}");
    assert_eq!(e.diagnostics.len(), 1, "{e:?}");
    let d = &e.diagnostics[0];
    assert_eq!((d.code, d.message.as_str()), ("check-limit", message));
    assert_eq!(d.phase, Phase::Check);
    assert!(d.span.is_none(), "{d:?}");
}

/// A program for the tests of the check deadline: its name, its vars and
/// their types, and its text.
type SlowProgram = (&'static str, Vec<(&'static str, &'static str)>, String);

/// Programs that take a check seconds in a build without optimization, and
/// a tenth of a second or more with it: a union of 256 variants (F5 2.6
/// item 3) narrowed by a test of its tag at each of 255 steps, on 120
/// lines. Each program is one line, for the places of completion and
/// hover.
fn slow_programs() -> Vec<SlowProgram> {
    let n = 256;
    let on_lines = |e: &str| -> String {
        (0..120)
            .map(|k| format!("const m{k} = {e}; "))
            .collect::<String>()
            + "u.k"
    };
    let un = tagged_union(n);
    let fields = joined(n, " | ", |i| format!("{{k: \"a{i}\", v{i}: int}}"));
    vec![
        (
            "or_tag",
            vec![("x", "any")],
            format!(
                "{un}{}",
                on_lines(&format!(
                    "if ({}) {{ u.v }} else {{ u.v }}",
                    joined(n - 1, " || ", |i| format!("u.k == \"a{i}\""))
                ))
            ),
        ),
        (
            "match_tag",
            vec![("x", "any")],
            format!(
                "{un}{}",
                on_lines(&format!(
                    "match u.k {{{}}}",
                    joined(n, ", ", |i| format!("\"a{i}\" => u.v"))
                ))
            ),
        ),
        (
            "match_tag_fields",
            vec![("x", "any")],
            format!(
                "type Un = {fields}; const u = x as Un; {}",
                on_lines(&format!(
                    "match u.k {{{}}}",
                    joined(n, ", ", |i| format!("\"a{i}\" => u.v{i}"))
                ))
            ),
        ),
    ]
}

/// A check deadline of zero fails every check at its first test: check,
/// compile, a template's program, the load of a config, a program with a
/// static error (the deadline is its one diagnostic). Completion and hover
/// give their empty result. A run does not read it.
#[test]
fn check_deadline_of_zero_fails_every_check() {
    let env = deadline_env(&[("n", "int")], Some(Duration::ZERO));
    let x = parse("n + 1").unwrap();
    assert_stopped(&env.check(&x, &Expected::None).err().unwrap(), "deadline");
    assert_stopped(
        &env.check_with(&x, &CompileOptions::default())
            .err()
            .unwrap(),
        "deadline",
    );
    assert_stopped(
        &env.compile(&x, CompileOptions::default()).err().unwrap(),
        "deadline",
    );
    let bad = parse("const a = 1; nope + 1").unwrap();
    assert_stopped(&env.check(&bad, &Expected::None).err().unwrap(), "deadline");
    let t = parse_template("total ${{ n + 1 }}").unwrap();
    assert_stopped(
        &env.compile(&t.program(TemplateMode::String), CompileOptions::default())
            .err()
            .unwrap(),
        "deadline",
    );
    let e = load_value(&env, "{a: 1}", &NoVars, LoadOptions::default())
        .err()
        .unwrap();
    assert_eq!(e.step, STEP_CHECK);
    assert_stopped(
        &Error {
            phase: Phase::Check,
            diagnostics: e.diagnostics,
        },
        "deadline",
    );
    let c = env.complete("n.", Pos { line: 1, column: 3 }, &Expected::None);
    assert!(c.items.is_empty());
    let c = env.complete("", Pos { line: 1, column: 1 }, &Expected::None);
    assert!(c.items.is_empty(), "{:?}", c.items);
    assert!(env
        .hover("n + 1", Pos { line: 1, column: 1 }, &Expected::None)
        .is_none());
    // Without the check, nothing checks: the compile and the run go on.
    let p = env
        .compile(
            &x,
            CompileOptions {
                check: false,
                ..CompileOptions::default()
            },
        )
        .unwrap();
    let mut vars = BTreeMap::new();
    vars.insert("n".to_string(), Data::Int(2));
    assert_eq!(p.run(&vars).unwrap().as_i64(), Some(3));
}

/// A deadline of 50 ms ends checks that take seconds within a second.
#[test]
fn check_deadline_ends_a_slow_check() {
    for (name, vars, src) in slow_programs() {
        let env = deadline_env(&vars, Some(Duration::from_millis(50)));
        let x = parse(&src).unwrap();
        let t0 = Instant::now();
        let e = env.compile(&x, CompileOptions::default()).err().unwrap();
        let took = t0.elapsed();
        assert_stopped(&e, "deadline");
        assert!(took < Duration::from_secs(1), "{name}: {took:?}");
        // So do completion after the last `u.` and hover over its `u`,
        // which check the whole program, with their empty result. With no
        // deadline each gives a result there.
        let at = src.rfind("u.").unwrap() as u32;
        let (u, dot) = (
            Pos {
                line: 1,
                column: at + 1,
            },
            Pos {
                line: 1,
                column: at + 3,
            },
        );
        let t0 = Instant::now();
        let c = env.complete(&src, dot, &Expected::None);
        assert!(c.items.is_empty(), "{name}");
        let h = env.hover(&src, u, &Expected::None);
        assert!(h.is_none(), "{name}");
        assert!(t0.elapsed() < Duration::from_secs(2), "{name}");
    }
}

/// A signal set before the check cancels it at its first test; one set
/// during the check ends it within a second; one never set changes nothing.
/// The signal of a load's run options is its check's too (`f10-config.md`
/// 5.1, 5.2 step 2): a load with a signal set fails at the check.
#[test]
fn cancel_before_and_during_a_check() {
    let env = deadline_env(&[("n", "int")], None);
    let x = parse("n + 1").unwrap();
    let set = Arc::new(AtomicBool::new(true));
    let opts = CompileOptions {
        cancel: Some(set.clone()),
        ..CompileOptions::default()
    };
    assert_stopped(&env.check_with(&x, &opts).err().unwrap(), "cancelled");
    assert_stopped(&env.compile(&x, opts.clone()).err().unwrap(), "cancelled");
    let load = LoadOptions {
        run: RunOptions {
            cancel: Some(set.clone()),
        },
        ..LoadOptions::default()
    };
    let e = load_value(&env, "{a: 1}", &NoVars, load).err().unwrap();
    assert_eq!(e.step, STEP_CHECK);
    assert_eq!(e.diagnostics.len(), 1);
    assert_eq!(e.diagnostics[0].message, "the host cancelled the check");
    // A signal never set.
    let clear = CompileOptions {
        cancel: Some(Arc::new(AtomicBool::new(false))),
        ..CompileOptions::default()
    };
    let r = env.check_with(&x, &clear).unwrap();
    assert_eq!(r.ty.to_string(), "int");
    // During: the signal is set 20 ms into a check that takes seconds.
    let (name, vars, src) = slow_programs().swap_remove(0);
    let env = deadline_env(&vars, None);
    let x = parse(&src).unwrap();
    let flag = Arc::new(AtomicBool::new(false));
    let setter = {
        let flag = flag.clone();
        std::thread::spawn(move || {
            std::thread::sleep(Duration::from_millis(20));
            flag.store(true, Ordering::Relaxed);
        })
    };
    let t0 = Instant::now();
    let e = env
        .check_with(
            &x,
            &CompileOptions {
                cancel: Some(flag),
                ..CompileOptions::default()
            },
        )
        .unwrap_err();
    let took = t0.elapsed();
    setter.join().unwrap();
    assert_stopped(&e, "cancelled");
    assert!(took < Duration::from_secs(1), "{name}: {took:?}");
}

/// The check deadline is one second by default (`05-types.md` 20.8 item
/// 1), in the limits and in an environment that gives none. With it off and
/// no signal a check is what it was, and so is one with a deadline it does
/// not reach: the same type, sites and diagnostics.
#[test]
fn no_check_deadline_behaves_as_before() {
    let second = Some(Duration::from_secs(1));
    assert_eq!(Limits::DEFAULT_CHECK_DEADLINE, Duration::from_secs(1));
    assert_eq!(Limits::default().check_deadline, second);
    assert_eq!(Env::default().limits().check_deadline, second);
    assert_eq!(
        Env::builder().build().unwrap().limits().check_deadline,
        second
    );
    let srcs = [
        "m.a.b ?? 1",
        "const f = (x) => x + 1; [f(1), f(2)]",
        "nope + 1",
        "if (m is {k: \"a\"}) { m.k } else { null }",
    ];
    for src in srcs {
        let x = parse(src).unwrap();
        let off = deadline_env(&[("m", "any")], None).check(&x, &Expected::None);
        let far = deadline_env(&[("m", "any")], Some(Duration::from_secs(600)))
            .check(&x, &Expected::None);
        assert_eq!(format!("{off:?}"), format!("{far:?}"), "{src}");
    }
}

/// F12 3.12 item 1 (R440): completion filters candidates by prefix before
/// formatting any `detail`, and cuts every `detail` longer than 256 code
/// points to 253 code points plus `...`, stopping the type printer at the cut.
#[test]
fn completion_filters_before_detail_and_bounds_detail_length() {
    // A 14-level shared record DAG whose leaf is a 63-char string of `\u0000`
    // escapes: its full printed type is ~6.2 MB per binding (~1.25 GB across
    // 200 bindings). Run with no check deadline so a slow path cannot mask
    // itself as an empty timed-out completion.
    let mut lines = Vec::with_capacity(216);
    lines.push(format!("const a0 = \"{}\";", "\\u0000".repeat(63)));
    for i in 1..=14 {
        lines.push(format!("const a{i} = {{ a: a{p}, b: a{p} }};", p = i - 1));
    }
    for i in 0..200 {
        lines.push(format!("const v{i} = {{ x: a14 }};"));
    }
    let base = lines.join("\n");
    let last_line = lines.len() as u32 + 1;

    let env = Env::builder()
        .limits(Limits {
            check_deadline: None,
            ..Limits::default()
        })
        .build()
        .unwrap();

    // Non-matching prefix `z`: filters before printing any `detail`, so zero
    // bindings are formatted and completion finishes quickly with empty items.
    let miss_src = format!("{base}\nz");
    let t0 = Instant::now();
    let miss = env.complete(
        &miss_src,
        Pos {
            line: last_line,
            column: 2,
        },
        &Expected::None,
    );
    assert!(
        miss.items.is_empty(),
        "expected no candidates, got {:?}",
        miss.items
    );
    assert!(
        t0.elapsed() < Duration::from_secs(2),
        "non-matching completion took {:?}",
        t0.elapsed()
    );

    // Matching a binding whose type exceeds 256 code points stops printing at
    // the cut and yields 253 code points + `...` (256 code points total).
    let hit_src = format!("{base}\nv199");
    let t0 = Instant::now();
    let hit = env.complete(
        &hit_src,
        Pos {
            line: last_line,
            column: 5,
        },
        &Expected::None,
    );
    assert_eq!(hit.items.len(), 1);
    assert_eq!(hit.items[0].label, "v199");
    assert_eq!(hit.items[0].kind, "name");
    let detail = hit.items[0]
        .detail
        .as_deref()
        .expect("v199 should have detail");
    assert_eq!(detail.chars().count(), 256);
    assert!(detail.ends_with("..."), "detail={detail}");
    assert!(
        detail.starts_with("{x: {a: {a: {a: {a: {a: {a: {a: {a: {a: {a: {a: {a: {a: {a: \"\\u0000"),
        "detail={detail}"
    );
    assert!(
        t0.elapsed() < Duration::from_secs(2),
        "matching completion took {:?}",
        t0.elapsed()
    );

    // Matching a field whose type is the 14-level DAG also stops at 256 code points.
    let field_src = format!("{base}\nv0.x");
    let t0 = Instant::now();
    let field = env.complete(
        &field_src,
        Pos {
            line: last_line,
            column: 5,
        },
        &Expected::None,
    );
    assert_eq!(field.items.len(), 1);
    assert_eq!(field.items[0].label, "x");
    assert_eq!(field.items[0].kind, "field");
    let fdetail = field.items[0]
        .detail
        .as_deref()
        .expect("x should have detail");
    assert_eq!(fdetail.chars().count(), 256);
    assert!(fdetail.ends_with("..."), "fdetail={fdetail}");
    assert!(
        t0.elapsed() < Duration::from_secs(2),
        "field completion took {:?}",
        t0.elapsed()
    );
}
