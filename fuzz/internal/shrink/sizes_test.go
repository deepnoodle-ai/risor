package shrink

import (
	"testing"

	"github.com/deepnoodle-ai/risor/fuzz/internal/gen"
)

func scaledCase(parts ...gen.Part) *gen.Case {
	c := &gen.Case{Name: "x", Mode: gen.Scaled, Shape: &gen.Shape{Parts: parts}}
	c.Shape.Build(c)
	return c
}

// spineSize gives the size of the first spine of a case, or 0.
func spineSize(c *gen.Case) int {
	for _, p := range c.Shape.Parts {
		if p.Family == "spine" {
			return p.Sizes[0]
		}
	}
	return 0
}

func TestSizes(t *testing.T) {
	c := scaledCase(
		gen.Part{Family: "literal", Sizes: []int{500}, Seed: 1, Use: -1},
		gen.Part{Family: "spine", Sizes: []int{20000}, Seed: 2, Use: -1},
	)
	tests := 0
	keep := func(k *gen.Case) bool { tests++; return spineSize(k) >= 3000 }
	got := Sizes(c, keep, 40, 0)
	if len(got.Shape.Parts) != 1 || got.Shape.Parts[0].Family != "spine" {
		t.Fatalf("the part that does not matter was kept: %s", got.Shape)
	}
	if n := spineSize(got); n < 3000 || n > 3600 {
		t.Errorf("shrunk to %d, want 3000 to 3600", n)
	}
	if tests > 14 {
		t.Errorf("%d tests", tests)
	}
	if got.Source == c.Source || len(got.Source) >= len(c.Source) {
		t.Error("the source was not built again")
	}
	// With a margin, the size stands a fourth above the least that kept.
	m := Sizes(c, func(k *gen.Case) bool { return spineSize(k) >= 3000 }, 40, 0.25)
	if n := spineSize(m); n < 3750 || n > 4500 {
		t.Errorf("with a margin shrunk to %d", n)
	}
	// A case with no shape is given back.
	plain := &gen.Case{Name: "y", Source: "1"}
	if Sizes(plain, keep, 40, 0) != plain {
		t.Error("a case with no shape changed")
	}
}
