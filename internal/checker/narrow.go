package checker

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/phaenonlang/phaenon/internal/ast"
	"github.com/phaenonlang/phaenon/internal/program"
	"github.com/phaenonlang/phaenon/internal/token"
	"github.com/phaenonlang/phaenon/internal/types"
	"github.com/phaenonlang/phaenon/stdlib"
)

// cond evaluates a condition and returns the environments in force when
// it is true and when it is false. env itself is left as the state after
// evaluating the condition's side effects (assignments). Where the test
// itself was reported as always true or always false, the variables and
// paths it narrowed to never in a branch are silenced there
// (state.silenced): a test it is made of, or a closure in it, reported
// so, marks nothing of its own.
func (x *fnCtx) cond(e ast.Expr, env *state) (then, els *state) {
	before := x.decided
	then, els = x.condOf(e, env)
	if x.decided > before && then != nil && els != nil && x.c.decidedAt(e.Span()) {
		then.silence(neverOnlyIn(then, els))
		els.silence(neverOnlyIn(els, then))
	}
	return then, els
}

// neverOnlyIn lists the variables ("$item") and paths a holds as never
// where b holds a value of them.
func neverOnlyIn(a, b *state) []string {
	var keys []string
	for k, va := range a.vars {
		if vb, ok := b.vars[k]; ok && isNeverType(va.t) && !isNeverType(vb.t) {
			keys = append(keys, "$"+k)
		}
	}
	for k, ta := range a.paths {
		if tb, ok := b.paths[k]; ok && isNeverType(ta) && !isNeverType(tb) {
			keys = append(keys, k)
		}
	}
	return keys
}

func (x *fnCtx) condOf(e ast.Expr, env *state) (then, els *state) {
	last := x.lastCond
	switch e := e.(type) {
	case *ast.Paren:
		return x.cond(e.Expr, env)
	case *ast.Unary:
		if e.Op == token.Kind('!') {
			x.lastCond = -last
			t, f := x.cond(e.Expr, env)
			x.lastCond = last
			x.condValueType = types.TBool
			return f, t
		}
	}
	// What the whole condition holds is the last condition; its parts
	// are not.
	x.lastCond = 0
	defer func() { x.lastCond = last }()
	switch e := e.(type) {
	case *ast.Binary:
		switch e.Op {
		case token.T_BOOLEAN_AND, token.T_LOGICAL_AND:
			t1, f1 := x.cond(e.Left, env)
			// The right operand runs only where the left holds, a version
			// guard's included (guards.go).
			positive, _ := x.guardOf(e.Left)
			pop := x.c.pushGuard(positive)
			t2, f2 := x.cond(e.Right, t1)
			pop()
			*env = *join(t2, join(f1, f2))
			x.condValueType = types.TBool
			return t2, join(f1, f2)
		case token.T_BOOLEAN_OR, token.T_LOGICAL_OR:
			t1, f1 := x.cond(e.Left, env)
			_, negative := x.guardOf(e.Left)
			pop := x.c.pushGuard(negative)
			t2, f2 := x.cond(e.Right, f1)
			pop()
			*env = *join(join(t1, t2), f2)
			x.condValueType = types.TBool
			return join(t1, t2), f2
		case token.T_LOGICAL_XOR:
			t1, f1 := x.cond(e.Left, env)
			both := join(t1, f1)
			t2, f2 := x.cond(e.Right, both)
			*env = *join(t2, f2)
			x.condValueType = types.TBool
			return join(t2, f2), join(t2, f2)
		case token.T_IS_IDENTICAL, token.T_IS_NOT_IDENTICAL, token.T_IS_EQUAL, token.T_IS_NOT_EQUAL:
			if then, els, ok := x.predicateCompared(e, env); ok {
				return then, els
			}
			return x.comparison(e, env)
		case token.Kind('>'), token.Kind('<'), token.T_IS_GREATER_OR_EQUAL, token.T_IS_SMALLER_OR_EQUAL:
			return x.ordering(e, env)
		}
	case *ast.Instanceof:
		return x.instanceofCond(e, env)
	case *ast.IsExpr:
		return x.isCond(e, env)
	case *ast.Isset:
		then = env.clone()
		for _, v := range e.Vars {
			x.idleNullsafe(v, env, "isset()", "in isset()")
			t := x.exprQuiet(v, env)
			x.narrowPathWith(then, v, t, types.StripNull, true)
			x.excluded(then, v, types.TNull)
			x.issetChain(then, v)
		}
		x.condValueType = types.TBool
		els = env.clone()
		if len(e.Vars) == 1 {
			t := x.exprQuiet(e.Vars[0], env)
			if _, isVar := e.Vars[0].(*ast.Variable); isVar && !x.maybeUndefined(e.Vars[0], env) {
				x.narrowPathWith(els, e.Vars[0], t, func(m types.Type) types.Type { return types.Intersect(m, types.TNull, x.p()) }, false)
			}
		}
		return then, els
	case *ast.Empty:
		x.idleNullsafe(e.Expr, env, "empty()", "in empty()")
		t := x.exprQuiet(e.Expr, env)
		then, els = env.clone(), env.clone()
		// empty() is a test of truthiness of a value that may be unset.
		x.narrowPathWith(then, e.Expr, t, types.Falsy, false)
		x.narrowPathWith(els, e.Expr, t, types.Truthy, true)
		x.markFound(then, e.Expr, -1)
		x.markFound(els, e.Expr, 1)
		x.excluded(els, e.Expr, falsyValues)
		x.issetChain(els, e.Expr)
		x.condValueType = types.TBool
		return then, els
	case *ast.Call:
		if then, els, ok := x.predicateCall(e, env); ok {
			return then, els
		}
	case *ast.MethodCall:
		if then, els, ok := x.methodAssert(e, env); ok {
			return then, els
		}
	case *ast.StaticCall:
		// Foo::isDocument($x) with @phpstan-assert-if-true tags.
		if ce, ok := x.calleeOf(e, env); ok && len(ce.asserts) > 0 {
			x.staticCall(e, env, nil)
			then, els = x.applyAsserts(ce, env)
			x.condValueType = types.TBool
			return then, els
		}
	case *ast.Assign:
		// if ($x = expr): the assigned value's truthiness narrows $x.
		x.truthyAssign = e
		t := x.assign(e, env)
		x.truthyAssign = nil
		x.condValueType = t
		then, els = env.clone(), env.clone()
		if e.Op == token.Kind('=') {
			x.narrowPathWith(then, e.Target, t, types.Truthy, true)
			x.narrowPathWith(els, e.Target, t, types.Falsy, false)
		}
		return then, els
	}
	t := x.expr(e, env, nil)
	x.condValueType = t
	then, els = env.clone(), env.clone()
	// The test narrows PHP's type of a variable a docblock refines too, as
	// PHPStan narrows the native type: under `@param positive-int $a`,
	// `if ($a) { if ($a) … }` decides the inner test.
	if native := x.nativeVar(e, env); native != nil {
		x.narrowPathNative(then, e, types.Truthy(t), types.Truthy(native), true)
		x.narrowPathNative(els, e, types.Falsy(t), types.Falsy(native), false)
	} else {
		x.narrowPath(then, e, types.Truthy(t), true)
		x.narrowPath(els, e, types.Falsy(t), false)
	}
	// What the test found holds on each way until the value changes, as
	// PHPStan's native mixed~falsy holds it, which no type here spells:
	// under `/** @var list<string> $errors */`, `if ($errors) { if
	// ($errors) … }` decides the inner test.
	x.markFound(then, e, 1)
	x.markFound(els, e, -1)
	x.excluded(then, e, falsyValues)
	if c, ok := pregMatchCall(e); ok {
		x.pregNarrow(c, then)
	}
	// The outcome is fixed where the type PHP guarantees fixes it, as
	// PHPStan decides a condition by the native type with
	// treatPhpDocTypesAsCertain off: `@param int<1, max> $a` over `int $a`
	// leaves `if ($a)` open, a PHP caller may pass 0, while an object, a
	// literal array or a value narrowed by a native test decides it.
	decided := x.nativeOr(e, t, env)
	verdict := truthOf(decided)
	if found := x.foundBefore(e, env); found != 0 && !isNeverType(t) {
		decided, verdict = t, found
	}
	if !lastAlwaysTrue(verdict, last) {
		x.alwaysCheck(e, decided, verdict)
	}
	// A fixed outcome makes the other branch unreachable (so `true ? 1 : 'a'` is 1).
	switch verdict {
	case -1:
		then.dead = true
	case 1:
		els.dead = true
	}
	return then, els
}

// truthOf is the outcome a test of truthiness of a value of type t has:
// 1 always true, -1 always false, 0 either.
func truthOf(t types.Type) int {
	if types.IsMixed(t) {
		return 0
	}
	if _, ok := t.(types.Never); ok {
		return 0
	}
	if _, ok := types.Truthy(t).(types.Never); ok {
		return -1
	}
	if _, ok := types.Falsy(t).(types.Never); ok {
		return 1
	}
	return 0
}

// lastAlwaysTrue reports the last condition of a chain (last, lastCond's
// value) that is always true, verdict its test of truthiness (truthOf),
// under a `!` for -1.
func lastAlwaysTrue(verdict, last int) bool {
	return last != 0 && verdict != 0 && verdict == last
}

// alwaysCheck reports conditions whose outcome is fixed, verdict as
// truthOf gives it for t, the type PHP guarantees, or as an earlier test
// of the same value found it.
func (x *fnCtx) alwaysCheck(e ast.Expr, t types.Type, verdict int) {
	if x.loopCond {
		switch e.(type) {
		case *ast.ConstFetch, *ast.Name, *ast.IntLit, *ast.StringLit, *ast.FloatLit:
			return // `while (true)` is idiomatic
		}
	}
	switch verdict {
	case -1:
		x.report(e.Span(), P2402, "condition is always false (%s)", x.typeName(t))
	case 1:
		x.report(e.Span(), P2402, "condition is always true (%s)", x.typeName(t))
	}
}

// falsyValues are PHP's falsy values, which a test of truthiness rules out.
var falsyValues = types.MakeUnion(types.TNull, types.TFalse, types.IntLit(0), types.FloatLit{V: 0},
	types.StringLit{V: ""}, types.StringLit{V: "0"}, types.Shape{})

// excluded tells the conditions remembered with a variable, e, that the
// branch being narrowed ruled every value of values out of it, which the
// variable's type cannot show when it is mixed (state.applyExclusion).
func (x *fnCtx) excluded(env *state, e ast.Expr, values types.Type) {
	for {
		p, ok := e.(*ast.Paren)
		if !ok {
			break
		}
		e = p.Expr
	}
	if v, ok := e.(*ast.Variable); ok && v.Name != "this" {
		env.applyExclusion(v.Name, values, x.p())
	}
}

// memberProof is the path under which a method_exists() or
// property_exists() that held is remembered for a receiver; the `::`
// makes an assignment to the receiver drop it, and no call does.
func memberProof(receiver string, method bool, name string) string {
	if method {
		return receiver + "::#method " + strings.ToLower(name)
	}
	return receiver + "::#property " + name
}

// provenMember reports whether method_exists() or property_exists() proved
// a member of the receiver expression.
func provenMember(env *state, receiver ast.Expr, method bool, name string) bool {
	base, ok := pathKey(receiver)
	if !ok {
		return false
	}
	_, proven := env.getPath(memberProof(base, method, name))
	return proven
}

// narrowPath sets the narrowed type of a path expression in env; define
// marks a variable as certainly defined.
func (x *fnCtx) narrowPath(env *state, e ast.Expr, t types.Type, define bool) {
	switch p := e.(type) {
	case *ast.Paren:
		x.narrowPath(env, p.Expr, t, define)
		return
	case *ast.Assign:
		// `null !== ($x = $m?->f)` narrows what was assigned, and what it
		// was assigned from.
		if p.Op == token.Kind('=') {
			x.narrowPath(env, p.Target, t, define)
			x.narrowPath(env, p.Value, t, false)
		}
		return
	case *ast.PropertyFetch:
		// A non-null `$m?->f` says $m is not null.
		if p.NullSafe && nonNullType(t) {
			x.narrowPath(env, p.Object, types.StripNull(x.pathType(p.Object, env)), false)
		}
	case *ast.MethodCall:
		if p.NullSafe && nonNullType(t) {
			x.narrowPath(env, p.Object, types.StripNull(x.pathType(p.Object, env)), false)
		}
	case *ast.Index:
		// `is_string($data[$field])` with $field one of a few literals (a
		// foreach over them) narrows each of those offsets, taken as
		// tested, each by what the test leaves of its own type
		// (eachOffsetMet): t is what it leaves of their union, and
		// `$row[$field] === null` failing leaves `name: string|null` a
		// string and `age: int|null` an int, not each an int|string.
		if v, ok := p.Index.(*ast.Variable); ok {
			if base, ok := x.pathKey(p.Array); ok {
				kt := x.pathType(v, env)
				if keys := literalOffsetKeys(kt); keys != nil {
					if len(keys) == 1 {
						env.setPath(base+keys[0], t)
					} else {
						for i, nt := range x.eachOffsetMet(env, p, base, kt, t) {
							env.setPath(base+keys[i], nt)
						}
					}
					// And the offset as written, which a write under the
					// same variable sets too: a join of the two keeps it,
					// `if (!isset($c[$k])) { $c[$k] = 1; }`.
					if key, ok := x.pathKey(p); ok {
						env.setPath(key, t)
					}
					return
				}
			}
		}
		x.narrowHolder(env, p, t)
	case *ast.Binary:
		// `is_string($a['k'] ?? null)`, `if ($a['k'] ?? false)`,
		// `in_array($a['k'] ?? '', ['x', 'y'], true)`: a type without null
		// and without any value of the default says the offset is set, and
		// of that type, as PHPStan has it.
		if p.Op == token.T_COALESCE && !types.IsNullable(t) && !types.IsMixed(t) {
			var def types.Type = types.TNever // `?? throw`: no value at all
			if _, throws := p.Right.(*ast.Throw); !throws {
				def = x.pathType(p.Right, env)
				if v, ok := x.decidedIdentity(p.Right, env); ok {
					def = types.BoolLit{V: v} // `?? null !== null` is `?? false`
				}
			}
			if !types.IsMixed(def) && !types.Overlaps(t, def, x.p()) {
				x.narrowPath(env, p.Left, t, define)
			}
		}
		return
	case *ast.Variable:
		if p.Name == "this" {
			env.setPath("$this", t)
			return
		}
		if superglobal(p.Name) && !localArgs(p.Name, env) {
			return
		}
		info, ok := env.get(p.Name)
		if !ok && !define {
			return
		}
		if _, isNever := t.(types.Never); isNever && !ok {
			return
		}
		// Narrowing keeps the member paths: the object is the same one, and
		// what a test found of it. An offset a test of count() proved goes:
		// its type is the value type of the list as it was (state.proved).
		var found types.Type
		if ok && info.found != nil && types.Equal(info.found, info.t) {
			found = t
		}
		env.vars[p.Name] = varInfo{t: t, maybe: ok && info.maybe && !define, native: narrowNative(info.native, t, x.p()), conds: info.conds, guaranteed: info.guaranteed, rewritten: info.rewritten, found: found, foundTruth: info.foundTruth, held: info.held,
			callNative: info.callNative}
		env.dropProvedUnder("$"+p.Name, t, x.p())
		if ok {
			env.applyConds(p.Name, t, x.p())
		}
		return
	}
	if x.impureChain(e, env) {
		return
	}
	if key, ok := x.pathKey(e); ok {
		env.setPath(key, t)
		env.dropProvedUnder(key, t, x.p())
	}
}

