package diff

import (
	"strings"
	"testing"
)

const patch = `@@ -1,4 +1,5 @@ package main
 import "fmt"
-func old() {}
+func a() {}
+func b() {}
 func c() {}
 func d() {}
@@ -20,2 +21,2 @@ func e()
-	x := 1
+	x := 2
 	return x
\ No newline at end of file`

func TestParseNumbersLines(t *testing.T) {
	p, err := Parse(patch)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Hunks) != 2 {
		t.Fatalf("want 2 hunks, got %d", len(p.Hunks))
	}
	h := p.Hunks[0]
	if h.Header != "package main" || h.NewStart != 1 || h.NewLines != 5 {
		t.Errorf("unexpected header %+v", h)
	}
	want := []Line{
		{Context, 1, 1, `import "fmt"`},
		{Removed, 2, 0, "func old() {}"},
		{Added, 0, 2, "func a() {}"},
		{Added, 0, 3, "func b() {}"},
		{Context, 3, 4, "func c() {}"},
		{Context, 4, 5, "func d() {}"},
	}
	for i, l := range h.Lines {
		if l != want[i] {
			t.Errorf("line %d: got %+v, want %+v", i, l, want[i])
		}
	}
	if got := p.Hunks[1].Lines[1]; got.NewNo != 21 || got.Kind != Added {
		t.Errorf("unexpected second hunk line %+v", got)
	}
}

func TestCommentable(t *testing.T) {
	p, err := Parse(patch)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		side       Side
		start, end int
		want       bool
	}{
		{Right, 2, 2, true},
		{Right, 2, 5, true},   // same hunk
		{Right, 1, 1, true},   // context line
		{Right, 5, 21, false}, // spans two hunks
		{Right, 10, 10, false},
		{Left, 2, 2, true},
		{Left, 20, 20, true},
		{Right, 3, 2, false},
		{Right, 0, 1, false},
	}
	for _, tt := range tests {
		if got := p.Commentable(tt.side, tt.start, tt.end); got != tt.want {
			t.Errorf("%s %d-%d: got %v, want %v", tt.side, tt.start, tt.end, got, tt.want)
		}
	}
	if text, ok := p.LineText(Right, 3); !ok || text != "func b() {}" {
		t.Errorf("got %q, %v", text, ok)
	}
}

func TestAnnotate(t *testing.T) {
	p, err := Parse(patch)
	if err != nil {
		t.Fatal(err)
	}
	got := p.Annotate()
	for _, want := range []string{"  R1 | import", "- L2 | func old", "+ R3 | func b", "@@ -20,2 +21,2 @@ func e()", "+ R21 | \tx := 2"} {
		if !strings.Contains(got, want) {
			t.Errorf("annotation lacks %q:\n%s", want, got)
		}
	}
}

func TestParseRejectsGarbage(t *testing.T) {
	if _, err := Parse("not a diff"); err == nil {
		t.Error("content before a hunk header must be refused")
	}
	if p, err := Parse(""); err != nil || len(p.Hunks) != 0 {
		t.Errorf("an empty patch should parse to nothing, got %v %v", p, err)
	}
}
