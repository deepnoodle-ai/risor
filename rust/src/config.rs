//! Package F10: the load of a config file (`f10-config.md` 5).
//!
//! A load makes the steps of 5.2 in order and stops at the first that
//! fails: 0 declare (the expected type), 1 parse, 2 check and compile, 3 run,
//! 4 conform (every failure, up to a maximum), and 5 decode, when a host type
//! is given. Only step 3 charges. The value is copied into [`Data`]: a load
//! gives no value that borrows the variables (5.5 item 3).
//!
//! Every copy counts against the copy limit of 6.1 item 12, the default
//! allocation limit of 1,000,000 units whatever the environment's limits
//! are, before it copies. With a host type it is the decode of step 5. With
//! none it is the copy into [`Data`], the decode into `Data`, and a load
//! past the limit fails at step 5 too ([`STEP_DECODE`]).
//!
//! ```
//! use risor::{load_value, Env, Expected, LoadOptions};
//! let env = Env::builder().var("env", "map<string>").build().unwrap();
//! let mut vars = std::collections::BTreeMap::new();
//! vars.insert("env".to_string(), risor::Data::Map(Default::default()));
//! let opts = LoadOptions {
//!     expected: Expected::text("{port: int}"),
//!     max: 1,
//!     ..LoadOptions::default()
//! };
//! let got = load_value(&env, "{port: 8080}", &vars, opts).unwrap();
//! assert!(matches!(got, risor::Data::Map(_)));
//! ```

use crate::api::Expected;
use crate::check::{compile_checked, Want};
use crate::decode::Decode;
use crate::diag::Diagnostic;
use crate::env::Env;
use crate::eval::{RunOptions, Usage};
use crate::host::{Data, Vars};
use crate::hosttype::HostType;
use crate::syntax::{ParseOptions, SOURCE_LIMIT};

/// Load step 0: declare (resolving the expected type and options).
pub const STEP_DECLARE: u8 = 0;
/// Load step 1: parse.
pub const STEP_PARSE: u8 = 1;
/// Load step 2: check and compile.
pub const STEP_CHECK: u8 = 2;
/// Load step 3: run.
pub const STEP_RUN: u8 = 3;
/// Load step 4: conform.
pub const STEP_CONFORM: u8 = 4;
/// Load step 5: decode.
pub const STEP_DECODE: u8 = 5;

/// The options of a load (`f10-config.md` 5.1).
#[derive(Clone, Debug)]
pub struct LoadOptions {
    /// The type T of the value: type text, which may name the
    /// environment's named types; a JSON Schema, which a host maps with the
    /// option `closed` and no other (5.6); or a type. [`Expected::None`] is
    /// `any`, and [`Expected::Condition`] is no type: step 0 fails.
    pub expected: Expected,
    /// The most `not-conforming` diagnostics step 4 reports; 0 is read as 1.
    pub max: usize,
    /// The source limit (5.1), which step 1 applies; by default
    /// [`SOURCE_LIMIT`]. A limit out of range is `bad-limit`, at step 0.
    pub source_limit: usize,
    /// Run options for step 3 (for example cancellation).
    pub run: RunOptions,
}

impl Default for LoadOptions {
    fn default() -> LoadOptions {
        LoadOptions {
            expected: Expected::None,
            max: 1,
            source_limit: SOURCE_LIMIT,
            run: RunOptions::default(),
        }
    }
}

/// The failure of a load: the step that failed (0 to 5), its diagnostics,
/// and the usage when the run was reached (5.2 item 4).
#[derive(Clone, Debug)]
pub struct LoadError {
    /// The load step that failed: [`STEP_DECLARE`] (0) through [`STEP_DECODE`] (5).
    pub step: u8,
    /// The diagnostics reported at `step`.
    pub diagnostics: Vec<Diagnostic>,
    /// The usage of step 3 when the run was reached; `None` if stopped earlier.
    pub usage: Option<Usage>,
}

impl std::fmt::Display for LoadError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(
            f,
            "the load failed at step {}: {}",
            self.step,
            crate::render::render_line(&self.diagnostics).trim_end()
        )
    }
}

impl std::error::Error for LoadError {}

fn fail(step: u8, diagnostics: Vec<Diagnostic>, usage: Option<Usage>) -> LoadError {
    LoadError {
        step,
        diagnostics,
        usage,
    }
}

