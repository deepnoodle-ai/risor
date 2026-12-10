// Package risorcli is a CLI-only support package for the risor command-line
// program (module github.com/deepnoodle-ai/risor/go/cmd/risor/v3). It exists so
// that the CLI module can stay separate from github.com/deepnoodle-ai/risor/go/v3
// without importing go/internal/, keeping go/v3 dependency-free.
//
// This package is not part of the Risor v3 host embedding API
// (spec/core/03-host.md) and carries no host API stability guarantee: hosts
// should embed github.com/deepnoodle-ai/risor/go/v3 and test with
// github.com/deepnoodle-ai/risor/go/v3/risortest. Symbols here may change or
// be removed to follow the CLI.
package risorcli

import (
	"encoding/json"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/casefile"
	"github.com/deepnoodle-ai/risor/go/v3/internal/eval"
)

// DecodeJSON reads one JSON value under the strict rules of the specification
// (no repeated object keys, no trailing text, no numbers that read as
// infinity, and a nesting limit).
func DecodeJSON(data []byte) (any, error) {
	return casefile.DecodeJSON(data)
}

// envLimits are the depth limit and the allocation limit of env's runs,
// the second NoLimit when it is off.
func envLimits(env *risor.Env) (depth int, alloc int64) {
	depth, alloc = eval.DefaultLimits.Depth, eval.DefaultLimits.Alloc
	if env == nil {
		return depth, alloc
	}
	if desc, err := env.Describe(); err == nil {
		var d struct {
			Limits struct {
				Depth      int
				Allocation *int64
			} `json:"limits"`
		}
		if json.Unmarshal(desc, &d) == nil {
			if d.Limits.Depth > 0 {
				depth = d.Limits.Depth
			}
			alloc = risor.NoLimit // null: the limit is off
			if d.Limits.Allocation != nil {
				alloc = *d.Limits.Allocation
			}
		}
	}
	return depth, alloc
}

// AllocationLimit is the allocation limit of env's runs, or risor.NoLimit
// when it is off. A command that writes a run's value gives it as the text
// limit (spec/packages/f10-config.md 9.2 item 7):
// risor.JSONText(v, risor.TextLimit(risorcli.AllocationLimit(env))).
func AllocationLimit(env *risor.Env) int64 {
	_, alloc := envLimits(env)
	return alloc
}

// RenderText renders a value a run returned (01-language.md 12) under the
// environment's depth limit, with the allocation limit of its runs as the
// text limit (F10 9.2 item 7): past it, allocation-exceeded, with no span,
// and nothing written. It is not a run, so it charges no steps or units.
func RenderText(env *risor.Env, v any) (string, error) {
	depth, alloc := envLimits(env)
	text, d := eval.RenderText(v, depth, alloc)
	if d != nil {
		return "", &risor.Error{Diagnostics: []risor.Diagnostic{*d}}
	}
	return text, nil
}

// PrettyText is the JSON text of a value a run returned, indented by two
// spaces as json.Indent indents it, for the flag --pretty of eval (F10 9.2
// item 6). The allocation limit of env's runs is its text limit, counted on
// the indented text: past it, allocation-exceeded and nothing written.
func PrettyText(env *risor.Env, v any) (string, error) {
	text, d := eval.Text(v, eval.TextOptions{Depth: eval.DefaultLimits.Depth, Limit: AllocationLimit(env), Indent: "  "})
	if d != nil {
		return "", &risor.Error{Diagnostics: []risor.Diagnostic{*d}}
	}
	return text, nil
}
