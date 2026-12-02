//! Package F1: the description of a type, a signature and an environment,
//! and an environment built from a description
//! (`spec/packages/f01-host-types.md` 5).

use crate::check::ty::{print, sig_type, Put, Text};
use crate::diag::{code, Diagnostic, Error, Phase};
use crate::env::{Env, Limits};
use crate::json::{self, Json};
use crate::types::text::{Bound, ParamType, Sig};
use std::fmt;

/// A signature printed (5.2). `opaque` is the environment's opaque types.
pub fn print_sig<N: crate::check::ty::TypeNames + ?Sized>(sig: &Sig, opaque: &N) -> String {
    let mut out = Text::unlimited();
    let _ = write_sig(sig, opaque, &mut out);
    out.finish()
}

/// A signature printed up to `limit` code points, stopping once full (R440).
pub(crate) fn print_sig_limit<N: crate::check::ty::TypeNames + ?Sized>(
    sig: &Sig,
    opaque: &N,
    limit: usize,
) -> String {
    let mut out = Text::limited(limit);
    let _ = write_sig(sig, opaque, &mut out);
    out.finish()
}

fn write_sig<N: crate::check::ty::TypeNames + ?Sized>(
    sig: &Sig,
    opaque: &N,
    out: &mut Text,
) -> Put {
    out.put("(")?;
    for (i, p) in sig.params.iter().enumerate() {
        if i > 0 {
            out.put(", ")?;
        }
        if p.rest {
            out.put("...")?;
        }
        out.put(&p.name)?;
        if p.optional {
            out.put("?")?;
        }
        out.put(": ")?;
        match &p.ty {
            ParamType::Type(t) => out.ty(&sig_type(t, opaque))?,
            // A host signature has no parameter of a function type
            // (`03-host.md` 3.3.4); a library one is printed for
            // completeness.
            ParamType::Fn(f) => {
                out.put("(")?;
                for (j, (n, t)) in f.params.iter().enumerate() {
                    if j > 0 {
                        out.put(", ")?;
                    }
                    out.put(n)?;
                    out.put(": ")?;
                    out.ty(&sig_type(t, opaque))?;
                }
                out.put(") => ")?;
                match &f.result {
                    Some(r) => out.ty(&sig_type(r, opaque))?,
                    None => out.put("any")?,
                }
            }
        }
    }
    out.put(") => ")?;
    out.ty(&sig_type(&sig.result, opaque))?;
    if sig.fails {
        out.put(" !")?;
    }
    if !sig.bounds.is_empty() {
        let mut bounds = sig.bounds.clone();
        bounds.sort_by_key(|b| b.0);
        out.put(" where ")?;
        for (i, (v, b)) in bounds.iter().enumerate() {
            if i > 0 {
                out.put(", ")?;
            }
            let name = match b {
                Bound::Ordered => "ordered",
                Bound::Number => "number",
            };
            let mut buf = [0u8; 4];
            out.put(v.encode_utf8(&mut buf))?;
            out.put(": ")?;
            out.put(name)?;
        }
    }
    Ok(())
}

fn obj(mut entries: Vec<(String, Json)>) -> Json {
    entries.sort_by(|a, b| a.0.cmp(&b.0));
    Json::Obj(entries)
}

fn limit(n: Option<u64>) -> Json {
    match n {
        Some(n) => Json::Num(n as f64),
        None => Json::Null,
    }
}

