package checker

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/phaenonlang/phaenon/internal/lexer"
)

// unnamedWrites are statements that may write a variable without naming
// it (writesUnnamed), each with a variable read after the construct in
// the same statement: the walk once let such a variable undo what it had
// found. $GLOBALS reaches the file's top level alone, but the walk takes
// it anywhere.
var unnamedWrites = []struct{ name, doc, params, stmt string }{
	{"include", "", "string $p, int $d", "$r = (include $p) ?: $d;"},
	{"eval", "", "string $p, int $d", "$r = eval($p) ?: $d;"},
	{"extract", "/** @param array<string, mixed> $p */\n", "array $p, int $d", "$r = extract($p) ?: $d;"},
	{"variableVariable", "", "string $p, int $d", "$r = $$p ?: $d;"},
	{"globals", "", "string $p, int $d", "$GLOBALS[$p] = $d;"},
}

// checkWants checks src and holds each code its `// want <code>` comments
// name to the lines they are on: the code is reported there and on no
// other line.
func checkWants(t *testing.T, src string, opts Options) {
	t.Helper()
	want := map[string][]int{}
	for i, line := range strings.Split(src, "\n") {
		if _, code, ok := strings.Cut(line, "// want "); ok {
			want[strings.TrimSpace(code)] = append(want[strings.TrimSpace(code)], i+1)
		}
	}
	p := newProgram(t)
	if _, err := p.AddFile("unnamed.phn", []byte(src), lexer.ModePhaenon, true); err != nil {
		t.Fatal(err)
	}
	got := map[string][]int{}
	for _, d := range New(p, opts).Check() {
		if _, ok := want[d.Code]; ok {
			got[d.Code] = append(got[d.Code], d.Line)
		}
	}
	for code, lines := range want {
		slices.Sort(got[code])
		if !slices.Equal(got[code], lines) {
			t.Errorf("%s on lines %v, want %v", code, got[code], lines)
		}
	}
}

// TestFinallyWritesUnnamed: after a finally block that may write a
// variable without naming it, the variables take what the block left, so
// the null $v may hold again is reported; a block that names nothing of it
// keeps what the try body found.
func TestFinallyWritesUnnamed(t *testing.T) {
	var b strings.Builder
	b.WriteString("function fetch(int $m): ?string\n{\n    return $m > 0 ? 'text' : null;\n}\n\nfunction cleanup(): void\n{\n}\n")
	body := func(name, doc, params, stmt, want string) {
		fmt.Fprintf(&b, "\n%sfunction finally%s(%s): string\n{\n    $v = fetch(1);\n    try {\n        if ($v === null) {\n            return '';\n        }\n    } finally {\n        %s\n    }\n\n    return strtoupper($v);%s\n}\n", doc, name, params, stmt, want)
	}
	body("Alone", "", "", "cleanup();", "")
	for _, w := range unnamedWrites {
		body(strings.ToUpper(w.name[:1])+w.name[1:], w.doc, w.params, w.stmt, " // want P2103")
	}
	checkWants(t, b.String(), Options{})
}

// TestUntouchedWritesUnnamed: a body that may write a variable without
// naming it proves no parameter untouched (untouched.go), so the finding
// on `$i ** -1` is no extra check there and stands with the extra checks
// off; in a body without one it is an extra check, and goes.
func TestUntouchedWritesUnnamed(t *testing.T) {
	var b strings.Builder
	b.WriteString("function takesInt(int $x): void\n{\n}\n")
	body := func(name, doc, params, stmt, want string) {
		fmt.Fprintf(&b, "\n%sfunction untouched%s(int $i%s): void\n{\n    %s\n    takesInt($i ** -1);%s\n}\n", doc, name, params, stmt, want)
	}
	body("Alone", "", "", "takesInt(0);", "")
	for _, w := range unnamedWrites {
		body(strings.ToUpper(w.name[:1])+w.name[1:], w.doc, ", "+w.params, w.stmt, " // want P2103")
	}
	checkWants(t, b.String(), Options{NoExtraChecks: true})
}

// TestClosureWritesUnnamed: in a body that may write a variable without
// naming it, a closure's by-reference use of itself is not taken for the
// closure (closureHoldsItself), and its call inside is "null is not
// callable" as before; in a body without one the use holds the closure.
func TestClosureWritesUnnamed(t *testing.T) {
	var b strings.Builder
	body := func(name, doc, params, stmt, want string) {
		fmt.Fprintf(&b, "\n%sfunction closure%s(%s): int\n{\n    %s\n    $f = function (int $k) use (&$f): int {\n        return $k <= 0 ? 0 : 1 + $f($k - 1);%s\n    };\n\n    return $f(3);\n}\n", doc, name, params, stmt, want)
	}
	body("Alone", "", "", "$r = 0;", "")
	for _, w := range unnamedWrites {
		body(strings.ToUpper(w.name[:1])+w.name[1:], w.doc, w.params, w.stmt, " // want P2109")
	}
	checkWants(t, b.String(), Options{})
}
