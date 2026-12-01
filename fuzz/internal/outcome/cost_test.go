package outcome

import (
	"fmt"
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
	// n numbers of two characters each: a canonical form past BigField.
	n := BigField/2 + 10
	a := `{"name":"a","phase":null,"value":[` + strings.Repeat("2, ", n) + `1],"steps":0,"units":0}`
	b := `{"name":"a","phase":null,"value":[` + strings.Repeat("2.0,", n) + `1e0],"steps":0,"units":0}`
	c := `{"name":"a","phase":null,"value":[` + strings.Repeat("2, ", n) + `3],"steps":0,"units":0}`
	la := mustParse(t, a)
	if !la.IsBig("value") {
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

// Two spellings of one value fall on one side of BigField, whatever their
// lengths as text, and compare equal.
func TestDiffBigFieldSpellings(t *testing.T) {
	line := func(v string) *Line {
		return mustParse(t, `{"name":"a","phase":null,"value":`+v+`,"steps":0,"units":0}`)
	}
	// About 30,000 numbers: 60 KB as "2,", 120 KB as "2.0,". One is past
	// BigField as text and the other is not; their value is under it.
	n := 30000
	short := line("[" + strings.Repeat("2,", n) + "2]")
	long := line("[" + strings.Repeat("2.0, ", n) + "2.00]")
	if short.IsBig("value") || long.IsBig("value") {
		t.Errorf("a value of %d numbers is big: %v, %v", n+1, short.IsBig("value"), long.IsBig("value"))
	}
	if d := Diff(short, long); d != "" {
		t.Errorf("2 and 2.0 across the text size differ in %s", d)
	}
	// A string past BigField, with one character escaped.
	s := strings.Repeat("a", BigField+100)
	plain, esc := line(`"`+s+`"`), line(`"\u0061`+s[1:]+`"`)
	if !plain.IsBig("value") || !esc.IsBig("value") {
		t.Fatal("a long string is not big")
	}
	if d := Diff(plain, esc); d != "" {
		t.Errorf("a and \\u0061 differ in %s", d)
	}
	if d := Diff(plain, line(`"b`+s[1:]+`"`)); d != "value" {
		t.Errorf("two long strings that differ compared as %q", d)
	}
	// An object past BigField with its keys in two orders, and -0 and 0.
	var k1, k2 []string
	for i := range 6000 {
		k1 = append(k1, fmt.Sprintf(`"key%d": %d`, i, i))
	}
	for i := 5999; i >= 0; i-- {
		k2 = append(k2, fmt.Sprintf(`"key%d": %d.0`, i, i))
	}
	o1, o2 := line("{"+strings.Join(k1, ", ")+`, "z": 0}`), line("{"+strings.Join(k2, ",")+`, "z": -0}`)
	if !o1.IsBig("value") || !o2.IsBig("value") {
		t.Fatal("a large object is not big")
	}
	if d := Diff(o1, o2); d != "" {
		t.Errorf("an object with its keys in two orders differs in %s", d)
	}
	// A list and an object with the same parts differ.
	xs := strings.Repeat(`"x",`, BigField/3) + `"x"`
	if d := Diff(line("["+xs+"]"), line(`{"x": [`+xs+`]}`)); d != "value" {
		t.Errorf("a list and an object compared as %q", d)
	}
}

// A big sites or type field is kept, and IsBig says so.
func TestBigSitesAndType(t *testing.T) {
	site := `{"class":"dynamic","span":[1,1,1,2]}`
	sites := "[" + strings.Repeat(site+",", BigField/len(site)+10) + site + "]"
	l := mustParse(t, `{"name":"a","type":"`+strings.Repeat("x", BigField+10)+`","sites":`+sites+`,"phase":null,"value":1,"steps":0,"units":0}`)
	if !l.HasSites || !l.IsBig("sites") || l.Sites != nil {
		t.Errorf("big sites: has %v, big %v", l.HasSites, l.IsBig("sites"))
	}
	if !l.HasType || !l.IsBig("type") || l.Type != "" {
		t.Errorf("big type: has %v, big %v, %q", l.HasType, l.IsBig("type"), l.Type[:min(len(l.Type), 20)])
	}
}

func TestParseSitesNotAList(t *testing.T) {
	if _, err := Parse(`{"name":"a","type":"int","sites":"x","phase":null,"value":1,"steps":0,"units":0}`); err == nil {
		t.Error("a sites field that is not an array parsed")
	}
}

// Two types too large to decode compare by their digests.
func TestDiffBigType(t *testing.T) {
	line := func(ty string) *Line {
		return mustParse(t, `{"name":"a","type":"`+ty+`","sites":[],"phase":null,"value":1,"steps":0,"units":0}`)
	}
	x := strings.Repeat("x", BigField+10)
	if d := Diff(line(x+"a"), line(x+"b")); d != "type" {
		t.Errorf("two big types that differ compared as %q", d)
	}
	if d := Diff(line(x), line(x)); d != "" {
		t.Errorf("two equal big types differ in %s", d)
	}
}

// A big field is checked for its kind before it is kept as a digest; text
// JSON rejects (01, a raw control character) is rejected with the line.
func TestBigFieldChecks(t *testing.T) {
	big := strings.Repeat("x", BigField+10)
	bad := []string{
		`{"name":"a","type":"t","sites":"` + big + `","phase":null,"value":1}`,
		`{"name":"a","type":["` + big + `"],"sites":[],"phase":null,"value":1}`,
		`{"name":"a","phase":null,"value":[` + strings.Repeat("01,", BigField/3) + `1]}`,
		`{"name":"a","phase":null,"value":["` + big + "\x01" + `"]}`,
	}
	for i, l := range bad {
		if _, err := Parse(l); err == nil {
			t.Errorf("line %d was read", i)
		}
	}
	if l := mustParse(t, `{"name":"a","type":"t","sites":null,"phase":null,"value":"`+big+`"}`); !l.IsBig("value") {
		t.Error("a big string value is not big")
	}
}

// Declare diagnostics of one code count once, whatever their messages.
func TestDiffDeclareMessages(t *testing.T) {
	one := `{"name":"a","phase":"declare","diagnostics":[{"code":"bad-type","message":"x"}]}`
	two := `{"name":"a","phase":"declare","diagnostics":[{"code":"bad-type","message":"y"},{"code":"bad-type","message":"z"}]}`
	other := `{"name":"a","phase":"declare","diagnostics":[{"code":"bad-type","message":"y"},{"code":"name-clash","message":"z"}]}`
	if d := Diff(mustParse(t, one), mustParse(t, two)); d != "" {
		t.Errorf("one and two bad-type with other messages differ in %s", d)
	}
	if d := Diff(mustParse(t, one), mustParse(t, other)); d != "diagnostics.count" {
		t.Errorf("another code compared as %q", d)
	}
}
