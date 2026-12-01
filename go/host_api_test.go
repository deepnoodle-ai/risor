package risor_test

import (
	"context"
	"testing"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

func TestLibraryNames(t *testing.T) {
	env, err := risor.NewEnv(risor.Groups("json"), risor.Without("len", "string.repeat"))
	assert.NoError(t, err)
	ln := env.LibraryNames()
	assert.True(t, contains(ln.Functions, "abs"))
	assert.False(t, contains(ln.Functions, "len"))
	assert.Equal(t, ln.Namespaces, []string{"json"})
	assert.Equal(t, ln.GroupFunctions, []string{"json.parse", "json.stringify"})
	assert.True(t, contains(ln.Methods["list"], "map"))
	assert.False(t, contains(ln.Methods["string"], "repeat"))
	assert.True(t, contains(ln.Methods["map"], "keys"))
	plain, _ := risor.NewEnv()
	assert.True(t, contains(plain.LibraryNames().Functions, "len"))
	assert.Equal(t, len(plain.LibraryNames().Namespaces), 0)
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func TestExprText(t *testing.T) {
	x, err := risor.Parse("  // note\n const a = 1;\n f(a + 1, `x${a}`, n => n) ")
	assert.NoError(t, err)
	assert.Equal(t, x.Text(), "const a = 1;\n f(a + 1, `x${a}`, n => n)")
	cs := x.Analyze().Calls
	assert.Equal(t, len(cs), 1)
	assert.Equal(t, cs[0].Name, "f")
	assert.Equal(t, cs[0].Args[0].Text(), "a + 1")
	assert.Equal(t, cs[0].Args[1].Text(), "`x${a}`")
	tp, err := risor.ParseTemplate("Hello ${{ user.name }}!")
	assert.NoError(t, err)
	assert.Equal(t, tp.Segments()[1].Expr.Text(), "user.name")
	assert.True(t, tp.Part(0) == tp.Segments()[1].Expr)
	assert.True(t, tp.Part(1) == nil)
	assert.True(t, tp.Part(-1) == nil)

	for _, tc := range []struct{ src, want string }{
		{"1 + 2;", "1 + 2"},
		{"  1 + 2 ; ", "1 + 2"},
		{"(1 + 2);", "(1 + 2)"},
		{"((1 + 2));", "((1 + 2))"},
		{"const a = 1; (a + 1);", "const a = 1; (a + 1)"},
		{"export const f = (x: int) => x;", "export const f = (x: int) => x;"},
	} {
		px, err := risor.Parse(tc.src)
		assert.NoError(t, err)
		assert.Equal(t, px.Text(), tc.want)
	}
	pcall, err := risor.Parse("f((a + 1))")
	assert.NoError(t, err)
	assert.Equal(t, pcall.Analyze().Calls[0].Args[0].Text(), "(a + 1)")
	ptp, err := risor.ParseTemplate("${{(a + 1)}}")
	assert.NoError(t, err)
	assert.Equal(t, ptp.Part(0).Text(), "(a + 1)")
}

func TestSchemaOfGoValues(t *testing.T) {
	s := map[string]any{
		"type":     "object",
		"required": []string{"kind"},
		"properties": map[string]map[string]any{
			"kind": {"enum": []string{"a", "b"}},
			"n":    {"type": "integer", "minimum": 0},
		},
		"additionalProperties": false,
	}
	ty, err := risor.TypeFromSchema(s)
	assert.NoError(t, err)
	assert.Equal(t, ty.String(), `{kind: "a" | "b", n?: int}`)
	_, err = risor.TypeFromSchema(map[int]any{1: "x"})
	assert.Error(t, err)
	_, err = risor.TypeFromSchema(map[string]any{"type": make(chan int)})
	assert.Error(t, err)
	env, err := risor.NewEnv(risor.VarSchema("v", s))
	assert.NoError(t, err)
	x, _ := risor.Parse(`v.kind`)
	cr, err := env.Check(x)
	assert.NoError(t, err)
	assert.Equal(t, cr.Type.String(), `"a" | "b"`)
}

func TestChildEnvironments(t *testing.T) {
	parent, err := risor.NewEnv(risor.VarRecord("{a: int, t: Token}"), risor.OpaqueType{Name: "Token"},
		risor.NamedType("Pair", "{x: int, y: int}"))
	assert.NoError(t, err)
	pair, _ := parent.ParseType("Pair")
	// A child that adds variables shares the parent's types.
	child, err := parent.With(risor.VarType("p", pair), risor.Var("b", "string"))
	assert.NoError(t, err)
	x, _ := risor.Parse(`[a, p.x, b, t]`)
	cr, err := child.Check(x)
	assert.NoError(t, err)
	assert.Equal(t, cr.Type.String(), "(int | string | Token)[]")
	// A child that replaces a variable, and one that declares an opaque
	// type and a named type, make their types again.
	c2, err := parent.With(risor.Var("a", "string"))
	assert.NoError(t, err)
	x2, _ := risor.Parse(`a`)
	cr2, _ := c2.Check(x2)
	assert.Equal(t, cr2.Type.String(), "string")
	c3, err := parent.With(risor.OpaqueType{Name: "Other"}, risor.NamedType("Pair", "{z: Other}"), risor.Var("q", "Pair"))
	assert.NoError(t, err)
	x3, _ := risor.Parse(`[q.z, t]`)
	cr3, err := c3.Check(x3)
	assert.NoError(t, err)
	assert.Equal(t, cr3.Type.String(), "(Other | Token)[]")
	// The parent is unchanged, and a child runs.
	_, err = parent.Check(x)
	assert.Error(t, err)
	p, err := child.Compile(x)
	assert.NoError(t, err)
	v, err := p.Run(context.Background(), risor.Map{"a": 1.0, "p": map[string]any{"x": 2.0, "y": 3.0}, "b": "s", "t": nil})
	assert.NoError(t, err)
	assert.Equal(t, v, any([]any{1.0, 2.0, "s", nil}))
}

// A child that declares a named type again keeps the types its parent gave
// to what it inherits (F4 3.4 item 1): the new type is the child's only.
func TestChildRedeclaresNamedType(t *testing.T) {
	mk := func(c *risor.Call, args []any) (any, error) { return map[string]any{"id": 7.0}, nil }
	parent, err := risor.NewEnv(risor.NamedType("Order", "{id: int}"),
		risor.Var("order", "Order"), risor.Var("orders", "Order[]"),
		risor.Function{Name: "mk", Type: "() => Order", Impl: mk})
	assert.NoError(t, err)
	child, err := parent.With(risor.NamedType("Order", "{id: string}"), risor.Var("fresh", "Order"))
	assert.NoError(t, err)
	vars := risor.Map{"order": map[string]any{"id": 5.0}, "orders": []any{}, "fresh": map[string]any{"id": " x "}}
	for src, want := range map[string]any{
		`mk().id + 1`:           8.0,
		`order.id + 1`:          6.0,
		`len(orders)`:           0.0,
		`fresh.id.trim()`:       "x",
		`[order.id, fresh.id]`:  []any{5.0, " x "},
		`mk().id == order.id`:   false,
		`orders.map(o => o.id)`: []any{},
	} {
		x, err := risor.Parse(src)
		assert.NoError(t, err)
		p, err := child.Compile(x)
		assert.NoError(t, err, src)
		v, err := p.Run(context.Background(), vars)
		assert.NoError(t, err, src)
		assert.Equal(t, v, want, src)
	}
	// The parent's types: an inherited id is an int, not a string.
	for _, src := range []string{`mk().id.trim()`, `order.id.trim()`, `orders[0]?.id?.trim()`} {
		x, err := risor.Parse(src)
		assert.NoError(t, err)
		_, err = child.Check(x)
		assert.Error(t, err, src)
	}
	// The description shows the inherited declarations with those types.
	assert.Equal(t, describe(t, child), `{"functions":{"mk":"() => {id: int}"},`+
		`"limits":{"allocation":1000000,"chain":256,"depth":200,"merges":32,"steps":1000000,"variants":256},"opaque":{},"reject":["constant-condition"],"removed":[],`+
		`"types":{"Order":"{id: string}"},"variables":{"fresh":"{id: string}","order":"{id: int}","orders":"{id: int}[]"},"version":"3.0"}`)
}