impl Env {
    /// The description of the environment (5.3), with the keys of every
    /// object in code point order.
    pub(crate) fn description(&self) -> Json {
        let d = self.data();
        let variables = d
            .vars
            .iter()
            .zip(&d.var_types)
            .map(|(n, t)| (n.clone(), Json::Str(print(t))))
            .collect();
        let functions = d
            .functions
            .iter()
            .map(|f| {
                (
                    f.name.clone(),
                    Json::Str(print_sig(&f.sig, f.names(&d.names))),
                )
            })
            .collect();
        let opaque = d
            .opaque
            .iter()
            .map(|o| {
                let methods = d
                    .methods
                    .iter()
                    .filter(|m| m.type_name == *o)
                    .map(|m| {
                        (
                            m.name.clone(),
                            Json::Str(print_sig(&m.sig, m.names(&d.names))),
                        )
                    })
                    .collect();
                (o.clone(), obj(methods))
            })
            .collect();
        let mut reject = d.reject.clone();
        reject.sort();
        reject.dedup();
        let mut entries = Vec::new();
        // F14 9.1: the host facts, present only when there is one.
        if !d.facts.is_empty() {
            entries.push((
                "facts".to_string(),
                Json::Arr(
                    self.fact_names()
                        .into_iter()
                        .map(|f| {
                            obj(vec![(
                                "someNotNull".to_string(),
                                Json::Arr(f.into_iter().map(Json::Str).collect()),
                            )])
                        })
                        .collect(),
                ),
            ));
        }
        // F6 2.7: the groups on, present only when there is one.
        if !d.groups.is_empty() {
            entries.push((
                "groups".to_string(),
                Json::Arr(d.groups.iter().cloned().map(Json::Str).collect()),
            ));
        }
        // F4 8, F17 12.4 item 3: the named types and the recursive types,
        // present only when there is one. A recursive type prints by its
        // unfolding, in which its own name stands for itself.
        let mut types: Vec<(String, Json)> = Vec::new();
        for (n, t) in &d.names.named {
            let shown = match t.refs.iter().next() {
                Some(r) if t.is_one_ref() && r.name() == n => t.view().into_owned(),
                _ => t.clone(),
            };
            types.push((n.clone(), Json::Str(print(&shown))));
        }
        let sigs = crate::env::sig_tys(&d.functions, &d.methods, &d.names);
        let reached = crate::check::ty::reach(
            d.names
                .named
                .iter()
                .map(|(_, t)| t)
                .chain(d.var_types.iter())
                .chain(sigs.iter()),
        );
        let mut shown: std::collections::HashSet<String> =
            types.iter().map(|(n, _)| n.clone()).collect();
        for r in reached {
            if !shown.insert(r.name().to_string()) {
                continue;
            }
            if let Some(u) = r.unfolding() {
                types.push((r.name().to_string(), Json::Str(print(&u))));
            }
        }
        if !types.is_empty() {
            entries.push(("types".to_string(), obj(types)));
        }
        entries.extend(vec![
            ("version".into(), Json::Str("3.0".into())),
            ("variables".into(), obj(variables)),
            ("functions".into(), obj(functions)),
            ("opaque".into(), obj(opaque)),
            (
                "removed".into(),
                Json::Arr(self.removed_names().into_iter().map(Json::Str).collect()),
            ),
            (
                "reject".into(),
                Json::Arr(reject.into_iter().map(Json::Str).collect()),
            ),
            (
                "limits".into(),
                obj(vec![
                    ("steps".into(), limit(d.limits.steps)),
                    ("allocation".into(), limit(d.limits.allocation)),
                    ("depth".into(), Json::Num(d.limits.depth as f64)),
                    ("chain".into(), Json::Num(d.limits.chain as f64)),
                    ("variants".into(), Json::Num(d.limits.variants as f64)),
                    ("merges".into(), Json::Num(d.limits.merges as f64)),
                ]),
            ),
        ]);
        obj(entries)
    }

    /// The text of the description (5.3 item 5): its JSON form, which two
    /// implementations give alike for one environment.
    pub fn description_text(&self) -> String {
        json::to_text(&self.description())
    }

