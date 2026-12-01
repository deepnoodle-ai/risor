//! Removed library entries (`03-host.md` 3.3.1 item 6)
//! and child environments (3.3.2).

use crate::{check, parse, Env, Limits};

fn check_codes(env: &Env, src: &str) -> Vec<&'static str> {
    let p = parse(src).unwrap();
    let r = check::check(env, &p, &check::Want::Nothing);
    r.diagnostics.iter().map(|d| d.code).collect()
}

#[test]
fn removed_entries_are_absent() {
    let env = Env::builder()
        .var_record("{s: string, xs: int[]}")
        .without(&["len"])
        .without(&["string.repeat"])
        .without(&["list.min"])
        .build()
        .unwrap();
    assert_eq!(check_codes(&env, "len(s)"), ["undefined-function"]);
    assert_eq!(check_codes(&env, "s.repeat(2)"), ["no-method"]);
    assert_eq!(check_codes(&env, "xs.min()"), ["no-method"]);
    assert!(check_codes(&env, "min(1, 2)").is_empty());
    assert!(check_codes(&env, "s.slice(1)").is_empty());
    assert_eq!(env.removed_names(), ["len", "list.min", "string.repeat"]);
}

#[test]
fn a_bad_removed_name_is_bad_name() {
    for name in [
        "lenn",
        "repeat",
        "string.map",
        "number.abs",
        "list",
        "list.len",
    ] {
        let e = Env::builder().without(&[name]).build().err().unwrap();
        assert_eq!(e.diagnostics[0].code, "bad-name", "{name}");
    }
    assert!(Env::builder()
        .without(&["len"])
        .without(&["len"])
        .build()
        .is_ok());
}

#[test]
fn a_host_function_may_take_a_removed_name() {
    assert!(Env::builder()
        .function_decl("len", "(s: string) => int", None)
        .build()
        .is_err());
    let env = Env::builder()
        .without(&["len"])
        .function_decl("len", "(s: string) => int", None)
        .build()
        .unwrap();
    assert!(check_codes(&env, "len(\"a\")").is_empty());
}

#[test]
fn a_child_inherits_and_cannot_bring_back() {
    let parent = Env::builder()
        .var_record("{a: int, b: string}")
        .without(&["len"])
        .reject(&["constant-condition", "dynamic"])
        .limits(Limits {
            steps: Some(10),
            ..Limits::default()
        })
        .build()
        .unwrap();
    let child = parent
        .with()
        .var("b", "bool")
        .without(&["len"])
        .without(&["string.trim"])
        .build()
        .unwrap();
    // The parent is unchanged.
    assert_eq!(parent.removed_names(), ["len"]);
    assert_eq!(child.removed_names(), ["len", "string.trim"]);
    assert_eq!(check_codes(&child, "len(\"a\")"), ["undefined-function"]);
    // The child's `b` replaces the parent's; `a` is kept.
    let d = child.description();
    assert_eq!(
        crate::json::to_text(d.get("variables").unwrap()),
        r#"{"a":"int","b":"bool"}"#
    );
    // Rejected classes and limits come from the parent unless the child
    // gives its own.
    assert_eq!(child.data().reject, ["constant-condition", "dynamic"]);
    assert_eq!(child.data().limits.steps, Some(10));
    let own = parent.with().reject(&[]).build().unwrap();
    assert!(own.data().reject.is_empty());
}

#[test]
fn removed_entries_round_trip_through_a_description() {
    let env = Env::builder()
        .without(&["map.keys"])
        .without(&["abs"])
        .build()
        .unwrap();
    let d = env.description();
    assert_eq!(
        crate::json::to_text(d.get("removed").unwrap()),
        r#"["abs","map.keys"]"#
    );
    let e2 = Env::from_description(&env.description_text()).unwrap();
    assert_eq!(e2.description_text(), env.description_text());
    assert!(matches!(
        Env::from_description(&env.description_text().replace("abs", "abz")),
        Err(crate::DescriptionError::Declare(_))
    ));
}

#[test]
fn a_child_declaration_replaces_across_kinds() {
    let parent = Env::builder().var_record("{a: int}").build().unwrap();
    let child = parent
        .with()
        .function_decl("a", "() => string", None)
        .build()
        .unwrap();
    assert!(child.data().vars.is_empty());
    assert_eq!(child.data().functions[0].name, "a");
    assert!(check_codes(&child, "a()").is_empty());
    // And back: a child variable replaces a parent function.
    let parent = Env::builder()
        .function_decl("f", "() => int", None)
        .build()
        .unwrap();
    let child = parent.with().var("f", "bool").build().unwrap();
    assert!(child.data().functions.is_empty());
    assert!(check_codes(&child, "f").is_empty());
}

