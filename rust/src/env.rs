//! The environment (`03-host.md` 3.3): declarations, and the errors of
//! phase `declare`.

use crate::check::ty::{from_text, Names, Ty};
use crate::diag::{code, Diagnostic, Error, Phase};
use crate::eval::Call;
use crate::host::{Data, HostError};
use crate::hosttype::{opaque_names, type_of, HostType};
use crate::json::Json;
use crate::library;
use crate::schema::SchemaOptions;
use crate::types::text::{parse_sig, parse_type, Rest, Sig, Type};
use crate::value::Value;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::sync::Arc;
use std::time::Duration;

/// The implementation of a host function or method. A method receives its
/// receiver as the first value.
pub type HostImpl =
    Arc<dyn Fn(&mut Call<'_>, &[Value<'_>]) -> Result<Data, HostError> + Send + Sync>;

#[derive(Clone)]
pub struct HostFn {
    /// The full name, `geo.distance` or `rate`.
    pub name: String,
    pub namespace: Option<String>,
    pub base: String,
    pub sig: Sig,
    pub imp: Option<HostImpl>,
    /// F16 11.6: its documentation, or none.
    pub doc: Option<Arc<str>>,
    /// The type names of the environment that declared it, where a child
    /// inherits it and declares again a named type it may use (`Scope`).
    pub scope: Scope,
}

#[derive(Clone)]
pub struct HostMethod {
    pub type_name: String,
    pub name: String,
    pub sig: Sig,
    pub imp: Option<HostImpl>,
    /// F16 11.6: its documentation, or none.
    pub doc: Option<Arc<str>>,
    /// As for a function (`HostFn::scope`).
    pub scope: Scope,
}

/// The type names a host function's or method's signature is resolved
/// against: those of the environment that declared it. A child that
/// declares a named type again replaces it in the child only, and a type of
/// the parent that used the name keeps the type it had (`f04-conversion.md`
/// 3.4 item 1), so what a child inherits keeps its parent's names. `None`:
/// the names of the environment that holds it.
pub type Scope = Option<Arc<Names>>;

impl HostFn {
    /// The type names its signature is resolved against, in an environment
    /// whose own names are `own`.
    pub fn names<'a>(&'a self, own: &'a Names) -> &'a Names {
        self.scope.as_deref().unwrap_or(own)
    }
}

impl HostMethod {
    /// As `HostFn::names`.
    pub fn names<'a>(&'a self, own: &'a Names) -> &'a Names {
        self.scope.as_deref().unwrap_or(own)
    }
}

/// The limits of a run and of a check (`03-host.md` 3.6.1). `None` turns
/// a limit off. A limit not given takes its default: build from
/// `Limits::default()`, or from a parent's `env.limits()`, and change the
/// fields you mean to.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Limits {
    /// Maximum evaluation steps (default `Some(1_000_000)`); `None` turns it off.
    pub steps: Option<u64>,
    /// Maximum allocation units (default `Some(1_000_000)`); `None` turns it off.
    pub allocation: Option<u64>,
    /// From 1 to 400 (`03-host.md` 3.6.1). The stack a run needs grows
    /// with it: the crate's documentation (Stack) gives the figures.
    pub depth: u32,
    /// Wall-clock deadline measured from the start of a run (default `None`).
    pub deadline: Option<Duration>,
    /// Wall-clock deadline measured from the start of each check (default
    /// `Some(`[`Limits::DEFAULT_CHECK_DEADLINE`]`)`, one second; `None`
    /// turns it off; `05-types.md` 20.8). A check past it fails with the
    /// one diagnostic `check-limit`, phase `check`, no span; completion and
    /// hover give their empty result. A run does not read it. A host whose
    /// programs are large sets a longer one or turns it off.
    pub check_deadline: Option<Duration>,
    /// The links of one chain at most, from 1 to [`Limits::MAX_CHAIN`]
    /// (default and most 256; `01-language.md` 13.3, `05-types.md` 20.9).
    /// The parse always applies 256; the check applies a lower limit: a
    /// chain past it is `check-limit`, template `chain`, the one
    /// diagnostic of the check. A program compiled without a check is held
    /// to 256.
    pub chain: u32,
    /// The variants of one union in a program type, and of the Unite of
    /// two facts, at most, from 1 to [`Limits::MAX_VARIANTS`] (default and
    /// most 256; F5 2.6). Over it a program type is `check-limit`, template
    /// `variants`. Type text and schemas the host declares stay at 256.
    pub variants: u32,
    /// The entries of one map literal that are a spread or a computed key
    /// at most, from 0 to [`Limits::MAX_MERGES`] (default and most 32;
    /// `05-types.md` 20.9). Over it the map literal is `check-limit`,
    /// template `merges`.
    pub merges: u32,
}

impl Limits {
    /// The check deadline of an environment that gives none: one second
    /// (`05-types.md` 20.8 item 1).
    pub const DEFAULT_CHECK_DEADLINE: Duration = Duration::from_secs(1);
    /// The default and the most of [`Limits::chain`].
    pub const MAX_CHAIN: u32 = 256;
    /// The default and the most of [`Limits::variants`].
    pub const MAX_VARIANTS: u32 = 256;
    /// The default and the most of [`Limits::merges`].
    pub const MAX_MERGES: u32 = 32;
}

impl Default for Limits {
    fn default() -> Limits {
        Limits {
            steps: Some(1_000_000),
            allocation: Some(1_000_000),
            depth: 200,
            deadline: None,
            check_deadline: Some(Limits::DEFAULT_CHECK_DEADLINE),
            chain: Limits::MAX_CHAIN,
            variants: Limits::MAX_VARIANTS,
            merges: Limits::MAX_MERGES,
        }
    }
}

pub struct EnvData {
    pub vars: Vec<String>,
    /// The type of each variable, as the checker reads it.
    pub var_types: Vec<crate::check::ty::Ty>,
    pub functions: Vec<HostFn>,
    pub opaque: Vec<String>,
    /// The opaque types and the named types (F4 3), which type text names.
    pub names: Names,
    pub methods: Vec<HostMethod>,
    pub limits: Limits,
    pub reject: Vec<String>,
    /// The removed library entries (`03-host.md` 3.3.1 item 6), as indices
    /// of `library::records()`, in order and each once; a group's constant
    /// is `records().len()` plus its index.
    pub removed: Vec<usize>,
    /// F6: the opt-in groups that are on, in code point order.
    pub groups: Vec<String>,
    /// F14: the host facts `someNotNull`, each a set of variables by index
    /// into `vars`, its members in code point order of their names; each
    /// distinct set once, in the order of `f14-host-facts.md` 9.1.
    pub facts: Vec<Vec<u32>>,
    /// F16 11.6: the documentation of the opaque types that have one.
    pub opaque_docs: BTreeMap<String, Arc<str>>,
}

/// A built environment. It does not change, and is cheap to clone and safe
/// to share between threads.
#[derive(Clone)]
pub struct Env {
    pub(crate) data: Arc<EnvData>,
}

impl Default for Env {
    fn default() -> Env {
        Env::builder()
            .build()
            .expect("the default environment builds")
    }
}

impl Env {
    /// Start building a new environment (`03-host.md` 3.3).
    pub fn builder() -> EnvBuilder {
        EnvBuilder::default()
    }

    pub(crate) fn data(&self) -> &EnvData {
        &self.data
    }

    /// The limits of a run in this environment (`03-host.md` 3.6.1). A
    /// child takes a whole `Limits`, so a host that changes one limit
    /// starts from these: `Limits { steps, ..env.limits() }`.
    pub fn limits(&self) -> Limits {
        self.data.limits
    }

