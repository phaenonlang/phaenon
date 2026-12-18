package emit

import (
	"bytes"
	"strings"

	"github.com/phaenonlang/phaenon/internal/ast"
	"github.com/phaenonlang/phaenon/internal/token"
	"github.com/phaenonlang/phaenon/internal/types"
)

// An explicit type argument is erased: `new Box<string>(strtolower($s))`
// compiles to `new Box(strtolower($s))`, of which PHPStan infers a
// Box<lowercase-string> and refuses it where a Box<string> is expected,
// although the source said what it holds and the checker took it. Where
// PHPStan reads a docblock about the value, the emitter says the type the
// checker gave the expression (program.File.Explicit) in a @var: above an
// assignment to a plain variable that is a statement of its own, and above
// a `return`, the block an expression body becomes included
// (design/generics.md §3.4, roadmap D35). The tag is written whatever
// PHPStan would infer of the erased call: it does not depend on a model of
// PHPStan's inference, which the checker's is not (PHPStan infers a
// narrower type than the checker of many a function: strtoupper(),
// random_int(), range()), and a tag left out leaves code the checker took
// refused on the output. The cost is stated in testdata/certainty: the
// variable's type becomes one of PHPDoc, of which PHPStan, with
// treatPhpDocTypesAsCertain off, reports no test as always true or always
// false; the checker reports its own (P2305 to P2308, P2402), and the
// file names those that are PHPStan's alone.
//
// A @var is taken on its word, so a wrong one hides from PHPStan what it
// would have found. The rule is therefore a list of the places probed
// against PHPStan, and anything else gets nothing:
//
//   - the value is the `new` or the call itself (parentheses aside), not a
//     part of it: an array literal's entry, a branch of `?:`, `??` or
//     `match`, an argument, a chained call's receiver;
//   - the statement is `$v = …;` or `return …;`: no compound or reference
//     assignment, no list, property, static property or offset target, no
//     assignment inside an expression; an arrow function's body and a
//     constant's initialiser have no place for a tag;
//   - the statement starts its line in the output, and no docblock stands
//     above it, own-line comments between the two or not: the author's
//     own wins; nor does an ignore comment of PHPStan's or Phaenon's
//     above a `return` or on its lines, whose return.type the tag would
//     take away from it. The tag goes between the comments above the
//     statement and the statement, or above the comments where they hold
//     an ignore comment, which then still points at the statement;
//   - no partial application or first-class callable, whose closure the
//     8.5 lowering writes and PHPStan types itself;
//   - the statement is in no trait, where self, parent and static are
//     each using class's, which the checker's type of the trait is not;
//   - the checker vouches for the type (program.File.Explicit), and
//     PHPStan has a spelling for it that means the same in the output
//     (varTagType).
func (e *emitter) lowerExplicit(f *ast.File) {
	if e.opts.File == nil || len(e.opts.File.Explicit) == 0 {
		return
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.ExprStmt:
			// An expression body under void is an ExprStmt that starts at
			// its arrow: the block it becomes is written by exprBody.
			a, ok := s.Expr.(*ast.Assign)
			if !ok || a.S.Start != s.S.Start || a.Op != token.Kind('=') || a.ByRef {
				return true
			}
			v, ok := a.Target.(*ast.Variable)
			if !ok || v.Name == "this" {
				return true
			}
			if t := e.explicitType(a.Value); t != "" {
				if at := e.tagAt(s.S, false); at >= 0 {
					e.statementTag(at, "/** @var "+t+" $"+v.Name+" */")
				}
			}
		case *ast.Return:
			// An expression body's return starts at its arrow and has no
			// keyword in the source: exprBody writes its tag.
			if s.Expr == nil || !e.keywordAt(s.S.Start, token.T_RETURN) {
				return true
			}
			if t := e.explicitType(s.Expr); t != "" {
				if at := e.tagAt(s.S, true); at >= 0 {
					e.statementTag(at, "/** @var "+t+" */")
				}
			}
		}
		return true
	})
}

// noteTraits records the spans of the file's traits, before the layout of
// functions asks explicitType of their expression bodies.
func (e *emitter) noteTraits(f *ast.File) {
	ast.Inspect(f, func(n ast.Node) bool {
		if d, ok := n.(*ast.ClassDecl); ok && d.Kind == ast.KindTrait {
			e.traits = append(e.traits, d.S)
		}
		return true
	})
}