// impureChain reports a path that reads the result of a call with side
// effects, `$lexer->next()` or a member of one: what a test learnt of it
// says nothing of the next call, and PHPStan remembers no such value
// (DefaultNarrowingHelper::isSubjectValueRemembered, which passes over a
// call that only may have side effects). A method tagged
// `@phpstan-impure` has them, and so does one of PHP's own that PHPStan
// lists with side effects though it returns a value (sideEffects); a
// method that returns void has nothing to test. An untagged method's
// result is remembered, as PHPStan remembers it, and so is a call made
// with ?->, which PHPStan narrows through its plain twin.
func (x *fnCtx) impureChain(e ast.Expr, env *state) bool {
	for {
		switch n := e.(type) {
		case *ast.Paren:
			e = n.Expr
		case *ast.PropertyFetch:
			e = n.Object
		case *ast.Index:
			e = n.Array
		case *ast.MethodCall:
			name, ok := identName(n.Name)
			if !ok {
				return false
			}
			if n.NullSafe {
				// PHPStan narrows a ?-> call through its plain twin, and
				// remembers what it learnt of it whatever the method.
				e = n.Object
				continue
			}
			saved := x.c.mark()
			classes := x.classesOf(types.StripNull(x.pathType(n.Object, env)), n.Object.Span())
			x.c.rollback(saved)
			if impureOnEvery(classes, name) {
				return true
			}
			e = n.Object
		case *ast.StaticCall:
			name, ok := identName(n.Name)
			if !ok {
				return false
			}
			var classes []*program.Class
			if cn, isName := n.Class.(*ast.Name); isName {
				switch x.res.ClassName(cn) {
				case "self", "static":
					if x.class != nil {
						classes = []*program.Class{x.class}
					}
				case "parent":
					if x.class != nil {
						if pc := x.class.ParentClass(); pc != nil {
							classes = []*program.Class{pc}
						}
					}
				default:
					if cl := x.p().Class(x.res.ClassName(cn)); cl != nil {
						classes = []*program.Class{cl}
					}
				}
			}
			return impureOnEvery(classes, name)
		default:
			return false
		}
	}
}

// impureOnEvery reports a method each of the receiver's classes has with
// side effects: PHPStan forgets a call's result where its side effects
// are certain, and on a union one class's pure method makes them only
// possible.
func impureOnEvery(classes []*program.Class, name string) bool {
	for _, cl := range classes {
		m := cl.FindMethod(name)
		if m == nil || !impureMethod(m) {
			return false
		}
	}
	return len(classes) > 0
}

// impureMethod reports a method whose call PHPStan holds to have side
// effects for certain, so that its result is not remembered: one tagged
// `@phpstan-impure`, or as impure as the method it overrides or implements
// where its own docblock says nothing of purity (Method.Impure), or one of
// PHP's own that PHPStan lists so.
func impureMethod(m *program.Method) bool {
	if m.Impure() {
		return true
	}
	if m.Class == nil || !isStubFile(m.Class.File) {
		return false
	}
	return stdlib.HasSideEffects(strings.ToLower(m.Class.Name) + "::" + strings.ToLower(m.Name))
}

// literalOffsetKeys spells a union of literal keys the way pathKey spells
// offsets ("['service']", "[3]"); nil when a member is not a literal.
func literalOffsetKeys(t types.Type) []string {
	var keys []string
	for _, m := range types.Members(t) {
		switch m := m.(type) {
		case types.StringLit:
			keys = append(keys, "['"+m.V+"']")
		case types.Int:
			if m.Lo != m.Hi {
				return nil
			}
			keys = append(keys, "["+strconv.FormatInt(m.Lo, 10)+"]")
		default:
			return nil
		}
	}
	return keys
}

// eachOffsetMet is, for each literal kt holds (in literalOffsetKeys'
// order), what t, a test's result for e, leaves of the offset that literal
// names: the offset's own type met with t, which is what the test leaves
// of it, a member of the union t was narrowed from. It is t, as before,
// wherever the meet could say more than the test does:
//   - t or the offset's type is mixed, holds mixed, or mentions a type
//     parameter: the test could not take from it what it rules out (no
//     null from mixed), and the meet would keep that in the offset;
//   - the meet is one value (null, a literal, an enum case): a later
//     identity test of the offset makes PHP's type of it that value, and
//     decides every test after it, where t decides none;
//   - the meet is empty: the offset's documented type has no value the
//     test lets through, so a value that got past the test under its key
//     is one the docblock does not describe.
func (x *fnCtx) eachOffsetMet(env *state, e *ast.Index, base string, kt, t types.Type) []types.Type {
	members := types.Members(kt)
	out := make([]types.Type, len(members))
	for i := range out {
		out[i] = t
	}
	if untakenFrom(t) {
		return out
	}
	// An offset is read as pathType reads it: its narrowed path, or the
	// entry of a variable's shape, or else from one copy of env for all of
	// them, as a copy per key costs a long function's every path that
	// many times over.
	var scratch *state
	saved := x.c.mark()
	var shape *types.Shape
	if v, ok := e.Array.(*ast.Variable); ok && v.Name != "this" && !superglobal(v.Name) && !x.byRef[v.Name] {
		if info, ok := env.get(v.Name); ok {
			if s, ok := info.t.(types.Shape); ok {
				shape = &s
			}
		}
	}
	for i, m := range members {
		// The offset's path, as pathKey spells `$row['name']`, `$row[3]`.
		var spelt string
		switch m := m.(type) {
		case types.StringLit:
			spelt = storedKey(m.V)
		case types.Int:
			if m.Lo != m.Hi || m.Lo == math.MinInt64 {
				continue
			}
			spelt = strconv.FormatInt(m.Lo, 10)
		default:
			continue
		}
		own, found := env.getPath(base + "[" + spelt + "]")
		if !found && shape != nil {
			if entry, ok := constantEntry(*shape, m); ok && !entry.Optional {
				own, found = entry.Type, true
			}
		}
		if !found {
			var key ast.Expr
			switch m := m.(type) {
			case types.StringLit:
				key = &ast.StringLit{S: e.Index.Span(), Raw: "'" + quoteEscaper.Replace(m.V) + "'"}
			case types.Int:
				key = &ast.IntLit{S: e.Index.Span(), Raw: strconv.FormatInt(m.Lo, 10)}
				if m.Lo < 0 {
					key = &ast.Unary{S: e.Index.Span(), Op: token.Kind('-'), Expr: &ast.IntLit{S: e.Index.Span(), Raw: strconv.FormatInt(-m.Lo, 10)}}
				}
			}
			if scratch == nil {
				scratch = env.clone()
			}
			own = x.exprLenient(&ast.Index{S: e.S, Array: e.Array, Index: key}, scratch)
		}
		if untakenFrom(own) {
			continue
		}
		if met := offsetMeet(own, t, x.p()); !isNeverType(met) && !oneValue(met) {
			out[i] = met
		}
	}
	x.c.rollback(saved)
	return out
}

// offsetMeet is types.Intersect(own, t) where t is neither mixed nor
// holds a type parameter, without the work for the members of own that t
// holds as they are, which stay, or for a null t does not hold, which
// goes: a test's result for several offsets is a long union, met with
// each of them.
func offsetMeet(own, t types.Type, h types.Hierarchy) types.Type {
	tm := types.Members(t)
	var out, rest []types.Type
	for _, m := range types.Members(own) {
		switch {
		case slices.ContainsFunc(tm, func(n types.Type) bool { return types.Equal(m, n) }):
			out = append(out, m)
		case isNullType(m):
		default:
			rest = append(rest, m)
		}
	}
	if len(rest) > 0 {
		out = append(out, types.Intersect(types.MakeUnion(rest...), t, h))
	}
	return types.MakeUnion(out...)
}

// untakenFrom reports a type a test may leave as it was where it rules
// something out: mixed, a union that holds it, or one that mentions a type
// parameter.
func untakenFrom(t types.Type) bool {
	return slices.ContainsFunc(types.Members(t), types.IsMixed) || mentionsParam(t)
}

// quoteEscaper writes a string's value as the body of a single-quoted
// literal.
var quoteEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

// narrowPathNative is narrowPath with the variable's PHP type narrowed by
// the same operation: nt is what the operation leaves of the PHP type, nil
// when the variable was certain.
func (x *fnCtx) narrowPathNative(env *state, e ast.Expr, t, nt types.Type, define bool) {
	x.narrowPath(env, e, t, define)
	if v, ok := variableOf(e); ok {
		if info, ok := env.get(v.Name); ok {
			if nt != nil {
				if _, never := nt.(types.Never); never || types.Equal(nt, t) {
					nt = nil
				}
			}
			info.native = nt
			env.vars[v.Name] = info
		}
		return
	}
	if key, ok := x.narrowedPathKey(e); ok && nt != nil {
		if _, never := nt.(types.Never); !never {
			env.keepNative(key, nt)
		}
	}
}

// narrowPathWith is narrowPath by a test that leaves f(t) of a type t,
// at e's type: PHP's type of e is narrowed by the same test, as PHPStan
// narrows the native type by the type a test specifies.
func (x *fnCtx) narrowPathWith(env *state, e ast.Expr, at types.Type, f func(types.Type) types.Type, define bool) {
	var nt types.Type
	if native := x.nativeVar(e, env); native != nil {
		nt = f(native)
	}
	x.narrowPathNative(env, e, f(at), nt, define)
}

// boundsOf is t with every type parameter read as its bound, mixed where
// it has none: what a value of it may be.
func boundsOf(t types.Type) types.Type {
	return types.MapDeep(t, func(n types.Type) types.Type {
		p, ok := n.(types.Param)
		if !ok {
			return n
		}
		if p.Bound == nil {
			return types.TMixed
		}
		return boundsOf(p.Bound)
	})
}

// onlyArrays reports a type every member of which is an array.
func onlyArrays(t types.Type) bool {
	for _, m := range types.Members(t) {
		switch m.(type) {
		case types.Array, types.Shape:
		default:
			return false
		}
	}
	return true
}

// hasTypeParam reports a type of which a type parameter is a member.
func hasTypeParam(t types.Type) bool {
	return slices.ContainsFunc(types.Members(t), func(m types.Type) bool {
		_, ok := m.(types.Param)
		return ok
	})
}

// narrowPathByFlow is narrowPathWith for count() and array_key_exists(),
// whose type PHPStan computes from the documented type of the value and
// narrows the native type by: a PHP type that is mixed becomes what the
// test leaves of the documented type, an inline @var's list<int> a
// non-empty-list<int> where count() is above 0, while a value documented
// as mixed stays mixed (count($m) === 0 leaves array{}|Countable to
// PHPStan, an empty Countable being truthy).
func (x *fnCtx) narrowPathByFlow(env *state, e ast.Expr, at types.Type, f func(types.Type) types.Type, define bool) {
	flow := f(at)
	var nt types.Type
	if native := x.nativeVar(e, env); native != nil {
		nt = types.Map(native, func(m types.Type) types.Type {
			if _, ok := m.(types.Mixed); ok {
				return flow
			}
			return f(m)
		})
	}
	x.narrowPathNative(env, e, flow, nt, define)
}

// nativeVar is the PHP type recorded for a variable expression, or a
// property's or an offset's (narrowedPathKey) where a docblock refines
// it, nil for anything else or for a certain one.
func (x *fnCtx) nativeVar(e ast.Expr, env *state) types.Type {
	if v, ok := variableOf(e); ok {
		if info, ok := env.get(v.Name); ok {
			return info.native
		}
		return nil
	}
	if _, ok := x.narrowedPathKey(e); ok {
		return x.nativeOf(e, env)
	}
	return nil
}

// narrowedPathKey is the key of a property, a static property or an
// offset among the narrowed paths, whose PHP type a test narrows as it
// narrows a variable's.
func (x *fnCtx) narrowedPathKey(e ast.Expr) (string, bool) {
	e = unparen(e)
	switch e.(type) {
	case *ast.PropertyFetch, *ast.StaticPropertyFetch, *ast.Index:
		return x.pathKey(e)
	}
	return "", false
}

// markFound records on a way that a test of e's truthiness found its
// value truthy (truth 1) or falsy (-1) there.
func (x *fnCtx) markFound(env *state, e ast.Expr, truth int) {
	if truth > 0 && !truthyNarrowable(x.nativeOr(e, x.pathType(e, env), env)) {
		return
	}
	if v, ok := variableOf(e); ok {
		if info, ok := env.vars[v.Name]; ok {
			info.found, info.foundTruth = info.t, truth
			env.vars[v.Name] = info
		}
		return
	}
	if key, ok := x.narrowedPathKey(e); ok {
		if t, ok := env.getPath(key); ok {
			env.setPath(foundPathKey(key, truth), t)
		}
	}
}

// truthyNarrowable reports a PHP type a test of truthiness leaves truthy
// to PHPStan, which narrows the native type by it: mixed to mixed~falsy, a
// string to a non-falsy string, the rest without its falsy values. A
// float and an iterable are not, to it: PHPStan takes neither 0.0 from a
// float nor the empty array from an iterable, so a repeated test of one
// stays open.
func truthyNarrowable(t types.Type) bool {
	for _, m := range types.Members(t) {
		switch m.(type) {
		case types.Float, types.FloatLit, types.Iterable, types.Param:
			return false
		}
	}
	return true
}

// foundBefore is what a test of truthiness found of a variable or a path
// on this way, 1 truthy, -1 falsy, where the value has not changed since;
// 0 where no test found anything.
func (x *fnCtx) foundBefore(e ast.Expr, env *state) int {
	if v, ok := variableOf(e); ok {
		// A variable a closure holds by reference is read as the type it
		// may be given there, which the checker does not follow (variable),
		// and what a test found of it is not known either: `use (&$xs)`.
		if info, ok := env.get(v.Name); ok && !x.byRef[v.Name] {
			return verdictOf(info)
		}
		return 0
	}
	if key, ok := x.narrowedPathKey(e); ok {
		t, has := env.getPath(key)
		for _, truth := range []int{1, -1} {
			if found, ok := env.getPath(foundPathKey(key, truth)); ok && has && types.Equal(found, t) {
				return truth
			}
		}
	}
	return 0
}

func variableOf(e ast.Expr) (*ast.Variable, bool) {
	switch e := e.(type) {
	case *ast.Paren:
		return variableOf(e.Expr)
	case *ast.Assign:
		if e.Op == token.Kind('=') {
			return variableOf(e.Target)
		}
	case *ast.Variable:
		return e, e.Name != "this"
	}
	return nil, false
}

// pathKey is the package's pathKey with an offset a class constant names
// keyed by the constant's value, as PHP stores it: `$r[self::NAME]` is
// `$r['name']` where NAME is 'name'. A constant `static::` reads, or one
// whose value is not a literal, keeps its spelling.
func (x *fnCtx) pathKey(e ast.Expr) (string, bool) {
	return pathKeyWith(e, x.constOffsetKey)
}

func (x *fnCtx) constOffsetKey(c *ast.ClassConstFetch) (string, bool) {
	if n, ok := c.Class.(*ast.Name); !ok || strings.EqualFold(strings.Join(n.Parts, "\\"), "static") {
		return "", false
	}
	if k, ok := x.constKeys[c]; ok {
		return k, k != ""
	}
	saved := x.c.mark()
	t := normaliseKey(x.exprLenient(c, newEnv()))
	x.c.rollback(saved)
	k := ""
	switch t := t.(type) {
	case types.StringLit:
		k = "'" + t.V + "'"
	case types.Int:
		if t.Lo == t.Hi {
			k = strconv.FormatInt(t.Lo, 10)
		}
	}
	if x.constKeys == nil {
		x.constKeys = map[*ast.ClassConstFetch]string{}
	}
	x.constKeys[c] = k
	return k, k != ""
}