    pub(crate) fn function(&self, name: &str) -> Option<usize> {
        self.data.functions.iter().position(|f| f.name == name)
    }

    pub(crate) fn is_namespace(&self, name: &str) -> bool {
        self.data.groups.iter().any(|g| g == name)
            || self
                .data
                .functions
                .iter()
                .any(|f| f.namespace.as_deref() == Some(name))
    }

    /// Whether an opt-in group is on (`f06-groups.md` 2.1).
    pub(crate) fn group_on(&self, name: &str) -> bool {
        self.data.groups.iter().any(|g| g == name)
    }

    /// The value of a constant `ns.name` of a group that is on, not removed
    /// (`f06-groups.md` 2.4 item 2).
    pub(crate) fn constant(&self, ns: &str, name: &str) -> Option<f64> {
        let full = format!("{ns}.{name}");
        let n = library::records().len();
        library::constants()
            .iter()
            .enumerate()
            .find(|(i, c)| {
                c.name == full && self.group_on(&c.group) && !self.data.removed.contains(&(n + i))
            })
            .map(|(_, c)| c.value)
    }

    pub(crate) fn method(&self, type_name: &str, name: &str) -> Option<usize> {
        self.data
            .methods
            .iter()
            .position(|m| m.type_name == type_name && m.name == name)
    }

    /// A type text resolved by the environment, as declared type text (F4
    /// 7.1 item 4): its names are the opaque and named types. An error is
    /// the `declare` error `bad-type`.
    pub fn parse_type(&self, text: &str) -> Result<crate::typ::Type, Error> {
        self.ty(text).map(crate::typ::Type::from_ty)
    }

    pub(crate) fn ty(&self, text: &str) -> Result<Ty, Error> {
        let bad = |m: String| Error::one(Diagnostic::bare(Phase::Declare, code::BAD_TYPE, m));
        let t = parse_type(text).map_err(|e| bad(e.to_string()))?;
        from_text(&t, &self.data.names, None).map_err(bad)
    }

    /// The names of the library entries the environment has (`03-host.md`
    /// 3.3.1, `05-host-api.md` E.2 item 8). Removed entries are not in it.
    pub fn library_names(&self) -> LibraryNames {
        let mut out = LibraryNames {
            functions: Vec::new(),
            namespaces: self.data.groups.clone(),
            group_functions: Vec::new(),
            methods: ["string", "list", "map"]
                .into_iter()
                .map(|k| (k.to_string(), Vec::new()))
                .collect(),
        };
        for (i, r) in library::records().iter().enumerate() {
            if self.data.removed.contains(&i) {
                continue;
            }
            match (&r.group, r.receiver) {
                (Some(g), _) if self.group_on(g) => out.group_functions.push(r.name.clone()),
                (Some(_), _) => {}
                (None, None) => out.functions.push(r.name.clone()),
                (None, Some(k)) => {
                    let key = match k {
                        crate::value::Kind::String => "string",
                        crate::value::Kind::List => "list",
                        _ => "map",
                    };
                    out.methods
                        .entry(key.to_string())
                        .or_default()
                        .push(r.name.clone());
                }
            }
        }
        for l in [
            &mut out.functions,
            &mut out.namespaces,
            &mut out.group_functions,
        ]
        .into_iter()
        .chain(out.methods.values_mut())
        {
            l.sort();
            l.dedup();
        }
        out
    }

    /// The library function of a name that the environment has: not
    /// removed.
    pub(crate) fn lib_function(&self, name: &str) -> Option<usize> {
        library::function(name).filter(|&i| {
            !self.data.removed.contains(&i)
                && library::records()[i]
                    .group
                    .as_ref()
                    .is_none_or(|g| self.group_on(g))
        })
    }

    /// The library method of a kind and a name that the environment has.
    pub(crate) fn lib_method(&self, kind: crate::value::Kind, name: &str) -> Option<usize> {
        library::method(kind, name).filter(|i| !self.data.removed.contains(i))
    }

    /// The names of the removed entries, as 3.3.1 writes them, in code point
    /// order.
    pub(crate) fn removed_names(&self) -> Vec<String> {
        let mut out: Vec<String> = self
            .data
            .removed
            .iter()
            .map(|&i| library::entry_name(i))
            .collect();
        out.sort();
        out
    }

    /// A child environment (`03-host.md` 3.3.2, `f14-host-facts.md` 3.3):
    /// its declarations are added to this one's, and a name it declares
    /// replaces this one's, in the child only. It may remove further entries
    /// and cannot bring one back. Its rejected classes and limits, when
    /// given, apply in it only.
    pub fn with(&self) -> EnvBuilder {
        EnvBuilder {
            parent: Some(self.clone()),
            ..EnvBuilder::default()
        }
    }

    /// F14: the host facts that have the variable `v` as a member.
    pub(crate) fn facts_of_var(&self, v: u32) -> impl Iterator<Item = &[u32]> {
        self.data
            .facts
            .iter()
            .filter(move |f| f.contains(&v))
            .map(|f| f.as_slice())
    }

    /// F14 4.1: whether the variable `v` is a member of some host fact.
    pub(crate) fn is_member(&self, v: u32) -> bool {
        self.data.facts.iter().any(|f| f.contains(&v))
    }

    /// F14 9.1: the host facts by the names of their members.
    pub(crate) fn fact_names(&self) -> Vec<Vec<String>> {
        let d = &self.data;
        d.facts
            .iter()
            .map(|f| f.iter().map(|&v| d.vars[v as usize].clone()).collect())
            .collect()
    }
}

/// The library entries an environment has (`05-host-api.md` E.2 item 8),
/// each list sorted.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct LibraryNames {
    /// The functions called by name: `len`.
    pub functions: Vec<String>,
    /// The opt-in groups that are on: `json`.
    pub namespaces: Vec<String>,
    /// The functions of those groups, by full name: `json.parse`.
    pub group_functions: Vec<String>,
    /// The methods by the kind of their receiver: `string`, `list`, `map`.
    pub methods: std::collections::BTreeMap<String, Vec<String>>,
}

/// The six check classes (`05-types.md` 17).
pub const CHECK_CLASSES: [&str; 6] = [
    "constant-condition",
    "dynamic",
    "index",
    "divide",
    "value",
    "host",
];

/// A `Name` of `01-language.md` 2.4: a word that is not reserved and not
/// `_`.
pub fn is_name(s: &str) -> bool {
    let b = s.as_bytes();
    !b.is_empty()
        && (b[0].is_ascii_alphabetic() || b[0] == b'_')
        && b.iter().all(|c| c.is_ascii_alphanumeric() || *c == b'_')
        && crate::syntax::token::is_name(s)
}

const RESERVED_NAMESPACES: [&str; 5] = ["json", "time", "math", "base64", "regexp"];

/// A named type's declaration (F4 3.1).
#[derive(Clone)]
enum NamedDecl {
    Text(String),
    Schema(Json, SchemaOptions),
    /// A type the host built, or the error of reading its schema.
    Type(Result<Ty, String>),
}

/// A variable declared alone: in type text, or by a JSON Schema (F1).
#[derive(Clone)]
enum VarDecl {
    Text(String),
    Schema(Json, SchemaOptions),
    /// A type derived from a host type (F1 6), or why it could not be.
    Host(Result<Ty, String>),
}

