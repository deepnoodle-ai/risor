package risor_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/runner"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
)

// Tests of package F12 that no case can hold.

// commentPlaces gives the texts made by putting a comment at each place
// between two tokens of a program: a block comment before each token, and
// a line comment after each.
func commentPlaces(text string) []string {
	f := syntax.NewFile(text)
	toks, err := syntax.Lex(f)
	if err != nil {
		return nil
	}
	src := f.Runes()
	var out []string
	for _, tk := range toks {
		if tk.Kind == syntax.TemplateMiddle || tk.Kind == syntax.TemplateTail {
			continue
		}
		out = append(out, string(src[:tk.Start])+"/* c */"+string(src[tk.Start:]))
		if tk.Kind != syntax.EOF && tk.Kind != syntax.TemplateHead {
			out = append(out, string(src[:tk.End])+" // c\n"+string(src[tk.End:]))
		}
	}
	return out
}

// TestFormatCommentsEverywhere puts a comment at every place between the
// tokens of programs of the suite, and tests that each comment is written
// once (the formatter panics otherwise) and that the laws hold.
func TestFormatCommentsEverywhere(t *testing.T) {
	texts := suiteTexts(t)
	n := 0
	for _, s := range texts {
		if s.template || len(s.text) > 160 || strings.Contains(s.text, "${") {
			continue
		}
		if _, err := risor.Format(s.text); err != nil {
			continue
		}
		for _, v := range commentPlaces(s.text) {
			out, err := risor.Format(v)
			if err != nil {
				continue // a comment inside an interpolation or a literal
			}
			n++
			again, err := risor.Format(out)
			if err != nil || again != out {
				t.Errorf("%q: not idempotent:\n%s\n---\n%s", v, out, again)
				continue
			}
			if strings.Count(out, "/* c */")+strings.Count(out, "// c") != 1 {
				t.Errorf("%q: the comment is not written once:\n%s", v, out)
			}
			if a, b := runner.TreeOf(false, v), runner.TreeOf(false, out); a != b {
				t.Errorf("%q: the tree differs:\n%s", v, out)
			}
		}
		if n > 40000 {
			break
		}
	}
	t.Logf("%d texts with a comment", n)
}

// TestAssistNeverFails runs completion and hover at every position of
// programs of the suite (F12 3.1: assist never fails). A completion's span
// ends at its position, and a hover's span holds it.
func TestAssistNeverFails(t *testing.T) {
	env, err := risor.NewEnv(risor.VarRecord("{x: any, n: int, s: string, xs: int[], m: {a: int, b: string}}"), risor.Groups("math", "json"))
	assert.NoError(t, err)
	texts := suiteTexts(t)
	count := 0
	for i, s := range texts {
		if s.template || len(s.text) > 120 || i%3 != 0 {
			continue
		}
		f := syntax.NewFile(s.text)
		line, col := 1, 1
		for _, r := range f.Runes() {
			pos := risor.Pos{Line: line, Column: col}
			c := env.Complete(s.text, pos)
			if c.Span.End != pos {
				t.Errorf("%q at %v: the span %v does not end at the position", s.text, pos, c.Span)
			}
			if h := env.Hover(s.text, pos); h != nil {
				if h.Span.Start.Line != line || h.Span.Start.Column > col || h.Span.End.Column <= col {
					t.Errorf("%q at %v: the hover span %v does not hold the position", s.text, pos, h.Span)
				}
			}
			count++
			if r == '\n' {
				line, col = line+1, 1
			} else {
				col++
			}
		}
	}
	t.Logf("%d positions", count)
	assert.Equal(t, risor.AssistPanics(), int64(0))
}

func TestAssistPositions(t *testing.T) {
	env, err := risor.NewEnv(risor.VarRecord("{user: {name: string}}"))
	assert.NoError(t, err)
	// A position in no line of the text: an empty list and no hover.
	c := env.Complete("user", risor.Pos{Line: 3, Column: 1})
	assert.Equal(t, len(c.Items), 0)
	assert.Nil(t, env.Hover("user", risor.Pos{Line: 1, Column: 9}))
	// A byte order mark is not counted.
	c = env.Complete("\uFEFFus", risor.Pos{Line: 1, Column: 3})
	assert.Equal(t, len(c.Items), 1)
	assert.Equal(t, c.Items[0].Label, "user")
	// The second line.
	c = env.Complete("const a = 1;\nuser.n", risor.Pos{Line: 2, Column: 7})
	assert.Equal(t, len(c.Items), 1)
	assert.Equal(t, c.Items[0].Insert, "name")
	h := env.Hover("const a = user;\na.name", risor.Pos{Line: 2, Column: 1})
	assert.NotNil(t, h)
	assert.Equal(t, *h.Type, "{name: string}")
	assert.Equal(t, h.Declaration.String(), "[1, 7, 1, 8]")
}

