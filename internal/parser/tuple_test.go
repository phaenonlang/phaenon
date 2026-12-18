package parser

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/phaenonlang/phaenon/internal/ast"
	"github.com/phaenonlang/phaenon/internal/lexer"
)

// typeTree writes a type as its structure: `tuple(…)` and `union(…)`,
// `group(…)` for a parenthesised intersection and `and(…)` for a bare one,
// `?T`, `Closure(…): R`, a name with its type arguments.
func typeTree(src []byte, t ast.TypeExpr) string {
	list := func(ts []ast.TypeExpr) string {
		var parts []string
		for _, m := range ts {
			parts = append(parts, typeTree(src, m))
		}
		return strings.Join(parts, ", ")
	}
	switch t := t.(type) {
	case *ast.NamedType:
		s := string(src[t.Name.S.Start:t.Name.S.End])
		if len(t.TypeArgs) > 0 {
			s += "<" + list(t.TypeArgs) + ">"
		}
		return s
	case *ast.NullableType:
		return "?" + typeTree(src, t.Type)
	case *ast.UnionType:
		return "union(" + list(t.Types) + ")"
	case *ast.IntersectionType:
		if t.Parenthesised {
			return "group(" + list(t.Types) + ")"
		}
		return "and(" + list(t.Types) + ")"
	case *ast.TupleType:
		return "tuple(" + list(t.Elems) + ")"
	case *ast.ClosureType:
		var params []ast.TypeExpr
		for _, p := range t.Params {
			params = append(params, p.Type)
		}
		s := "Closure(" + list(params) + ")"
		if t.Return != nil {
			s += ": " + typeTree(src, t.Return)
		}
		return s
	}
	return string(src[t.Span().Start:t.Span().End])
}

// paramType parses `function f(<typ> $x): void {}` and returns the source
// and the parameter's type.
func paramType(typ string, mode lexer.Mode) ([]byte, ast.TypeExpr, error) {
	src := "function f(" + typ + " $x): void {}\n"
	if mode == lexer.ModePHP {
		src = "<?php " + src
	}
	f, err := Parse([]byte(src), mode)
	if err != nil {
		return []byte(src), nil, err
	}
	fn := f.Stmts[len(f.Stmts)-1].(*ast.FunctionDecl)
	return []byte(src), fn.Params[0].Type, nil
}

// TestTupleFirstElement: a tuple's first element is any type, as its
// others are (design/collections.md §2.4). The parenthesis that opens it
// opens PHP's group (A&B) too, and the comma after the first element is
// what makes the tuple.
func TestTupleFirstElement(t *testing.T) {
	for typ, want := range map[string]string{
		"(int|string, string)":               "tuple(union(int, string), string)",
		"(A&B, string)":                      "tuple(and(A, B), string)",
		"(?int, string)":                     "tuple(?int, string)",
		"((A&B)|null, C)":                    "tuple(union(group(A, B), null), C)",
		"((A&B)|C, D)":                       "tuple(union(group(A, B), C), D)",
		"(list<int>, string)":                "tuple(list<int>, string)",
		"(Closure(int): string, int)":        "tuple(Closure(int): string, int)",
		"(Closure(): int|string, int)":       "tuple(Closure(): union(int, string), int)",
		"((int, string), int)":               "tuple(tuple(int, string), int)",
		"((int|string, string), (A&B, C))":   "tuple(tuple(union(int, string), string), tuple(and(A, B), C))",
		"(int, string|null)":                 "tuple(int, union(string, null))",
		"(int|string, string, A&B)":          "tuple(union(int, string), string, and(A, B))",
		"list<(int|string, string)>":         "list<tuple(union(int, string), string)>",
		"map<string, (A&B, C)>":              "map<string, tuple(and(A, B), C)>",
		"?(int|string, string)":              "?tuple(union(int, string), string)",
		"(int|string, string)|null":          "union(tuple(union(int, string), string), null)",
		"Closure((int|string, string)): int": "Closure(tuple(union(int, string), string)): int",
	} {
		src, got, err := paramType(typ, lexer.ModePhaenon)
		if err != nil {
			t.Errorf("%s: %v", typ, err)
			continue
		}
		if s := typeTree(src, got); s != want {
			t.Errorf("%s: %s, want %s", typ, s, want)
		}
		if s := string(src[got.Span().Start:got.Span().End]); s != typ {
			t.Errorf("%s: the type spans %q", typ, s)
		}
	}
}