    /// An environment built from a description (5.4): for check only. Each
    /// type text is read on its own. Its functions and methods have no
    /// implementation, so a compile against it fails with
    /// `no-implementation` while it declares one.
    pub(crate) fn from_description_json(d: &Json) -> Result<Env, DescriptionError> {
        let form = |m: &str| DescriptionError::Form(m.to_string());
        let o = d
            .as_obj()
            .ok_or_else(|| form("a description is a JSON object"))?;
        const KEYS: [&str; 10] = [
            "facts",
            "groups",
            "types",
            "version",
            "variables",
            "functions",
            "opaque",
            "removed",
            "reject",
            "limits",
        ];
        for (k, _) in o {
            if !KEYS.contains(&k.as_str()) {
                return Err(form(&format!("a description has no key {k:?}")));
            }
        }
        let get = |k: &str| {
            d.get(k)
                .ok_or_else(|| form(&format!("the key {k} is missing")))
        };
        let strings_of =
            |v: &Json, what: &str| -> Result<Vec<(String, String)>, DescriptionError> {
                let m = v
                    .as_obj()
                    .ok_or_else(|| form(&format!("{what} is not an object")))?;
                m.iter()
                    .map(|(k, x)| {
                        x.as_str()
                            .map(|s| (k.clone(), s.to_string()))
                            .ok_or_else(|| form(&format!("{what}.{k} is not a string")))
                    })
                    .collect()
            };
        let list_of = |v: &Json, what: &str| -> Result<Vec<String>, DescriptionError> {
            let a = v
                .as_arr()
                .ok_or_else(|| form(&format!("{what} is not an array")))?;
            a.iter()
                .map(|x| {
                    x.as_str()
                        .map(String::from)
                        .ok_or_else(|| form(&format!("{what} holds a value that is not a string")))
                })
                .collect()
        };
        let mut b = Env::builder();
        let version = get("version")?
            .as_str()
            .ok_or_else(|| form("version is not a string"))?;
        b = b.version(version);
        if let Some(g) = d.get("groups") {
            for name in list_of(g, "groups")? {
                b = b.groups(&[&name]);
            }
        }
        // F4 8 item 3: each entry of `types` is a named type by type text.
        if let Some(t) = d.get("types") {
            for (name, text) in strings_of(t, "types")? {
                b = b.named_type(&name, &text);
            }
        }
        for (name, text) in strings_of(get("variables")?, "variables")? {
            b = b.var(&name, &text);
        }
        // F14 9.2: each entry of `facts` is a host fact.
        if let Some(f) = d.get("facts") {
            let a = f.as_arr().ok_or_else(|| form("facts is not an array"))?;
            for e in a {
                let m = e
                    .as_obj()
                    .filter(|m| m.len() == 1)
                    .ok_or_else(|| form("an entry of facts is not {\"someNotNull\": [names]}"))?;
                let names = m
                    .iter()
                    .find(|(k, _)| k == "someNotNull")
                    .ok_or_else(|| form("an entry of facts has a key other than someNotNull"))?;
                let names = list_of(&names.1, "facts.someNotNull")?;
                let names: Vec<&str> = names.iter().map(String::as_str).collect();
                b = b.some_not_null(&names);
            }
        }
        for (name, text) in strings_of(get("functions")?, "functions")? {
            b = b.function_decl(&name, &text, None);
        }
        let opaque = get("opaque")?
            .as_obj()
            .ok_or_else(|| form("opaque is not an object"))?;
        for (t, methods) in opaque {
            b = b.opaque(t);
            for (m, text) in strings_of(methods, &format!("opaque.{t}"))? {
                b = b.method_decl(&format!("{t}.{m}"), &text, None);
            }
        }
        for r in list_of(get("removed")?, "removed")? {
            b = b.without(&[&r]);
        }
        let reject = list_of(get("reject")?, "reject")?;
        let reject: Vec<&str> = reject.iter().map(String::as_str).collect();
        b = b.reject(&reject);
        // Limits (`f01-host-types.md` 5.4 item 2): a negative or fractional number is `bad-limit`; a
        // value of another JSON kind, or a missing key, is a form error.
        let l = get("limits")?;
        let lo = l.as_obj().ok_or_else(|| form("limits is not an object"))?;
        for (k, _) in lo {
            if ![
                "steps",
                "allocation",
                "depth",
                "chain",
                "variants",
                "merges",
            ]
            .contains(&k.as_str())
            {
                return Err(form(&format!("limits has no key {k:?}")));
            }
        }
        let mut bad: Vec<Diagnostic> = Vec::new();
        let mut count = |k: &str, nullable: bool| -> Result<Option<f64>, DescriptionError> {
            match l.get(k) {
                None => Err(form(&format!("limits.{k} is missing"))),
                Some(Json::Null) if nullable => Ok(None),
                Some(Json::Num(n)) => {
                    let ok = *n >= 0.0 && crate::value::is_whole(*n);
                    if !ok {
                        bad.push(Diagnostic::bare(
                            Phase::Declare,
                            code::BAD_LIMIT,
                            format!("the {k} limit {n} is not a whole number of 0 or more"),
                        ));
                    }
                    Ok(if ok { Some(*n) } else { None })
                }
                Some(_) => Err(form(&format!("limits.{k} is not a number"))),
            }
        };
        let defaults = Limits::default();
        let steps = count("steps", true)?;
        let allocation = count("allocation", true)?;
        let depth = count("depth", false)?;
        let chain = count("chain", false)?;
        let variants = count("variants", false)?;
        let merges = count("merges", false)?;
        let null_or = |k: &str| matches!(l.get(k), Some(Json::Null));
        let limits = Limits {
            steps: match steps {
                Some(n) => Some(n as u64),
                None if null_or("steps") => None,
                None => defaults.steps,
            },
            allocation: match allocation {
                Some(n) => Some(n as u64),
                None if null_or("allocation") => None,
                None => defaults.allocation,
            },
            // A depth outside 1 to 400 is reported by the builder.
            depth: match depth {
                Some(n) if n <= 400.0 => n as u32,
                Some(_) => 0,
                None => defaults.depth,
            },
            // F1 5.1 item 2: neither deadline is described, so each takes
            // its default: the run's off, the check's one second.
            deadline: defaults.deadline,
            check_deadline: defaults.check_deadline,
            // `03-host.md` 3.6.1: a count out of its range is reported by
            // the builder (an `as` saturates past `u32::MAX`).
            chain: chain.map_or(defaults.chain, |n| n as u32),
            variants: variants.map_or(defaults.variants, |n| n as u32),
            merges: merges.map_or(defaults.merges, |n| n as u32),
        };
        b = b.limits(limits);
        match b.build() {
            Ok(env) if bad.is_empty() => Ok(env),
            Ok(_) => Err(DescriptionError::Declare(Error {
                phase: Phase::Declare,
                diagnostics: bad,
            })),
            Err(mut e) => {
                e.diagnostics.extend(bad);
                Err(DescriptionError::Declare(e))
            }
        }
    }