/// Builder for an immutable [`Env`] (`03-host.md` 3.3). Start from
/// [`Env::builder`] or [`Env::with`] and finish with [`EnvBuilder::build`].
#[derive(Default)]
pub struct EnvBuilder {
    version: Option<String>,
    vars: Option<String>,
    one_vars: Vec<(String, VarDecl)>,
    functions: Vec<(String, String, Option<HostImpl>)>,
    opaque: Vec<String>,
    /// F4: named types, in the order declared.
    named: Vec<(String, NamedDecl)>,
    methods: Vec<(String, String, Option<HostImpl>)>,
    reject: Option<Vec<String>>,
    limits: Option<Limits>,
    removed: Vec<String>,
    groups: Vec<String>,
    /// F14: the host facts `someNotNull` declared, as written.
    facts: Vec<Vec<String>>,
    /// F16 11.6: the documentation given, by what it documents.
    docs: Vec<(DocOf, String)>,
    parent: Option<Env>,
}

/// What a `Doc` documents (F16 11.6).
#[derive(Clone, PartialEq, Eq)]
enum DocOf {
    Function(String),
    Method(String, String),
    Opaque(String),
}

impl EnvBuilder {
    /// A host fact `someNotNull` (`f14-host-facts.md` 2.2): in every run, at
    /// least one of these variables is not null. It does not fail here: the
    /// names are tested by `build`, when every variable is known (3.3).
    pub fn some_not_null(mut self, names: &[&str]) -> Self {
        self.facts
            .push(names.iter().map(|n| n.to_string()).collect());
        self
    }

    /// Turn opt-in groups on: `json`, `time`, `math` or `base64`
    /// (`f06-groups.md` 2.1). Another name is the `declare` error `bad-name`.
    pub fn groups(mut self, names: &[&str]) -> Self {
        self.groups.extend(names.iter().map(|n| n.to_string()));
        self
    }

    /// Library entries the environment does not have (`03-host.md` 3.3.1):
    /// a function by its name, `len`; a method by its receiver's kind, a dot
    /// and its name, `string.repeat`, `list.map`, `map.keys`; a group by its
    /// name, `core`. A name that is no entry is the `declare` error
    /// `bad-name`.
    pub fn without(mut self, entries: &[&str]) -> Self {
        self.removed.extend(entries.iter().map(|e| e.to_string()));
        self
    }

    /// The specification version the environment wants (`03-host.md` 3.9).
    /// Only `"3.0"` is offered; any other version fails with `unsupported-version`.
    pub fn version(mut self, v: &str) -> Self {
        self.version = Some(v.to_string());
        self
    }

    /// The variables, as one record type: `{input: {...}, limit: int}`.
    pub fn var_record(mut self, record: &str) -> Self {
        self.vars = Some(record.to_string());
        self
    }

    /// One variable and its type text, read on its own as declared type
    /// text (`05-types.md` 19.5), not inside the record of `vars`: its type
    /// may be 64 deep.
    pub fn var(mut self, name: &str, ty: &str) -> Self {
        self.one_vars
            .push((name.to_string(), VarDecl::Text(ty.to_string())));
        self
    }

    /// A variable declared by a JSON Schema, given as JSON text, with the
    /// options given (F1, `f01-host-types.md` 2). Its type is M(S); the
    /// schema is not kept. An error in the schema is the `declare` error
    /// `bad-type`.
    pub fn var_schema(mut self, name: &str, schema: &str, opts: SchemaOptions) -> Self {
        let decl = match crate::json::parse(schema) {
            Ok(j) => VarDecl::Schema(j, opts),
            Err(e) => VarDecl::Host(Err(format!("the schema is not JSON: {e}"))),
        };
        self.one_vars.push((name.to_string(), decl));
        self
    }

    pub(crate) fn var_schema_json(
        mut self,
        name: &str,
        schema: &Json,
        opts: SchemaOptions,
    ) -> Self {
        self.one_vars
            .push((name.to_string(), VarDecl::Schema(schema.clone(), opts)));
        self
    }

    /// A variable of a type the host built (`05-host-api.md` E.7). An opaque
    /// name in it that the environment does not declare is the `declare`
    /// error `bad-type`.
    pub fn var_type(mut self, name: &str, t: &crate::typ::Type) -> Self {
        self.one_vars
            .push((name.to_string(), VarDecl::Host(t.ty().cloned())));
        self
    }

    /// A variable whose type is derived from the host type `T` (F1 6). A
    /// type that cannot be derived, or that names an opaque type the
    /// environment does not declare, is the `declare` error `bad-type`.
    pub fn var_host<T: HostType + ?Sized>(mut self, name: &str) -> Self {
        let t = type_of::<T>().map(|t| t.into_ty()).map_err(|e| e.0);
        self.one_vars.push((name.to_string(), VarDecl::Host(t)));
        self
    }