/// Load a config file into a value (`f10-config.md` 5): steps 0 to 4. The
/// value is copied into [`Data`] with the 200-level nesting bound: opaque
/// values fail at [`STEP_DECODE`] with `not-conforming`, out-of-range host
/// numbers with `number-range`, and deeper nesting with `depth-exceeded`.
/// The copy counts against the copy limit of 6.1 item 12, 1,000,000 units,
/// before it copies: past it the load fails at [`STEP_DECODE`] with
/// `allocation-exceeded`, of class `limit`, with no path and no span.
pub fn load_value(
    env: &Env,
    text: &str,
    vars: &dyn Vars,
    opts: LoadOptions,
) -> Result<Data, LoadError> {
    // Step 0.
    let parse = ParseOptions {
        source_limit: opts.source_limit,
    };
    parse
        .limit()
        .map_err(|e| fail(STEP_DECLARE, e.diagnostics, None))?;
    let ty = match opts
        .expected
        .want(env)
        .map_err(|e| fail(STEP_DECLARE, e.diagnostics, None))?
    {
        Want::Type(t) => t,
        Want::Nothing => crate::check::ty::Ty::any(),
        Want::Condition => {
            return Err(fail(
                STEP_DECLARE,
                vec![Diagnostic::bare(
                    crate::diag::Phase::Declare,
                    crate::diag::code::BAD_TYPE,
                    "a load expects a type, and a condition is not one",
                )],
                None,
            ))
        }
    };
    run_steps(env, text, parse, ty, vars, opts.max, opts.run, |v| {
        crate::bounded::charge_copy(v, COPY_LIMIT).map_err(|d| vec![d])?;
        crate::decode::value_to_data(v, &mut Vec::new(), 0).map_err(|d| vec![d])
    })
}

/// The copy limit of a load (`f10-config.md` 6.1 item 12): the default
/// allocation limit, whatever the environment's limits are.
const COPY_LIMIT: Option<u64> = Some(crate::bounded::DEFAULT_LIMIT);

