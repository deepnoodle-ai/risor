package gen

import (
	"bytes"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestScaledSeed(t *testing.T) {
	opts := Options{ScaledShare: 100}
	for i := range 40 {
		a, b := Generate(nil, opts, 9, 2, i), Generate(nil, opts, 9, 2, i)
		if a.Mode != Scaled || a.Shape == nil {
			t.Fatalf("case %d is not scaled", i)
		}
		if !bytes.Equal(a.JSON(), b.JSON()) {
			t.Fatalf("case %d: one seed gave two cases", i)
		}
	}
	// Without the generator of scaled shapes, the cases are as they were.
	lib := loadLib(t)
	if !bytes.Equal(Generate(lib, Options{}, 9, 2, 3).JSON(), Generate(lib, Options{ScaledShare: 0}, 9, 2, 3).JSON()) {
		t.Fatal("ScaledShare 0 changed a case")
	}
}

func TestScaledFits(t *testing.T) {
	sizes := make([]int, 0, 400)
	for i := range 400 {
		c := Generate(nil, Options{ScaledShare: 100}, 3, 0, i)
		n := utf8.RuneCountInString(c.Source)
		if n > MaxSource {
			t.Fatalf("%s: source of %d code points: %s", c.Name, n, c.Shape)
		}
		if varsSize(c) > 1<<20 {
			t.Fatalf("%s: host values of %d bytes", c.Name, varsSize(c))
		}
		sizes = append(sizes, n)
	}
	sort.Ints(sizes)
	// Most cases are cheap and some are large.
	if med := sizes[len(sizes)/2]; med > 20_000 {
		t.Errorf("the median source has %d code points", med)
	}
	if big := sizes[len(sizes)*95/100]; big < 50_000 {
		t.Errorf("the 95th percentile source has only %d code points", big)
	}
}

func TestScaledFamiliesAtTheirEnds(t *testing.T) {
	for _, f := range families {
		for _, end := range []string{"lo", "hi"} {
			for seed := range uint64(12) {
				p := Part{Family: f.name, Seed: seed*7919 + 1, Use: -1}
				for _, sd := range f.sizes {
					if end == "lo" {
						p.Sizes = append(p.Sizes, sd.lo)
					} else {
						p.Sizes = append(p.Sizes, sd.hi)
					}
				}
				c := &Case{Name: "x", Mode: Scaled, Shape: &Shape{Parts: []Part{p}}}
				Fit(c)
				if n := utf8.RuneCountInString(c.Source); n > MaxSource || n == 0 {
					t.Fatalf("%s at %s: %d code points", f.name, end, n)
				}
				src := c.Source
				c.Shape.Build(c)
				if c.Source != src {
					t.Fatalf("%s: two builds of one shape differ", f.name)
				}
				if len(c.Shape.Desc) != 1 || c.Shape.Key() == "" {
					t.Fatalf("%s: no description", f.name)
				}
			}
		}
	}
}

func TestShapeWithout(t *testing.T) {
	s := &Shape{Parts: []Part{
		{Family: "doubling", Sizes: []int{3, 2, 1}, Use: -1},
		{Family: "spine", Sizes: []int{10}, Use: 0},
		{Family: "literal", Sizes: []int{10}, Use: 1},
	}}
	w := s.Without(0)
	if len(w.Parts) != 2 || w.Parts[0].Use != -1 || w.Parts[1].Use != 0 {
		t.Errorf("without part 0: %+v", w.Parts)
	}
	w = s.Without(1)
	if w.Parts[1].Use != -1 {
		t.Errorf("a part kept a use of a part left out: %+v", w.Parts)
	}
	c := s.Clone()
	c.Parts[0].Sizes[0] = 99
	if s.Parts[0].Sizes[0] != 3 {
		t.Error("Clone shares the sizes")
	}
}

// Leaving out a part keeps the choices of the others, so that a shrunk
// case is the same program with less in it.
func TestShapeWithoutKeepsChoices(t *testing.T) {
	for i := range 200 {
		c := Generate(nil, Options{ScaledShare: 100}, 5, 1, i)
		if len(c.Shape.Parts) < 2 {
			continue
		}
		w := c.Clone()
		w.Shape = c.Shape.Without(0)
		w.Shape.Build(w)
		for k, d := range w.Shape.Desc {
			if c.Shape.Parts[k+1].Use == 0 {
				continue // it read part 0, and now reads a value of its own
			}
			if d != c.Shape.Desc[k+1] {
				t.Fatalf("%s: part %d was %q and is %q", c.Name, k+1, c.Shape.Desc[k+1], d)
			}
		}
	}
}

func TestSkew(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var xs []int
	for range 4000 {
		n := skew(r, 4, 32000)
		if n < 4 || n > 32000 {
			t.Fatalf("size %d out of range", n)
		}
		xs = append(xs, n)
	}
	sort.Ints(xs)
	if xs[len(xs)/2] > 1500 || xs[len(xs)*97/100] < 8000 {
		t.Errorf("median %d, 97th percentile %d", xs[len(xs)/2], xs[len(xs)*97/100])
	}
}

func TestFamiliesUnknown(t *testing.T) {
	if _, err := Families([]string{"spine", "nope"}); err == nil {
		t.Error("an unknown family was accepted")
	}
	if _, err := Families(FamilyNames()); err != nil {
		t.Error(err)
	}
}

// The package switches and the entries left out reach scaled cases: no
// family or choice that needs what is left out is drawn.
func TestScaledSwitches(t *testing.T) {
	cases := []struct {
		name    string
		opts    Options
		banned  []string // text the source must not hold
		family  string   // a family that must not be drawn
		noTypes bool     // no named types (the case field types)
	}{
		{"-noe2", Options{NoE2: true}, nil, "rectype", false},
		{"-noe1", Options{NoE1: true}, []string{"(q: "}, "", false},
		{"-nof16", Options{NoF16: true}, []string{"type ", "): ", "(q: ", "(acc: "}, "rectype", false},
		{"-nof4", Options{NoF4: true}, []string{" as ", " is "}, "union", true},
		{"-nof6", Options{NoF6: true}, []string{"json."}, "", false},
		{"-exclude repeat", Options{Exclude: map[string]bool{"repeat": true}}, []string{".repeat("}, "longstr", false},
		{"-exclude len,fail", Options{Exclude: map[string]bool{"len": true, "fail": true}}, []string{"len(", "fail("}, "", false},
	}
	for _, tc := range cases {
		tc.opts.ScaledShare = 100
		seen := map[string]bool{}
		for i := range 300 {
			c := Generate(nil, tc.opts, 11, 0, i)
			for _, p := range c.Shape.Parts {
				seen[p.Family] = true
			}
			for _, b := range tc.banned {
				if strings.Contains(c.Source, b) {
					t.Fatalf("%s: %s holds %q: %s", tc.name, c.Name, b, c.Shape)
				}
			}
			if tc.family != "" && seen[tc.family] {
				t.Fatalf("%s: %s draws %s", tc.name, c.Name, tc.family)
			}
			if tc.noTypes && len(c.Types) > 0 {
				t.Fatalf("%s: %s has named types", tc.name, c.Name)
			}
			if tc.opts.NoF6 && (len(c.Groups) > 0 || c.JSONLimit != nil) {
				t.Fatalf("%s: %s turns on groups %v", tc.name, c.Name, c.Groups)
			}
			if tc.opts.NoE1 && strings.Contains(c.Shape.Key(), "walk") {
				t.Fatalf("%s: %s walks", tc.name, c.Name)
			}
			// A rebuilt case (shrinking) keeps to the switches too.
			k := c.Clone()
			k.Shape = c.Shape.Clone()
			k.Shape.Build(k)
			if k.Source != c.Source {
				t.Fatalf("%s: %s builds two ways", tc.name, c.Name)
			}
		}
		if len(seen) < 5 {
			t.Errorf("%s: only the families %v", tc.name, seen)
		}
	}
	// A family named by -families that needs what is left out is an error;
	// with no -families it is left out of the pool.
	if _, err := ScaledPool(Options{Families: []string{"rectype", "spine"}, NoE2: true}); err == nil || !strings.Contains(err.Error(), "-noe2") {
		t.Errorf("rectype under -noe2: %v", err)
	}
	pool, err := ScaledPool(Options{NoF4: true})
	if err != nil || strings.Contains(strings.Join(pool, ","), "union") || len(pool) != len(families)-2 {
		t.Errorf("the pool under -nof4: %v, %v", pool, err)
	}
	if _, err := ScaledPool(Options{Families: []string{"longstr"}, Exclude: map[string]bool{"repeat": true}}); err == nil {
		t.Error("longstr without repeat")
	}
}