    /// A host function (`03-host.md` 3.5): its name, `rate` or
    /// `geo.distance`, its signature, and its implementation.
    pub fn function(
        mut self,
        name: &str,
        sig: &str,
        imp: impl Fn(&mut Call<'_>, &[Value<'_>]) -> Result<Data, HostError> + Send + Sync + 'static,
    ) -> Self {
        self.functions
            .push((name.to_string(), sig.to_string(), Some(Arc::new(imp))));
        self
    }

    /// A host function with an implementation, or none: compile fails with
    /// `no-implementation` while one has none.
    pub(crate) fn function_decl(mut self, name: &str, sig: &str, imp: Option<HostImpl>) -> Self {
        self.functions
            .push((name.to_string(), sig.to_string(), imp));
        self
    }

    /// A named type by type text (F4 3.1). It may name the opaque types and
    /// the named types declared before it.
    pub fn named_type(mut self, name: &str, ty: &str) -> Self {
        self.named
            .push((name.to_string(), NamedDecl::Text(ty.to_string())));
        self
    }

    /// A named type by JSON Schema, given as JSON text, with the options of
    /// F1 4 (F4 3.1 item 4).
    pub fn named_type_schema(mut self, name: &str, schema: &str, opts: SchemaOptions) -> Self {
        let decl = match crate::json::parse(schema) {
            Ok(j) => NamedDecl::Schema(j, opts),
            Err(e) => NamedDecl::Type(Err(format!("the schema is not JSON: {e}"))),
        };
        self.named.push((name.to_string(), decl));
        self
    }

    pub(crate) fn named_type_schema_json(
        mut self,
        name: &str,
        schema: &Json,
        opts: SchemaOptions,
    ) -> Self {
        self.named
            .push((name.to_string(), NamedDecl::Schema(schema.clone(), opts)));
        self
    }

    /// A named type of a type the host built (`05-host-api.md` E.7).
    pub fn named_type_of(mut self, name: &str, t: &crate::typ::Type) -> Self {
        self.named
            .push((name.to_string(), NamedDecl::Type(t.ty().cloned())));
        self
    }

    /// Declare an opaque host type by name (`03-host.md` 3.4.6): an upper-case
    /// letter followed by one or more ASCII letters, digits or underscores.
    pub fn opaque(mut self, name: &str) -> Self {
        self.opaque.push(name.to_string());
        self
    }

    /// A method of an opaque type: the type's name, the method's name, its
    /// signature without the receiver, and its implementation, which
    /// receives the receiver as its first value.
    pub fn method(
        mut self,
        type_name: &str,
        name: &str,
        sig: &str,
        imp: impl Fn(&mut Call<'_>, &[Value<'_>]) -> Result<Data, HostError> + Send + Sync + 'static,
    ) -> Self {
        self.methods.push((
            format!("{type_name}.{name}"),
            sig.to_string(),
            Some(Arc::new(imp)),
        ));
        self
    }

    /// A method by its key, `"Token.owner"`, with an implementation or none.
    pub(crate) fn method_decl(mut self, key: &str, sig: &str, imp: Option<HostImpl>) -> Self {
        self.methods.push((key.to_string(), sig.to_string(), imp));
        self
    }

    /// The documentation of a host function this builder declares (F16
    /// 11.6): hover shows it as given. It is not part of the environment's
    /// description, and an empty text is none. Documentation of a function
    /// the builder does not declare has no effect.
    pub fn function_doc(mut self, name: &str, doc: &str) -> Self {
        self.docs
            .push((DocOf::Function(name.to_string()), doc.to_string()));
        self
    }

    /// The documentation of a method this builder declares (F16 11.6), as
    /// [`EnvBuilder::function_doc`].
    pub fn method_doc(mut self, type_name: &str, name: &str, doc: &str) -> Self {
        self.docs.push((
            DocOf::Method(type_name.to_string(), name.to_string()),
            doc.to_string(),
        ));
        self
    }

    /// The documentation of an opaque type this builder declares (F16
    /// 11.6), as [`EnvBuilder::function_doc`].
    pub fn opaque_doc(mut self, name: &str, doc: &str) -> Self {
        self.docs
            .push((DocOf::Opaque(name.to_string()), doc.to_string()));
        self
    }

    /// Set the whole set of rejected check classes (`05-types.md` 17),
    /// replacing the default (`["constant-condition"]`) or the parent's set.
    /// Pass `&[]` to reject none.
    pub fn reject(mut self, classes: &[&str]) -> Self {
        self.reject = Some(classes.iter().map(|c| c.to_string()).collect());
        self
    }

    /// Set the execution limits for runs compiled in this environment
    /// (`03-host.md` 3.6.1).
    pub fn limits(mut self, l: Limits) -> Self {
        self.limits = Some(l);
        self
    }

    /// Validate all declarations and build the immutable [`Env`]. Any
    /// declaration problem returns an [`Error`] of phase `declare`.
    pub fn build(self) -> Result<Env, Error> {
        let mut errs: Vec<Diagnostic> = Vec::new();
        let mut bad =
            |c: &'static str, msg: String| errs.push(Diagnostic::bare(Phase::Declare, c, msg));
        if let Some(v) = &self.version {
            if v != "3.0" {
                bad(
                    code::UNSUPPORTED_VERSION,
                    format!("version {v} is not offered"),
                );
            }
        }
        let parent = self.parent.as_ref().map(|p| p.data.clone());
        let mut removed: Vec<usize> = parent
            .as_ref()
            .map(|p| p.removed.clone())
            .unwrap_or_default();
        for name in &self.removed {
            match library::entry_of(name) {
                Some(i) => removed.push(i),
                None => bad(
                    code::BAD_NAME,
                    format!("{name:?} names no entry of the library"),
                ),
            }
        }
        removed.sort_unstable();
        removed.dedup();
        // F6 2.1, 2.6: the groups on, a child's with its parent's.
        let mut groups: Vec<String> = parent
            .as_ref()
            .map(|p| p.groups.clone())
            .unwrap_or_default();
        for g in &self.groups {
            if library::GROUPS.contains(&g.as_str()) {
                groups.push(g.clone());
            } else {
                bad(code::BAD_NAME, format!("{g:?} is not an opt-in group"));
            }
        }
        groups.sort();
        groups.dedup();
        let mut opaque: Vec<String> = parent
            .as_ref()
            .map(|p| p.opaque.clone())
            .unwrap_or_default();
        let inherited_opaque = opaque.len();
        for name in &self.opaque {
            let b = name.as_bytes();
            let ok = b.len() >= 2
                && b[0].is_ascii_uppercase()
                && b[1..]
                    .iter()
                    .all(|c| c.is_ascii_alphanumeric() || *c == b'_');
            if !ok {
                bad(
                    code::BAD_NAME,
                    format!("{name:?} cannot name an opaque type"),
                );
            } else if opaque[inherited_opaque..].contains(name) {
                bad(
                    code::NAME_CLASH,
                    format!("the opaque type {name} is declared twice"),
                );
            }
            // A child's opaque type of a parent's name replaces it.
            if !opaque[..inherited_opaque].contains(name) {
                opaque.push(name.clone());
            }
        }
        // F4 3.1, 3.2, F17 12.4: the named types the environment declares
        // itself are one list, resolved together against the opaque types
        // and the parent's named types.
        let mut names = Names {
            opaque: opaque.clone(),
            named: parent
                .as_ref()
                .map(|p| p.names.named.clone())
                .unwrap_or_default(),
        };
        let mut items: Vec<(String, Item)> = Vec::new();
        let mut seen: HashSet<&str> = HashSet::new();
        for (name, decl) in &self.named {
            if !crate::syntax::parser::is_type_name(name) {
                bad(code::BAD_NAME, format!("{name:?} cannot name a type"));
                continue;
            }
            if opaque.contains(name) || !seen.insert(name.as_str()) {
                bad(
                    code::NAME_CLASH,
                    format!("the type name {name} is declared twice"),
                );
                continue;
            }
            let item = match decl {
                NamedDecl::Text(text) => match parse_type(text) {
                    Ok(t) => Item::Text(t),
                    Err(e) => Item::Fixed(Err(e.to_string())),
                },
                NamedDecl::Schema(schema, opts) => {
                    Item::Fixed(crate::schema::ty_schema_named(schema, *opts, name))
                }
                // A type the host built names only declared opaque types,
                // as a variable's does (`05-host-api.md` E.7).
                NamedDecl::Type(t) => Item::Fixed(t.clone().and_then(|t| {
                    let mut names = std::collections::BTreeSet::new();
                    opaque_names(&t, &mut names, &mut Default::default());
                    match names.iter().find(|n| !opaque.contains(n)) {
                        Some(n) => Err(format!("{n} is not a declared opaque type")),
                        None => Ok(t),
                    }
                })),
            };
            items.push((name.clone(), item));
        }
        let mut declared: Vec<(String, Ty)> = Vec::new();
        for ((name, _), r) in items.iter().zip(named_list(&items, &names)) {
            match r {
                Ok(t) => declared.push((name.clone(), t)),
                Err(e) => bad(code::BAD_TYPE, format!("the named type {name}: {e}")),
            }
        }
        // A child's named type replaces its parent's (3.4).
        let replaced: HashSet<&str> = declared.iter().map(|(n, _)| n.as_str()).collect();
        names.named.retain(|(n, _)| !replaced.contains(n.as_str()));
        names.named.extend(declared);
        // 3.4 item 2: a child's opaque type of a parent's named type's name.
        if let Some(p) = &parent {
            for o in &self.opaque {
                if p.names.named.iter().any(|(n, _)| n == o) {
                    bad(
                        code::NAME_CLASH,
                        format!("{o} is a named type of the parent"),
                    );
                }
            }
        }
        let mut vars: Vec<String> = Vec::new();
        let mut var_types = Vec::new();
        if let Some(text) = &self.vars {
            match parse_type(text) {
                // `03-host.md` 3.3.4: parentheses do not make a record.
                Ok(Type::Record(r)) if text.trim_start().starts_with('{') => {
                    if r.rest != Rest::Exact || r.fields.iter().any(|f| f.optional) {
                        bad(
                            code::BAD_TYPE,
                            "the record of an environment has no optional field and no rest".into(),
                        );
                    }
                    for f in r.fields {
                        if !is_name(&f.key) {
                            bad(
                                code::BAD_NAME,
                                format!("{:?} cannot name a variable", f.key),
                            );
                        } else if vars.contains(&f.key) {
                            bad(
                                code::NAME_CLASH,
                                format!("the variable {} is declared twice", f.key),
                            );
                        }
                        // 19.5, the rules beyond the grammar.
                        match from_text(&f.ty, &names, None) {
                            Ok(t) => var_types.push(t),
                            Err(e) => {
                                bad(code::BAD_TYPE, format!("the variable {}: {e}", f.key));
                                var_types.push(Ty::any());
                            }
                        }
                        vars.push(f.key);
                    }
                }
                Ok(_) => bad(code::BAD_TYPE, "the variables are not a record type".into()),
                Err(e) => bad(code::BAD_TYPE, format!("variables: {e}")),
            }
        }
        for (name, decl) in &self.one_vars {
            if !is_name(name) {
                bad(code::BAD_NAME, format!("{name:?} cannot name a variable"));
            } else if vars.contains(name) {
                bad(
                    code::NAME_CLASH,
                    format!("the variable {name} is declared twice"),
                );
            }
            let ty = match decl {
                VarDecl::Text(text) => match parse_type(text) {
                    Ok(t) => {
                        from_text(&t, &names, None).map_err(|e| format!("the variable {name}: {e}"))
                    }
                    Err(e) => Err(format!("the variable {name}: {e}")),
                },
                VarDecl::Schema(schema, opts) => {
                    // F17 12.4 item 2: a recursive root takes the variable's
                    // name, its first letter upper-cased.
                    let mut root = name.clone();
                    if let Some(c) = root.get(0..1) {
                        let up = c.to_ascii_uppercase();
                        root.replace_range(0..1, &up);
                    }
                    crate::schema::ty_schema_named(schema, *opts, &root)
                        .map_err(|e| format!("the variable {name}: {e}"))
                }
                VarDecl::Host(t) => match t {
                    Ok(t) => {
                        let mut names = std::collections::BTreeSet::new();
                        opaque_names(t, &mut names, &mut Default::default());
                        match names.iter().find(|n| !opaque.contains(n)) {
                            Some(n) => Err(format!(
                                "the variable {name}: {n} is not a declared opaque type"
                            )),
                            None => Ok(t.clone()),
                        }
                    }
                    Err(e) => Err(format!("the variable {name}: {e}")),
                },
            };
            match ty {
                Ok(t) => var_types.push(t),
                Err(e) => {
                    bad(code::BAD_TYPE, e);
                    var_types.push(Ty::any());
                }
            }
            vars.push(name.clone());
        }
        let mut methods = Vec::new();
        for (key, text, imp) in self.methods {
            let (t, m) = key.split_once('.').unwrap_or((&key, ""));
            if !opaque.iter().any(|o| o == t) {
                bad(
                    code::BAD_SIGNATURE,
                    format!("the receiver of {key} is not a declared opaque type"),
                );
            }
            match parse_sig(&text) {
                Ok(s) if s.has_fn_param() => bad(
                    code::BAD_SIGNATURE,
                    format!("the method {key} takes a function"),
                ),
                Ok(sig) if !sig_types(&sig, &names, &mut bad) => {}
                Ok(sig) => methods.push(HostMethod {
                    scope: None,
                    doc: doc_of(&self.docs, &DocOf::Method(t.to_string(), m.to_string())),
                    type_name: t.to_string(),
                    name: m.to_string(),
                    sig,
                    imp,
                }),
                Err(e) => bad(code::BAD_SIGNATURE, format!("the method {key}: {e}")),
            }
        }
        // F14 2.6: the names the child declares, which replace a parent's.
        let child_names: Vec<String> = self
            .one_vars
            .iter()
            .map(|(v, _)| v.clone())
            .chain(self.functions.iter().map(|(f, _, _)| f.clone()))
            .chain(declared_in(self.vars.as_deref()))
            .collect();
        let mut functions: Vec<HostFn> = Vec::new();
        for (name, text, imp) in self.functions {
            let parts: Vec<&str> = name.split('.').collect();
            let (ns, base) = match parts.as_slice() {
                [b] => (None, *b),
                [n, b] => (Some(*n), *b),
                _ => (None, parts.last().copied().unwrap_or_default()),
            };
            if parts.len() > 2 || parts.iter().any(|p| !is_name(p)) {
                bad(code::BAD_NAME, format!("{name:?} cannot name a function"));
            }
            if let Some(n) = ns {
                if RESERVED_NAMESPACES.contains(&n) {
                    bad(
                        code::RESERVED_NAMESPACE,
                        format!("the namespace {n} is reserved"),
                    );
                }
            }
            // A removed function is not one the environment has (3.3.1
            // item 6).
            if ns.is_none() && library::function(base).is_some_and(|i| !removed.contains(&i)) {
                bad(
                    code::NAME_CLASH,
                    format!("{name} is a function of the library"),
                );
            }
            if functions.iter().any(|f| f.name == name) {
                bad(
                    code::NAME_CLASH,
                    format!("the function {name} is declared twice"),
                );
            }
            if vars.contains(&name) {
                bad(
                    code::NAME_CLASH,
                    format!("{name} is a variable and a function"),
                );
            }
            let sig = match parse_sig(&text) {
                Ok(s) if s.has_fn_param() => {
                    bad(
                        code::BAD_SIGNATURE,
                        format!("the function {name} takes a function"),
                    );
                    None
                }
                Ok(s) if sig_types(&s, &names, &mut bad) => Some(s),
                Ok(_) => None,
                Err(e) => {
                    bad(code::BAD_SIGNATURE, format!("the function {name}: {e}"));
                    None
                }
            };
            if let Some(sig) = sig {
                functions.push(HostFn {
                    scope: None,
                    doc: doc_of(&self.docs, &DocOf::Function(name.clone())),
                    namespace: ns.map(String::from),
                    base: base.to_string(),
                    name,
                    sig,
                    imp,
                });
            }
        }
        let limits = self
            .limits
            .or(parent.as_ref().map(|p| p.limits))
            .unwrap_or_default();
        // `03-host.md` 3.3.4, `bad-limit`: a step or allocation limit must be a whole number
        // (`02-evaluation.md` 3.1 item 2, at most 2^53 - 1), and the depth from 1 to 400.
        const MAX_WHOLE: u64 = crate::value::MAX_WHOLE as u64;
        if limits.steps.is_some_and(|n| n > MAX_WHOLE) {
            bad(
                code::BAD_LIMIT,
                "the steps limit is above 2^53 - 1".to_string(),
            );
        }
        if limits.allocation.is_some_and(|n| n > MAX_WHOLE) {
            bad(
                code::BAD_LIMIT,
                "the allocation limit is above 2^53 - 1".to_string(),
            );
        }
        if !(1..=400).contains(&limits.depth) {
            bad(
                code::BAD_LIMIT,
                format!("the depth limit {} is outside 1 to 400", limits.depth),
            );
        }
        // 3.6.1: the three counts of `05-types.md` 20.9 may be lowered,
        // never raised.
        if !(1..=Limits::MAX_CHAIN).contains(&limits.chain) {
            bad(
                code::BAD_LIMIT,
                format!(
                    "the chain length limit {} is outside 1 to 256",
                    limits.chain
                ),
            );
        }
        if !(1..=Limits::MAX_VARIANTS).contains(&limits.variants) {
            bad(
                code::BAD_LIMIT,
                format!(
                    "the union variant limit {} is outside 1 to 256",
                    limits.variants
                ),
            );
        }
        if limits.merges > Limits::MAX_MERGES {
            bad(
                code::BAD_LIMIT,
                format!("the map merge limit {} is outside 0 to 32", limits.merges),
            );
        }
        let reject = match self.reject {
            Some(classes) => {
                for c in &classes {
                    if !CHECK_CLASSES.contains(&c.as_str()) {
                        bad(code::BAD_CLASS, format!("{c:?} is not a check class"));
                    }
                }
                classes
            }
            None => match &parent {
                Some(p) => p.reject.clone(),
                None => vec!["constant-condition".to_string()],
            },
        };
        // A child's declarations replace its parent's of the same name
        // (3.3.2): the parent's others are kept.
        if let Some(p) = &parent {
            let taken =
                |n: &str| vars.iter().any(|v| v == n) || functions.iter().any(|f| f.name == n);
            let mut pv: Vec<String> = Vec::new();
            let mut pt = Vec::new();
            for (n, t) in p.vars.iter().zip(&p.var_types) {
                if !taken(n) {
                    pv.push(n.clone());
                    pt.push(t.clone());
                }
            }
            // F4 3.4 item 1: what the child inherits keeps the types it had,
            // as a variable keeps its resolved type. Where the child declares
            // again a named type of its parent, an inherited signature keeps
            // the parent's names.
            let renamed = self
                .named
                .iter()
                .any(|(n, _)| p.names.named.iter().any(|(m, _)| m == n));
            let parent_names: Scope = renamed.then(|| Arc::new(p.names.clone()));
            let keep = |scope: &Scope| scope.clone().or_else(|| parent_names.clone());
            let pf: Vec<HostFn> = p
                .functions
                .iter()
                .filter(|f| !taken(&f.name))
                .map(|f| HostFn {
                    scope: keep(&f.scope),
                    ..f.clone()
                })
                .collect();
            pv.append(&mut vars);
            pt.append(&mut var_types);
            vars = pv;
            var_types = pt;
            let mut pf = pf;
            pf.append(&mut functions);
            functions = pf;
            let mut pm: Vec<HostMethod> = p
                .methods
                .iter()
                // `03-host.md` 3.3.2: a child's opaque type replaces the parent's
                // whole, methods included; a child's method alone adds or
                // replaces that one method.
                .filter(|m| {
                    !self.opaque.contains(&m.type_name)
                        && !methods
                            .iter()
                            .any(|c: &HostMethod| c.type_name == m.type_name && c.name == m.name)
                })
                .map(|m| HostMethod {
                    scope: keep(&m.scope),
                    ..m.clone()
                })
                .collect();
            pm.append(&mut methods);
            methods = pm;
        }
        // F6 2.2: a variable, or a host function with no namespace, named
        // like a group that is on.
        for g in &groups {
            if vars.contains(g) {
                bad(
                    code::NAME_CLASH,
                    format!("the variable {g} is named like a group"),
                );
            }
            if functions
                .iter()
                .any(|f| f.namespace.is_none() && f.name == *g)
            {
                bad(
                    code::NAME_CLASH,
                    format!("the function {g} is named like a group"),
                );
            }
        }
        // `03-host.md` 3.3.2: the clash rules apply to the whole environment, after
        // a child's replacements.
        for f in &functions {
            if let Some(n) = &f.namespace {
                if vars.contains(n) {
                    bad(
                        code::NAME_CLASH,
                        format!("the variable {n} is named like a namespace"),
                    );
                }
                if functions
                    .iter()
                    .any(|g| g.namespace.is_none() && g.name == *n)
                {
                    bad(
                        code::NAME_CLASH,
                        format!("the function {n} is named like a namespace"),
                    );
                }
            }
        }
        // F17 12.4: the recursive types the declarations reach share one
        // space of names with the named types. Two with one name and one
        // structure are one type.
        {
            use crate::check::ty::{equal, reach, Ref};
            let one = |r: &Ref| Ty {
                refs: [r.clone()].into(),
                ..Ty::default()
            };
            let sigs = sig_tys(&functions, &methods, &names);
            let found = reach(
                names
                    .named
                    .iter()
                    .map(|(_, t)| t)
                    .chain(var_types.iter())
                    .chain(sigs.iter()),
            );
            let named: HashMap<&str, &Ty> =
                names.named.iter().map(|(n, t)| (n.as_str(), t)).collect();
            let mut by_name: HashMap<&str, Vec<&Ref>> = HashMap::new();
            let mut clashes: std::collections::BTreeSet<String> = Default::default();
            for r in &found {
                let earlier = by_name.entry(r.name()).or_default();
                if earlier.iter().any(|s| !equal(&one(s), &one(r))) {
                    clashes.insert(r.name().to_string());
                }
                earlier.push(r);
                // 12.4 item 2 (R315): a named type of its name is no clash
                // only when it is that recursive type, its own reference;
                // an alias of another, even of one structure, clashes. So
                // does an opaque type of its name (F4 3.2).
                if let Some(t) = named.get(r.name()) {
                    let itself = t.is_one_ref()
                        && t.refs.iter().all(|x| x.name() == r.name())
                        && equal(t, &one(r));
                    if !itself {
                        clashes.insert(r.name().to_string());
                    }
                }
                if opaque.iter().any(|o| o == r.name()) {
                    clashes.insert(r.name().to_string());
                }
            }
            for n in clashes {
                bad(
                    code::NAME_CLASH,
                    format!("the recursive type {n} has the name of another type"),
                );
            }
        }
        // F14 2.5, 2.6: the host facts, a parent's less those that name a
        // variable the child replaces, then the child's own.
        let mut sets: Vec<Vec<String>> = Vec::new();
        if let Some(p) = &parent {
            let replaced = |n: &str| child_names.iter().any(|c| c == n);
            for f in &p.facts {
                let names: Vec<String> = f.iter().map(|&v| p.vars[v as usize].clone()).collect();
                if names.iter().all(|n| !replaced(n) && vars.contains(n)) {
                    sets.push(names);
                }
            }
        }
        for f in &self.facts {
            if f.is_empty() {
                bad(code::BAD_NAME, "a host fact names no variable".into());
                continue;
            }
            let mut ok = true;
            let mut seen: Vec<&String> = Vec::new();
            for n in f {
                if !vars.contains(n) {
                    bad(
                        code::BAD_NAME,
                        format!("the host fact names {n:?}, which is no variable"),
                    );
                    ok = false;
                } else if seen.contains(&n) {
                    bad(
                        code::BAD_NAME,
                        format!("the host fact names the variable {n} twice"),
                    );
                    ok = false;
                } else {
                    seen.push(n);
                }
            }
            if ok {
                sets.push(f.clone());
            }
        }
        if !errs.is_empty() {
            return Err(Error {
                phase: Phase::Declare,
                diagnostics: errs,
            });
        }
        // 9.1: members in code point order, each set once, ordered by their
        // lists of members.
        let mut facts: Vec<Vec<String>> = sets
            .into_iter()
            .map(|mut f| {
                f.sort();
                f
            })
            .collect();
        facts.sort();
        facts.dedup();
        let facts: Vec<Vec<u32>> = facts
            .iter()
            .map(|f| {
                f.iter()
                    .filter_map(|n| vars.iter().position(|v| v == n).map(|i| i as u32))
                    .collect()
            })
            .collect();
        // F16 11.6 item 4: a child keeps the documentation it inherits,
        // and an opaque type it declares again brings its own.
        let mut opaque_docs: BTreeMap<String, Arc<str>> = parent
            .as_ref()
            .map(|p| p.opaque_docs.clone())
            .unwrap_or_default();
        for o in &self.opaque {
            opaque_docs.remove(o);
            if let Some(d) = doc_of(&self.docs, &DocOf::Opaque(o.clone())) {
                opaque_docs.insert(o.clone(), d);
            }
        }
        Ok(Env {
            data: Arc::new(EnvData {
                opaque_docs,
                vars,
                var_types,
                functions,
                opaque,
                names,
                methods,
                limits,
                reject,
                removed,
                groups,
                facts,
            }),
        })
    }
}

