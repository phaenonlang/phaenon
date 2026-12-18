package checker

import (
	"math"
	"strings"

	"github.com/phaenonlang/phaenon/internal/program"
	"github.com/phaenonlang/phaenon/internal/types"
)

// This file holds how a type argument the checker infers is generalised:
// as PHPStan generalises it (TemplateTypeHelper::
// generalizeInferredTemplateType, PHPStan 2.3.4), which is the model of
// PHPStan's inference the checker keeps (roadmap D35, checker.md §9). The
// rule is read from probes of PHPStan, not from its documentation:
//
//   - a type parameter declared covariant keeps what was inferred;
//   - under a bound written `array-key`, a scalar is generalised, a
//     refinement too: `new KBox(strtolower($s))` is a `KBox<string>`;
//   - otherwise a constant value is generalised, unless the bound is
//     scalar: `new Box('abc')` is a `Box<string>`, `new SBox('abc')`
//     under `SBox<T of string>` an `SBox<'abc'>`. A bound written
//     `int|string` is scalar, and is not `array-key`.
//
// It is applied at a `new`, to every type parameter of the class, and at a
// call of a generic function or method, to each of the callee's own type
// parameters the arguments decided, where the return type holds it in a
// type argument of a generic class: `wrap('abc')` is a `Box<string>`, and
// `id('abc')` stays `'abc'`.

// generaliseInferred is the type argument PHPStan makes of t, inferred
// for tp. bound is tp's bound as PHPStan reads it at the place: the
// declared one at a `new`, with the receiver's type arguments in it at a
// call of a method. A finite range of integers is a union of literals to
// the lattice as well (`1|2` is `int<1, 2>`), which PHPStan generalises
// and a range it keeps; rangesAsLiterals says which the place takes it
// for, the reading it had before the rule (generalised at a `new`, kept
// at a call), since the two cannot be told apart.
func generaliseInferred(t types.Type, tp *program.TypeParam, bound types.Type, rangesAsLiterals bool, h types.Hierarchy) types.Type {
	if t == nil || tp.Variance == types.Covariant {
		return t
	}
	arrayKey := strings.EqualFold(strings.TrimSpace(tp.BoundText), "array-key")
	switch {
	case arrayKey && scalarArgument(t):
		return generaliseAll(t, h)
	case constantArgument(t, rangesAsLiterals) && (arrayKey || !scalarBound(bound)):
		return generaliseAll(t, h)
	}
	return t
}

// constantArgument is PHPStan's isConstantValue()->yes(): a literal, null, a
// sealed shape whatever its values, a union of such, and an intersection
// with one among its members (`T&5`, what `$a === 5` leaves of a `T`).
// An enum case is none, nor is a general array, whatever it holds.
func constantArgument(t types.Type, rangesAsLiterals bool) bool {
	switch v := t.(type) {
	case types.StringLit, types.FloatLit, types.BoolLit, types.Null:
		return true
	case types.Int:
		if v.Lo == v.Hi {
			return true
		}
		return rangesAsLiterals && v.Lo != math.MinInt64 && v.Hi != math.MaxInt64
	case types.Shape:
		return !v.Unsealed
	case types.Union:
		for _, m := range v.Types {
			if !constantArgument(m, rangesAsLiterals) {
				return false
			}
		}
		return true
	case types.Intersection:
		for _, m := range v.Types {
			if constantArgument(m, rangesAsLiterals) {
				return true
			}
		}
	}
	return false
}

// scalarArgument is PHPStan's isScalar()->yes() of a value: a string of any
// kind, an int, a float, a bool, a union of them, an intersection with one
// of them, a type parameter whose bound is one.
func scalarArgument(t types.Type) bool {
	switch v := t.(type) {
	case types.String, types.StringLit, types.ClassString, types.Int, types.Float, types.FloatLit, types.Bool, types.BoolLit, types.Bytes:
		return true
	case types.Union:
		for _, m := range v.Types {
			if !scalarArgument(m) {
				return false
			}
		}
		return true
	case types.Intersection:
		for _, m := range v.Types {
			if scalarArgument(m) {
				return true
			}
		}
	case types.Param:
		return v.Bound != nil && scalarArgument(v.Bound)
	}
	return false
}

// scalarBound is whether PHPStan takes a type parameter with this bound
// for a scalar one. PHPStan makes a template type of the bound by its
// kind (TemplateTypeFactory), and a bound it has no template type for, a
// class-string or a float literal, becomes mixed: no scalar.
func scalarBound(b types.Type) bool {
	switch v := b.(type) {
	case nil:
		return false
	case types.ClassString, types.FloatLit:
		return false
	case types.Param:
		return scalarBound(v.Bound)
	}
	return scalarArgument(b)
}