/// `03-host.md` 3.3.2: the clash rules apply to the child's whole environment.
#[test]
fn a_child_clashes_with_what_it_inherits() {
    let parent = Env::builder()
        .function_decl("geo.distance", "(a: string) => float", None)
        .build()
        .unwrap();
    let e = parent.with().var("geo", "int").build().err().unwrap();
    assert_eq!(e.diagnostics[0].code, "name-clash");
    let e = parent
        .with()
        .function_decl("geo", "() => int", None)
        .build()
        .err()
        .unwrap();
    assert_eq!(e.diagnostics[0].code, "name-clash");
    let parent = Env::builder().var_record("{geo: int}").build().unwrap();
    let e = parent
        .with()
        .function_decl("geo.x", "() => int", None)
        .build()
        .err()
        .unwrap();
    assert_eq!(e.diagnostics[0].code, "name-clash");
}

#[test]
fn a_child_limits_are_its_own_when_given() {
    let parent = Env::builder()
        .limits(Limits {
            steps: Some(10),
            ..Limits::default()
        })
        .build()
        .unwrap();
    let child = parent
        .with()
        .limits(Limits {
            depth: 5,
            ..Limits::default()
        })
        .build()
        .unwrap();
    assert_eq!(child.data().limits.depth, 5);
    assert_eq!(child.data().limits.steps, Some(1_000_000));
    assert_eq!(parent.data().limits.steps, Some(10));
    assert_eq!(
        parent.with().build().unwrap().data().reject,
        ["constant-condition"]
    );
}