// pathType returns the current type of a path without side effects.
func (x *fnCtx) pathType(e ast.Expr, env *state) types.Type {
	saved := x.c.mark()
	t := x.exprLenient(e, env.clone())
	x.c.rollback(saved)
	return t
}

// narrowHolder narrows the array a constant offset is in, where the offset
// was narrowed to t: the array has the key, its value of type t, as
// PHPStan's specifyExpressionType has it (HasOffsetValueType). The array is
// narrowed in turn, `$a['k']` for `$a['k']['l']`, up to the variable or
// property that holds it, so that what a test of the offset learnt,
// isset() or `?? throw` or `!== null`, is in the type: it holds through a
// write to another key, a copy, an argument or a return as any type does,
// and goes with the array where it is assigned again. A mixed array is
// left as it is, as PHPStan leaves it.
func (x *fnCtx) narrowHolder(env *state, e *ast.Index, t types.Type) {
	key := x.literalOffset(e, env)
	if key == nil {
		return
	}
	if nt, ok := withOffsetValue(x.pathType(e.Array, env), key, t, x.p()); ok {
		x.narrowPath(env, e.Array, nt, false)
	}
}

// issetChain narrows, where isset() or !empty() of e holds, each object e
// reads a member of as not null, and so set: `$r['o']` of
// `isset($r['o']->p)`, as PHPStan has it. The array an offset is in is
// narrowed already (narrowHolder), and so is PHP's type of a variable or
// a static property holding it here: an array that holds the offset is not
// empty, as PHPStan narrows their native type by the offset it has
// (HasOffsetType), but of a value whose type is mixed, a type parameter's
// without a bound among them. PHPStan 2.3 leaves the native type of an
// instance's property and of an offset as it was.
func (x *fnCtx) issetChain(env *state, e ast.Expr) {
	for {
		switch n := unparen(e).(type) {
		case *ast.Index:
			e = n.Array
			switch unparen(e).(type) {
			case *ast.Variable, *ast.StaticPropertyFetch:
				if native := x.nativeVar(e, env); native != nil && !bareMixed(x.pathType(e, env)) {
					x.keepPHPType(env, e, withAnOffset(native, x.literalOffset(n, env)))
				}
			}
		case *ast.PropertyFetch:
			e = n.Object
			if t := x.pathType(e, env); !types.IsMixed(t) {
				x.narrowPathWith(env, e, t, types.StripNull, false)
			}
		default:
			return
		}
	}
}

// bareMixed reports a type PHPStan's isset() takes nothing from: mixed, or
// a type parameter with no bound, itself and not in a union.
func bareMixed(t types.Type) bool {
	if p, ok := t.(types.Param); ok {
		return openParam(p)
	}
	return types.IsMixed(t)
}

// withAnOffset is PHP's type t of a value that has an offset, key where
// it is a literal: an array holds it, an unsealed shape with that entry,
// as PHPStan's hasOffset(key), so that unset() of another key leaves it
// non-empty; an array is not empty where the key is no literal. Null and
// a number or a bool have no offset isset() finds, nor a string one under
// a key that is no number. A mixed one is an array with the offset or an
// ArrayAccess, and a string that is not empty, which may be '0', where the
// key may be a number. The rest stays, an object among them.
func withAnOffset(t, key types.Type) types.Type {
	var entry types.ShapeEntry
	literal := false
	switch k := normaliseKey(key).(type) {
	case types.StringLit:
		entry, literal = types.ShapeEntry{Key: k.V}, true
	case types.Int:
		if k.Lo == k.Hi {
			entry, literal = types.ShapeEntry{IsInt: true, IntKey: k.Lo}, true
		}
	}
	named := literal && !entry.IsInt // a key that is no number, which no string has
	nonEmptyString := types.String{NonEmpty: true}
	return types.Map(t, func(m types.Type) types.Type {
		switch m := m.(type) {
		case types.Mixed:
			array := types.Type(types.Array{Key: types.TArrayKey, Value: types.TMixed, NonEmpty: true})
			if literal {
				e := entry
				e.Type = types.TMixed
				array = types.Shape{Entries: []types.ShapeEntry{e}, Unsealed: true}
			}
			if named {
				return types.MakeUnion(array, types.NewClass("ArrayAccess"))
			}
			return types.MakeUnion(array, types.NewClass("ArrayAccess"), nonEmptyString)
		case types.String, types.StringLit:
			if named {
				return types.TNever
			}
			if _, ok := m.(types.String); ok {
				return nonEmptyString
			}
			return m
		case types.Int, types.Float, types.FloatLit, types.Bool, types.BoolLit:
			return types.TNever
		case types.Array:
			if !literal {
				m.NonEmpty = true
				return m
			}
			e := entry
			e.Type = m.Value
			return types.Shape{Entries: []types.ShapeEntry{e}, Unsealed: true}
		case types.Shape:
			if !literal || !m.Unsealed {
				return types.NonEmptyShape(m)
			}
			for i, have := range m.Entries {
				if keyedBy(have, key) {
					entries := append([]types.ShapeEntry(nil), m.Entries...)
					entries[i].Optional = false
					m.Entries = entries
					return m
				}
			}
			e := entry
			e.Type = types.TMixed
			m.Entries = append(append([]types.ShapeEntry(nil), m.Entries...), e)
			m.List = false
			return m
		case types.Null:
			return types.TNever
		}
		return m
	})
}

// keepPHPType gives a variable a docblock refines, or a narrowed path,
// the PHP type nt a test left of it, its type as it was.
func (x *fnCtx) keepPHPType(env *state, e ast.Expr, nt types.Type) {
	if _, never := nt.(types.Never); never {
		return
	}
	if v, ok := variableOf(e); ok {
		if info, ok := env.vars[v.Name]; ok && info.native != nil {
			info.native = nt
			if types.Equal(nt, info.t) {
				info.native = nil
			}
			env.vars[v.Name] = info
		}
		return
	}
	if key, ok := x.narrowedPathKey(e); ok {
		env.keepNative(key, nt)
	}
}

// decidedIdentity is the value of `a === b` or `a !== b` whose sides are
// each one literal value, as PHPStan folds it: `null !== null` is false.
func (x *fnCtx) decidedIdentity(e ast.Expr, env *state) (value, ok bool) {
	b, isBinary := unparen(e).(*ast.Binary)
	if !isBinary || b.Op != token.T_IS_IDENTICAL && b.Op != token.T_IS_NOT_IDENTICAL {
		return false, false
	}
	l, r := x.pathType(b.Left, env), x.pathType(b.Right, env)
	if !singleValue(l) || !singleValue(r) {
		return false, false
	}
	return types.Equal(l, r) == (b.Op == token.T_IS_IDENTICAL), true
}

// singleValue reports a type of one value: null, a bool, int or string
// literal.
func singleValue(t types.Type) bool {
	switch t := t.(type) {
	case types.Null, types.BoolLit, types.StringLit:
		return true
	case types.Int:
		return t.Lo == t.Hi
	}
	return false
}

// literalOffset is the key of a constant offset as PHP stores it, nil for
// any other. A constant read through static:: is one only where the class
// or the constant is final: elsewhere a subclass may give it another
// value, and PHPStan does not take it as the value it has here.
func (x *fnCtx) literalOffset(e *ast.Index, env *state) types.Type {
	if e.Index == nil {
		return nil
	}
	if c, ok := unparen(e.Index).(*ast.ClassConstFetch); ok {
		if n, ok := c.Class.(*ast.Name); ok && strings.EqualFold(strings.Join(n.Parts, "\\"), "static") {
			name, isIdent := c.Name.(*ast.Ident)
			if x.class == nil || !isIdent {
				return nil
			}
			if k := x.class.FindConst(name.Name); !x.class.Final && (k == nil || !k.Final) {
				return nil
			}
		}
	}
	if key := normaliseKey(x.pathType(e.Index, env)); isLiteralKey(key) {
		return key
	}
	return nil
}

// forgetOffset takes the offset unset() removes out of what the flow knows
// of the arrays it is in: its narrowed path, under the key PHP stores
// (`$r[self::NAME]` is `$r['name']`), and the entry a test made certain in
// the type of the array holding it, `isset($r['a']['name'])` before
// `unset($r['a']['name'])`: that array takes its type without the entry,
// and each array above it takes the one it holds (replaceOffset), up to
// the variable or property.
func (x *fnCtx) forgetOffset(t *ast.Index, env *state) {
	if key, ok := x.pathKey(t); ok {
		env.invalidatePrefix(key)
	}
	key := x.literalOffset(t, env)
	if key == nil {
		return
	}
	at := x.pathType(t.Array, env)
	if nt := withoutEntry(at, key); !types.Equal(nt, at) {
		x.replaceOffset(env, t.Array, nt)
	}
}

// replaceOffset gives the expression e the type vt, a value that replaced
// the one it held: an offset's own path, and the entry the array holding it
// has under a constant key, up to the variable or property, which takes
// its new type keeping what is known of its other members. Unlike
// narrowPath, nothing is intersected with what was known.
func (x *fnCtx) replaceOffset(env *state, e ast.Expr, vt types.Type) {
	idx, ok := unparen(e).(*ast.Index)
	if !ok {
		// A property that was certain holds what replaced its value, to
		// PHP as well (keepWritten).
		certain := x.certainPath(e, x.pathType(e, env), env)
		x.narrowPath(env, e, vt, false)
		if key, ok := x.narrowedPathKey(e); ok && certain {
			env.keepNative(key, vt)
		}
		return
	}
	if key, ok := x.pathKey(idx); ok {
		env.setPath(key, vt)
	}
	key := x.literalOffset(idx, env)
	if key == nil {
		return
	}
	if pt := x.pathType(idx.Array, env); !types.IsMixed(pt) {
		x.replaceOffset(env, idx.Array, types.Map(pt, func(m types.Type) types.Type {
			s, ok := m.(types.Shape)
			if !ok {
				return m
			}
			entries := append([]types.ShapeEntry{}, s.Entries...)
			for i, e := range entries {
				if keyedBy(e, key) {
					entries[i].Type = vt
				}
			}
			s.Entries = entries
			return s
		}))
	}
}

// withoutEntry is t without the entry a constant key names in its shapes,
// which are lists no more where they lose one.
func withoutEntry(t, key types.Type) types.Type {
	return types.Map(t, func(m types.Type) types.Type {
		s, ok := m.(types.Shape)
		if !ok {
			return m
		}
		var entries []types.ShapeEntry
		for _, e := range s.Entries {
			if !keyedBy(e, key) {
				entries = append(entries, e)
			}
		}
		if len(entries) == len(s.Entries) {
			return s
		}
		return types.Shape{Entries: entries, Unsealed: s.Unsealed}
	})
}

