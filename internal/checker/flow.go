package checker

import (
	"github.com/phaenonlang/phaenon/internal/ast"
	"github.com/phaenonlang/phaenon/internal/types"
)

// What PHP guarantees of a value passed on.
//
// A value a docblock refines keeps what PHP guarantees of it (native.go)
// wherever it is carried on: the way of a ternary or a `?:` it takes, the
// arm of a match, an element of an array literal and the offset of it
// read, a destructuring of it (`[$a, $b] = …`, list(), a foreach's), an
// assignment used as a value, a variable a closure captures, the call of a
// closure or an arrow function, a side of `??`. PHPStan computes the native type of each
// from the native types of its parts, with treatPhpDocTypesAsCertain off,
// and decides a comparison or a test of truthiness of it by that type:
// `$x = $c ? $p : 1` of an `@param positive-int $p` over `int $p` is an
// int to PHP, and `if ($x > 0)` after it decides nothing. A value made of
// parts PHP guarantees, count(), strlen(), literals, is certain as before,
// and decides the same test.
//
// The type PHP guarantees of an array literal (arrayLit: the literal's own
// shape with what PHP guarantees of each element a docblock refines, the
// keys resolved as its type resolves them), of `??` and of a closure's
// call is recorded when the expression is typed (flowNatives), from what
// phpType answers of its parts there, and phpType reads it back; that of a ternary, a match, a spread and an
// offset read is computed by phpType from the parts (native.go). A closure's call returns what
// PHP guarantees of the values it returns, an arrow function's of its
// body, within the type either declares (callNatives). A
// function or a method with no PHP return type guarantees nothing of what
// it returns, whatever its docblock says (guaranteedOf), and a comparison
// or a test asks for what PHP guarantees (nativeOr).

// noteFlow records what PHP guarantees of e, typed t, for phpType: nothing
// where it is t, or where no part of e is refined (native nil).
func (x *fnCtx) noteFlow(e ast.Expr, native, t types.Type) {
	delete(x.flowNatives, e)
	if native == nil || types.Equal(native, t) {
		return
	}
	if x.flowNatives == nil {
		x.flowNatives = map[ast.Expr]types.Type{}
	}
	x.flowNatives[e] = native
}

// flowOf is what noteFlow recorded of e; nil where e is certain as typed.
func (x *fnCtx) flowOf(e ast.Expr) types.Type {
	return x.flowNatives[e]
}

// noteCallNative records what PHP guarantees a call of the closure or the
// arrow function e returns, native, where it differs from ret, the return
// type the checker gives it: what PHP guarantees of the values it returns
// (of an arrow function's body), within the type it declares. PHPStan
// reads a closure's call by the return type it infers, a docblock's value
// returned included, which PHP does not bear out: the checker follows PHP.
func (x *fnCtx) noteCallNative(e ast.Expr, native, ret types.Type) {
	delete(x.callNatives, e)
	if native == nil || ret == nil || types.Equal(native, ret) {
		return
	}
	if x.callNatives == nil {
		x.callNatives = map[ast.Expr]types.Type{}
	}
	x.callNatives[e] = native
}

// calleeNative is what PHP guarantees a call of callee returns, where it
// is a closure or an arrow function written there, or a variable a
// closure literal was assigned; nil where it is the call's type.
func (x *fnCtx) calleeNative(callee ast.Expr, env *state) types.Type {
	switch c := unparen(callee).(type) {
	case *ast.Closure, *ast.ArrowFunc:
		return x.callNatives[c]
	case *ast.Variable:
		if info, ok := env.get(c.Name); ok {
			return info.callNative
		}
	}
	return nil
}
