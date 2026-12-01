//! Package F5: tagged unions, through the binding surface.

use crate::check::ty::{find_tag, print, Ty};
use crate::{Data, Env};
use std::collections::BTreeMap;

const SHAPE: &str = "{kind: \"circle\", r: float} | {kind: \"rect\", h: float, w: float}";

fn env() -> Env {
    Env::builder()
        .named_type("Shape", SHAPE)
        .var_record("{s: Shape, blob: any}")
        .build()
        .unwrap()
}

fn shape_ty() -> Ty {
    env().ty("Shape").unwrap()
}

#[test]
fn a_union_prints_by_its_variants_and_finds_its_tag() {
    let t = shape_ty();
    assert_eq!(
        print(&t),
        "{kind: \"circle\", r: float} | {h: float, kind: \"rect\", w: float}"
    );
    let vs = t.variants();
    assert_eq!(find_tag(&vs).as_deref(), Some("kind"));
    // The record every read sees is flat(U).
    assert_eq!(
        print(&Ty::rec(t.record().unwrap().clone())),
        "{h?: float, kind: \"circle\" | \"rect\", r?: float, w?: float}"
    );
    // Records with no tag stay an error.
    assert!(env().ty("{a: int} | {b: string}").is_err());
    assert!(env().ty("Shape | Shape").is_err());
}

#[test]
fn the_walk_reads_the_tag_first() {
    use crate::conform::{test, Count};
    let t = shape_ty();
    let rect = |w: f64, h: Option<f64>| {
        let mut m = BTreeMap::new();
        m.insert("kind".to_string(), Data::Str("rect".into()));
        m.insert("w".to_string(), Data::Float(w));
        if let Some(h) = h {
            m.insert("h".to_string(), Data::Float(h));
        }
        crate::Value::from_data(&Data::Map(m))
    };
    let mut c = Count::default();
    assert!(test(&rect(2.0, Some(3.0)), &t, &mut c).unwrap().is_none());
    // F5 7.4: the map, `kind`, `h`, `w`.
    assert_eq!(c.0, 4);
    let mut c = Count::default();
    let f = test(&rect(2.0, None), &t, &mut c).unwrap().unwrap();
    assert_eq!(f.message(), "required field \"h\" is missing");
    assert_eq!(c.0, 3);
}

#[test]
fn a_test_of_the_tag_narrows() {
    let env = env();
    let p = crate::parse("s.kind == \"circle\" ? s.r : s.w * s.h").unwrap();
    let r = env.check(&p, &crate::Expected::None).unwrap();
    assert_eq!(r.ty.to_string(), "float");
    let p = crate::parse("s.r").unwrap();
    let e = env.check(&p, &crate::Expected::None).unwrap_err();
    assert_eq!(e.diagnostics[0].code, "maybe-absent");
}

#[test]
fn the_right_operand_of_and_reads_the_unite_of_or() {
    // F4 6.4 item 4, F5 5.4: T(d || e) holds {v: Unite(Ab, Bb)}, in a chain
    // of operators as in a test of `if`.
    let env = Env::builder().var_record("{v: any}").build().unwrap();
    let types = "type Ab = {tag: \"a\"}; type Bb = {tag: \"b\", n: int}; ";
    for tail in [
        "(v is Ab || v is Bb) && v.n > 0",
        "if ((v is Ab || v is Bb) && true) { v.n } else { 0 }",
    ] {
        let p = crate::parse(&format!("{types}{tail}")).unwrap();
        let e = env.check(&p, &crate::Expected::None).unwrap_err();
        assert_eq!(e.diagnostics[0].code, "maybe-absent", "{tail}");
    }
    let p = crate::parse(&format!(
        "{types}(v is Ab || v is Bb) && v.tag == \"b\" && v.n > 0"
    ))
    .unwrap();
    let r = env.check(&p, &crate::Expected::None).unwrap();
    assert_eq!(r.ty.to_string(), "bool");
}

#[test]
fn a_schema_union_round_trips_through_a_description() {
    let schema = r#"{"oneOf": [{"type": "object", "properties": {"kind": {"const": "a"}}, "required": ["kind"]},
                     {"type": "object", "properties": {"kind": {"const": "b"}}, "required": ["kind"]}]}"#;
    let env = Env::builder()
        .var_schema("v", schema, crate::SchemaOptions::default())
        .build()
        .unwrap();
    let d = env.description();
    assert_eq!(
        d.get("variables").unwrap().get("v").unwrap().as_str(),
        Some("{kind: \"a\", ...} | {kind: \"b\", ...}")
    );
    let e2 = Env::from_description(&env.description_text()).unwrap();
    assert_eq!(e2.description_text(), env.description_text());
}