// TestTupleElsewhere: the first element is any type wherever a type
// stands: a return, a property, a constant, a type argument of a call, a
// `type` declaration, a closure's parameter and return, a nullable tuple.
func TestTupleElsewhere(t *testing.T) {
	for _, src := range []string{
		"function f(): (int|string, string) { return [1, 'x']; }",
		"function f(): (A&B, string) => [new C(), 'x'];",
		"class K { private (int|string, string) $p = [1, 'x']; }",
		"class K { const (int|string, string) P = [1, 'x']; }",
		"class K { take(?(A&B, C) $x): void {} }",
		"class K { public function __construct(private (int|string, string) $p) {} }",
		"type Pair = (int|string, string);",
		"type Pairs = list<((A&B)|null, C)>;",
		"$f = fn ((int|string, string) $p): (A&B, C) => $p;",
		"$f = function ((int|string, string) $p): (A&B, C) { return $p; };",
		"$x = f<(int|string, string)>($y);",
		"$x = new Box<(A&B, C)>();",
		"interface I { m((int|string, string) ...$ps): void; }",
	} {
		if _, err := Parse([]byte(src+"\n"), lexer.ModePhaenon); err != nil {
			t.Errorf("%s: %v", src, err)
		}
	}
}

// TestParenthesisedTypes: a parenthesis without a comma after its first
// type is PHP's group, read as before tuples could begin with any type:
// PHP's DNF types mean what PHP means, and in Phaenon one type alone is a
// parenthesised type. In PHP mode no parenthesis makes a tuple.
func TestParenthesisedTypes(t *testing.T) {
	dnf := map[string]string{
		"(A&B)|null":     "union(group(A, B), null)",
		"(A&B)|C":        "union(group(A, B), C)",
		"A|(B&C)":        "union(A, group(B, C))",
		"(A&B)|(C&D)":    "union(group(A, B), group(C, D))",
		"(A&B&C)|D":      "union(group(A, B, C), D)",
		"(\\A&B\\C)|D":   `union(group(\A, B\C), D)`,
		"null|(A&B)":     "union(null, group(A, B))",
		"A&B":            "and(A, B)",
		"(A&B)":          "group(A, B)",
		"(A)":            "group(A)",
		"(A)|null":       "union(group(A), null)",
		"int|(A&B)|null": "union(int, group(A, B), null)",
	}
	for _, mode := range []lexer.Mode{lexer.ModePhaenon, lexer.ModePHP} {
		for typ, want := range dnf {
			src, got, err := paramType(typ, mode)
			if err != nil {
				t.Errorf("%s (mode %d): %v", typ, mode, err)
				continue
			}
			if s := typeTree(src, got); s != want {
				t.Errorf("%s (mode %d): %s, want %s", typ, mode, s, want)
			}
		}
	}
	// Phaenon's own groups, as they read before.
	for typ, want := range map[string]string{
		"(?A)":   "group(?A)",
		"(?A&B)": "group(?A, B)",
		"?(A&B)": "?group(A, B)",
	} {
		src, got, err := paramType(typ, lexer.ModePhaenon)
		if err != nil {
			t.Errorf("%s: %v", typ, err)
			continue
		}
		if s := typeTree(src, got); s != want {
			t.Errorf("%s: %s, want %s", typ, s, want)
		}
	}
	for _, typ := range []string{"(int, string)", "(int|string, string)", "(A&B, C)"} {
		if _, _, err := paramType(typ, lexer.ModePHP); err == nil {
			t.Errorf("%s: a tuple in PHP mode", typ)
		}
	}
}