// explicitType is the @var type of a statement's value: the type the
// checker gave a `new` or a call written with explicit type arguments,
// spelled for PHPStan; "" for any other value, where the checker does not
// vouch for the type, and where PHPStan has no spelling of it.
func (e *emitter) explicitType(x ast.Expr) string {
	for {
		p, ok := x.(*ast.Paren)
		if !ok {
			break
		}
		x = p.Expr
	}
	var args *ast.ArgList
	switch c := x.(type) {
	case *ast.New:
		args = c.Args
	case *ast.Call:
		args = c.Args
	case *ast.MethodCall:
		args = c.Args
	case *ast.StaticCall:
		args = c.Args
	default:
		return ""
	}
	if args != nil && (args.FirstClassCallable || args.Partial()) {
		return ""
	}
	if e.opts.File == nil {
		return ""
	}
	for _, t := range e.traits {
		if t.Start <= x.Span().Start && x.Span().End <= t.End {
			// self, parent and static are each using class's, and a method
			// the trait calls may be overridden there: the checker's type
			// is the trait's alone.
			return ""
		}
	}
	t := e.opts.File.Explicit[x]
	if t == nil {
		return ""
	}
	return e.varTagType(t)
}

// varTagType spells t for a @var that PHPStan reads as the checker's type,
// or "" where it cannot: mixed, void or never as the whole type (the first
// says less than any inference, the others no value), and anything that
// holds a type the output does not spell as the checker means it: a type
// parameter, whose name the output may resolve to another or to none;
// static and $this, which a tag reads in the class it stands in; a
// conditional type; a benevolent union, which PHPStan would read as a
// strict one; an unresolved name; never and void; a class the program does
// not know, given other than one argument for each of its type parameters
// (a generic class without them, as `static` resolves to, is PHPStan's
// missingType.generics), or one a type cannot name: a trait, which is what
// `self` in a trait is to the checker and the class that uses it is to
// PHP, and an anonymous class, whose name is the checker's own; a generic
// class with a method of its own that declares a type parameter of the
// class's name again, whose parameter PHPStan cannot resolve once the
// class's is given; a text that holds `*/`. A class is written by its
// declared name, whatever case the source gave it, and iterable types with
// their value type, as PHPStan asks of a tag (PrintQualifiedValues).
func (e *emitter) varTagType(t types.Type) string {
	switch t.(type) {
	case types.Mixed, types.Void, types.Never:
		return ""
	}
	if e.opts.Program == nil {
		return ""
	}
	ok := true
	types.Walk(t, func(m types.Type) {
		switch m := m.(type) {
		case types.Param, types.Static, types.This, types.Conditional, types.Unknown, types.Never, types.Void:
			ok = false
		case types.Union:
			ok = ok && !m.Benevolent
		case types.Class:
			ok = ok && e.nameable(m.Name) && e.fullyApplied(m)
		case types.EnumCase:
			ok = ok && e.nameable(m.Class)
		}
	})
	if !ok {
		return ""
	}
	t = types.MapDeep(t, func(m types.Type) types.Type {
		switch m := m.(type) {
		case types.Class:
			m.Name = e.declaredName(m.Name)
			return m
		case types.EnumCase:
			m.Class = e.declaredName(m.Class)
			return m
		}
		return m
	})
	s := types.PrintQualifiedValues(t)
	if strings.Contains(s, "*/") {
		// A literal or a shape's key that holds the comment's end, which
		// would close the docblock: `spair<string>($s, '*/')`, whose B is
		// a type parameter under a scalar bound, which keeps the literal.
		return ""
	}
	return s
}

// nameable reports a class, interface or enum of the program that a type
// in the output names as the checker means it: no trait, no anonymous
// class, and none with a method, its own or inherited, that declares a
// type parameter of its own named as one of the class's.
func (e *emitter) nameable(name string) bool {
	cl := e.opts.Program.Class(name)
	if cl == nil || cl.Anonymous || cl.Kind == ast.KindTrait {
		return false
	}
	cl = cl.Signature()
	for _, m := range cl.MethodTable() {
		for _, mp := range m.TypeParams {
			for _, cp := range cl.TypeParams {
				if mp.Name == cp.Name {
					return false
				}
			}
		}
	}
	return true
}