/// Steps 1 to 4, then `copy`, the step that makes the value a load gives
/// from the run's value: step 5. Its failure is reported at step 5.
#[allow(clippy::too_many_arguments)]
fn run_steps<T>(
    env: &Env,
    text: &str,
    parse: ParseOptions,
    ty: crate::check::ty::Ty,
    vars: &dyn Vars,
    max: usize,
    run: RunOptions,
    copy: impl FnOnce(&crate::value::Value<'_>) -> Result<T, Vec<Diagnostic>>,
) -> Result<T, LoadError> {
    // Step 1.
    let parsed = crate::syntax::parse_with(text, parse)
        .map_err(|e| fail(STEP_PARSE, e.diagnostics, None))?;
    if !parsed.has_result() {
        return Err(fail(
            STEP_DECLARE,
            vec![Diagnostic::bare(
                crate::diag::Phase::Declare,
                crate::diag::code::NO_RESULT,
                "the program has no result expression",
            )],
            None,
        ));
    }
    // Step 2: always with the check.
    // 5.2 step 2 and 20.8 item 6: the check has the environment's check
    // deadline, and the load's signal (5.1) cancels it as it does the run.
    let (program, _) = compile_checked(env, parsed, &Want::Type(ty.clone()), run.cancel.as_ref())
        .map_err(|e| fail(STEP_CHECK, e.diagnostics, None))?;
    // Step 3.
    let out = program.outcome_with(vars, run);
    let usage = out.usage;
    let v = out
        .result
        .map_err(|f| fail(STEP_RUN, vec![program.diagnostic(&f)], Some(usage)))?;
    // Step 4: every failure, up to the maximum; not catchable, not part of
    // the run's usage. It counts steps against the default limit (F10 5.2
    // item 1, F8 6.4).
    let all = crate::conform::all(&v, &ty, max.max(1), Some(crate::conform::FREE_STEPS));
    if !all.is_empty() {
        return Err(fail(
            STEP_CONFORM,
            all.iter().map(|f| f.diagnostic()).collect(),
            Some(usage),
        ));
    }
    // Step 5: the copy reads the run's value; nothing is copied before it.
    copy(&v).map_err(|d| fail(STEP_DECODE, d, Some(usage)))
}

/// Steps 0 to 5 with T = D(H), the type derived from `H` (F1 6): the value
/// decoded into `H`. The decode of step 5 has the copy limit of 6.1 item 12,
/// 1,000,000 units whatever the environment's limits are: past it the load
/// fails at [`STEP_DECODE`] with `allocation-exceeded`, of class `limit`,
/// with no path and no span, and copies nothing.
pub fn load<H: Decode + HostType>(
    env: &Env,
    text: &str,
    vars: &dyn Vars,
    max: usize,
) -> Result<H, LoadError> {
    load_with(
        env,
        text,
        vars,
        LoadOptions {
            max,
            ..LoadOptions::default()
        },
    )
}

/// [`load`] with [`LoadOptions`]: `max`, `source_limit` (step 1) and `run`
/// (step 3 cancellation). `opts.expected` is ignored: the expected type is
/// always derived from `H`. A `source_limit` out of range is `bad-limit`, at
/// step 0. The copy limit of step 5 is the default, as for [`load`].
pub fn load_with<H: Decode + HostType>(
    env: &Env,
    text: &str,
    vars: &dyn Vars,
    opts: LoadOptions,
) -> Result<H, LoadError> {
    let parse = ParseOptions {
        source_limit: opts.source_limit,
    };
    parse
        .limit()
        .map_err(|e| fail(STEP_DECLARE, e.diagnostics, None))?;
    let ty = crate::hosttype::type_of::<H>().map_err(|e| {
        fail(
            STEP_DECLARE,
            vec![Diagnostic::bare(
                crate::diag::Phase::Declare,
                crate::diag::code::BAD_TYPE,
                e.0,
            )],
            None,
        )
    })?;
    let max = opts.max;
    run_steps(env, text, parse, ty.into_ty(), vars, max, opts.run, |v| {
        crate::decode::decode_max::<H>(v, max, COPY_LIMIT)
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::schema::SchemaOptions;
    use std::collections::BTreeMap;

    fn vars(s: &str) -> BTreeMap<String, Data> {
        let mut m = BTreeMap::new();
        m.insert("s".to_string(), Data::Str(s.to_string()));
        m
    }

    fn env() -> Env {
        Env::builder()
            .var("s", "string")
            .groups(&["json"])
            .build()
            .unwrap()
    }

    #[test]
    fn the_steps_in_order() {
        let e = env();
        let opts = |expected: Expected, max: usize| LoadOptions {
            expected,
            max,
            ..LoadOptions::default()
        };
        let r = load_value(
            &e,
            "{port: 1}",
            &vars(""),
            opts(Expected::text("{port: int}"), 1),
        );
        assert_eq!(
            r.unwrap(),
            Data::Map([("port".into(), Data::Float(1.0))].into())
        );
        let fails = |src: &str, exp: Expected, s: &str| load_value(&e, src, &vars(s), opts(exp, 3));
        assert_eq!(
            fails("{port: 1}", Expected::text("Nope"), "")
                .unwrap_err()
                .step,
            0
        );
        assert_eq!(
            fails("{port: ", Expected::text("{port: int}"), "")
                .unwrap_err()
                .step,
            1
        );
        assert_eq!(
            fails("{prot: 1}", Expected::text("{port: int}"), "")
                .unwrap_err()
                .step,
            2
        );
        assert_eq!(
            fails(
                "1 / 0 > 1 ? {port: 1} : {port: 2}",
                Expected::text("{port: int}"),
                ""
            )
            .unwrap_err()
            .step,
            2
        );
        let e3 = fails("{port: int(s)}", Expected::text("{port: int}"), "x").unwrap_err();
        assert_eq!(e3.step, 3);
        assert!(e3.usage.is_some());
        // Step 4: through `any`, and not catchable.
        let e4 = fails(
            "try { json.parse(s) } catch { {port: 0} }",
            Expected::text("{port: int}"),
            r#"{"port": "x", "debug": true}"#,
        )
        .unwrap_err();
        assert_eq!(e4.step, 4);
        assert_eq!(e4.diagnostics.len(), 2);
        assert!(e4.diagnostics[0].span.is_none());
    }

    #[test]
    fn a_schema_is_closed() {
        let e = env();
        let s = Expected::schema(
            r#"{"type": "object", "properties": {"port": {"type": "integer"}}, "required": ["port"]}"#,
            SchemaOptions {
                closed: true,
                ..SchemaOptions::default()
            },
        )
        .unwrap();
        let opts = |expected: Expected| LoadOptions {
            expected,
            max: 1,
            ..LoadOptions::default()
        };
        let r = load_value(&e, "{port: 1, prot: 2}", &vars(""), opts(s.clone()));
        assert_eq!(r.unwrap_err().step, 2);
        let r = load_value(
            &e,
            "json.parse(s)",
            &vars(r#"{"port": 1, "prot": 2}"#),
            opts(s),
        );
        let err = r.unwrap_err();
        assert_eq!(err.step, 4);
        assert_eq!(
            err.diagnostics[0].message,
            "the type does not allow key \"prot\""
        );
    }

    #[test]
    fn into_a_host_type() {
        let e = env();
        let got = load::<BTreeMap<String, u8>>(&e, "{a: 1, b: 2}", &vars(""), 1).unwrap();
        assert_eq!(got.get("b"), Some(&2));
        let err = load::<BTreeMap<String, u8>>(&e, "{a: 300}", &vars(""), 1).unwrap_err();
        assert_eq!(err.step, 5);
    }

    /// F10 6.1 item 12: 50 references to one string of weight 6,400,000
    /// count 51 + 5,000,000, past the copy limit of a load, which is the
    /// default whatever the environment's limits are. Both loads fail at
    /// step 5 and copy nothing.
    #[test]
    fn a_load_has_the_copy_limit() {
        let e = Env::builder()
            .limits(crate::Limits {
                allocation: None,
                ..crate::Limits::default()
            })
            .build()
            .unwrap();
        let refs = ["s"; 50].join(", ");
        let src = format!("const s = \"a\".repeat(6400000); [{refs}]");
        let t = std::time::Instant::now();
        let err = load::<Vec<String>>(&e, &src, &crate::NoVars, 1).unwrap_err();
        assert_eq!(err.step, STEP_DECODE);
        assert_eq!(err.diagnostics.len(), 1);
        let d = &err.diagnostics[0];
        assert_eq!((d.code, d.class), ("allocation-exceeded", Some("limit")));
        assert!(d.path.is_none() && d.span.is_none());
        assert!(err.usage.is_some());
        let err = load_value(&e, &src, &crate::NoVars, LoadOptions::default()).unwrap_err();
        assert_eq!(err.step, STEP_DECODE);
        assert_eq!(err.diagnostics[0].code, "allocation-exceeded");
        assert!(t.elapsed() < std::time::Duration::from_secs(5));
        // Ten references count 11 + 1,000,000: refused. Nine pass.
        let nine = format!("const s = \"a\".repeat(6400000); [{}]", ["s"; 9].join(", "));
        assert_eq!(
            load::<Vec<String>>(&e, &nine, &crate::NoVars, 1)
                .unwrap()
                .len(),
            9
        );
    }

    #[test]
    fn no_result_program_fails_step_declare() {
        let e = Env::default();
        let src = "export const f = (x: int) => x + 1;";
        let err = load_value(&e, src, &crate::NoVars, LoadOptions::default()).unwrap_err();
        assert_eq!(err.step, STEP_DECLARE);
        assert_eq!(err.diagnostics[0].phase, crate::Phase::Declare);
        assert_eq!(err.diagnostics[0].code, "no-result");

        let err = load::<i64>(&e, src, &crate::NoVars, 1).unwrap_err();
        assert_eq!(err.step, STEP_DECLARE);
        assert_eq!(err.diagnostics[0].phase, crate::Phase::Declare);
        assert_eq!(err.diagnostics[0].code, "no-result");
    }

    #[test]
    fn load_value_rejects_bad_num_opaque_and_deep_nesting() {
        let e = Env::builder()
            .var("x", "any")
            .opaque("Tok")
            .build()
            .unwrap();

        // Out-of-range host number inside a container (not read during run).
        let mut v_bad = BTreeMap::new();
        v_bad.insert("x".to_string(), Data::List(vec![Data::Float(f64::NAN)]));
        let err = load_value(&e, "x", &v_bad, LoadOptions::default()).unwrap_err();
        assert_eq!(err.step, STEP_DECODE);
        assert_eq!(err.diagnostics[0].code, "number-range");

        // Opaque value.
        let mut v_op = BTreeMap::new();
        v_op.insert(
            "x".to_string(),
            Data::Opaque(crate::host::OpaqueRef::new("Tok", 1u64)),
        );
        let err = load_value(&e, "x", &v_op, LoadOptions::default()).unwrap_err();
        assert_eq!(err.step, STEP_DECODE);
        assert_eq!(err.diagnostics[0].code, "not-conforming");

        // Nesting past 200 levels (200 ok, 201 fails with depth-exceeded).
        let mut d200 = Data::Int(1);
        for _ in 0..200 {
            d200 = Data::List(vec![d200]);
        }
        let mut v200 = BTreeMap::new();
        v200.insert("x".to_string(), d200.clone());
        assert!(load_value(&e, "x", &v200, LoadOptions::default()).is_ok());

        let mut v201 = BTreeMap::new();
        v201.insert("x".to_string(), Data::List(vec![d200]));
        let err = load_value(&e, "x", &v201, LoadOptions::default()).unwrap_err();
        assert_eq!(err.step, STEP_DECODE);
        assert_eq!(err.diagnostics[0].code, "depth-exceeded");
    }
}