/// The last documentation given for a declaration; an empty text is none.
fn doc_of(docs: &[(DocOf, String)], of: &DocOf) -> Option<Arc<str>> {
    docs.iter()
        .rev()
        .find(|(k, _)| k == of)
        .filter(|(_, d)| !d.is_empty())
        .map(|(_, d)| Arc::from(d.as_str()))
}

/// The fields that the record type text of `vars` declares.
fn declared_in(record: Option<&str>) -> Vec<String> {
    match record.map(parse_type) {
        Some(Ok(Type::Record(r))) => r.fields.into_iter().map(|f| f.key).collect(),
        _ => Vec::new(),
    }
}

/// The rules of 19.5 beyond the grammar, for a signature: every type names
/// declared opaque types only and is at most 64 deep (`bad-type`), and a rest
/// parameter is a list (`bad-signature`). Returns whether it holds.
/// An item of the list of an environment's own named types (F17 12.4).
enum Item {
    /// Type text, which may name the other items.
    Text(Type),
    /// A type a schema or the host gave, or why there is none.
    Fixed(Result<Ty, String>),
}

/// Resolve the named types an environment declares itself as one list (F17
/// 12.2, 12.4): what each declares, or why it is `bad-type`. `outside` holds
/// the opaque types and the parent's named types.
fn named_list(items: &[(String, Item)], outside: &Names) -> Vec<Result<Ty, String>> {
    use crate::check::list;
    use crate::check::ty::{
        beside_its_kind, convert_with, text_names, watch, Ref, Table, TypeNames,
    };
    let n = items.len();
    let opaque: HashSet<&str> = outside.opaque.iter().map(String::as_str).collect();
    let mut first: HashMap<&str, usize> = HashMap::new();
    for (i, (m, _)) in items.iter().enumerate() {
        first.entry(m.as_str()).or_insert(i);
    }
    let own = |name: &str| -> Option<usize> {
        if opaque.contains(name) {
            return None;
        }
        first.get(name).copied()
    };
    // Each item's index in its component's table.
    let mut at_in_comp = vec![0u32; n];
    // The uses of each item, and its undefined names.
    let mut uses: Vec<Vec<(usize, bool)>> = vec![Vec::new(); n];
    let mut undefined: Vec<Vec<String>> = vec![Vec::new(); n];
    for (i, (_, it)) in items.iter().enumerate() {
        if let Item::Text(t) = it {
            text_names(t, true, &mut |name, top| match own(name) {
                Some(j) => uses[i].push((j, top)),
                None => {
                    if outside.lookup(name).is_none() {
                        undefined[i].push(name.to_string());
                    }
                }
            });
        }
    }
    let plan = list::plan(&list::Graph { uses });
    let mut comp_of = vec![0usize; n];
    for (c, comp) in plan.components.iter().enumerate() {
        for &i in comp {
            comp_of[i] = c;
        }
    }
    let mut out: Vec<Option<Result<Ty, String>>> = (0..n).map(|_| None).collect();
    let failed = |out: &Vec<Option<Result<Ty, String>>>, j: usize| matches!(out[j], Some(Err(_)));
    // The limits a definition is tested against where it is declared (F17
    // 12.6 item 1).
    // F4 3.5: depth (step 5) before size (step 6).
    let limits = |t: &Ty| -> Result<(), String> {
        if t.depth() > 64 {
            return Err("the type is deeper than 64".into());
        }
        // F5 2.6 item 4: the count of variants after the depth.
        if crate::check::ty::too_many_variants(t) {
            return Err(crate::check::ty::VARIANTS_MESSAGE.into());
        }
        if t.too_big() {
            return Err(format!(
                "the type is larger than {}",
                crate::check::ty::SIZE_LIMIT
            ));
        }
        Ok(())
    };
    for (c, comp) in plan.components.iter().enumerate() {
        // F17 12.2 items 2, 3 and 7.
        let mut errs: Vec<(usize, String)> = Vec::new();
        for &i in comp {
            if let Some(u) = undefined[i].first() {
                errs.push((
                    i,
                    format!("{u} is not a declared opaque type or named type"),
                ));
            }
            if let Item::Text(t) = &items[i].1 {
                let mut named_failed: Option<String> = None;
                text_names(t, true, &mut |name, _| {
                    if let Some(j) = own(name) {
                        if comp_of[j] != c && failed(&out, j) && named_failed.is_none() {
                            named_failed = Some(name.to_string());
                        }
                    }
                });
                if let Some(m) = named_failed {
                    errs.push((i, format!("{m} is a named type that failed")));
                }
            }
            if plan.direct[i] {
                errs.push((
                    i,
                    format!(
                        "{} refers to itself outside any list, map or record",
                        items[i].0
                    ),
                ));
            }
        }
        if errs.is_empty() && !plan.recursive[comp[0]] {
            let i = comp[0];
            let r = match &items[i].1 {
                Item::Fixed(r) => r.clone(),
                Item::Text(t) => {
                    let w = watch();
                    let mut lookup = |name: &str, _top: bool| -> Option<Ty> {
                        match own(name) {
                            Some(j) => out[j].clone().and_then(|r| r.ok()),
                            None => outside.lookup(name),
                        }
                    };
                    let r = convert_with(t, true, &mut lookup, None);
                    if w.passed() {
                        Err("comparing the types takes more than 4096 pairs of types".into())
                    } else {
                        r.and_then(|t| limits(&t).map(|_| t))
                    }
                }
            };
            out[i] = Some(r);
            continue;
        }
        if errs.is_empty() {
            // A recursive component: a table, and each item resolved after
            // the items of the component it names at top places.
            let table = Table::new();
            for (k, &i) in comp.iter().enumerate() {
                at_in_comp[i] = k as u32;
            }
            let at = &at_in_comp;
            let idx = |i: usize| at[i];
            let mut seq: Vec<usize> = comp.clone();
            seq.sort_by_key(|&i| plan.top_rank[i]);
            let mut defs: Vec<Option<Ty>> = vec![None; comp.len()];
            for &i in &seq {
                let Item::Text(t) = &items[i].1 else {
                    continue;
                };
                let w = watch();
                let r = {
                    let defs_now = &defs;
                    let out_now = &out;
                    let table = &table;
                    let mut lookup = |name: &str, top: bool| -> Option<Ty> {
                        let Some(j) = own(name) else {
                            return outside.lookup(name);
                        };
                        if comp_of[j] == c {
                            if top {
                                return Some(defs_now[idx(j) as usize].clone().unwrap_or_default());
                            }
                            return Some(Ty {
                                refs: [Ref::new(table, idx(j), &items[j].0)].into(),
                                ..Ty::default()
                            });
                        }
                        let d = out_now[j].clone().and_then(|r| r.ok()).unwrap_or_default();
                        if top && plan.recursive[j] {
                            return Some(
                                d.refs
                                    .iter()
                                    .next()
                                    .and_then(|r| r.definition())
                                    .unwrap_or_default(),
                            );
                        }
                        Some(d)
                    };
                    convert_with(t, true, &mut lookup, None)
                };
                let r = if w.passed() {
                    Err("comparing the types takes more than 4096 pairs of types".into())
                } else {
                    r.and_then(|t| limits(&t).map(|_| t))
                };
                match r {
                    Ok(t) => defs[idx(i) as usize] = Some(t),
                    Err(e) => errs.push((i, e)),
                }
            }
            if errs.is_empty() {
                let ds: Vec<Ty> = defs.iter().map(|d| d.clone().unwrap_or_default()).collect();
                table.set(ds.clone());
                // F17 12.2 item 9: a recursive item whose definition is
                // `any`; item 6 is then not applied.
                for &i in comp {
                    if ds[idx(i) as usize].any {
                        errs.push((
                            i,
                            format!("{} refers to itself, but its type is any", items[i].0),
                        ));
                    }
                }
                let walked: &[usize] = if errs.is_empty() { comp } else { &[] };
                for &i in walked {
                    if let Some((name, at)) = beside_its_kind(&ds[idx(i) as usize]) {
                        errs.push((i, at.message(&name)));
                        continue;
                    }
                    // F17 12.6 item 1: the definition is tested with each
                    // reference at its top replaced (12.2 item 4), which a
                    // reference through an item that is not recursive
                    // makes larger than its text.
                    let top = Ref::new(&table, idx(i), &items[i].0)
                        .unfolding()
                        .unwrap_or_default();
                    if let Err(e) = limits(&top) {
                        errs.push((i, e));
                    }
                }
            }
            if errs.is_empty() {
                for &i in comp {
                    out[i] = Some(Ok(Ty {
                        refs: [Ref::new(&table, idx(i), &items[i].0)].into(),
                        ..Ty::default()
                    }));
                }
                continue;
            }
        }
        // The component fails: each item of it is `bad-type`.
        for &i in comp {
            let e = errs
                .iter()
                .find(|(j, _)| *j == i)
                .map(|(_, e)| e.clone())
                .unwrap_or_else(|| "another named type of its cycle failed".into());
            out[i] = Some(Err(e));
        }
    }
    out.into_iter()
        .map(|r| r.unwrap_or_else(|| Err("not resolved".into())))
        .collect()
}

