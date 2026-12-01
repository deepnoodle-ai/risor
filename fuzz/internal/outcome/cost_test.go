package outcome

import (
	"strings"
	"testing"
)

func TestDiffLarge(t *testing.T) {
	large := `{"name":"a","type":"any","sites":[],"phase":null,"large":true,"steps":1,"units":2}`
	value := `{"name":"a","type":"any","sites":[],"phase":null,"value":[1],"steps":1,"units":2}`
	if d := Diff(mustParse(t, large), mustParse(t, large)); d != "" {
		t.Errorf("two large lines differ in %s", d)
	}
	if d := Diff(mustParse(t, large), mustParse(t, value)); d != "large" {
		t.Errorf("a large line and a value differ in %q, want large", d)
	}
	if k := mustParse(t, large).Kind(); k != "large" {
		t.Errorf("kind %q", k)
	}
}

func TestDiffDeclareCount(t *testing.T) {
	one := `{"name":"a","phase":"declare","diagnostics":[{"code":"bad-type"}]}`
	two := `{"name":"a","phase":"declare","diagnostics":[{"code":"bad-type"},{"code":"bad-type"}]}`
	other := `{"name":"a","phase":"declare","diagnostics":[{"code":"bad-name"},{"code":"bad-type"}]}`
	if d := Diff(mustParse(t, one), mustParse(t, two)); d != "" {
		t.Errorf("one and two bad-type differ in %s", d)
	}
	if d := Diff(mustParse(t, one), mustParse(t, other)); d != "diagnostics.count" {
		t.Errorf("another code differs in %q", d)
	}
	// Only declare failures are compared by code.
	run1 := `{"name":"a","phase":"check","diagnostics":[{"code":"no-field","span":[1,1,1,2]}]}`
	run2 := `{"name":"a","phase":"check","diagnostics":[{"code":"no-field","span":[1,1,1,2]},{"code":"no-field","span":[1,1,1,2]}]}`
	if d := Diff(mustParse(t, run1), mustParse(t, run2)); d != "diagnostics.count" {
		t.Errorf("check diagnostics compared as %q", d)
	}
}

func TestDiffBigField(t *testing.T) {
	n := BigField/3 + 10
	a := `{"name":"a","phase":null,"value":[` + strings.Repeat("2, ", n) + `1],"steps":0,"units":0}`
	b := `{"name":"a","phase":null,"value":[` + strings.Repeat("2.0,", n) + `1e0],"steps":0,"units":0}`
	c := `{"name":"a","phase":null,"value":[` + strings.Repeat("2, ", n) + `3],"steps":0,"units":0}`
	la := mustParse(t, a)
	if _, ok := la.Value.(Big); !ok {
		t.Fatalf("a value of %d bytes was decoded", len(a))
	}
	if len(la.Raw) >= len(a) {
		t.Errorf("the raw line of a big value was kept whole")
	}
	if d := Diff(la, mustParse(t, b)); d != "" {
		t.Errorf("big values spelled apart differ in %s", d)
	}
	if d := Diff(la, mustParse(t, c)); d != "value" {
		t.Errorf("big values that differ compared as %q", d)
	}
}

func TestParseSitesNotAList(t *testing.T) {
	if _, err := Parse(`{"name":"a","type":"int","sites":"x","phase":null,"value":1,"steps":0,"units":0}`); err == nil {
		t.Error("a sites field that is not an array parsed")
	}
}