// TestParenthesisedTypeErrors: what a group cannot hold is the error it
// was before, at the token a group's grammar stops at: a union inside it
// at its first `|`, a parenthesis inside it at that parenthesis. PHP
// refuses each of them too.
func TestParenthesisedTypeErrors(t *testing.T) {
	for _, c := range []struct{ typ, at, msg string }{
		{"(A|B)", "|", `unexpected token "|" (|), expecting ")"`},
		{"(A|B&C)", "|", `unexpected token "|" (|), expecting ")"`},
		{"(A&B|C)", "|", `unexpected token "|" (|), expecting ")"`},
		{"(?A|B)", "|", `unexpected token "|" (|), expecting ")"`},
		{"((A&B)|null)", "(A", `unexpected token "(" ((), expecting name`},
		{"((A&B))", "(A", `unexpected token "(" ((), expecting name`},
		{"((A&B)&C)", "(A", `unexpected token "(" ((), expecting name`},
		{"((A, B))", "(A", `unexpected token "(" ((), expecting name`},
		{"(A&(B))", "(B", `unexpected token "(" ((), expecting name`},
		{"(A, B", "$x", `unexpected token "$x" (T_VARIABLE), expecting ")"`},
		{"(A|, B)", ", B", `unexpected token "," (,), expecting name`},
	} {
		src, _, err := paramType(c.typ, lexer.ModePhaenon)
		var perr *Error
		if !errors.As(err, &perr) {
			t.Errorf("%s: %v, want a syntax error", c.typ, err)
			continue
		}
		at := strings.Index(string(src), "f(") + 2 + strings.Index(c.typ+" $x", c.at)
		if perr.Msg != c.msg || perr.Offset != at {
			t.Errorf("%s: %q at %d, want %q at %d", c.typ, perr.Msg, perr.Offset, c.msg, at)
		}
	}
}

// TestParseType: a type standing alone parses as a declaration reads it,
// to its end; a shape only as the right-hand side of a `type` declaration.
func TestParseType(t *testing.T) {
	for _, c := range []struct {
		src   string
		alias bool
		want  string // the tree, or the error's message
	}{
		{"(int|string, string)", false, "tuple(union(int, string), string)"},
		{"list<((A&B)|null, C)>", false, "list<tuple(union(group(A, B), null), C)>"},
		{"(A&B)|null", false, "union(group(A, B), null)"},
		{"Closure(int, string...): ?static", false, "Closure(int, string): ?static"},
		{"class<Foo>|null", false, "union(class<Foo>, null)"},
		{"?int|string", false, `unexpected token "|" (|) after the type`},
		{"A&B|null", false, `unexpected token "|" (|) after the type`},
		{"(A|B)", false, `unexpected token "|" (|), expecting ")"`},
		{"array{id: int}", true, "array{id: int}"},
		{"array{id: int}", false, misplacedShape},
	} {
		got, err := ParseType([]byte(c.src), c.alias)
		s := ""
		if err != nil {
			var perr *Error
			if errors.As(err, &perr) {
				s = perr.Msg
			} else {
				s = err.Error()
			}
		} else {
			s = typeTree([]byte(c.src), got)
		}
		if s != c.want {
			t.Errorf("%s (alias %v): %s, want %s", c.src, c.alias, s, c.want)
		}
	}
}

// A comparison with a parenthesis, `$x < (A | B)`, is first tried as type
// arguments, where the parenthesis reads as a group holding a union: the
// error that ends the try must cost the group's length, not the file's.
// With a search from the file's first token, 20,000 such lines took ten
// times as long as without the parenthesis; the time of four times the
// lines is held here to well under the square of four.
func TestGroupErrorCostsItsLength(t *testing.T) {
	if testing.Short() {
		t.Skip("times parses of 5,000 and 20,000 lines")
	}
	source := func(lines int) []byte {
		var b strings.Builder
		b.WriteString("function g(int $x): void {\n")
		for i := range lines {
			fmt.Fprintf(&b, "    if ($x < (E_ALL | E_STRICT)) { echo %d; }\n", i)
		}
		b.WriteString("}\n")
		return []byte(b.String())
	}
	fastest := func(src []byte) time.Duration {
		best := time.Duration(1<<63 - 1)
		for range 3 {
			began := time.Now()
			if _, err := Parse(src, lexer.ModePhaenon); err != nil {
				t.Fatal(err)
			}
			best = min(best, time.Since(began))
		}
		return best
	}
	small, large := fastest(source(5000)), fastest(source(20000))
	if large > 8*small {
		t.Errorf("4× the lines took %.1f× the time (%v, %v): the parse is not linear", float64(large)/float64(small), small, large)
	}
}