/// The resolved types of every parameter and result of the host functions and
/// methods, each resolved against the type names of the environment that
/// declared it.
pub(crate) fn sig_tys(functions: &[HostFn], methods: &[HostMethod], own: &Names) -> Vec<Ty> {
    use crate::check::ty::sig_type;
    use crate::types::text::ParamType;
    let mut out = Vec::new();
    let mut push = |sig: &Sig, names: &Names| {
        for p in &sig.params {
            match &p.ty {
                ParamType::Type(t) => out.push(sig_type(t, names)),
                ParamType::Fn(f) => {
                    for (_, t) in &f.params {
                        out.push(sig_type(t, names));
                    }
                    if let Some(r) = &f.result {
                        out.push(sig_type(r, names));
                    }
                }
            }
        }
        out.push(sig_type(&sig.result, names));
    };
    for f in functions {
        push(&f.sig, f.names(own));
    }
    for m in methods {
        push(&m.sig, m.names(own));
    }
    out
}

/// Whether `t` contains a type variable at any depth (`05-types.md` 19.2).
fn has_var(t: &Type) -> bool {
    match t {
        Type::Var(_) => true,
        Type::List(e) | Type::MapOf(e) => has_var(e),
        Type::Record(r) => {
            r.fields.iter().any(|f| has_var(&f.ty))
                || matches!(&r.rest, Rest::Typed(t) if has_var(t))
        }
        Type::Union(alts) => alts.iter().any(has_var),
        _ => false,
    }
}