// declaredName is the name a class was declared with, which the source
// may have written in another case: PHPStan's class.nameCase.
func (e *emitter) declaredName(name string) string {
	if cl := e.opts.Program.Class(name); cl != nil && strings.EqualFold(strings.TrimPrefix(cl.Name, `\`), strings.TrimPrefix(name, `\`)) {
		return strings.TrimPrefix(cl.Name, `\`)
	}
	return name
}

// fullyApplied reports a class type that names a class of the program by
// its own name, with as many type arguments as the class has parameters.
func (e *emitter) fullyApplied(c types.Class) bool {
	cl := e.opts.Program.Class(c.Name)
	return cl != nil && len(cl.Signature().TypeParams) == len(c.Args) && strings.EqualFold(strings.TrimPrefix(cl.Name, `\`), strings.TrimPrefix(c.Name, `\`))
}

// tagAt is the offset a tag of the statement s is written at, or -1
// where none may stand. The statement starts its line in the output (in
// the source, or as the first statement of a one-line body the layout
// moves to a line of its own), no docblock stands before it, which
// PHPStan would read as the statement's, and no other edit has taken the
// text there. An ignore comment, `@phpstan-ignore` and its -line and
// -next-line forms or Phaenon's `@phaenon-ignore`, is the author's word
// on the line below it, and the tag does not come between them: above an
// assignment the tag goes above the run of comments on the lines just
// above the statement, where PHPStan reads both (the tag changes no
// finding of the assignment's own line); a `return` with such a comment
// above it or on its lines gets none, since the tag would take away the
// return.type the comment may be there for, and PHPStan would report the
// comment as unmatched. ret says the statement is a `return`.
func (e *emitter) tagAt(s ast.Span, ret bool) int {
	off := s.Start
	moved := false
	for _, l := range e.exprLines {
		moved = moved || l.Start == off
	}
	if !e.startsLine(off) && !moved {
		return -1
	}
	toks := e.tokens()
	first := e.tokenAt(off)
	// run is the start of the comments on the lines just above the
	// statement, each on a line of its own, with no blank line among
	// them; off where there are none.
	run, pos := off, off
	for i := first - 1; i >= 0; i-- {
		t := toks[i]
		if t.Kind == token.T_WHITESPACE {
			nl := bytes.Count(e.src[t.Start:t.End], []byte("\n"))
			if i > 0 && bytes.HasSuffix(e.src[toks[i-1].Start:toks[i-1].End], []byte("\n")) {
				nl++ // a `//` comment ends with its line break
			}
			if t.End != pos || nl > 1 {
				break
			}
			pos = t.Start
			continue
		}
		if t.Kind != token.T_COMMENT || !e.startsLine(t.Start) {
			break
		}
		run, pos = t.Start, t.Start
	}
	ignored := false
	for i := first - 1; i >= 0 && toks[i].Kind.IsTrivia(); i-- {
		t := toks[i]
		switch {
		case t.Kind == token.T_DOC_COMMENT:
			return -1
		case t.Kind == token.T_COMMENT && ignoreComment(e.src[t.Start:t.End]):
			if ret || t.Start < run {
				return -1
			}
			ignored = true
		}
	}
	if ret && e.ignoredOnLines(off, s.End) {
		return -1
	}
	at := off
	if ignored {
		at = run
	}
	if e.editedWithin(ast.Span{Start: at, End: at + 1}) || e.editedWithin(ast.Span{Start: off, End: off + 1}) {
		return -1
	}
	return at
}

// ignoredOnLines reports an ignore comment (ignoreComment) from off to
// the end of the line that holds end: inside a statement, or after it.
func (e *emitter) ignoredOnLines(off, end int) bool {
	if n := bytes.IndexByte(e.src[end:], '\n'); n >= 0 {
		end += n
	} else {
		end = len(e.src)
	}
	toks := e.tokens()
	for i := e.tokenAt(off); i < len(toks) && toks[i].Start < end; i++ {
		if toks[i].Kind == token.T_COMMENT && ignoreComment(e.src[toks[i].Start:toks[i].End]) {
			return true
		}
	}
	return false
}

// ignoreComment reports a comment that silences findings of a line:
// PHPStan's `@phpstan-ignore`, `@phpstan-ignore-line` and
// `@phpstan-ignore-next-line`, and Phaenon's `@phaenon-ignore` forms.
func ignoreComment(text []byte) bool {
	return bytes.Contains(text, []byte("@phpstan-ignore")) || bytes.Contains(text, []byte("@phaenon-ignore"))
}

// statementTag writes a one-line docblock on a line of its own above the
// statement at off, at the statement's indentation in the output.
func (e *emitter) statementTag(off int, tag string) {
	e.insertFree(off, tag+"\n"+e.outIndent(off))
}

// keywordAt reports whether the token at off is of kind k.
func (e *emitter) keywordAt(off int, k token.Kind) bool {
	toks := e.tokens()
	i := e.tokenAt(off)
	return i < len(toks) && toks[i].Start == off && toks[i].Kind == k
}