// TestHoverDoc: hover gives the Doc of a host function, of a method and of
// an opaque type, and a child environment keeps them (F16 11.6, 11.7).
func TestHoverDoc(t *testing.T) {
	env, err := risor.NewEnv(
		risor.Var("tok", "Token"),
		risor.OpaqueType{Name: "Token", Doc: "A session token.", Methods: map[string]risor.Function{
			"owner": {Type: "() => string", Doc: "Who holds it."},
		}},
		risor.Function{Name: "rate", Type: "(code: string) => float", Doc: "The rate of a code."},
	)
	assert.NoError(t, err)
	child, err := env.With(risor.Var("n", "int"))
	assert.NoError(t, err)
	for _, e := range []*risor.Env{env, child} {
		h := e.Hover(`rate("EUR")`, risor.Pos{Line: 1, Column: 1})
		assert.Equal(t, *h.Doc, "The rate of a code.")
		h = e.Hover(`tok.owner()`, risor.Pos{Line: 1, Column: 5})
		assert.Equal(t, *h.Doc, "Who holds it.")
		h = e.Hover(`const f = (t: Token) => 1; 1`, risor.Pos{Line: 1, Column: 15})
		assert.Equal(t, *h.Doc, "A session token.")
	}
	// The description of an environment has no Doc.
	d, err := env.Describe()
	assert.NoError(t, err)
	assert.False(t, strings.Contains(string(d), "session"))
}

// TestSchemaOfRefused: a type with an opaque type has no schema.
func TestSchemaOfRefused(t *testing.T) {
	env, err := risor.NewEnv(risor.OpaqueType{Name: "Token"})
	assert.NoError(t, err)
	ty, err := env.ParseType("{t: Token}")
	assert.NoError(t, err)
	_, err = risor.SchemaOf(ty)
	var re *risor.Error
	assert.True(t, errors.As(err, &re))
	assert.Equal(t, re.Diagnostics[0].Code, "bad-type")
}

func TestFormatSmall(t *testing.T) {
	for src, want := range map[string]string{
		"":                            "",
		"x // a\n// b\n":              "x // a\n// b\n",
		"[\n// only\n]":               "[\n// only\n]\n",
		"f(\n  a, /* x */\n  b\n)":    "f(a, /* x */ b)\n",
		"{a: 1, // one\n}":            "{\n  a: 1, // one\n}\n",
		"x as {a: int, /* c */}":      "x as {a: int /* c */}\n",
		"\"\"\"\n  a\n  \"\"\".len()": "\"\"\"\n  a\n  \"\"\".len()\n",
	} {
		got, err := risor.Format(src)
		if src == "" {
			assert.NotNil(t, err) // an empty text has no expression
			continue
		}
		assert.NoError(t, err, src)
		assert.Equal(t, got, want, src)
	}
}

func TestHoverCutTakesOnlyTheNextParen(t *testing.T) {
	env, err := risor.NewEnv(risor.VarRecord("{xs: string[]}"))
	assert.NoError(t, err)
	// Hover's cut takes a ( only when it is the very next character (F12
	// 3.2 item 3), whether the text lexes or not (#).
	for _, text := range []string{"xs.first(", "xs.first( #"} {
		h := env.Hover(text, risor.Pos{Line: 1, Column: 5})
		assert.NotNil(t, h, text)
		assert.Equal(t, h.Kind, "method", text)
	}
	// White space or a comment between: the ( is not in the cut, and the
	// word is read as a field.
	for _, text := range []string{"xs.first (", "xs.first /* c */ (", "xs.first /* c */ ( #", "xs.first // c\n( #", "xs.first\t( #"} {
		h := env.Hover(text, risor.Pos{Line: 1, Column: 5})
		assert.NotNil(t, h, text)
		assert.Equal(t, h.Kind, "field", text)
	}
}

func TestHoverParameterTakesTheFirstCheck(t *testing.T) {
	// A const lambda is checked at each use; a parameter's detail is that
	// of the first check that reaches the position (F12 3.12).
	env, err := risor.NewEnv(risor.VarRecord("{}"))
	assert.NoError(t, err)
	for _, c := range []struct {
		text string
		col  int
		want string
	}{
		{`const f = x => x + x; [f(1), f("a")]`, 11, "int"},
		{`const f = x => x + x; [f(1), f("a")]`, 16, "int"},
		{`const f = x => x + x; [f("a"), f(1)]`, 16, `"a"`},
	} {
		h := env.Hover(c.text, risor.Pos{Line: 1, Column: c.col})
		assert.NotNil(t, h, c.text)
		assert.NotNil(t, h.Type, c.text)
		assert.Equal(t, *h.Type, c.want, c.text)
	}
}