/// `05-types.md` 18.3: a `host` site counts only on the failing call itself.
#[test]
fn a_host_site_on_an_argument_is_not_the_outer_calls() {
    let env = Env::builder()
        .function("rate", "(code: string) => string !", |_, _| {
            Ok(crate::Data::Str("x".into()))
        })
        .function("geo.distance", "(a: string, b: string) => float", |_, _| {
            Err(crate::HostError::Text("far".into()))
        })
        .build()
        .unwrap();
    let p = env
        .compile(
            &parse(r#"geo.distance(rate("x"), "b")"#).unwrap(),
            Default::default(),
        )
        .unwrap();
    let f = p.outcome(&crate::NoVars).result.err().unwrap();
    let d = p.diagnostic(&f);
    assert_eq!((d.code, d.class), ("function-error", Some("environment")));
    // The marked call itself is at its own `host` site.
    let env = Env::builder()
        .function("rate", "(code: string) => string !", |_, _| {
            Err(crate::HostError::Text("no".into()))
        })
        .build()
        .unwrap();
    let p = env
        .compile(&parse(r#"rate("x")"#).unwrap(), Default::default())
        .unwrap();
    let f = p.outcome(&crate::NoVars).result.err().unwrap();
    assert_eq!(p.diagnostic(&f).class, Some("host"));
}

/// `03-host.md` 3.3.2 and 3.3.4 item 1: a child replaces only in the same space of names. A child
/// variable `Time` leaves an inherited opaque type `Time` and its methods.
#[test]
fn a_child_variable_does_not_replace_an_opaque_type() {
    let parent = Env::builder()
        .opaque("Time")
        .method_decl("Time.format", "(layout: string) => string", None)
        .var("t", "Time")
        .build()
        .unwrap();
    let child = parent.with().var("Time", "int").build().unwrap();
    assert_eq!(child.data().opaque, ["Time"]);
    assert_eq!(child.data().methods.len(), 1);
    assert!(check_codes(&child, "Time + 1").is_empty());
    assert!(check_codes(&child, "t.format(\"x\")").is_empty());
}

/// `03-host.md` 3.3.2: a child's opaque type replaces the parent's whole; a child's
/// method alone adds or replaces one method.
#[test]
fn a_child_opaque_type_replaces_the_parents_whole() {
    let parent = Env::builder()
        .opaque("Time")
        .method_decl("Time.format", "(layout: string) => string", None)
        .method_decl("Time.unix", "() => int", None)
        .build()
        .unwrap();
    let child = parent
        .with()
        .opaque("Time")
        .method_decl("Time.year", "() => int", None)
        .build()
        .unwrap();
    let names: Vec<&str> = child
        .data()
        .methods
        .iter()
        .map(|m| m.name.as_str())
        .collect();
    assert_eq!(names, ["year"]);
    let child = parent
        .with()
        .method_decl("Time.unix", "() => float", None)
        .method_decl("Time.year", "() => int", None)
        .build()
        .unwrap();
    let mut got: Vec<String> = child
        .data()
        .methods
        .iter()
        .map(|m| format!("{} {}", m.name, crate::describe::print_sig(&m.sig, &[])))
        .collect();
    got.sort();
    assert_eq!(
        got,
        [
            "format (layout: string) => string",
            "unix () => float",
            "year () => int"
        ]
    );
    // The parent is unchanged.
    assert_eq!(parent.data().methods.len(), 2);
}

/// F4 3.4 item 1: a child that declares a parent's named type again
/// replaces it in the child only. A function, a method and a variable it
/// inherits keep the parent's type, in the check, in the run and in the
/// description; what the child declares itself takes the child's.
#[test]
fn what_a_child_inherits_keeps_the_parents_named_types() {
    use crate::Data;
    let order = |id: Data| Data::Map([("id".to_string(), id)].into_iter().collect());
    let parent = Env::builder()
        .named_type("Order", "{id: int}")
        .opaque("Shop")
        .var("order", "Order")
        .var("shop", "Shop")
        .function("mk", "() => Order", move |_, _| Ok(order(Data::Int(7))))
        .method("Shop", "last", "() => Order", move |_, _| {
            Ok(order(Data::Int(9)))
        })
        .build()
        .unwrap();
    let child = parent
        .with()
        .named_type("Order", "{id: string}")
        .function("mk2", "() => Order", move |_, _| {
            Ok(order(Data::Str("a".into())))
        })
        .build()
        .unwrap();
    for src in ["mk().id.trim()", "shop.last().id.trim()", "order.id.trim()"] {
        assert_eq!(check_codes(&child, src), ["no-method"], "{src}");
    }
    assert_eq!(check_codes(&child, "mk2().id + 1"), ["kind"]);
    let mut vars = std::collections::BTreeMap::new();
    vars.insert("order".to_string(), order(Data::Int(5)));
    let shop = Data::Opaque(crate::OpaqueRef::new("Shop", ()));
    vars.insert("shop".to_string(), shop);
    let src = "[mk().id + 1, shop.last().id + 1, order.id + 1, mk2().id.trim()]";
    let p = child
        .compile(&parse(src).unwrap(), Default::default())
        .unwrap();
    assert_eq!(format!("{:?}", p.run(&vars).unwrap()), r#"[8, 10, 6, "a"]"#);
    let text = child.description_text();
    for want in [
        r#""last":"() => {id: int}""#,
        r#""mk":"() => {id: int}""#,
        r#""mk2":"() => {id: string}""#,
        r#""order":"{id: int}""#,
    ] {
        assert!(text.contains(want), "{want} in {text}");
    }
}

/// `05-types.md` 20.7 with R422: an opaque type's name adds its size as a
/// string, its weight divided by 64. `R15`, fifteen doublings of a record
/// over the name, has size 4 · 2^15 - 1 = 131,071 when the name weighs 128
/// and 98,303 when it weighs 127: `bad-type` in the environment and
/// `check-limit` in a program for the first alone.
#[test]
fn an_opaque_name_counts_its_text_in_the_size_of_a_type() {
    use crate::check::ty::Ty;
    let name = |w: usize| format!("O{}", "p".repeat(w - 1));
    assert_eq!(Ty::opaque(&name(63)).size(), 1);
    assert_eq!(Ty::opaque(&name(64)).size(), 2);
    assert_eq!(Ty::opaque(&name(128)).size(), 3);
    for (w, over) in [(127, false), (128, true)] {
        let n = name(w);
        let mut b = Env::builder().opaque(&n).named_type("R0", &n);
        let mut src = format!("type P0 = {n};\n");
        for i in 1..=15 {
            let t = format!("{{a: R{0}, b: R{0}}}", i - 1);
            b = b.named_type(&format!("R{i}"), &t);
            src.push_str(&format!("type P{i} = {{a: P{0}, b: P{0}}};\n", i - 1));
        }
        match b.build() {
            Ok(_) => assert!(!over, "weight {w}: the environment builds"),
            Err(e) => {
                assert!(over, "weight {w}: {:?}", e.diagnostics);
                assert!(e.diagnostics.iter().all(|d| d.code == "bad-type"));
            }
        }
        let env = Env::builder().opaque(&n).build().unwrap();
        let codes = check_codes(&env, &(src + "1"));
        assert_eq!(codes.is_empty(), !over, "weight {w}: {codes:?}");
        assert!(codes.iter().all(|c| *c == "check-limit"), "{codes:?}");
    }
}