    /// The description of the environment (5.3) as host data: a map, whose
    /// keys are in code point order. [`Env::description_text`] gives its
    /// JSON text.
    pub fn describe(&self) -> crate::host::Data {
        fn data(j: &Json) -> crate::host::Data {
            use crate::host::Data;
            match j {
                Json::Null => Data::Null,
                Json::Bool(b) => Data::Bool(*b),
                Json::Num(n)
                    if crate::value::is_whole(*n) && n.abs() < 9.007_199_254_740_992e15 =>
                {
                    Data::Int(*n as i64)
                }
                Json::Num(n) => Data::Float(*n),
                Json::Str(s) => Data::Str(s.clone()),
                Json::Arr(a) => Data::List(a.iter().map(data).collect()),
                Json::Obj(o) => Data::Map(o.iter().map(|(k, v)| (k.clone(), data(v))).collect()),
            }
        }
        data(&self.description())
    }

    /// An environment built from a description's JSON text (5.4): for check
    /// only. Each type text is read on its own. Its functions and methods
    /// have no implementation, so a compile against it fails with
    /// `no-implementation` while it declares one; [`Env::with`] adds them.
    ///
    /// An error of a declaration is [`DescriptionError::Declare`], which
    /// holds the `Error`; text that is not a description at all is
    /// [`DescriptionError::Form`], with no diagnostic code (`05-host-api.md`
    /// E.3).
    pub fn from_description(text: &str) -> Result<Env, DescriptionError> {
        let d = json::parse(text).map_err(DescriptionError::Form)?;
        Env::from_description_json(&d)
    }
}

/// Why an environment could not be built from a description (5.4 item 2).
#[derive(Debug)]
pub enum DescriptionError {
    /// The description is not a JSON object of the form of 5.3: the
    /// binding's own error.
    Form(String),
    /// What it declares has `declare` errors (`03-host.md` 3.3.4).
    Declare(Error),
}

impl fmt::Display for DescriptionError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            DescriptionError::Form(m) => write!(f, "not a description: {m}"),
            DescriptionError::Declare(e) => {
                let codes: Vec<String> = e
                    .diagnostics
                    .iter()
                    .map(|d| format!("{}: {}", d.code, d.message))
                    .collect();
                write!(f, "declare errors: {}", codes.join("; "))
            }
        }
    }
}

impl std::error::Error for DescriptionError {}