// generaliseAll is PHPStan's generalize() at the precision of a type
// argument: a literal is its kind, a refinement of a string or a range of
// integers the plain type, an enum case its enum; a shape keeps its keys
// and generalises its values, as an array its key and value, a generic
// class its type arguments, an object shape its properties and a callable
// its parameters and return type, all the way down. A class-string and a
// callable-string stay as they are.
func generaliseAll(t types.Type, h types.Hierarchy) types.Type {
	switch v := t.(type) {
	case types.StringLit:
		return types.TString
	case types.String:
		if v.Callable {
			return v
		}
		return types.TString
	case types.Int:
		return types.TInt
	case types.FloatLit:
		return types.TFloat
	case types.BoolLit:
		return types.TBool
	case types.EnumCase:
		return types.Class{Name: v.Class}
	case types.Union:
		ms := make([]types.Type, len(v.Types))
		for i, m := range v.Types {
			ms[i] = generaliseAll(m, h)
		}
		w := types.MakeUnion(ms...)
		if types.Equal(w, types.MakeUnion(v.Types...)) {
			return t // a benevolent union that nothing changed stays one
		}
		return w
	case types.Intersection:
		ms := make([]types.Type, len(v.Types))
		for i, m := range v.Types {
			ms[i] = generaliseAll(m, h)
		}
		return meetGeneralised(ms, h)
	case types.Shape:
		entries := make([]types.ShapeEntry, len(v.Entries))
		for i, e := range v.Entries {
			e.Type = generaliseAll(e.Type, h)
			entries[i] = e
		}
		v.Entries = entries
		return v
	case types.Array:
		v.Key, v.Value = generaliseAll(v.Key, h), generaliseAll(v.Value, h)
		return v
	case types.Iterable:
		v.Key, v.Value = generaliseAll(v.Key, h), generaliseAll(v.Value, h)
		return v
	case types.Class:
		if len(v.Args) == 0 {
			return v
		}
		args := make([]types.Type, len(v.Args))
		for i, a := range v.Args {
			args[i] = generaliseAll(a, h)
		}
		v.Args = args
		return v
	case types.Callable:
		if v.Return != nil {
			v.Return = generaliseAll(v.Return, h)
		}
		if len(v.Params) > 0 {
			params := make([]types.CallableParam, len(v.Params))
			for i, p := range v.Params {
				p.Type = generaliseAll(p.Type, h)
				params[i] = p
			}
			v.Params = params
		}
		return v
	case types.ObjectShape:
		entries := make([]types.ShapeEntry, len(v.Entries))
		for i, e := range v.Entries {
			e.Type = generaliseAll(e.Type, h)
			entries[i] = e
		}
		v.Entries = entries
		return v
	}
	return t
}

// meetGeneralised is the intersection of members once generalised, where a
// type parameter absorbs the kind its bound already is: `5&T` under
// `T of int` is `int&T`, which is `T`, as PHPStan's TypeCombinator has it,
// and under a `T` without a bound `int&T`.
func meetGeneralised(ms []types.Type, h types.Hierarchy) types.Type {
	r := types.MakeIntersection(ms...)
	in, ok := r.(types.Intersection)
	if !ok {
		return r
	}
	var keep []types.Type
	for _, m := range in.Types {
		absorbed := false
		if _, isParam := m.(types.Param); !isParam {
			for _, o := range in.Types {
				if p, ok := o.(types.Param); ok && p.Bound != nil && types.IsSubtype(p.Bound, m, h) {
					absorbed = true
					break
				}
			}
		}
		if !absorbed {
			keep = append(keep, m)
		}
	}
	if len(keep) == 1 {
		return keep[0]
	}
	return types.Intersection{Types: keep}
}

// generaliseInObjects substitutes gen for the type parameters it names
// wherever they stand in a type argument of a generic class within t, and
// nowhere else: PHPStan generalises the type inferred for a function's
// type parameter there only (ResolvedFunctionVariantWithOriginal), so that
// `array{Box<T>, T}` given `'abc'` is `array{Box<string>, 'abc'}`.
func generaliseInObjects(t types.Type, gen map[string]types.Type) types.Type {
	if len(gen) == 0 {
		return t
	}
	return types.MapDeep(t, func(m types.Type) types.Type {
		c, ok := m.(types.Class)
		if !ok || len(c.Args) == 0 {
			return m
		}
		args := make([]types.Type, len(c.Args))
		for i, a := range c.Args {
			args[i] = types.Substitute(a, gen)
		}
		c.Args = args
		return c
	})
}