// withOffsetValue is the array t where the offset key holds a value of type
// vt: a shape's entry is there, not optional, its type narrowed by vt; an
// unsealed shape without the key gains it; a sealed shape without it, or
// whose entry cannot be vt, is no value of the array, and nor is null
// where vt is not null. A general array, an object and anything else stay
// as they are. False where nothing would be left, or t is mixed.
func withOffsetValue(t, key, vt types.Type, p *program.Program) (types.Type, bool) {
	if types.IsMixed(t) {
		return nil, false
	}
	var out []types.Type
	for _, m := range types.Members(t) {
		switch m := m.(type) {
		case types.Null:
			if types.IsNullable(vt) {
				out = append(out, m)
			}
		case types.Shape:
			entries := append([]types.ShapeEntry{}, m.Entries...)
			found := false
			for i, e := range entries {
				if keyedBy(e, key) {
					found = true
					entries[i].Optional = false
					entries[i].Type = types.Intersect(e.Type, vt, p)
				}
			}
			if !found {
				if !m.Unsealed {
					continue
				}
				entry := types.ShapeEntry{Type: vt}
				switch k := key.(type) {
				case types.StringLit:
					entry.Key = k.V
				case types.Int:
					entry.IsInt, entry.IntKey = true, k.Lo
				}
				entries = append(entries, entry)
				m.List = false
			}
			if hasNeverEntry(entries) {
				continue
			}
			m.Entries = entries
			out = append(out, m)
		default:
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return types.MakeUnion(out...), true
}

// keyedBy reports the entry a constant key names, as PHP stores the key.
func keyedBy(e types.ShapeEntry, key types.Type) bool {
	switch k := normaliseKey(key).(type) {
	case types.StringLit:
		return !e.IsInt && e.Key == k.V
	case types.Int:
		return e.IsInt && k.Lo == k.Hi && e.IntKey == k.Lo
	}
	return false
}

// hasNeverEntry reports an entry no value can have.
func hasNeverEntry(entries []types.ShapeEntry) bool {
	for _, e := range entries {
		if isNeverType(e.Type) {
			return true
		}
	}
	return false
}

// shapeMayHave reports a shape with an entry a key of any type may name.
func shapeMayHave(s types.Shape, key types.Type) bool {
	for _, e := range s.Entries {
		if types.Overlaps(shapeEntryKey(e), key, nil) {
			return true
		}
	}
	return false
}

// keysSource is the array whose keys e lists, `array_keys($r)` (a value to
// search for or not), written as the iterable itself: PHPStan follows
// that one, not a variable holding the keys; nil otherwise.
func (x *fnCtx) keysSource(e ast.Expr) ast.Expr {
	if c, ok := unparen(e).(*ast.Call); ok {
		return x.arrayArg(c, "array_keys", 0)
	}
	return nil
}

// arrayArg is the argument at index i of a call to PHP's function name,
// where it is a path the flow can key an offset of; nil otherwise.
func (x *fnCtx) arrayArg(c *ast.Call, name string, i int) ast.Expr {
	n, ok := c.Callee.(*ast.Name)
	if !ok || c.Args == nil || c.Args.Closure() || len(c.Args.Args) <= i {
		return nil
	}
	if fn := x.lookupFunction(n); fn == nil || !strings.EqualFold(fn.Name, name) {
		return nil
	}
	for _, a := range c.Args.Args[:i+1] {
		if a.Value == nil || a.Unpack || a.Name != nil {
			return nil
		}
	}
	arr := c.Args.Args[i].Value
	if _, ok := x.pathKey(arr); !ok {
		return nil
	}
	return arr
}

// valuesOf is what the values of an array are, as a read of a key it has
// gives them: every entry's own type, an optional one's without null.
func (x *fnCtx) valuesOf(arr ast.Expr, env *state) types.Type {
	if _, v, ok := types.IterableKV(x.pathType(arr, env), x.p()); ok {
		return v
	}
	return types.TMixed
}

// rememberKeyOf records, on $k assigned a key taken from an array, that
// `$r[$k]` is there, as PHPStan has it: after array_key_first($r),
// array_key_last($r) or array_rand($r) at once where $r cannot be empty,
// and otherwise, but array_rand(), where $k is not null; after
// array_search($v, $r) where $k is not false, of the type of $v too
// where the search is strict; after array_find_key($r, …) where $k is
// not null. So for an assignment that is a statement, or a condition
// itself, `if ($k = array_key_first($r))`. One compared with null in a
// condition, `($k = array_key_first($r)) !== null`, records nothing,
// where the array cannot be empty too: PHPStan follows no key there. One
// compared with false, array_search()'s, is followed. A foreach over
// array_keys($r) is the other way (keysSource). Whatever changes $r or $k
// forgets it (state.invalidatePrefix, state.set).
func (x *fnCtx) rememberKeyOf(assign *ast.Assign, name string, value ast.Expr, env *state) {
	x.rememberLastOffset(assign, name, value, env)
	c, ok := unparen(value).(*ast.Call)
	if !ok {
		return
	}
	var arr ast.Expr
	var sentinel types.Type // $k where no key is found; nil: there is one
	first := false          // a key wherever the array has one
	val := types.Type(nil)
	switch {
	case x.arrayArg(c, "array_key_first", 0) != nil:
		arr, sentinel, first = x.arrayArg(c, "array_key_first", 0), types.TNull, true
	case x.arrayArg(c, "array_key_last", 0) != nil:
		arr, sentinel, first = x.arrayArg(c, "array_key_last", 0), types.TNull, true
	case x.arrayArg(c, "array_rand", 0) != nil && randsOne(c):
		arr, sentinel = x.arrayArg(c, "array_rand", 0), nil
	case x.arrayArg(c, "array_find_key", 0) != nil:
		arr, sentinel = x.arrayArg(c, "array_find_key", 0), types.TNull
	case x.arrayArg(c, "array_search", 1) != nil:
		arr, sentinel = x.arrayArg(c, "array_search", 1), types.BoolLit{V: false}
		if len(c.Args.Args) >= 3 && isTrueLit(c.Args.Args[2].Value) {
			val = types.Intersect(x.pathType(c.Args.Args[0].Value, env), x.valuesOf(arr, env), x.p())
		}
	default:
		return
	}
	if val == nil {
		val = x.valuesOf(arr, env)
	}
	nonEmpty := certainlyNonEmpty(x.pathType(arr, env))
	asStatement := x.stmtExpr == ast.Expr(assign) || x.truthyAssign == assign
	switch {
	case !asStatement && (sentinel == nil || first || isNullType(sentinel)):
		// Compared with null, `($k = array_key_first($r)) !== null`:
		// PHPStan follows no key there, the array certain or not.
		return
	case !nonEmpty && sentinel == nil:
		return // array_rand() of what may be empty
	}
	key, ok := x.pathKey(&ast.Index{S: value.Span(), Array: arr, Index: &ast.Variable{S: value.Span(), Name: name}})
	if !ok {
		return
	}
	if nonEmpty && (sentinel == nil || first) {
		env.setPath(key, val)
		return
	}
	info, defined := env.get(name)
	if !defined {
		return
	}
	when := x.subtract(info.t, sentinel, x.p())
	if isNeverType(when) {
		return
	}
	env.setConds(name, &condHolder{whenType: when, offsets: map[string]types.Type{key: val}})
}

// rememberLastOffset records, on `$k = count($list) - 1` as a statement,
// that `$list[$k]` is there where $list is a list that cannot be empty,
// as PHPStan has it (AssignHandler): the last offset of the list.
func (x *fnCtx) rememberLastOffset(assign *ast.Assign, name string, value ast.Expr, env *state) {
	m, ok := unparen(value).(*ast.Binary)
	if !ok || m.Op != token.Kind('-') || x.stmtExpr != ast.Expr(assign) {
		return
	}
	one, ok := unparen(m.Right).(*ast.IntLit)
	if !ok {
		return
	}
	if v, isLit := types.IsIntLit(intLitType(one.Raw)); !isLit || v != 1 {
		return
	}
	arr, ok := x.countedArg(m.Left)
	if !ok {
		return
	}
	if t := x.pathType(arr, env); !allLists(t) || !certainlyNonEmpty(t) {
		return
	}
	if key, ok := x.pathKey(&ast.Index{S: value.Span(), Array: arr, Index: &ast.Variable{S: value.Span(), Name: name}}); ok {
		env.setProvedPath(key, x.valuesOf(arr, env))
	}
}

// certainlyNonEmpty reports an array type every value of which holds an
// entry: a shape with a required one, a non-empty array.
func certainlyNonEmpty(t types.Type) bool {
	members := types.Members(t)
	for _, m := range members {
		switch m := m.(type) {
		case types.Shape:
			required := false
			for _, e := range m.Entries {
				required = required || !e.Optional
			}
			if !required {
				return false
			}
		case types.Array:
			if !m.NonEmpty {
				return false
			}
		default:
			return false
		}
	}
	return len(members) > 0
}

// keyOfSameArray reports an offset whose key is taken from the variable
// it reads, which cannot be empty, `$r[array_key_first($r)]`,
// `$r[array_rand($r)]`: it is there, as PHPStan has it. Another array, a
// property or an offset is no such key (PHPStan's NonexistentOffset rule
// names the variable alone), nor is array_search(), which may return
// false.
func (x *fnCtx) keyOfSameArray(e *ast.Index, env *state) bool {
	c, ok := unparen(e.Index).(*ast.Call)
	if !ok || c.Args == nil {
		return false
	}
	v, ok := unparen(e.Array).(*ast.Variable)
	if !ok {
		return false
	}
	var arr ast.Expr
	switch {
	case x.arrayArg(c, "array_key_first", 0) != nil:
		arr = x.arrayArg(c, "array_key_first", 0)
	case x.arrayArg(c, "array_key_last", 0) != nil:
		arr = x.arrayArg(c, "array_key_last", 0)
	case x.arrayArg(c, "array_rand", 0) != nil && randsOne(c):
		arr = x.arrayArg(c, "array_rand", 0)
	default:
		return false
	}
	a, ok := unparen(arr).(*ast.Variable)
	return ok && a.Name == v.Name && certainlyNonEmpty(x.pathType(arr, env))
}

// randsOne reports array_rand() asked for one key: no count, or 1.
func randsOne(c *ast.Call) bool {
	switch len(c.Args.Args) {
	case 1:
		return true
	case 2:
		lit, ok := unparen(c.Args.Args[1].Value).(*ast.IntLit)
		return ok && lit.Raw == "1"
	}
	return false
}

// presentValue is what an offset holds where its key is there: the entries
// a key of literals names, each its own type, without the null a read of
// an optional one gives; any other offset as a read gives it.
func (x *fnCtx) presentValue(offset *ast.Index, env *state) types.Type {
	lits := keyLiterals(normaliseKey(x.pathType(offset.Index, env)))
	if lits == nil {
		return x.pathType(offset, env)
	}
	var ts []types.Type
	for _, m := range types.Members(x.pathType(offset.Array, env)) {
		s, ok := m.(types.Shape)
		if !ok {
			return x.pathType(offset, env)
		}
		for _, k := range lits {
			if entry, ok := constantEntry(s, k); ok {
				ts = append(ts, entry.Type)
			}
		}
		if s.Unsealed {
			ts = append(ts, types.TMixed)
		}
	}
	if len(ts) == 0 {
		return x.pathType(offset, env)
	}
	return types.MakeUnion(ts...)
}

// isLiteralKey reports a constant offset: one string or int literal.
func isLiteralKey(t types.Type) bool {
	switch k := t.(type) {
	case types.StringLit:
		return true
	case types.Int:
		return k.Lo == k.Hi
	}
	return false
}

// predicateCompared narrows on a test compared strictly with true or
// false, `isset($a['k']) === false`, `array_key_exists('k', $a) !== true`:
// the test's own narrowing, the branches swapped for false, as PHPStan
// has it. Only isset(), empty() and a call typed bool, both values open,
// qualify, whose truth is their identity with true: a call typed `true` or
// `false` by a docblock alone decides nothing PHP guarantees, and a value
// of another type is compared as it is (comparison).
func (x *fnCtx) predicateCompared(e *ast.Binary, env *state) (then, els *state, ok bool) {
	if e.Op != token.T_IS_IDENTICAL && e.Op != token.T_IS_NOT_IDENTICAL {
		return nil, nil, false
	}
	test, lit := e.Left, e.Right
	want, isBool := boolConst(lit)
	if !isBool {
		test, lit = e.Right, e.Left
		if want, isBool = boolConst(lit); !isBool {
			return nil, nil, false
		}
	}
	for {
		p, isParen := test.(*ast.Paren)
		if !isParen {
			break
		}
		test = p.Expr
	}
	switch test.(type) {
	case *ast.Isset, *ast.Empty:
	case *ast.Call, *ast.StaticCall, *ast.MethodCall:
		if !types.Equal(x.pathType(test, env), types.TBool) {
			return nil, nil, false
		}
	default:
		return nil, nil, false
	}
	then, els = x.cond(test, env)
	x.condValueType = types.TBool
	if want == (e.Op == token.T_IS_NOT_IDENTICAL) {
		then, els = els, then
	}
	return then, els, true
}

// boolConst reads the constant true or false.
func boolConst(e ast.Expr) (value, ok bool) {
	n, isName := constName(e)
	switch {
	case !isName:
		return false, false
	case n == "true":
		return true, true
	case n == "false":
		return false, true
	}
	return false, false
}

// comparison narrows on ===, !==, ==, !=.
func (x *fnCtx) comparison(e *ast.Binary, env *state) (then, els *state) {
	strict := e.Op == token.T_IS_IDENTICAL || e.Op == token.T_IS_NOT_IDENTICAL
	negate := e.Op == token.T_IS_NOT_IDENTICAL || e.Op == token.T_IS_NOT_EQUAL
	lt := x.expr(e.Left, env, nil)
	rt := x.expr(e.Right, env, nil)
	x.condValueType = types.TBool
	if !strict {
		x.objectNumberComparison(e.Op, lt, rt, e.S)
	}
	if strict && !types.IsMixed(lt) && !types.IsMixed(rt) && !types.Overlaps(lt, rt, x.p()) && x.disjointComparison(e, lt, rt, env) {
		x.condValueType = types.TFalse
		if negate {
			x.condValueType = types.TTrue
		}
	}
	if strict && isNullType(lt) && isNullType(rt) {
		// Two values that are only null are identical: a ternary on the
		// test takes one branch, as PHPStan's does (identical.alwaysTrue,
		// which the checker does not report).
		x.condValueType = types.TTrue
		if negate {
			x.condValueType = types.TFalse
		}
	}
	then, els = env.clone(), env.clone()
	// count($x) === 0 and friends.
	if c, ok := x.countCompare(e); ok {
		at := x.pathType(c.arg, env)
		switch {
		case c.n == 0:
			x.narrowPathByFlow(then, c.arg, at, emptyArray, false)
			x.narrowPathWith(els, c.arg, at, nonEmptyArray, false)
		case c.n > 0:
			x.narrowPathByFlow(then, c.arg, at, func(t types.Type) types.Type { return countAtLeast(nonEmptyArray(t), c.n) }, false)
		}
		if negate {
			return els, then
		}
		return then, els
	}
	// Binary data and text compared identical hold the same bytes, and
	// those are text: where they match both operands are string&bytes, as
	// after mb_check_encoding() (strings.md §6). A mismatch says nothing.
	if strict && bytesAgainstText(lt, rt) {
		equal := x.equalTextBytes(lt, rt)
		x.narrowPath(then, e.Left, equal, true)
		x.narrowPath(then, e.Right, equal, true)
		if negate {
			return els, then
		}
		return then, els
	}
	// `'' === ($u['host'] ?? '')`: the default decides which branch knows
	// the offset. A default the literal cannot be: a match found the offset
	// set, to the literal. A default that is the literal: a mismatch found
	// the offset set, to something else.
	x.coalesceCompared(then, els, e.Left, rt, strict, env)
	x.coalesceCompared(then, els, e.Right, lt, strict, env)
	narrowBy := func(target ast.Expr, targetT, other types.Type) {
		if !oneValue(other) {
			// `$x === $y` with a non-literal, or with one of several values
			// (`$kind !== $person` where $person is null|A|B, `$v !== $flag`
			// where $flag is a bool, true or false): the then
			// branch intersects, the else branch learns nothing — $x may
			// still be any one value $y is not.
			if strict {
				x.narrowPathWith(then, target, targetT, func(t types.Type) types.Type { return types.Intersect(t, other, x.p()) }, true)
			}
			return
		}
		if strict || isNullType(other) {
			// Where the test holds, PHP's type is narrowed to the value.
			// Where it fails, PHPStan takes the value from the native type
			// only where the docblock's type may hold it: `$a !== 0` of a
			// documented int<1, max> leaves PHP's int as it was.
			x.narrowPathWith(then, target, targetT, func(t types.Type) types.Type { return types.Intersect(t, other, x.p()) }, true)
			if types.IsSubtype(other, boundsOf(targetT), x.p()) {
				// Of a value the docblock's type gives as the int, string,
				// float or enum case compared with, nothing of PHP's type is
				// left where the identity fails, as PHPStan has it: under
				// `@param 7 $d` over `int $d`, after `if ($d === 7) {}` PHP's
				// type is 7. Of true, false and null it keeps the rest.
				gone := strict && leavesNothing(other) && isNeverType(x.subtract(targetT, other, x.p()))
				x.narrowPathWith(els, target, targetT, func(t types.Type) types.Type {
					if gone {
						return types.TNever
					}
					return x.subtract(t, other, x.p())
				}, false)
			} else if native := x.nativeVar(target, env); native != nil && isNullType(other) && types.IsNullable(native) {
				// A null PHP's type holds and the checker's does not, as
				// after `$this->n--;` of a ?int, which PHP leaves null: the
				// failing test takes it from PHP's type, as PHP does, for a
				// property or an offset as for a variable, so that the way
				// the test found it null and this one join to PHP's ?int.
				x.narrowPathNative(els, target, x.subtract(targetT, other, x.p()), types.StripNull(native), false)
			} else {
				x.narrowPath(els, target, x.subtract(targetT, other, x.p()), false)
			}
			x.excluded(els, target, other)
			if !strict {
				// == null is truthiness-like, to PHP's type too, but for a
				// string: PHP 8 compares null with a string as '', so '0'
				// is falsy and not == null. Of a value of a type parameter,
				// PHPStan takes the falsy values from its native type where
				// it does not hold, not the truthy ones where it holds.
				x.narrowPathWith(then, target, targetT, looselyNull, true)
				if hasTypeParam(targetT) {
					x.narrowPath(els, target, looselyNotNull(targetT), false)
				} else {
					x.narrowPathWith(els, target, targetT, looselyNotNull, false)
				}
			}
		}
	}
	narrowBy(e.Left, lt, rt)
	narrowBy(e.Right, rt, lt)
	// `1 === preg_match(…)`: the subject matched (with !==, in the branch
	// the swap below makes the else branch).
	for _, side := range []struct {
		call  ast.Expr
		other types.Type
	}{{e.Left, rt}, {e.Right, lt}} {
		if c, ok := pregMatchCall(side.call); ok && types.Equal(side.other, types.Int{Lo: 1, Hi: 1}) {
			x.pregNarrow(c, then)
		}
	}
	// `gettype($x) === 'integer'`: $x is an int, and not one where the
	// names differ (with !==, the branches swap below), as PHPStan has it.
	for _, side := range []struct {
		call  ast.Expr
		other types.Type
	}{{e.Left, rt}, {e.Right, lt}} {
		lit, isLit := side.other.(types.StringLit)
		arg, isCall := gettypeArg(side.call)
		if !isLit || !isCall {
			continue
		}
		if t, ok := gettypeNames[lit.V]; ok {
			at := x.pathType(arg, env)
			x.narrowPathWith(then, arg, at, func(m types.Type) types.Type { return types.Intersect(m, t, x.p()) }, true)
			x.narrowPathWith(els, arg, at, func(m types.Type) types.Type { return x.subtract(m, t, x.p()) }, false)
		}
	}
	// `$x::class === Dog::class`, `get_class($x) == Dog::class`: $x is a
	// Dog where the two are equal (with != and !==, the branches swap
	// below). Where they differ, $x may still be a subclass of Dog, or a
	// Dog of a class it extends, and nothing is taken away, as PHPStan
	// takes nothing away.
	for _, side := range [][2]ast.Expr{{e.Left, e.Right}, {e.Right, e.Left}} {
		if obj, class, ok := x.classIdentity(side[0], side[1]); ok {
			x.narrowPath(then, obj, types.Intersect(x.pathType(obj, env), class, x.p()), true)
		}
	}
	// `$x === []` / `$x !== []`, the empty array on either side. A value
	// loosely unlike the empty array is truthy to PHPStan, which decides a
	// test of its truthiness there, whatever its PHP type.
	for _, side := range []struct {
		target ast.Expr
		t      types.Type
		other  ast.Expr
	}{{e.Left, lt, e.Right}, {e.Right, rt, e.Left}} {
		if !isEmptyArrayLit(side.other) {
			continue
		}
		native := x.nativeOr(side.target, side.t, env)
		x.narrowPathWith(then, side.target, side.t, emptyArray, false)
		if !types.IsSubtype(types.Shape{}, boundsOf(side.t), x.p()) {
			// A value that cannot be the empty array: PHPStan takes
			// nothing from PHP's type where the test fails.
			x.narrowPath(els, side.target, nonEmptyArray(side.t), false)
			break
		}
		x.narrowPathWith(els, side.target, side.t, nonEmptyArray, false)
		// Loosely unlike the empty array is truthy of an array; 0, 0.0, ''
		// and '0' are unlike it too in PHP 8, and PHPStan decides nothing
		// of a type with null or false beside the arrays either.
		if !strict && onlyArrays(side.t) && onlyArrays(native) {
			x.markFound(els, side.target, 1)
		}
		break
	}
	if negate {
		return els, then
	}
	return then, els
}

// looselyNull is what of t is == null in PHP 8: its falsy values but a
// string other than the empty string, which is what null is compared
// with a string as ('0' == null is false, '0' == false is true).
func looselyNull(t types.Type) types.Type {
	return types.Map(types.Falsy(t), func(m types.Type) types.Type {
		if s, ok := m.(types.StringLit); ok && s.V != "" {
			return types.TNever
		}
		return m
	})
}

// looselyNotNull is what of t is != null in PHP 8: its truthy values and
// the string '0'.
func looselyNotNull(t types.Type) types.Type {
	return types.Map(t, func(m types.Type) types.Type {
		if s, ok := m.(types.StringLit); ok && s.V == "0" {
			return m
		}
		return types.Truthy(m)
	})
}

// isCall reports a function, method or static call, parentheses aside.
func isCall(e ast.Expr) bool {
	for {
		p, ok := e.(*ast.Paren)
		if !ok {
			break
		}
		e = p.Expr
	}
	switch e.(type) {
	case *ast.Call, *ast.MethodCall, *ast.StaticCall:
		return true
	}
	return false
}

// gettypeNames are the names gettype() gives the types it tells apart
// exactly: the value is of the type when, and only when, the name is
// this one (PHPStan's TypeSpecifier narrows on the same names).
var gettypeNames = map[string]types.Type{
	"boolean": types.TBool,
	"integer": types.TInt,
	"double":  types.TFloat,
	"string":  types.TString,
	"array":   types.TArray,
	"object":  types.TObject,
	"NULL":    types.TNull,
}

// classIdentity reads one side of a comparison as the class of an object,
// `$x::class` or get_class($x), and the other as a class written
// `Dog::class` (or self::class, parent::class): the object and the class.
// In a trait's body self::class narrows to the trait's own type, the self
// of its signatures.
// PHPStan narrows by nothing else: not by a class's name in a string, by
// another object's class or by a class-string value, and not by
// static::class, the class of the call.
func (x *fnCtx) classIdentity(side, other ast.Expr) (ast.Expr, types.Type, bool) {
	obj := x.objectOfClass(side)
	if obj == nil {
		return nil, nil, false
	}
	class, ok := x.writtenClass(other)
	return obj, class, ok
}

// objectOfClass is $x of `$x::class` or get_class($x), nil for any other
// expression.
func (x *fnCtx) objectOfClass(e ast.Expr) ast.Expr {
	e = unparen(e)
	if obj := classOfSubject(e); obj != nil {
		return obj
	}
	c, ok := e.(*ast.Call)
	if !ok || c.Args == nil || c.Args.FirstClassCallable || c.Args.Partial() || len(c.Args.Args) != 1 {
		return nil
	}
	n, ok := c.Callee.(*ast.Name)
	if !ok {
		return nil
	}
	if fn := x.lookupFunction(n); fn == nil || !strings.EqualFold(fn.Name, "get_class") {
		return nil
	}
	a := c.Args.Args[0]
	if a.Unpack || a.Value == nil || a.Name != nil && a.Name.Name != "object" {
		return nil
	}
	return a.Value
}

// writtenClass is the class of `Dog::class`, self::class or
// parent::class, as an object type; false for static::class, a class not
// known and any other expression.
func (x *fnCtx) writtenClass(e ast.Expr) (types.Type, bool) {
	c, ok := unparen(e).(*ast.ClassConstFetch)
	if !ok {
		return nil, false
	}
	if id, ok := c.Name.(*ast.Ident); !ok || !strings.EqualFold(id.Name, "class") {
		return nil, false
	}
	n, ok := c.Class.(*ast.Name)
	if !ok {
		return nil, false
	}
	switch specialClassName(n) {
	case "static":
		return nil, false
	case "self":
		if x.class == nil {
			return nil, false
		}
		return types.NewClass(x.class.Name), true
	case "parent":
		if x.class == nil || x.class.ParentClass() == nil {
			return nil, false
		}
		return types.NewClass(x.class.ParentClass().Name), true
	}
	name := x.res.ClassName(n)
	if x.p().Class(name) == nil {
		return nil, false // a class not known narrows nothing: its name is reported already
	}
	return types.NewClass(name), true
}

// unknownClassName reports `Missing::class` for a class the program does
// not know. PHPStan reads it as the name of some class, which may be any
// class's subclass, so that no comparison of it is always false; the
// class not known is the one finding.
func (x *fnCtx) unknownClassName(e ast.Expr) bool {
	c, ok := unparen(e).(*ast.ClassConstFetch)
	if !ok {
		return false
	}
	if id, ok := c.Name.(*ast.Ident); !ok || !strings.EqualFold(id.Name, "class") {
		return false
	}
	n, ok := c.Class.(*ast.Name)
	return ok && specialClassName(n) == "" && x.p().Class(x.res.ClassName(n)) == nil
}

// gettypeArg reports a call to PHP's gettype() and the value it names.
func gettypeArg(e ast.Expr) (ast.Expr, bool) {
	for {
		p, ok := e.(*ast.Paren)
		if !ok {
			break
		}
		e = p.Expr
	}
	c, ok := e.(*ast.Call)
	if !ok || c.Args == nil || c.Args.FirstClassCallable || c.Args.Partial() || len(c.Args.Args) != 1 {
		return nil, false
	}
	n, ok := c.Callee.(*ast.Name)
	if !ok || len(n.Parts) != 1 || !strings.EqualFold(n.Parts[0], "gettype") {
		return nil, false
	}
	a := c.Args.Args[0]
	if a.Unpack || a.Value == nil || a.Name != nil && a.Name.Name != "value" {
		return nil, false
	}
	return a.Value, true
}

// pregMatchCall reports a call to PHP's preg_match() with a pattern and a
// subject.
func pregMatchCall(e ast.Expr) (*ast.Call, bool) {
	for {
		p, ok := e.(*ast.Paren)
		if !ok {
			break
		}
		e = p.Expr
	}
	c, ok := e.(*ast.Call)
	if !ok || c.Args == nil || c.Args.FirstClassCallable || len(c.Args.Args) < 2 {
		return nil, false
	}
	n, ok := c.Callee.(*ast.Name)
	if !ok || len(n.Parts) != 1 || !strings.EqualFold(n.Parts[0], "preg_match") {
		return nil, false
	}
	for _, a := range c.Args.Args[:2] {
		if a.Name != nil || a.Unpack || a.Value == nil {
			return nil, false
		}
	}
	return c, true
}

// pregNarrow gives the subject of a preg_match() that matched, in then,
// the type PHPStan gives it: a non-empty-string, when it is a string and
// every match of its constant pattern consumes a character (regex.go).
func (x *fnCtx) pregNarrow(c *ast.Call, then *state) {
	subject := c.Args.Args[1].Value
	st := x.pathType(subject, then)
	if types.IsMixed(st) || !types.IsSubtype(st, types.TString, x.p()) {
		return
	}
	patterns := types.Members(x.pathType(c.Args.Args[0].Value, then))
	if len(patterns) == 0 {
		return
	}
	for _, m := range patterns {
		lit, ok := m.(types.StringLit)
		if !ok || !regexConsumes(lit.V) {
			return
		}
	}
	x.narrowPath(then, subject, types.Intersect(st, types.String{NonEmpty: true}, x.p()), false)
}

// coalesceCompared narrows the left operand of a `??` compared strictly
// with one literal; see comparison.
func (x *fnCtx) coalesceCompared(then, els *state, side ast.Expr, other types.Type, strict bool, env *state) {
	for {
		p, ok := side.(*ast.Paren)
		if !ok {
			break
		}
		side = p.Expr
	}
	co, ok := side.(*ast.Binary)
	if !ok || co.Op != token.T_COALESCE || !strict || !oneValue(other) {
		return
	}
	saved := x.c.mark() // both operands were typed with the comparison already
	def := x.exprLenient(co.Right, env)
	inner := types.StripNull(x.exprQuiet(co.Left, env))
	x.c.rollback(saved)
	switch {
	case types.IsMixed(def) || types.IsMixed(inner):
	case !types.Overlaps(def, other, x.p()):
		x.narrowPath(then, co.Left, types.Intersect(inner, other, x.p()), true)
	case oneValue(def):
		x.narrowPath(els, co.Left, x.subtract(inner, other, x.p()), true)
	}
}

func isNullType(t types.Type) bool {
	_, ok := t.(types.Null)
	return ok
}

// isLiteralLike reports whether narrowing against t is meaningful.
func isLiteralLike(t types.Type) bool {
	for _, m := range types.Members(t) {
		switch m := m.(type) {
		case types.Null, types.BoolLit, types.StringLit, types.FloatLit, types.EnumCase, types.Bool:
		case types.Int:
			if m.Lo != m.Hi {
				return false
			}
		case types.Shape:
			if len(m.Entries) > 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// oneValue reports a literal-like type of one value, which a strict
// comparison that fails rules out: a literal, null, an enum case, the
// empty array. bool is two values, true and false, and NAN is no value a
// comparison finds: NAN !== NAN.
func oneValue(t types.Type) bool {
	ms := types.Members(t)
	if len(ms) != 1 || !isLiteralLike(t) {
		return false
	}
	switch m := ms[0].(type) {
	case types.Bool:
		return false
	case types.FloatLit:
		return !math.IsNaN(m.V)
	}
	return true
}

func isEmptyArrayLit(e ast.Expr) bool {
	a, ok := e.(*ast.ArrayLit)
	return ok && len(a.Items) == 0
}

func emptyArray(t types.Type) types.Type {
	return types.Map(t, func(m types.Type) types.Type {
		switch m := m.(type) {
		case types.Array:
			if m.NonEmpty {
				return types.TNever
			}
			return types.Shape{List: m.List}
		case types.Shape:
			for _, e := range m.Entries {
				if !e.Optional {
					return types.TNever
				}
			}
			return types.Shape{List: m.List}
		}
		return m
	})
}

func nonEmptyArray(t types.Type) types.Type {
	return types.Map(t, func(m types.Type) types.Type {
		switch m := m.(type) {
		case types.Array:
			m.NonEmpty = true
			return m
		case types.Shape:
			return types.NonEmptyShape(m)
		}
		return m
	})
}

// countAtLeast is t where count() gives at least n: a sealed shape whose
// keys are 0, 1, … in order and has no more than n entries holds them all,
// its optional ones included, as PHPStan has it (`count($p) === 2` on
// `array{0: string, 1?: string}`). PHPStan narrows no other shape by a
// count, neither a shape with other keys nor a longer one by its first n.
func countAtLeast(t types.Type, n int64) types.Type {
	return types.Map(t, func(m types.Type) types.Type {
		s, ok := m.(types.Shape)
		if !ok || s.Unsealed || n < int64(len(s.Entries)) {
			return m
		}
		for i, e := range s.Entries {
			if !e.IsInt || e.IntKey != int64(i) {
				return m
			}
		}
		entries := append([]types.ShapeEntry{}, s.Entries...)
		for i := range entries {
			entries[i].Optional = false
		}
		s.Entries = entries
		return s
	})
}

// countComparison is a comparison of count($x) with an integer literal,
// read as count($x) <op> n whichever side the call is written on.
type countComparison struct {
	arg ast.Expr   // what is counted
	op  token.Kind // the comparison with the call on the left
	n   int64
}

// countCompare recognises count($x) <op> N and N <op> count($x) with a
// literal N, parentheses aside; N < count($x) comes back mirrored, as
// count($x) > N, so that both spellings narrow alike. The call is PHP's
// count() or its alias sizeof() as the call resolves them (a namespace's
// own count() is not it), and what it counts is its first argument,
// positional or named $value, the one PHPStan narrows: a spread, a
// placeholder or a first-class callable counts nothing yet.
func (x *fnCtx) countCompare(e *ast.Binary) (countComparison, bool) {
	op := e.Op
	call, ok := unparen(e.Left).(*ast.Call)
	lit, ok2 := unparen(e.Right).(*ast.IntLit)
	if !ok || !ok2 {
		call, ok = unparen(e.Right).(*ast.Call)
		lit, ok2 = unparen(e.Left).(*ast.IntLit)
		if !ok || !ok2 {
			return countComparison{}, false
		}
		op = flipOrdering(op)
	}
	n, isName := call.Callee.(*ast.Name)
	if !isName || call.Args == nil || call.Args.Closure() || len(call.Args.Args) == 0 {
		return countComparison{}, false
	}
	first := call.Args.Args[0]
	if first.Value == nil || first.Unpack || first.Name != nil && first.Name.Name != "value" {
		return countComparison{}, false
	}
	fn := x.lookupFunction(n)
	if fn == nil || !strings.EqualFold(fn.Name, "count") && !strings.EqualFold(fn.Name, "sizeof") {
		return countComparison{}, false
	}
	v, ok := types.IsIntLit(intLitType(lit.Raw))
	if !ok {
		return countComparison{}, false
	}
	return countComparison{arg: first.Value, op: op, n: v}, true
}

// countNarrow narrows what count($x) counts in env, where count($x) <op> n
// holds: to an empty array where the count can only be 0, to a non-empty
// one where it is at least 1, and not at all where it may be either, or
// where the comparison never holds (count($x) < 0). Members that are not
// arrays (a Countable) stay.
func (x *fnCtx) countNarrow(env *state, c countComparison, op token.Kind, at types.Type) {
	lo, hi := int64(0), int64(math.MaxInt64) // count()'s own range
	switch op {
	case token.Kind('>'):
		if c.n == math.MaxInt64 {
			return
		}
		lo = max(lo, c.n+1)
	case token.T_IS_GREATER_OR_EQUAL:
		lo = max(lo, c.n)
	case token.Kind('<'):
		if c.n == math.MinInt64 {
			return
		}
		hi = c.n - 1
	case token.T_IS_SMALLER_OR_EQUAL:
		hi = c.n
	default:
		return
	}
	switch {
	case lo > hi:
	case hi == 0:
		x.narrowPathWith(env, c.arg, at, emptyArray, false)
	case lo >= 1:
		x.narrowPathByFlow(env, c.arg, at, func(t types.Type) types.Type { return countAtLeast(nonEmptyArray(t), lo) }, false)
	}
}

// ordering narrows count($x) > 0 and similar.
func (x *fnCtx) ordering(e *ast.Binary, env *state) (then, els *state) {
	lt := x.expr(e.Left, env, nil)
	rt := x.expr(e.Right, env, nil)
	x.condValueType = types.TBool
	x.objectNumberComparison(e.Op, lt, rt, e.S)
	then, els = env.clone(), env.clone()
	// A range from a docblock (`@param positive-int`) is not certain: PHP
	// may still pass what the check refuses (checker.md §9). What PHP
	// guarantees of the operands decides, as the native types decide it to
	// PHPStan: a native int narrowed by a test, or computed from count().
	nl, nr := x.nativeOr(e.Left, lt, env), x.nativeOr(e.Right, rt, env)
	if li, ok := nl.(types.Int); ok && intOnly(lt) {
		if ri, ok := nr.(types.Int); ok && intOnly(rt) {
			if always, value := orderingOutcome(e.Op, li, ri); always {
				x.report(e.S, P2402, "comparison between %s and %s is always %v", x.typeName(lt), x.typeName(rt), value)
				if value {
					els.dead = true
				} else {
					then.dead = true
				}
			}
		}
	}
	x.countedOffset(then, e, e.Op, env)
	x.countedOffset(els, e, negateOrdering(e.Op), env)
	c, ok := x.countCompare(e)
	if !ok {
		x.lengthNarrow(then, e, e.Op, env)
		x.lengthNarrow(els, e, negateOrdering(e.Op), env)
		x.rangeNarrow(then, e.Left, lt, rt, e.Op)
		x.rangeNarrow(then, e.Right, rt, lt, flipOrdering(e.Op))
		x.rangeNarrow(els, e.Left, lt, rt, negateOrdering(e.Op))
		x.rangeNarrow(els, e.Right, rt, lt, negateOrdering(flipOrdering(e.Op)))
		return then, els
	}
	at := x.pathType(c.arg, env)
	x.countNarrow(then, c, c.op, at)
	x.countNarrow(els, c, negateOrdering(c.op), at)
	return then, els
}

// countedOffset records, where `$i < count($list)` holds by op (or
// `count($list) > $i`, the comparison seen from the other side), that
// `$list[$i]` is there, as PHPStan's comparison narrowing infers it
// (BinaryOpHandler): $list a list, and $i an int that is not negative and
// no constant. So does `$i < count($list) - $n` and `$i <= count($list) -
// $n` with $n at least 1. A test that fails, `$i >= count($list)` before a
// return, holds the other comparison where it does not hold. The offset
// is a path: whatever changes $list or $i forgets it (state.set), and a
// write at it keeps the list a list (assignIndex's existing).
func (x *fnCtx) countedOffset(env *state, e *ast.Binary, op token.Kind, at *state) {
	if env.dead {
		return
	}
	idx, right := e.Left, e.Right
	switch op {
	case token.Kind('>'), token.T_IS_GREATER_OR_EQUAL:
		idx, right = e.Right, e.Left
		op = flipOrdering(op)
	}
	if op != token.Kind('<') && op != token.T_IS_SMALLER_OR_EQUAL {
		return
	}
	arg, ok := x.countedArg(right)
	if !ok {
		// `count($list) - $n`, $n at least 1.
		m, isMinus := unparen(right).(*ast.Binary)
		if !isMinus || m.Op != token.Kind('-') {
			return
		}
		if arg, ok = x.countedArg(m.Left); !ok {
			return
		}
		if n, isInt := x.pathType(m.Right, at).(types.Int); !isInt || n.Lo < 1 {
			return
		}
	} else if op != token.Kind('<') {
		return // `$i <= count($list)` may be one past the end
	}
	i, isInt := x.pathType(idx, at).(types.Int)
	if !isInt || i.Lo < 0 || i.Lo == i.Hi || !allLists(x.pathType(arg, at)) {
		return
	}
	if key, ok := x.pathKey(&ast.Index{S: e.S, Array: arg, Index: idx}); ok {
		env.setProvedPath(key, x.valuesOf(arg, at))
	}
}

// countedArg is what count($x) or sizeof($x) counts, PHP's own as the
// call resolves it, in its normal mode: the expression's first argument.
func (x *fnCtx) countedArg(e ast.Expr) (ast.Expr, bool) {
	call, ok := unparen(e).(*ast.Call)
	if !ok {
		return nil, false
	}
	n, isName := call.Callee.(*ast.Name)
	if !isName || call.Args == nil || call.Args.Closure() || len(call.Args.Args) != 1 {
		return nil, false
	}
	first := call.Args.Args[0]
	if first.Value == nil || first.Unpack || first.Name != nil && first.Name.Name != "value" {
		return nil, false
	}
	fn := x.lookupFunction(n)
	if fn == nil || !strings.EqualFold(fn.Name, "count") && !strings.EqualFold(fn.Name, "sizeof") {
		return nil, false
	}
	return first.Value, true
}

// allLists reports a type every value of which is a list (isList),
// PHPStan's isList() yes.
func allLists(t types.Type) bool {
	members := types.Members(t)
	for _, m := range members {
		if !isList(m) {
			return false
		}
	}
	return len(members) > 0
}

// lengthNarrow narrows what strlen() or mb_strlen() measures where its
// result compared with an int literal (`strlen($s) > 3`, `0 < strlen($s)`)
// holds by op and leaves at least one character: the string is non-empty,
// as PHPStan has it, so a strlen() above zero of `$a['k']` with the empty
// string for a default finds the offset set.
func (x *fnCtx) lengthNarrow(env *state, e *ast.Binary, op token.Kind, at *state) {
	call, ok := unparen(e.Left).(*ast.Call)
	lit, ok2 := unparen(e.Right).(*ast.IntLit)
	if !ok || !ok2 {
		call, ok = unparen(e.Right).(*ast.Call)
		lit, ok2 = unparen(e.Left).(*ast.IntLit)
		if !ok || !ok2 {
			return
		}
		op = flipOrdering(op)
	}
	n, isName := call.Callee.(*ast.Name)
	if !isName || call.Args == nil || call.Args.Closure() || len(call.Args.Args) == 0 {
		return
	}
	arg := call.Args.Args[0]
	if arg.Value == nil || arg.Unpack || arg.Name != nil {
		return
	}
	fn := x.lookupFunction(n)
	if fn == nil || !strings.EqualFold(fn.Name, "strlen") && !strings.EqualFold(fn.Name, "mb_strlen") {
		return
	}
	v, ok := types.IsIntLit(intLitType(lit.Raw))
	if !ok {
		return
	}
	if op == token.Kind('>') && v >= 0 || op == token.T_IS_GREATER_OR_EQUAL && v >= 1 {
		t := x.pathType(arg.Value, at)
		x.narrowPath(env, arg.Value, types.Intersect(t, types.String{NonEmpty: true}, x.p()), false)
	}
}

// rangeNarrow narrows an int compared with an int by `<`, `>`, `<=` or `>=`
// to the range the comparison leaves it: after `$port < 1 || $port > 65535`
// has returned, $port is int<1, 65535>, as PHPStan says. The bound is the
// other operand's range; `$x < $y` with $y in int<0, 10> leaves $x at most 9
// when true and at least 0 when false. Members of $x that are not int (a
// null PHP would compare as 0) stay.
func (x *fnCtx) rangeNarrow(env *state, target ast.Expr, t, bound types.Type, op token.Kind) {
	if env.dead {
		return
	}
	b, ok := bound.(types.Int)
	if !ok {
		return
	}
	lo, hi, ok := orderingBounds(op, b)
	if !ok {
		return
	}
	out, narrowed := clipInts(t, lo, hi)
	// The PHP type of a variable a docblock refines is narrowed by the
	// comparison too, as PHPStan narrows the native type, by the bound as
	// typed: `@param int<0, max> $a` over `int $a`, `$a > 0` makes PHP's
	// int an int<1, max>; so is the int behind a type parameter, which
	// the comparison leaves as it is.
	if native := x.nativeVar(target, env); native != nil {
		clipped, nativeNarrowed := clipInts(native, lo, hi)
		// PHP's type loses the null, the bools and the 0.0 the comparison
		// rules out too, as PHPStan narrows the native type by the type
		// the bound's getGreaterType() and its kin give: `$a > 0` of a
		// bool leaves true, of an ?int an int<1, max>, of a ?Row a Row,
		// under `@param T $a` as well. Where they are all it held, `$a >
		// -1` of a bool, it stays: a PHP type of nothing would make the
		// variable certain, and a type parameter's type decide the tests
		// PHP never reaches.
		if away := comparedAway(op, b); away != nil {
			rest := x.subtract(clipped, away, x.p())
			if !types.Equal(rest, clipped) && !isNeverType(rest) {
				clipped, nativeNarrowed = rest, true
			}
		}
		if narrowed || nativeNarrowed {
			x.narrowPathNative(env, target, out, clipped, false)
		}
		return
	}
	if narrowed {
		x.narrowPath(env, target, out, false)
	}
}

// leavesNothing reports a literal of which PHPStan leaves nothing of the
// native type where an identity with it fails, the docblock's type being
// that literal: an int, a string, a float or an enum case, not true, false
// or null, of which it keeps the rest of the type.
func leavesNothing(t types.Type) bool {
	switch t.(type) {
	case types.Int, types.StringLit, types.FloatLit, types.EnumCase:
		return true
	}
	return false
}

// comparedAway is what PHPStan takes from a value `$x op b` holds of
// besides the ints out of range, b an int: the null, false, true and 0.0
// PHP's loose comparison with b rules out, as its getSmallerType(),
// getSmallerOrEqualType(), getGreaterType() and getGreaterOrEqualType()
// of a constant int and of an int range give them. nil where it takes
// none of them.
func comparedAway(op token.Kind, b types.Int) types.Type {
	constant := b.Lo == b.Hi
	zero := constant && b.Lo == 0
	// A range all of whose values are truthy, as PHPStan asks of one.
	signed := !constant && (b.Lo != math.MinInt64 && b.Lo > 0 || b.Hi != math.MaxInt64 && b.Hi < 0)
	falsy := []types.Type{types.TNull, types.TFalse}
	var away []types.Type
	switch op {
	case token.Kind('<'):
		away = append(away, types.TTrue)
		if zero {
			away = append(away, types.TNull, types.TFalse, types.FloatLit{V: 0})
		}
	case token.T_IS_SMALLER_OR_EQUAL:
		if zero {
			away = append(away, types.TTrue)
		}
	case token.Kind('>'):
		away = append(away, falsy...)
		if constant {
			away = append(away, types.FloatLit{V: 0})
		}
		if constant && !zero || signed {
			away = append(away, types.TTrue)
		}
	case token.T_IS_GREATER_OR_EQUAL:
		if constant && !zero {
			away = append(away, types.TNull, types.TFalse, types.FloatLit{V: 0})
		}
		if signed {
			away = append(away, falsy...)
		}
	}
	if len(away) == 0 {
		return nil
	}
	return types.MakeUnion(away...)
}

// orderingBounds is what `$x op b` says of $x, the bounds of an int range;
// false for an operator that says nothing so.
func orderingBounds(op token.Kind, b types.Int) (lo, hi int64, ok bool) {
	lo, hi = math.MinInt64, math.MaxInt64
	switch op {
	case token.Kind('<'):
		if b.Hi == math.MinInt64 {
			return 0, 0, false
		}
		hi = b.Hi - 1
	case token.T_IS_SMALLER_OR_EQUAL:
		hi = b.Hi
	case token.Kind('>'):
		if b.Lo == math.MaxInt64 {
			return 0, 0, false
		}
		lo = b.Lo + 1
	case token.T_IS_GREATER_OR_EQUAL:
		lo = b.Lo
	default:
		return 0, 0, false
	}
	return lo, hi, true
}

// clipInts is t with its integers within [lo, hi], never where none is,
// and whether anything changed.
func clipInts(t types.Type, lo, hi int64) (types.Type, bool) {
	var out []types.Type
	narrowed := false
	for _, m := range types.Members(t) {
		i, ok := m.(types.Int)
		if !ok {
			out = append(out, m)
			continue
		}
		i.Lo, i.Hi = max(i.Lo, lo), min(i.Hi, hi)
		if i.Lo > i.Hi {
			narrowed = true
			continue // nothing of this member satisfies the comparison
		}
		narrowed = narrowed || i != m
		out = append(out, i)
	}
	if len(out) == 0 {
		return types.Never{}, narrowed
	}
	return types.MakeUnion(out...), narrowed
}

// flipOrdering turns `N < $x` into `$x > N`: the comparison seen from the
// right operand.
func flipOrdering(op token.Kind) token.Kind {
	switch op {
	case token.Kind('<'):
		return token.Kind('>')
	case token.Kind('>'):
		return token.Kind('<')
	case token.T_IS_SMALLER_OR_EQUAL:
		return token.T_IS_GREATER_OR_EQUAL
	case token.T_IS_GREATER_OR_EQUAL:
		return token.T_IS_SMALLER_OR_EQUAL
	}
	return op
}

// negateOrdering is the comparison that holds when op does not.
func negateOrdering(op token.Kind) token.Kind {
	switch op {
	case token.Kind('<'):
		return token.T_IS_GREATER_OR_EQUAL
	case token.Kind('>'):
		return token.T_IS_SMALLER_OR_EQUAL
	case token.T_IS_SMALLER_OR_EQUAL:
		return token.Kind('>')
	case token.T_IS_GREATER_OR_EQUAL:
		return token.Kind('<')
	}
	return op
}

// instanceofCond narrows on instanceof and reports always-true/false.
func (x *fnCtx) instanceofCond(e *ast.Instanceof, env *state) (then, els *state) {
	t := x.expr(e.Expr, env, nil)
	target := x.instanceofTarget(e, env)
	x.condValueType = types.TBool
	then, els = env.clone(), env.clone()
	if target == nil {
		return then, els
	}
	_, literalClass := e.Class.(*ast.Name)
	if c, ok := target.(types.Class); ok && literalClass && !types.IsMixed(t) && !x.traitTyped(target) {
		// No object is an instance of a trait, whatever classes use it:
		// PHP's instanceof is false, as PHPStan reports it.
		if cl := x.p().Class(c.Name); cl != nil && cl.Kind == ast.KindTrait {
			x.condValueType = types.TFalse
			x.report(e.S, P2306, "%s is never an instance of %s", x.typeName(t), x.typeName(target))
			x.narrowPath(then, e.Expr, types.Intersect(t, target, x.p()), true) // an object read as the trait, as PHPStan reads it
			return then, els
		}
	}
	if nt := x.nativeOr(e.Expr, t, env); !types.IsMixed(t) && literalClass && !x.traitTyped(t) && !x.traitTyped(target) {
		// `$x instanceof $class` with a class-string<Foo> tests for a
		// subclass the string names: never decided here, as PHPStan.
		if _, isObject := target.(types.Object); !isObject {
			switch {
			case types.IsSubtype(t, target, x.p()) && !isParamType(t):
				x.condValueType = types.TTrue
				if !types.IsMixed(nt) && types.IsSubtype(nt, target, x.p()) {
					x.report(e.S, P2306, "%s is always an instance of %s", x.typeName(t), x.typeName(target))
				}
			case !types.Overlaps(t, target, x.p()):
				x.condValueType = types.TFalse
				if !types.IsMixed(nt) && !types.Overlaps(nt, target, x.p()) {
					x.report(e.S, P2306, "%s is never an instance of %s", x.typeName(t), x.typeName(target))
				}
			}
		}
	}
	var nthen, nels types.Type
	if nold := x.nativeVar(e.Expr, env); nold != nil {
		nthen, nels = types.Intersect(nold, target, x.p()), x.subtract(nold, target, x.p())
	}
	x.narrowPathNative(then, e.Expr, types.Intersect(t, target, x.p()), nthen, true)
	x.narrowPathNative(els, e.Expr, x.subtract(t, target, x.p()), nels, false)
	return then, els
}

func isParamType(t types.Type) bool {
	for _, m := range types.Members(t) {
		if _, ok := m.(types.Param); ok {
			return true
		}
	}
	return false
}

// instanceofTarget resolves the right-hand side of instanceof to a type.
func (x *fnCtx) instanceofTarget(e *ast.Instanceof, env *state) types.Type {
	switch c := e.Class.(type) {
	case *ast.Name:
		if specialClassName(c) == "parent" && x.inTraitBody() {
			if parents := x.traitParents(c.S); len(parents) > 0 {
				return classTypes(parents)
			}
			return types.TObject
		}
		if specialClassName(c) == "parent" && x.class != nil {
			if pc := x.class.ParentClass(); pc != nil {
				return types.Class{Name: pc.Name}
			}
		}
		// instanceof with a class the running PHP lacks is false, not an
		// error: no library check.
		saved := x.nameOnly
		x.nameOnly = true
		t, _ := x.classRefType(c, c.S)
		x.nameOnly = saved
		return types.StripNull(t)
	default:
		ct := x.expr(e.Class, env, nil)
		var out []types.Type
		for _, m := range types.Members(ct) {
			switch m := m.(type) {
			case types.ClassString:
				if m.Of != nil {
					out = append(out, m.Of)
				} else {
					out = append(out, types.TObject)
				}
			case types.StringLit:
				out = append(out, types.Class{Name: m.V})
			case types.Class, types.Static, types.This:
				out = append(out, m)
			default:
				out = append(out, types.TObject)
			}
		}
		return types.MakeUnion(out...)
	}
}

// instanceofType types an instanceof used as a value.
func (x *fnCtx) instanceofType(e *ast.Instanceof, env *state) {
	then, els := x.instanceofCond(e, env)
	*env = *join(then, els)
}

// predicateTarget is the type an is_*() function tests for, nil for other
// names.
func predicateTarget(name string) types.Type {
	switch name {
	case "is_int", "is_integer", "is_long":
		return types.TInt
	case "is_float", "is_double":
		return types.TFloat
	case "is_string":
		return types.TString
	case "is_bool":
		return types.TBool
	case "is_array":
		return types.TArray
	case "is_object":
		return types.TObject
	case "is_null":
		return types.TNull
	case "is_iterable":
		return types.TIterable
	case "is_callable":
		return types.TCallable
	case "is_scalar":
		return types.TScalar
	case "is_numeric":
		return types.TNumeric
	case "is_countable":
		return types.MakeUnion(types.TArray, types.NewClass("Countable"))
	case "is_resource":
		return types.TResource
	}
	return nil
}

// predicateCall narrows on is_*() and the other predicate functions.
func (x *fnCtx) predicateCall(e *ast.Call, env *state) (then, els *state, ok bool) {
	n, isName := e.Callee.(*ast.Name)
	if !isName || e.Args == nil || len(e.Args.Args) == 0 || e.Args.FirstClassCallable {
		return nil, nil, false
	}
	if len(n.Parts) > 1 && n.Kind != ast.NameFullyQualified {
		return nil, nil, false
	}
	// "" for a function of the project's, `\App\is_int()` or `is_int()` in
	// a namespace that declares one: no case below is it, and its own
	// @phpstan-assert, if any, says what it proves.
	name := x.phpFunction(n)
	arg := e.Args.Args[0].Value
	target := predicateTarget(name)
	if target == nil {
		switch name {
		case "is_a", "is_subclass_of":
			if len(e.Args.Args) < 2 {
				return nil, nil, false
			}
			x.call(e, env, nil)
			ct := x.pathType(e.Args.Args[1].Value, env)
			// One class or several, `self::class` in a trait two classes
			// use: the subject is one of them where the test holds, and
			// not the one it is tested against, whichever that is, where
			// it fails, which only a single class says.
			var classes []types.Type
			for _, m := range types.Members(ct) {
				switch c := m.(type) {
				case types.StringLit:
					classes = append(classes, types.Class{Name: c.V})
				case types.ClassString:
					if c.Of != nil {
						classes = append(classes, c.Of)
					} else {
						classes = append(classes, types.TObject) // some class: the subject is an object, or a class-string
					}
				case types.String:
					classes = append(classes, types.TObject)
				default:
					classes = nil
				}
				if classes == nil {
					break
				}
			}
			var cls types.Type
			if classes != nil {
				cls = types.MakeUnion(classes...)
			}
			single := len(classes) == 1
			then, els = env.clone(), env.clone()
			x.condValueType = types.TBool
			if cls == nil {
				return then, els, true
			}
			at := x.pathType(arg, env)
			// $allow_string: false by default for is_a, true for
			// is_subclass_of; an argument that is not a literal may be
			// either, which the class-string reading covers.
			allowString := name == "is_subclass_of"
			if len(e.Args.Args) >= 3 {
				lit, ok := constName(e.Args.Args[2].Value)
				allowString = !ok || lit != "false"
			}
			if allowString {
				x.narrowPathWith(then, arg, at, func(t types.Type) types.Type {
					return types.Intersect(t, types.MakeUnion(cls, types.ClassString{Of: cls}), x.p())
				}, true)
			} else {
				x.narrowPathWith(then, arg, at, func(t types.Type) types.Type { return types.Intersect(t, cls, x.p()) }, true)
				if single {
					x.narrowPathWith(els, arg, at, func(t types.Type) types.Type { return x.subtract(t, cls, x.p()) }, false)
				}
			}
			return then, els, true
		case "mb_check_encoding":
			// Phaenon's one reading of a PHP call (design/strings.md §6,
			// checker.md §9): with the encoding a literal naming UTF-8,
			// bytes that pass are text, string&bytes, and bytes that fail
			// stay bytes. Another encoding, or none, which
			// mb_internal_encoding() decides at run time, narrows nothing.
			if len(e.Args.Args) != 2 || e.Args.Args[0].Name != nil || e.Args.Args[1].Name != nil || !utf8Literal(e.Args.Args[1].Value) {
				return nil, nil, false
			}
			x.call(e, env, nil)
			then, els = env.clone(), env.clone()
			x.condValueType = types.TBool
			at := x.pathType(arg, env)
			text := types.Map(at, func(m types.Type) types.Type {
				if _, binary := m.(types.Bytes); binary {
					return types.TTextBytes
				}
				return m
			})
			if !types.Equal(text, at) {
				x.narrowPath(then, arg, text, true)
			}
			return then, els, true
		case "array_key_exists", "key_exists":
			if len(e.Args.Args) < 2 {
				return nil, nil, false
			}
			x.call(e, env, nil)
			then, els = env.clone(), env.clone()
			x.condValueType = types.TBool
			keyT := x.pathType(arg, env)
			arrExpr := e.Args.Args[1].Value
			at := x.pathType(arrExpr, env)
			x.narrowPathByFlow(then, arrExpr, at, func(t types.Type) types.Type { return withKey(t, keyT, true) }, false)
			x.narrowPathByFlow(els, arrExpr, at, func(t types.Type) types.Type { return withKey(t, keyT, false) }, false)
			// `$r[$k]` is there where it holds, as isset($r[$k]) says,
			// whichever literal $k is, with the value of an entry it names.
			offset := &ast.Index{S: e.S, Array: arrExpr, Index: arg}
			if key, ok := x.pathKey(offset); ok {
				if _, known := then.getPath(key); !known {
					then.setPath(key, x.presentValue(offset, then))
				}
			}
			return then, els, true
		case "in_array":
			if len(e.Args.Args) < 3 || !isTrueLit(e.Args.Args[2].Value) {
				return nil, nil, false
			}
			x.call(e, env, nil)
			then, els = env.clone(), env.clone()
			x.condValueType = types.TBool
			at := x.pathType(arg, env)
			hay := x.pathType(e.Args.Args[1].Value, env)
			_, v, _ := types.IterableKV(hay, x.p())
			// PHP's type of a variable a docblock refines is narrowed by the
			// haystack too, as PHPStan narrows the native type.
			native := x.nativeVar(arg, env)
			if isLiteralLike(v) {
				if native != nil {
					x.narrowPathNative(then, arg, types.Intersect(at, v, x.p()), types.Intersect(native, v, x.p()), true)
					x.narrowPathNative(els, arg, x.subtract(at, v, x.p()), x.subtract(native, v, x.p()), false)
				} else {
					x.narrowPath(then, arg, types.Intersect(at, v, x.p()), true)
					x.narrowPath(els, arg, x.subtract(at, v, x.p()), false)
				}
			} else {
				x.narrowPathWith(then, arg, at, func(t types.Type) types.Type { return types.Intersect(t, v, x.p()) }, true)
			}
			// `in_array($x::class, [A::class, B::class], true)`: $x is an A
			// or a B, as each identity would make it (classIdentity).
			if obj := x.objectOfClass(arg); obj != nil {
				if list, ok := unparen(e.Args.Args[1].Value).(*ast.ArrayLit); ok && len(list.Items) > 0 {
					var classes []types.Type
					for _, it := range list.Items {
						if it == nil || it.Unpack || it.ByRef {
							classes = nil
							break
						}
						class, ok := x.writtenClass(it.Value)
						if !ok {
							classes = nil
							break
						}
						classes = append(classes, class)
					}
					if classes != nil {
						x.narrowPath(then, obj, types.Intersect(x.pathType(obj, env), types.MakeUnion(classes...), x.p()), true)
					}
				}
			}
			return then, els, true
		case "assert":
			then, els = x.cond(arg, env)
			x.condValueType = types.TBool
			return then, then.clone(), true
		case "method_exists", "property_exists":
			x.call(e, env, nil)
			x.condValueType = types.TBool
			then, els = env.clone(), env.clone()
			// `method_exists($o, 'toArray')`: on an `object` the member is
			// known from here on, as PHPStan's hasMethod / hasProperty.
			if len(e.Args.Args) >= 2 {
				if base, ok := x.pathKey(arg); ok {
					if lit, ok := e.Args.Args[1].Value.(*ast.StringLit); ok {
						then.setPath(memberProof(base, name == "method_exists", program.StringValue(lit)), types.TMixed)
					}
				}
			}
			return then, els, true
		case "function_exists":
			x.call(e, env, nil)
			x.condValueType = types.TBool
			return env.clone(), env.clone(), true
		default:
			// User functions with @phpstan-assert.
			fn := x.lookupFunction(n)
			if fn == nil || len(fn.Signature().Asserts) == 0 {
				return nil, nil, false
			}
			x.call(e, env, nil)
			then, els = x.applyAsserts(x.functionCallee(fn, e.Args), env)
			x.condValueType = types.TBool
			return then, els, true
		}
	}
	x.call(e, env, nil)
	x.condValueType = types.TBool
	at := x.pathType(arg, env)
	h := x.calledFrom()
	then, els = env.clone(), env.clone()
	var nthen, nels types.Type
	if nold := x.nativeVar(arg, env); nold != nil {
		nthen, nels = types.Intersect(nold, target, h), x.subtract(nold, target, h)
	}
	atElse := x.subtract(at, target, h)
	x.narrowPathNative(then, arg, types.Intersect(at, target, h), nthen, true)
	x.narrowPathNative(els, arg, atElse, nels, false)
	if isNullType(target) {
		// Where is_null() fails the value is not null. Other predicates are
		// not exact both ways: is_resource() fails on a closed resource.
		x.excluded(els, arg, target)
	}
	nt := x.nativeOr(arg, at, env)
	if !types.IsMixed(at) && (!x.traitTyped(at) || name == "is_callable" && callableArray(at)) {
		held := x.heldExpression(arg, env)
		// A test is always true where it leaves nothing for its false
		// branch: a callable's array form that may name no method is taken
		// where a callable is expected and still leaves itself there. The
		// array written in the call, `is_callable([$o, 'm'])`, is a test of
		// the method in PHPStan (method_exists()), which never calls it
		// always true.
		inline := arg
		for {
			p, ok := inline.(*ast.Paren)
			if !ok {
				break
			}
			inline = p.Expr
		}
		_, literal := inline.(*ast.ArrayLit)
		if _, isNever := types.Intersect(at, target, h).(types.Never); isNever {
			x.condValueType = types.TFalse
			if _, never := types.Intersect(nt, target, h).(types.Never); never && !types.IsMixed(nt) && !held {
				x.report(e.S, P2402, "%s() on %s is always false", name, x.typeName(at))
			}
		} else if types.IsSubtype(at, target, h) && isNeverType(atElse) && !isParamType(at) {
			x.condValueType = types.TTrue
			if !types.IsMixed(nt) && types.IsSubtype(nt, target, h) && isNeverType(x.subtract(nt, target, h)) && !held && !(literal && name == "is_callable") {
				x.report(e.S, P2402, "%s() on %s is always true", name, x.typeName(at))
			}
		}
	}
	return then, els, true
}

// callableArray reports the array form of a callable, [self::class, 'm']
// or [$this, 'm']. In a trait's body its first entry is the trait's own
// type or name (traitTyped), and the test is still decided: it is answered
// in the scope of each class using the trait and only where every one
// answers alike (types.CalledFromTrait), which is the one way a type test
// in a trait is decided for the classes it serves.
func callableArray(t types.Type) bool {
	s, ok := t.(types.Shape)
	if !ok || len(s.Entries) != 2 {
		return false
	}
	for _, e := range s.Entries {
		if !e.IsInt || e.IntKey < 0 || e.IntKey > 1 {
			return false
		}
	}
	return true
}

// calledFrom is the program as a test of a callable made in this body
// sees it: with the class whose scope the body runs in and whether it has
// $this (types.CalledFrom). A trait's body runs in the scope of each class
// that uses it, through another trait too, but for one whose own method
// replaces the trait's (runsBody), as traitUserConstants reads them
// (types.CalledFromTrait). An anonymous class is asked of the hierarchy by
// no name, and its scope is not known.
func (x *fnCtx) calledFrom() types.Hierarchy {
	c := x.class
	switch {
	case c == nil || c.Anonymous:
		return types.CalledFrom(x.p(), "", !x.static)
	case c.Kind == ast.KindTrait:
		method := x.method
		for e := x; method == nil && e.enclosing != nil; e = e.enclosing {
			method = e.enclosing.method
		}
		seen := map[string]bool{}
		var users []string
		var walk func(t *program.Class)
		walk = func(t *program.Class) {
			if seen[strings.ToLower(t.Name)] {
				return
			}
			seen[strings.ToLower(t.Name)] = true
			for _, u := range x.p().TraitUsers(t.Name) {
				u.Signature()
				switch {
				case method != nil && !runsBody(u, method):
				case u.Kind == ast.KindTrait:
					walk(u)
				default:
					users = append(users, u.Name)
				}
			}
		}
		walk(c)
		return types.CalledFromTrait(x.p(), c.Name, users, !x.static)
	}
	return types.CalledFrom(x.p(), c.Name, !x.static)
}

// subtract is types.Subtract with enums expanded into their cases first, so
// that removing Suit::Hearts from Suit leaves the other cases.
func (x *fnCtx) subtract(t, target types.Type, h types.Hierarchy) types.Type {
	return types.Subtract(x.expandEnums(t), target, h)
}

func (x *fnCtx) expandEnums(t types.Type) types.Type {
	return types.Map(t, func(m types.Type) types.Type {
		c, ok := m.(types.Class)
		if !ok {
			return m
		}
		cl := x.p().Class(c.Name)
		if cl == nil || cl.Kind != ast.KindEnum {
			return m
		}
		cl.Signature()
		if len(cl.Cases) == 0 {
			return m
		}
		cases := make([]types.Type, 0, len(cl.Cases))
		for _, cs := range cl.Cases {
			cases = append(cases, types.EnumCase{Class: cl.Name, Case: cs.Name})
		}
		return types.MakeUnion(cases...)
	})
}

func isTrueLit(e ast.Expr) bool {
	n, ok := constName(e)
	return ok && n == "true"
}

// withKey marks a shape key as present (or absent) in t.
func withKey(t types.Type, key types.Type, present bool) types.Type {
	key = normaliseKey(key)
	if lits := keyLiterals(key); len(lits) > 1 {
		// A key that is one of a few literals: the array has one of them,
		// where it holds; where it does not, which one it lacks is unknown.
		if !present {
			return t
		}
		var out []types.Type
		for _, k := range lits {
			out = append(out, withKey(t, k, true))
		}
		return types.MakeUnion(out...)
	}
	if keyLiterals(key) == nil {
		// Any other key, `string $k`: which entry it names is unknown. A
		// shape no entry of which it can name, sealed, has no value where
		// the test holds; the others stay.
		return types.Map(t, func(m types.Type) types.Type {
			switch m := m.(type) {
			case types.Shape:
				if present && !m.Unsealed && !shapeMayHave(m, key) {
					return types.TNever
				}
			case types.Array:
				if present {
					m.NonEmpty = true
				}
			}
			return m
		})
	}
	return types.Map(t, func(m types.Type) types.Type {
		if _, isMixed := m.(types.Mixed); isMixed && present {
			// array_key_exists('k', $m) answers true only for an array
			// that has the key.
			switch k := key.(type) {
			case types.StringLit:
				return types.Shape{Entries: []types.ShapeEntry{{Key: k.V, Type: types.TMixed}}, Unsealed: true}
			case types.Int:
				if k.Lo == k.Hi {
					return types.Shape{Entries: []types.ShapeEntry{{IsInt: true, IntKey: k.Lo, Type: types.TMixed}}, Unsealed: true}
				}
			}
			return types.Array{Key: types.TArrayKey, Value: types.TMixed, NonEmpty: true}
		}
		if p, ok := m.(types.Param); ok {
			// `T of array{…}`: the test narrows what T is known to be,
			// and T stays itself.
			switch p.Bound.(type) {
			case types.Shape, types.Array:
				if b := withKey(p.Bound, key, present); !isNeverType(b) {
					p.Bound = b
				}
			}
			return p
		}
		s, ok := m.(types.Shape)
		if !ok {
			if a, ok := m.(types.Array); ok && present {
				a.NonEmpty = true
				return a
			}
			return m
		}
		entries := append([]types.ShapeEntry{}, s.Entries...)
		for i, e := range entries {
			match := false
			switch k := key.(type) {
			case types.StringLit:
				match = !e.IsInt && e.Key == k.V
			case types.Int:
				match = e.IsInt && k.Lo == k.Hi && e.IntKey == k.Lo
			}
			if !match {
				continue
			}
			if present {
				entries[i].Optional = false
			} else {
				if !e.Optional {
					return types.TNever
				}
				entries = append(entries[:i], entries[i+1:]...)
			}
			return types.Shape{Entries: entries, Unsealed: s.Unsealed, List: s.List}
		}
		if present && !s.Unsealed {
			return types.TNever
		}
		if present {
			// An unsealed shape that has the key has it as any value.
			e := types.ShapeEntry{Type: types.TMixed}
			switch k := key.(type) {
			case types.StringLit:
				e.Key = k.V
			case types.Int:
				if k.Lo != k.Hi {
					return s
				}
				e.IsInt, e.IntKey = true, k.Lo
			default:
				return s
			}
			return types.Shape{Entries: append(append([]types.ShapeEntry{}, s.Entries...), e), Unsealed: true}
		}
		return s
	})
}

// methodAssert narrows on methods with @phpstan-assert tags.
func (x *fnCtx) methodAssert(e *ast.MethodCall, env *state) (then, els *state, ok bool) {
	name, isIdent := identName(e.Name)
	if !isIdent {
		return nil, nil, false
	}
	obj := x.pathType(e.Object, env)
	if then, els, ok := x.reflectionNarrow(e, name, obj, env); ok {
		return then, els, true
	}
	var m *program.Method
	for _, cl := range x.classesOf(types.StripNull(obj), e.Object.Span()) {
		if mm := cl.FindMethod(name); mm != nil {
			m = mm
			break
		}
	}
	if m == nil || len(m.Asserts) == 0 {
		return nil, nil, false
	}
	x.methodCall(e, env, nil)
	then, els = x.applyAsserts(x.methodCallee(m, types.StripNull(obj), e.Args, e.Object), env)
	x.condValueType = types.TBool
	return then, els, true
}

// callee is what a call statement resolves to, for assertion handling.
type callee struct {
	asserts []docblockAssert
	params  []*program.Param
	tps     []*program.TypeParam
	args    *ast.ArgList
	this    ast.Expr
	// res resolves the assert types in the callee's own scope (its file,
	// class and templates); classSubst maps the declaring class's type
	// parameters to the receiver's arguments.
	res        *program.Resolver
	classSubst map[string]types.Type
}

// methodCallee builds the callee record of a method found on a receiver.
func (x *fnCtx) methodCallee(m *program.Method, recv types.Type, args *ast.ArgList, this ast.Expr) callee {
	return callee{asserts: m.Asserts, params: m.Params, tps: m.TypeParams, args: args, this: this,
		res:        x.p().NewResolver(m.Class.File, m.Class.Scope, m.Class, m.Span).WithParams(m.TypeParams),
		classSubst: x.memberSubst(recv, m.Class)}
}

// functionCallee builds the callee record of a function.
func (x *fnCtx) functionCallee(fn *program.Function, args *ast.ArgList) callee {
	fn.Signature()
	return callee{asserts: fn.Asserts, params: fn.Params, tps: fn.TypeParams, args: args,
		res: x.p().NewResolver(fn.File, fn.Scope, nil, fn.Span).WithParams(fn.TypeParams)}
}

// calleeOf finds the function or method a call expression targets, without
// reporting (the call itself is checked separately).
func (x *fnCtx) calleeOf(e ast.Expr, env *state) (callee, bool) {
	switch e := e.(type) {
	case *ast.Call:
		n, ok := e.Callee.(*ast.Name)
		if !ok || e.Args == nil || e.Args.FirstClassCallable {
			return callee{}, false
		}
		fn := x.lookupFunction(n)
		if fn == nil {
			return callee{}, false
		}
		return x.functionCallee(fn, e.Args), true
	case *ast.MethodCall:
		name, ok := identName(e.Name)
		if !ok || e.Args == nil || e.Args.FirstClassCallable {
			return callee{}, false
		}
		obj := x.pathType(e.Object, env)
		saved := x.c.mark()
		classes := x.classesOf(types.StripNull(obj), e.Object.Span())
		x.c.rollback(saved)
		for _, cl := range classes {
			if m := cl.FindMethod(name); m != nil {
				return x.methodCallee(m, types.StripNull(obj), e.Args, e.Object), true
			}
		}
	case *ast.StaticCall:
		name, ok := identName(e.Name)
		if !ok || e.Args == nil || e.Args.FirstClassCallable {
			return callee{}, false
		}
		var classes []*program.Class
		if n, isName := e.Class.(*ast.Name); isName {
			switch x.res.ClassName(n) {
			case "self", "static":
				if x.class != nil {
					classes = []*program.Class{x.class}
				}
			case "parent":
				if x.inTraitBody() {
					saved := x.c.mark()
					classes = x.traitParents(n.S)
					x.c.rollback(saved) // the call reports it
				} else if x.class != nil {
					if pc := x.class.ParentClass(); pc != nil {
						classes = []*program.Class{pc}
					}
				}
			default:
				if cl := x.p().Class(x.res.ClassName(n)); cl != nil {
					classes = []*program.Class{cl}
				}
			}
		} else {
			saved := x.c.mark()
			classes = x.classesOf(x.pathType(e.Class, env), e.Class.Span())
			x.c.rollback(saved)
		}
		for _, cl := range classes {
			if m := cl.FindMethod(name); m != nil {
				return x.methodCallee(m, types.Class{Name: cl.Name}, e.Args, nil), true
			}
		}
	}
	return callee{}, false
}

// applyCallAsserts handles a call statement whose callee declares
// unconditional @phpstan-assert tags (PHPUnit's assertNotNull and friends).
func (x *fnCtx) applyCallAsserts(e ast.Expr, env *state) bool {
	ce, ok := x.calleeOf(e, env)
	if !ok {
		return false
	}
	plain := false
	for _, a := range ce.asserts {
		if !a.IfTrue && !a.IfFalse {
			plain = true
		}
	}
	if !plain {
		return false
	}
	x.expr(e, env, nil)
	then, _ := x.applyAsserts(ce, env)
	*env = *then
	return true
}

// applyAsserts turns @phpstan-assert tags into narrowings of the argument
// expressions (or $this). Template parameters of the callee mentioned by
// the tags are inferred from the arguments first.
func (x *fnCtx) applyAsserts(ce callee, env *state) (then, els *state) {
	asserts, params, args, this := ce.asserts, ce.params, ce.args, ce.this
	then, els = env.clone(), env.clone()
	res := ce.res
	if res == nil {
		res = x.res.WithParams(ce.tps)
	}
	subst := map[string]types.Type{}
	if len(ce.tps) > 0 && args != nil {
		inferable := map[string]bool{}
		for _, tp := range ce.tps {
			inferable[tp.Name] = true
		}
		for i, arg := range args.Args {
			if arg.Value == nil {
				continue
			}
			var p *program.Param
			if arg.Name != nil {
				for _, cand := range params {
					if cand.Name == arg.Name.Name {
						p = cand
					}
				}
			} else if i < len(params) {
				p = params[i]
			}
			if p != nil {
				unify(p.Type, x.pathType(arg.Value, env), subst, inferable, x.p())
			}
		}
	}
	for _, a := range asserts {
		var target ast.Expr
		if a.Var == "this" {
			target = this
		} else {
			idx := -1
			for i, p := range params {
				if p.Name == a.Var {
					idx = i
				}
			}
			if idx < 0 || args == nil {
				continue
			}
			for i, arg := range args.Args {
				if (arg.Name == nil && i == idx) || (arg.Name != nil && arg.Name.Name == a.Var) {
					target = arg.Value
				}
			}
		}
		if target == nil {
			continue
		}
		t := types.Substitute(types.Substitute(res.Doc(a.Type), ce.classSubst), subst)
		if b, ok := t.(types.BoolLit); ok && a.Var != "this" && !a.IfTrue && !a.IfFalse && !a.Negated {
			// `@phpstan-assert true $condition` (PHPUnit's assertTrue): the
			// argument is a condition that holds from here on.
			if key, ok := x.pathKey(target); ok && isCall(target) {
				// A call's result an earlier assertion fixed is a docblock
				// fact, which PHPStan takes as uncertain: the object may
				// have changed since (another object holding it was
				// called). Asserted again, this assertion decides it.
				delete(then.paths, key)
			}
			saved := x.c.mark()
			cthen, cels := x.cond(target, then)
			x.c.rollback(saved) // the argument was checked when the call was
			if b.V {
				then = cthen
			} else {
				then = cels
			}
			els = then.clone()
			continue
		}
		cur := x.pathType(target, env)
		// PHP's type of a variable a docblock refines is narrowed by the
		// tag too, as PHPStan narrows the native type by what an assertion
		// specifies: `assertPositive($v)` makes PHP's int an int<1, max>.
		narrow := func(m types.Type) types.Type {
			if a.Negated {
				return x.subtract(m, t, x.p())
			}
			if a.Exact {
				return t
			}
			return types.Intersect(m, t, x.p())
		}
		switch {
		case a.IfTrue:
			x.narrowPathWith(then, target, cur, narrow, true)
		case a.IfFalse:
			x.narrowPathWith(els, target, cur, narrow, true)
		default:
			x.narrowPathWith(then, target, cur, narrow, true)
			x.narrowPathWith(els, target, cur, narrow, true)
		}
	}
	return then, els
}

// reflectionNarrow types `$r->isSubclassOf(Foo::class)` and
// `$r->implementsInterface(Foo::class)` on a ReflectionClass: true means
// the reflected class is a Foo, so $r is ReflectionClass<Foo> from there
// (PHPStan's type-specifying extension does the same).
func (x *fnCtx) reflectionNarrow(e *ast.MethodCall, name string, obj types.Type, env *state) (then, els *state, ok bool) {
	switch strings.ToLower(name) {
	case "issubclassof", "implementsinterface":
	default:
		return nil, nil, false
	}
	if e.Args == nil || len(e.Args.Args) != 1 || e.Args.FirstClassCallable {
		return nil, nil, false
	}
	rc, isClass := types.StripNull(obj).(types.Class)
	if !isClass || !strings.EqualFold(rc.Name, "ReflectionClass") {
		return nil, nil, false
	}
	cls, isLit := x.classNameConst(e.Args.Args[0].Value)
	if !isLit {
		return nil, nil, false
	}
	x.methodCall(e, env, nil)
	x.condValueType = types.TBool
	then, els = env.clone(), env.clone()
	x.narrowPath(then, e.Object, types.Class{Name: "ReflectionClass", Args: []types.Type{types.Class{Name: cls}}}, false)
	return then, els, true
}

// nonNullType reports a type that excludes null and is not empty or mixed.
func nonNullType(t types.Type) bool {
	if _, never := t.(types.Never); never || t == nil {
		return false
	}
	return !types.IsNullable(t) && !types.IsMixed(t)
}

// utf8Literal reports a string literal naming UTF-8, in any case.
func utf8Literal(e ast.Expr) bool {
	lit, ok := e.(*ast.StringLit)
	if !ok {
		return false
	}
	switch strings.ToLower(program.StringValue(lit)) {
	case "utf-8", "utf8":
		return true
	}
	return false
}

// heldExpression reports an argument of a type test that is no variable
// and whose type the flow holds, a property or an offset the function
// wrote or narrowed, and no call or write elsewhere has forgotten since.
// PHPStan reports no type test of such an expression always true or false
// (ImpossibleCheckTypeHelper::isSpecified, its scope's expression type):
// `$this->pages = $a / $b;` holds the int the property takes, and
// is_float($this->pages) after it, or after `$this->pages > 0`, is no
// impossible check to it. A variable is held to its type as before.
func (x *fnCtx) heldExpression(arg ast.Expr, env *state) bool {
	if _, isVar := unparen(arg).(*ast.Variable); isVar {
		return false
	}
	k, ok := x.pathKey(arg)
	if !ok {
		return false
	}
	_, held := env.getPath(k)
	return held
}
