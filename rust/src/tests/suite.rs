//! The conformance suite. Runs every case file under `suite/core-run/`, or
//! the file or directory named by the environment variable `RISOR_CASES`,
//! and the cases of `suite/messages.json` and `suite/library.json`, and
//! prints the count of each verdict (`03-host.md` 3.10.8).
//!
//! ```text
//! cargo test --test suite -- --nocapture
//! RISOR_CASES=path/to/cases.json cargo test --test suite -- --nocapture
//! ```

use crate::json::Json;
use crate::testing::{
    case_files, load_doc, run_case, run_case_unchecked, run_file_with, Counts, Verdict,
};
use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

fn suite_dir() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../suite")
}

fn print_skips(skips: &BTreeMap<String, usize>) {
    for (why, n) in skips {
        println!("  skip x{n}: {why}");
    }
}

fn undisputed(failed: &[String]) -> Vec<&String> {
    failed.iter().collect()
}

fn run(target: &Path, checked: bool) -> Counts {
    run_names(target, checked).0
}

fn run_names(target: &Path, checked: bool) -> (Counts, Vec<String>) {
    let files = if target.is_file() {
        vec![target.to_path_buf()]
    } else {
        for f in crate::testing::skipped_files(target) {
            println!(
                "not run (an until- file of a package offered): {}",
                f.display()
            );
        }
        case_files(target)
    };
    let mut total = Counts::default();
    let mut failed = Vec::new();
    let mut skips: BTreeMap<String, usize> = BTreeMap::new();
    for f in &files {
        let report = run_file_with(f, checked);
        print!("{report}");
        for (name, v) in &report.results {
            match v {
                Verdict::Skip(why) => *skips.entry(why.clone()).or_default() += 1,
                Verdict::Fail(_) => failed.push(name.clone()),
                _ => {}
            }
        }
        total.merge(report.counts());
    }
    print_skips(&skips);
    let mode = if checked {
        "checked"
    } else {
        "static rules alone"
    };
    println!(
        "{} ({} files, {mode}): {total}",
        target.display(),
        files.len()
    );
    (total, failed)
}

/// The headerless case lists of a data file's entries.
fn run_lists(label: &str, lists: Vec<(String, Json)>) -> Counts {
    // With the static rules alone, every case passes.
    let (plain, plain_failed) = run_lists_names(
        &format!("{label}, static rules alone"),
        lists.clone(),
        false,
    );
    assert!(plain_failed.is_empty(), "cases failed: {plain_failed:?}");
    assert_eq!(plain.invalid, 0);
    let (total, failed) = run_lists_names(&format!("{label}, checked"), lists, true);
    assert!(
        undisputed(&failed).is_empty(),
        "cases failed: {:?}",
        undisputed(&failed)
    );
    total
}

fn run_lists_names(
    label: &str,
    lists: Vec<(String, Json)>,
    checked: bool,
) -> (Counts, Vec<String>) {
    let mut failed_names = Vec::new();
    let mut total = Counts::default();
    let mut skips: BTreeMap<String, usize> = BTreeMap::new();
    for (entry, cases) in lists {
        match load_doc(&cases, &suite_dir()) {
            Err(why) => {
                println!("  invalid: {entry}: {why}");
                total.add(&Verdict::Invalid(why));
            }
            Ok(cases) => {
                for c in &cases {
                    let v = if checked {
                        run_case(c)
                    } else {
                        run_case_unchecked(c)
                    };
                    match &v {
                        Verdict::Fail(diffs) => {
                            failed_names.push(c.name.clone());
                            println!("  fail: {entry}: {}", c.name);
                            for d in diffs {
                                println!(
                                    "    {}: expected {}, found {}",
                                    d.name, d.expected, d.found
                                );
                            }
                        }
                        Verdict::Skip(why) => *skips.entry(why.clone()).or_default() += 1,
                        _ => {}
                    }
                    total.add(&v);
                }
            }
        }
    }
    print_skips(&skips);
    println!("{label}: {total}");
    (total, failed_names)
}

#[test]
fn conformance_suite() {
    let target = match std::env::var_os("RISOR_CASES") {
        Some(p) => PathBuf::from(p),
        None => suite_dir().join("core-run"),
    };
    let (total, failed) = run_names(&target, true);
    assert!(
        undisputed(&failed).is_empty(),
        "cases failed: {:?}",
        undisputed(&failed)
    );
    assert_eq!(total.invalid, 0, "files were invalid");
}