// A repaired program with a chain of more than 256 links is no program
// (F12 3.3): completion gives an empty list with the span of the prefix,
// not the fallback's names, and hover gives nothing. A repair that fails
// otherwise keeps the fallback.
func TestAssistLongChain(t *testing.T) {
	env, err := risor.NewEnv(risor.VarRecord("{s: string, target: string}"))
	assert.NoError(t, err)
	for _, trims := range []int{255, 256} {
		pre := "s" + strings.Repeat(".trim()", trims) + ".startsWith("
		c := env.Complete(pre+"ta", risor.Pos{Line: 1, Column: len(pre) + 3})
		assert.Equal(t, c.Span.String(), (risor.Span{Start: risor.Pos{Line: 1, Column: len(pre) + 1}, End: risor.Pos{Line: 1, Column: len(pre) + 3}}).String())
		h := env.Hover(pre+"target)", risor.Pos{Line: 1, Column: len(pre) + 1})
		if trims == 255 { // 256 links
			assert.Equal(t, len(c.Items), 1)
			assert.Equal(t, c.Items[0].Label, "target")
			assert.NotNil(t, h)
			continue
		}
		assert.Equal(t, len(c.Items), 0)
		assert.Nil(t, h)
	}
	// The fallback, for a repair that fails for another reason, lists the
	// names.
	c := env.Complete("const a = 1 1; ta", risor.Pos{Line: 1, Column: 18})
	assert.Equal(t, len(c.Items), 1)
	assert.Equal(t, c.Items[0].Label, "target")
}

// R440 (F12 3.12 item 1): completion filters by prefix before formatting any
// detail, and cuts each detail to at most 256 code points (first 253 + "..."),
// stopping the type printer at the cut so a shared record DAG does not expand.
func TestCompletePrefixBeforeDetailAndCut(t *testing.T) {
	// 14-level shared record DAG (2^14 = 16,384 leaves; full printed type is
	// ~200 KB per binding) referenced across 200 bindings.
	var b strings.Builder
	b.WriteString("const a0 = {l: 1, r: 2};\n")
	for i := 1; i <= 13; i++ {
		fmt.Fprintf(&b, "const a%d = {l: a%d, r: a%d};\n", i, i-1, i-1)
	}
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "const b%03d = a13;\n", i)
	}
	line := 14 + 200 + 1
	env, err := risor.NewEnv(risor.Limits{CheckDeadline: risor.NoLimit})
	assert.NoError(t, err)

	// Non-matching prefix "z" must not print any of the 200 shared DAG types.
	start := time.Now()
	c := env.Complete(b.String()+"z", risor.Pos{Line: line, Column: 2})
	elapsed := time.Since(start)
	assert.Equal(t, len(c.Items), 0)
	assert.True(t, elapsed < 2*time.Second, "completion took %v", elapsed)

	// Matching prefix "b000" must cut detail to 256 code points ending in "...".
	start = time.Now()
	c = env.Complete(b.String()+"b000", risor.Pos{Line: line, Column: 5})
	elapsed = time.Since(start)
	assert.Equal(t, len(c.Items), 1)
	assert.Equal(t, c.Items[0].Label, "b000")
	assert.NotNil(t, c.Items[0].Detail)
	assert.Equal(t, utf8.RuneCountInString(*c.Items[0].Detail), 256)
	assert.True(t, strings.HasSuffix(*c.Items[0].Detail, "..."))
	assert.True(t, elapsed < 2*time.Second, "completion took %v", elapsed)

	// Multi-byte UTF-8 code points in detail: 256 code points, not 256 bytes.
	// `"é...é"` with 254 'é' runes has printed type of 256 code points (no cut);
	// 255 'é' runes has 257 code points -> cut to 253 code points + "...".
	src256 := `const s256 = "` + strings.Repeat("é", 254) + `";` + "\ns25"
	c = env.Complete(src256, risor.Pos{Line: 2, Column: 4})
	assert.Equal(t, len(c.Items), 1)
	assert.Equal(t, utf8.RuneCountInString(*c.Items[0].Detail), 256)
	assert.False(t, strings.HasSuffix(*c.Items[0].Detail, "..."))

	src257 := `const s257 = "` + strings.Repeat("é", 255) + `";` + "\ns25"
	c = env.Complete(src257, risor.Pos{Line: 2, Column: 4})
	assert.Equal(t, len(c.Items), 1)
	assert.Equal(t, utf8.RuneCountInString(*c.Items[0].Detail), 256)
	assert.Equal(t, *c.Items[0].Detail, `"`+strings.Repeat("é", 252)+`...`)
}