/// `05-types.md` 19.2, 19.5 (R434): in a parameter type of a host signature, a
/// `Type` union that contains a `Var` at any depth may have no alternative
/// beside it other than the literal keyword `null`.
fn var_in_bad_union(t: &Type) -> bool {
    match t {
        Type::List(e) | Type::MapOf(e) => var_in_bad_union(e),
        Type::Record(r) => {
            r.fields.iter().any(|f| var_in_bad_union(&f.ty))
                || matches!(&r.rest, Rest::Typed(t) if var_in_bad_union(t))
        }
        Type::Union(alts) if has_var(t) => {
            let mut non_null = alts.iter().filter(|a| !a.is_null_only());
            let first = non_null.next();
            if non_null.next().is_some() {
                return true;
            }
            first.is_some_and(var_in_bad_union)
        }
        _ => false,
    }
}

fn sig_types(sig: &Sig, opaque: &Names, bad: &mut impl FnMut(&'static str, String)) -> bool {
    use crate::types::text::ParamType;
    let none = crate::check::ty::Solutions::new();
    let mut ok = true;
    let check = |t: &Type, ok: &mut bool, bad: &mut dyn FnMut(&'static str, String)| -> bool {
        // `03-host.md` 3.3.4: every error in a signature is `bad-signature`.
        if let Err(e) = from_text(t, opaque, Some(&none)) {
            bad(code::BAD_SIGNATURE, e);
            *ok = false;
            return false;
        }
        true
    };
    for p in &sig.params {
        match &p.ty {
            ParamType::Type(t) => {
                if check(t, &mut ok, bad) && var_in_bad_union(t) {
                    bad(
                        code::BAD_SIGNATURE,
                        format!(
                            "the parameter {} places a type variable in a union other than T | null",
                            p.name
                        ),
                    );
                    ok = false;
                }
                if p.rest && !matches!(t, Type::List(_)) {
                    bad(
                        code::BAD_SIGNATURE,
                        format!("the rest parameter {} is not a list", p.name),
                    );
                    ok = false;
                }
            }
            ParamType::Fn(f) => {
                for (_, t) in &f.params {
                    check(t, &mut ok, bad);
                }
                if let Some(r) = &f.result {
                    check(r, &mut ok, bad);
                }
            }
        }
    }
    check(&sig.result, &mut ok, bad);
    ok
}

/// The expected result of a check or a compile (`03-host.md` 3.2.3): its
/// text must be `condition` or a type.
pub fn check_expected(text: &str) -> Result<(), Diagnostic> {
    if text == "condition" {
        return Ok(());
    }
    parse_type(text).map(|_| ()).map_err(|e| {
        Diagnostic::bare(
            Phase::Declare,
            code::BAD_TYPE,
            format!("expected result: {e}"),
        )
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn var_union_with_parenthesized_nulls() {
        for sig in [
            "(x: T | null) => T",
            "(x: T | (null | null)) => T",
            "(x: (T | null) | (null | (null | null))) => T",
            "(x: {a: T | (null | null)} | (null | null)) => T",
        ] {
            let env = Env::builder()
                .function("f", sig, |_, _| Ok(Data::Null))
                .build();
            assert!(
                env.is_ok(),
                "expected {sig} to be accepted, got {:?}",
                env.err()
            );
        }

        // Calling a function with `T | (null | null)` must also bind `T` cleanly.
        let env = Env::builder()
            .var("x", "int | null")
            .function("f", "(x: T | (null | null)) => T", |_, _| Ok(Data::Null))
            .build()
            .unwrap();
        let x = crate::parse("f(x)").unwrap();
        let p = env.compile(&x, crate::CompileOptions::default()).unwrap();
        assert_eq!(p.check_result().unwrap().ty.to_string(), "int");

        for sig in [
            "(x: T | (null | never)) => T",
            "(x: T | (null | int)) => T",
            "(x: (T | int) | (null | null)) => T",
            "(x: T | (null | Nullish)) => T",
        ] {
            let err = Env::builder()
                .named_type("Nullish", "null")
                .function("f", sig, |_, _| Ok(Data::Null))
                .build()
                .err()
                .unwrap_or_else(|| panic!("expected {sig} to be rejected"));
            assert_eq!(err.first().code, code::BAD_SIGNATURE, "{sig}");
        }
    }
}