/// `suite/core-run/` with the static rules alone: a program compiled
/// without a check behaves as before (3.10.13).
#[test]
fn conformance_suite_unchecked() {
    let total = run(&suite_dir().join("core-run"), false);
    assert_eq!(total.fail, 0, "cases failed");
    assert_eq!(total.invalid, 0, "files were invalid");
}

#[test]
fn core_check() {
    let total = run(&suite_dir().join("core-check"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

#[test]
fn catalog_cases() {
    let lists = crate::messages::catalog().cases.clone();
    let total = run_lists("suite/messages.json", lists);
    assert_eq!(total.invalid, 0, "lists were invalid");
}

#[test]
fn library_cases() {
    let lists: Vec<(String, Json)> = crate::library::records()
        .iter()
        .filter(|r| r.group.is_none() && !r.queries && !r.recursion)
        .filter_map(|r| r.cases.clone().map(|c| (r.name.clone(), c)))
        .collect();
    let total = run_lists("suite/library.json", lists);
    assert_eq!(total.invalid, 0, "lists were invalid");
}

/// Package F6: the cases of `suite/library-groups.json`, run as those of
/// `library.json` are (`f06-groups.md` 3.5).
#[test]
fn library_groups_cases() {
    let lists: Vec<(String, Json)> = crate::library::records()
        .iter()
        .filter(|r| r.group.is_some())
        .filter_map(|r| r.cases.clone().map(|c| (r.name.clone(), c)))
        .chain(
            crate::library::constants()
                .iter()
                .filter_map(|c| c.cases.clone().map(|x| (c.name.clone(), x))),
        )
        .collect();
    let total = run_lists("suite/library-groups.json", lists);
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F6: `suite/groups/` (`f06-groups.md` 11.4).
#[test]
fn groups_package() {
    let total = run(&suite_dir().join("groups"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F3, string forms: `suite/strings/`, run as `core-run` is.
#[test]
fn strings_package() {
    let total = run(&suite_dir().join("strings"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F1, host types: every case of `suite/host-types/` runs checked,
/// once (`f01-host-types.md` 7.3).
#[test]
fn host_types_package() {
    let total = run(&suite_dir().join("host-types"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F2: templates, run as `core-run` is (`f02-templates-analysis.md`
/// 4.7).
#[test]
fn templates_package() {
    let total = run(&suite_dir().join("templates"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F2: analysis cases, each run once.
#[test]
fn analysis_package() {
    let total = run(&suite_dir().join("analysis"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// `03-host.md` 3.11 item 4: an `until-fNN-` file of a package this build offers is not
/// run; every other file is.
#[test]
fn until_files_of_offered_packages_are_not_run() {
    use crate::testing::skipped_by_package;
    use std::path::Path;
    for (name, skip) in [
        ("until-f01-x.json", true),
        ("until-f02-errors.json", true),
        ("until-f03-strings.json", true),
        ("until-f04-as-is.json", true),
        ("until-f07-methods.json", true),
        ("until-f08-parse-errors.json", true),
        ("until-f09-x.json", true),
        ("until-f10-x.json", true),
        ("until-f12-x.json", true),
        ("until-f14-x.json", true),
        ("until-f13-math.json", true),
        ("until-f16-scope.json", true),
        ("until-f17-complete.json", true),
        ("until-f19-x.json", true),
        ("until-fx-a.json", false),
        ("until-f02.json", false),
        ("check-until-f02-a.json", false),
    ] {
        assert_eq!(skipped_by_package(Path::new(name)), skip, "{name}");
    }
    assert_eq!(crate::PACKAGES.len(), 17);
}

/// `03-host.md` 3.11 item 7: a package directory's `-check.json` file runs checked only.
#[test]
fn check_files_of_package_directories() {
    use crate::testing::check_only_file;
    use std::path::Path;
    assert!(check_only_file(Path::new(
        "suite/strings/strings-check.json"
    )));
    assert!(check_only_file(Path::new(
        "suite/conversion/conversion-check.json"
    )));
    assert!(!check_only_file(Path::new("suite/core-run/x-check.json")));
    assert!(!check_only_file(Path::new(
        "suite/strings/strings-raw.json"
    )));
}

/// Package F4: checked conversion (`f04-conversion.md` 9.4).
#[test]
fn conversion_package() {
    let total = run(&suite_dir().join("conversion"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F5: tagged unions (`f05-unions.md` 11.2).
#[test]
fn unions_package() {
    let total = run(&suite_dir().join("unions"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F7: the records of `suite/library-queries.json`, the extension of
/// `sortBy` among them (`f07-queries.md` 12).
#[test]
fn library_queries_cases() {
    let lists: Vec<(String, Json)> = crate::library::records()
        .iter()
        .filter_map(|r| {
            if r.queries {
                r.cases.clone().map(|c| (r.name.clone(), c))
            } else {
                r.ext_cases.clone().map(|c| (r.name.clone(), c))
            }
        })
        .collect();
    let total = run_lists("suite/library-queries.json", lists);
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F7: the cases of `suite/messages-queries.json`.
#[test]
fn catalog_queries_cases() {
    let lists = crate::messages::catalog().query_cases.clone();
    let total = run_lists("suite/messages-queries.json", lists);
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F7: `suite/queries/`.
#[test]
fn queries_package() {
    let total = run(&suite_dir().join("queries"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F8: `suite/errors/` (`f08-errors.md` 7.8).
#[test]
fn errors_package() {
    let total = run(&suite_dir().join("errors"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F8: the cases of `suite/messages-parse.json`.
#[test]
fn catalog_parse_cases() {
    let lists = crate::messages::catalog().parse_cases.clone();
    let total = run_lists("suite/messages-parse.json", lists);
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F8: the cases of `suite/messages-check.json`, each run once,
/// checked (`f08-errors.md` 7.8 item 2).
#[test]
fn catalog_check_cases() {
    let mut total = Counts::default();
    let mut failed = Vec::new();
    for (entry, cases) in crate::messages::catalog().check_cases.clone() {
        let cases = load_doc(&cases, &suite_dir()).expect("the cases are valid");
        for c in &cases {
            let v = crate::testing::run_case_in(c, true);
            if let Verdict::Fail(diffs) = &v {
                failed.push(c.name.clone());
                println!("  fail: {entry}: {}", c.name);
                for d in diffs {
                    println!("    {}: expected {}, found {}", d.name, d.expected, d.found);
                }
            }
            total.add(&v);
        }
    }
    println!("suite/messages-check.json, checked: {total}");
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert!(failed.is_empty(), "cases failed: {failed:?}");
}

/// Package F9: `suite/testing/` (`f09-testing.md` 9.3).
#[test]
fn testing_package() {
    let total = run(&suite_dir().join("testing"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// F9 7.1: with the default environment as the base and no variables, the
/// helper gives every case the verdict the runner gives it.
#[test]
fn the_helper_agrees_with_the_runner() {
    let env = crate::env::Env::default();
    for dir in ["core-run", "testing", "conversion"] {
        for path in case_files(&suite_dir().join(dir)) {
            let Ok(file) = crate::testing::load(&path, &env) else {
                continue;
            };
            let report = file.run(&crate::host::NoVars);
            for (c, v) in file.cases().iter().zip(report.verdicts()) {
                assert_eq!(
                    v.label(),
                    run_case(c).label(),
                    "{}: {}",
                    path.display(),
                    c.name
                );
            }
        }
    }
}

/// F9 7.1: a stub with no `type` takes the signature of the base the file
/// is loaded with; with the default base the file is invalid.
#[test]
fn a_stub_with_no_type_reads_the_base() {
    let text = r#"[{"name": "a", "source": "rate(\"A\") * 2",
        "functions": {"rate": {"calls": [{"args": ["A"], "result": 0.5}]}},
        "expect": {"value": 1}}]"#;
    let plain = crate::env::Env::default();
    assert!(crate::testing::from_text(text, false, &plain).is_err());
    let base = crate::env::Env::builder()
        .function("rate", "(code: string) => float !", |_, _| {
            Err(crate::host::HostError::Text("not in a test".into()))
        })
        .build()
        .expect("a base");
    let file = crate::testing::from_text(text, false, &base).expect("a valid file");
    let report = file.run(&crate::host::NoVars);
    assert!(
        matches!(report.verdicts()[0], Verdict::Pass),
        "{}",
        report.text()
    );
}

/// F19 5.3: a `failed` stub error's `data` is read as `vars` are, so an
/// opaque value in it names a declared type.
#[test]
fn a_failed_stub_errors_data_names_declared_opaque_types() {
    let file = |opaque: &str, data: &str| {
        format!(
            r#"{{{opaque}"cases": [{{"name": "a", "source": "try {{ f() }} catch (e) {{ 1 }}",
            "functions": {{"f": {{"type": "() => int !", "calls": [{{"error":
            {{"code": "failed", "message": "m", "data": {data}}}}}]}}}},
            "expect": {{"value": 1}}}}]}}"#
        )
    };
    let env = crate::env::Env::default();
    let ghost = r#"{"$opaque": {"type": "Ghost", "id": 0}}"#;
    assert!(crate::testing::from_text(&file("", ghost), false, &env).is_err());
    let declared = r#""opaque": ["Ghost"], "#;
    assert!(crate::testing::from_text(&file(declared, ghost), false, &env).is_ok());
    assert!(crate::testing::from_text(&file("", r#"{"a": [1]}"#), false, &env).is_ok());
}

/// Package F10: `suite/config/` (`f10-config.md` 10.3).
#[test]
fn config_package() {
    let total = run(&suite_dir().join("config"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F13: the records of `suite/library-math.json` (`f13-math.md` 5).
#[test]
fn library_math_cases() {
    let lists: Vec<(String, Json)> = crate::library::records()
        .iter()
        .filter(|r| r.name.starts_with("math.") && r.name != "math.sqrt")
        .filter_map(|r| r.cases.clone().map(|c| (r.name.clone(), c)))
        .collect();
    assert_eq!(lists.len(), 11);
    let total = run_lists("suite/library-math.json", lists);
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F13: `suite/math/`.
#[test]
fn math_package() {
    let total = run(&suite_dir().join("math"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F14: `suite/facts/` (`f14-host-facts.md` 10.3).
#[test]
fn facts_package() {
    let total = run(&suite_dir().join("facts"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F16, slice D1: `suite/entry-points/`, after `suite/facts/` and
/// before F17 (`f16-entry-points.md` 8). Its files named `tools-` are run as
/// `suite/tools/` is, since this build offers F12 (8 item 2).
#[test]
fn entry_points_package() {
    let total = run(&suite_dir().join("entry-points"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
    assert!(total.pass > 0, "no case ran");
}

/// Package F16: the cases of `suite/messages-entry-points.json`, each run
/// once, checked (`f16-entry-points.md` 8 item 3, 12.9).
#[test]
fn catalog_entry_points_cases() {
    let mut total = Counts::default();
    let mut failed = Vec::new();
    let dir = suite_dir().join("entry-points");
    for (entry, cases) in crate::messages::catalog().entry_point_cases.clone() {
        let cases = load_doc(&cases, &dir).expect("the cases are valid");
        for c in &cases {
            let v = crate::testing::run_case_in(c, true);
            if let Verdict::Fail(diffs) = &v {
                failed.push(c.name.clone());
                println!("  fail: {entry}: {}", c.name);
                for d in diffs {
                    println!("    {}: expected {}, found {}", d.name, d.expected, d.found);
                }
            }
            total.add(&v);
        }
    }
    println!("suite/messages-entry-points.json, checked: {total}");
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert!(failed.is_empty(), "cases failed: {failed:?}");
    assert_eq!(total.pass, 5);
}

/// Package F17: the cases of `suite/messages-recursion.json`, each run
/// once, checked, with the static codes of `suite/recursion/`
/// (`f17-recursion.md` 8 item 5, 9 and 13.8 item 1).
#[test]
fn catalog_recursion_cases() {
    let mut total = Counts::default();
    let mut failed = Vec::new();
    let dir = suite_dir().join("recursion");
    for (entry, cases) in crate::messages::catalog().recursion_cases.clone() {
        // 8 item 5 and 13.8 item 2: the static codes are those of
        // `suite/recursion/`.
        let cases = load_doc(&cases, &dir).expect("the cases are valid");
        for c in &cases {
            let v = crate::testing::run_case_in(c, true);
            if let Verdict::Fail(diffs) = &v {
                failed.push(c.name.clone());
                println!("  fail: {entry}: {}", c.name);
                for d in diffs {
                    println!("    {}: expected {}, found {}", d.name, d.expected, d.found);
                }
            }
            total.add(&v);
        }
    }
    println!("suite/messages-recursion.json, checked: {total}");
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert!(failed.is_empty(), "cases failed: {failed:?}");
    assert_eq!(total.pass, 10);
}

/// Package F17: the record of `suite/library-recursion.json`, run as those
/// of `library.json` are (`f17-recursion.md` 8 item 1).
#[test]
fn library_recursion_cases() {
    let lists: Vec<(String, Json)> = crate::library::records()
        .iter()
        .filter(|r| r.recursion)
        .filter_map(|r| r.cases.clone().map(|c| (r.name.clone(), c)))
        .collect();
    assert_eq!(lists.len(), 1);
    let total = run_lists("suite/library-recursion.json", lists);
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// Package F17: `suite/recursion/`, after `suite/facts/` (`f17-recursion.md`
/// 8). Its files named `tools-` are run as `suite/tools/` is, since this
/// build offers F12 (8 item 2).
#[test]
fn recursion_package() {
    let total = run(&suite_dir().join("recursion"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
    assert!(total.pass > 0, "no case ran");
}

/// Package F19: `suite/feedback/`, after `suite/recursion/` and before
/// `suite/tools/` (`f19-author-feedback.md` 6 item 1).
#[test]
fn feedback_package() {
    let total = run(&suite_dir().join("feedback"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
    assert!(total.pass > 0, "no case ran");
}

/// Package F19: the cases of `suite/messages-feedback.json`, each run once,
/// checked (`f19-author-feedback.md` 6 item 1).
#[test]
fn catalog_feedback_cases() {
    let mut total = Counts::default();
    let mut failed = Vec::new();
    for (entry, cases) in crate::messages::catalog().feedback_cases.clone() {
        let cases = load_doc(&cases, &suite_dir()).expect("the cases are valid");
        for c in &cases {
            let v = crate::testing::run_case_in(c, true);
            if let Verdict::Fail(diffs) = &v {
                failed.push(c.name.clone());
                println!("  fail: {entry}: {}", c.name);
                for d in diffs {
                    println!("    {}: expected {}, found {}", d.name, d.expected, d.found);
                }
            }
            total.add(&v);
        }
    }
    println!("suite/messages-feedback.json, checked: {total}");
    assert_eq!(total.invalid, 0, "lists were invalid");
    assert!(failed.is_empty(), "cases failed: {failed:?}");
    assert_eq!(total.pass, 9);
}

/// Package F12: `suite/tools/` (`f12-tools.md` 7.6).
#[test]
fn tools_package() {
    let total = run(&suite_dir().join("tools"), true);
    assert_eq!(total.invalid, 0, "files were invalid");
    assert_eq!(total.fail, 0, "cases failed");
}

/// The bundled copies in `rust/data/` and crate `LICENSE` files must stay
/// byte-for-byte identical to `suite/` and the root `LICENSE` so the
/// published crates.io archives never drift from the repository sources.
#[test]
fn bundled_data_and_license_match_repo() {
    let manifest_dir = Path::new(env!("CARGO_MANIFEST_DIR"));
    let suite = suite_dir();
    let bundled: &[(&str, &str)] = &[
        ("casemap.json", crate::casemap::SOURCE),
        ("foreign-names.json", crate::feedback::FOREIGN_SOURCE),
        ("library.json", crate::library::SOURCE),
        ("library-groups.json", crate::library::GROUPS_SOURCE),
        ("library-math.json", crate::library::MATH_SOURCE),
        ("library-queries.json", crate::library::QUERIES_SOURCE),
        ("library-recursion.json", crate::library::RECURSION_SOURCE),
        ("messages.json", crate::messages::SOURCE),
        ("messages-check.json", crate::messages::CHECK_SOURCE),
        (
            "messages-entry-points.json",
            crate::messages::ENTRY_POINTS_SOURCE,
        ),
        ("messages-feedback.json", crate::messages::FEEDBACK_SOURCE),
        ("messages-parse.json", crate::messages::PARSE_SOURCE),
        ("messages-queries.json", crate::messages::QUERIES_SOURCE),
        ("messages-recursion.json", crate::messages::RECURSION_SOURCE),
    ];
    for (name, embedded) in bundled {
        let want = std::fs::read_to_string(suite.join(name))
            .unwrap_or_else(|e| panic!("read suite/{name}: {e}"));
        assert_eq!(
            *embedded, want,
            "rust/data/{name} differs from suite/{name}; run ./rust/scripts/sync-data.sh"
        );
    }
    let mut data_files: Vec<String> = std::fs::read_dir(manifest_dir.join("data"))
        .expect("read rust/data")
        .map(|e| e.unwrap().file_name().to_string_lossy().into_owned())
        .collect();
    data_files.sort();
    let mut expected_files: Vec<String> = bundled.iter().map(|(n, _)| (*n).to_string()).collect();
    expected_files.sort();
    assert_eq!(
        data_files, expected_files,
        "rust/data/ must contain only the bundled suite tables"
    );

    let root_license =
        std::fs::read_to_string(manifest_dir.join("../LICENSE")).expect("read root LICENSE");
    for rel in ["LICENSE", "derive/LICENSE"] {
        let got = std::fs::read_to_string(manifest_dir.join(rel))
            .unwrap_or_else(|e| panic!("read rust/{rel}: {e}"));
        assert_eq!(
            got, root_license,
            "rust/{rel} differs from LICENSE; run ./rust/scripts/sync-data.sh"
        );
    }
}
