package checker

import (
	"math"
	"math/big"

	"github.com/phaenonlang/phaenon/internal/ast"
	"github.com/phaenonlang/phaenon/internal/token"
	"github.com/phaenonlang/phaenon/internal/types"
)

// Arithmetic on integer ranges, as PHPStan computes it where it holds
// every value PHP gives.
//
// PHPStan types `$a + $b`, `$a - $b`, `$a * $b` over integers by the bounds
// of the operands (InitializerExprTypeResolver::integerRangeMath), `$a % $b`
// by the bounds of the dividend and the largest divisor (getModType), and
// `-$a` as `$a * -1`: `$count + 1` of an int<0, max> is an int<1, max>, and
// a counter declared positive-int stays one when it is stepped. The
// checker follows it case by case, and computes no range where PHPStan
// computes none, since a range PHPStan does not have is a narrower type
// than its own, which decides comparisons it leaves open. Where PHPStan's
// range leaves out a value PHP gives, the result holds PHP's values too,
// so that it decides what PHPStan's decides and PHP bears out, and nothing
// else:
//
//   - a plain int on either side gives a plain int, member by member of a
//     union (`int<1, 5> + int`, `?int + 1`): PHPStan's IntegerType is no
//     range, and its union with the other member's result is int;
//   - a bound that is open (min, max) stays open, and one that passes the
//     integers opens: `int<0, max> + 1` is int<1, max>, never a float, as
//     PHPStan has it, while literals past PHP_INT_MAX make a float
//     (pastTheIntegers, before this);
//   - `-` keeps PHPStan's asymmetries where they hold PHP's difference,
//     from the least of the left less the greatest of the right to the
//     greatest less the least: of an operand with an open end the result
//     is int (`int<1, 5> - int<0, max>`), or, from a single integer,
//     everything up to it (`5 - int<0, max>` is int<min, 5>). PHPStan reads
//     `5 - int<min, 0>` so too, where PHP gives 5 or more, and
//     `5 - int<-3, max>`, where PHP gives up to 8: the result holds both
//     readings, int and int<min, 8>. Of a single integer, PHP's reads an
//     open end as the platform's bound where the difference then stays
//     inside the integers: `PHP_INT_MIN - int<min, 0>` is int<min, 0>. A
//     range the lattice writes may be literals to PHPStan (`1|2`), so that
//     reading is held beside the range's;
//   - `*` multiplies the bounds, an open one as infinity, and opens a
//     product past the integers: `int<0, max> * -2` is int<min, 0>; a
//     product with 0, null or false is 0 whatever the other integer;
//   - `%` of literals is computed pair by pair; otherwise the result has
//     the sign of the dividend and is smaller in magnitude than the
//     largest divisor, so `$i % 7` is int<-6, 6> for any int, and has the
//     dividend's bounds where the divisor has none. A divisor whose
//     literals may hold 0 is an error to PHPStan, and int here;
//   - `-` of a union that holds a range other than one range is int, where
//     PHPStan leaves the union as it was, which is no negation;
//   - true, false and null are the 1, 0 and 0 PHPStan's toNumber() reads
//     them as, and bool the two literals 0 and 1.
//
// Operands that hold a float, a numeric string or a benevolent union are
// typed as before (arithResult), more widely than PHPStan, which computes
// the integer members' ranges beside the float; so are `/`, `**`, the
// shifts and the bitwise operators, which PHPStan computes too.
//
// What PHP guarantees of the result is the same arithmetic on what PHP
// guarantees of the operands (arithNatives; of a step or a compound
// assignment, memberwise), as PHPStan computes the native type of an
// expression from the native types of its operands: a range computed from
// count(), strlen(), a literal or a declared int a test narrowed is
// certain, and decides a comparison and a test of truthiness; one computed
// from a docblock's range stays the docblock's, wherever it is passed on
// (flow.go), and a test narrows it as it narrows the variable
// (narrowPathWith).

// rangeArith is l op r for `+`, `-` and `*` over operands that are
// integers, true, false or null, as PHPStan types it; false where an
// operand is anything else.
func rangeArith(op token.Kind, l, r types.Type) (types.Type, bool) {
	if _, ok := asInteger(l); !ok {
		return nil, false
	}
	if _, ok := asInteger(r); !ok {
		return nil, false
	}
	// A product with 0 is 0 whatever the other integer is, before PHPStan
	// looks at ranges (getMulType): null and false are 0 too.
	if op == token.Kind('*') {
		for _, t := range []types.Type{l, r} {
			n, _ := asInteger(t)
			if v, ok := types.IsIntLit(n); ok && v == 0 {
				return types.IntLit(0), true
			}
		}
	}
	ls, rs := operandMembers(l), operandMembers(r)
	if ls == nil || rs == nil {
		return types.TInt, true
	}
	var out []types.Type
	for _, a := range ls {
		for _, b := range rs {
			out = append(out, integerRangeMath(a, op, b))
		}
	}
	return types.MakeUnion(out...), true
}

// operandMembers lists the integers an operand of arithmetic is, as
// PHPStan's toNumber() reads it (asInteger), member by member; nil where a
// member is the plain int, which PHPStan computes nothing with. Where every
// member is a single value, true, false and null among them, the values
// stay apart, as PHPStan's constants do: bool is 0 and 1, not int<0, 1>.
func operandMembers(t types.Type) []types.Int {
	n, ok := asInteger(t)
	if !ok {
		return nil
	}
	ms := intMembers(n)
	if ms == nil {
		return nil
	}
	for _, m := range types.Members(t) {
		switch m := m.(type) {
		case types.Int:
			if m.Lo != m.Hi {
				return ms
			}
		case types.Bool, types.BoolLit, types.Null:
		default:
			return ms
		}
	}
	var out []types.Int
	for _, m := range ms {
		if uint64(m.Hi)-uint64(m.Lo) > 128 {
			return ms
		}
		for v := m.Lo; ; v++ {
			out = append(out, types.Int{Lo: v, Hi: v})
			if v == m.Hi {
				break
			}
		}
	}
	return out
}

// intMembers lists the members of an integer type, nil where one of them is
// the plain int, which PHPStan computes nothing with.
func intMembers(t types.Type) []types.Int {
	var out []types.Int
	for _, m := range types.Members(t) {
		i, ok := m.(types.Int)
		if !ok || i.Lo == math.MinInt64 && i.Hi == math.MaxInt64 {
			return nil
		}
		out = append(out, i)
	}
	return out
}

// lower and upper are the bounds of a member as PHPStan holds them: a
// literal's value, nil for an open end.
func lower(i types.Int) *big.Int {
	if i.Lo == math.MinInt64 && i.Lo != i.Hi {
		return nil
	}
	return big.NewInt(i.Lo)
}

func upper(i types.Int) *big.Int {
	if i.Hi == math.MaxInt64 && i.Lo != i.Hi {
		return nil
	}
	return big.NewInt(i.Hi)
}

// integerRangeMath is one member of each operand under `+`, `-` or `*`,
// PHPStan's integerRangeMath. A bound past the integers is a float in
// PHP, which PHPStan opens.
func integerRangeMath(r types.Int, op token.Kind, o types.Int) types.Type {
	rmin, rmax, omin, omax := lower(r), upper(r), lower(o), upper(o)
	var min, max *big.Int
	switch op {
	case token.Kind('+'):
		min, max = addBound(rmin, omin), addBound(rmax, omax)
	case token.Kind('-'):
		// PHP's difference runs from the least of r less the greatest of
		// o to the greatest of r less the least of o, open where either
		// is. PHPStan's is narrower where one of its asymmetries leaves
		// out values PHP gives: `5 - int<min, 0>` is int<min, 5> to it
		// and 5 or more to PHP. The result holds both, so that it decides
		// what PHPStan's decides and PHP bears out, and nothing else.
		return types.MakeUnion(stanDifference(r, o), phpDifference(r, o))
	case token.Kind('*'):
		min, max = mulBounds(rmin, rmax, omin, omax)
	default:
		return types.TInt
	}
	return fromInterval(min, max)
}

// phpDifference is r - o as PHP computes it: from the least of r less the
// greatest of o to the greatest of r less the least of o, open where either
// is. Of a single integer, an open end of o is the platform's bound where
// that keeps the whole difference inside the integers: `PHP_INT_MIN -
// int<min, 0>` is int<min, 0>, `PHP_INT_MIN - PHP_INT_MIN` being 0, and
// `5 - int<min, 0>` stays open above, past PHP_INT_MAX.
func phpDifference(r, o types.Int) types.Type {
	rmin, rmax, omin, omax := lower(r), upper(r), lower(o), upper(o)
	if r.Lo == r.Hi && (omin == nil || omax == nil) {
		lo, hi := omin, omax
		if lo == nil {
			lo = big.NewInt(math.MinInt64)
		}
		if hi == nil {
			hi = big.NewInt(math.MaxInt64)
		}
		if a, b := subBound(rmin, hi), subBound(rmax, lo); a.IsInt64() && b.IsInt64() {
			return fromInterval(a, b)
		}
	}
	return fromInterval(subBound(rmin, omax), subBound(rmax, omin))
}

// stanDifference is r - o as PHPStan's integerRangeMath computes it, with
// its asymmetries: of a single integer less a range with an open end, all
// up to that integer, whichever end is open.
func stanDifference(r, o types.Int) types.Type {
	rmin, rmax, omin, omax := lower(r), upper(r), lower(o), upper(o)
	switch {
	case o.Lo == o.Hi:
		return fromInterval(subBound(rmin, omin), subBound(rmax, omin))
	case r.Lo == r.Hi && (omin == nil || omax == nil):
		return fromInterval(nil, rmin)
	case omin == nil || omax == nil:
		// A range the lattice writes may be literals to PHPStan, `1|2`,
		// each of which it reads as the single integer above: the
		// result holds both readings.
		return types.MakeUnion(subRange(rmin, rmax, omin, omax), fromInterval(nil, rmax))
	}
	return subRange(rmin, rmax, omin, omax)
}

// subRange is a range minus a range that is no single integer, in
// PHPStan's branches and their order.
func subRange(rmin, rmax, omin, omax *big.Int) types.Type {
	var min, max *big.Int
	switch {
	case omin == nil:
		min = nil
	case rmin != nil && omax != nil:
		min = subBound(rmin, omax)
	case rmin != nil:
		min = subBound(rmin, omin)
	}
	switch {
	case omax == nil:
		min, max = nil, nil
	case rmax != nil && rmin != nil && omin == nil:
		min, max = subBound(rmin, omax), nil
	case rmax != nil && omin != nil:
		max = subBound(rmax, omin)
	default:
		max = nil
	}
	if min != nil && max != nil && min.Cmp(max) > 0 {
		min, max = max, min
	}
	return fromInterval(min, max)
}

func addBound(a, b *big.Int) *big.Int {
	if a == nil || b == nil {
		return nil
	}
	return new(big.Int).Add(a, b)
}

func subBound(a, b *big.Int) *big.Int {
	if a == nil || b == nil {
		return nil
	}
	return new(big.Int).Sub(a, b)
}

// xbound is a bound in PHPStan's arithmetic of products, where an open end
// is an infinity: inf is -1 or 1 for one, 0 for the finite value v.
type xbound struct {
	inf int
	v   *big.Int
}

func (a xbound) cmp(b xbound) int {
	switch {
	case a.inf != b.inf:
		if a.inf < b.inf {
			return -1
		}
		return 1
	case a.inf != 0:
		return 0
	}
	return a.v.Cmp(b.v)
}

func (a xbound) sign() int {
	if a.inf != 0 {
		return a.inf
	}
	return a.v.Sign()
}

func mulX(a, b xbound) xbound {
	if a.inf == 0 && b.inf == 0 {
		return xbound{v: new(big.Int).Mul(a.v, b.v)}
	}
	return xbound{inf: a.sign() * b.sign()} // a zero factor is taken before (mulBounds)
}

// mulBounds is the bounds of a product, as PHPStan computes them: each end
// of one operand by each end of the other, a product with a zero end zero,
// an open end an infinity of its sign.
func mulBounds(rmin, rmax, omin, omax *big.Int) (min, max *big.Int) {
	end := func(b *big.Int, inf int) xbound {
		if b == nil {
			return xbound{inf: inf}
		}
		return xbound{v: b}
	}
	zero := func(b *big.Int) bool { return b != nil && b.Sign() == 0 }
	product := func(a *big.Int, ainf int, b *big.Int, binf int) xbound {
		if zero(a) || zero(b) {
			return xbound{v: new(big.Int)}
		}
		return mulX(end(a, ainf), end(b, binf))
	}
	ps := []xbound{
		product(rmin, -1, omin, -1),
		product(rmin, -1, omax, 1),
		product(rmax, 1, omin, -1),
		product(rmax, 1, omax, 1),
	}
	lo, hi := ps[0], ps[0]
	for _, p := range ps[1:] {
		if p.cmp(lo) < 0 {
			lo = p
		}
		if p.cmp(hi) > 0 {
			hi = p
		}
	}
	if lo.inf == 0 {
		min = lo.v
	}
	if hi.inf == 0 {
		max = hi.v
	}
	return min, max
}

// fromInterval is PHPStan's IntegerRangeType::fromInterval of two bounds,
// nil for an open end, where a bound past the integers is open as a float
// is in its arithmetic: both open is int, a single value its literal.
func fromInterval(min, max *big.Int) types.Type {
	lo, hi := int64(math.MinInt64), int64(math.MaxInt64)
	if min != nil && min.IsInt64() {
		lo = min.Int64()
	}
	if max != nil && max.IsInt64() {
		hi = max.Int64()
	}
	if lo > hi {
		return types.TNever
	}
	return types.Int{Lo: lo, Hi: hi}
}

// modType is l % r over operands that are integers, true, false or null,
// as PHPStan's getModType types it; false where an operand is anything
// else, or where the divisor may be the literal 0, which PHPStan types as
// an error.
func modType(l, r types.Type) (types.Type, bool) {
	ln, ok := asInteger(l)
	if !ok {
		return nil, false
	}
	rn, ok := asInteger(r)
	if !ok {
		return nil, false
	}
	ls, rs := intMembers(ln), intMembers(rn)
	// A divisor that may be 0 is an error to PHPStan where 0 is one of
	// its literals, false and null among them, which a short range of the
	// lattice may be (`0|1` is int<0, 1>): no range is computed then. A
	// long one, count()'s int<0, max>, is a range to PHPStan too.
	for _, m := range rs {
		if m.Lo <= 0 && 0 <= m.Hi && uint64(m.Hi)-uint64(m.Lo) <= 128 {
			return nil, false
		}
	}
	// Literals on both sides, pair by pair (PHPStan's
	// CALCULATE_SCALARS_LIMIT).
	if lits, ok := literals(ls); ok {
		if divs, ok := literals(rs); ok && len(lits)*len(divs) <= 128 {
			var out []types.Type
			for _, a := range lits {
				for _, b := range divs {
					out = append(out, types.IntLit(a%b))
				}
			}
			return types.MakeUnion(out...), true
		}
	}
	if len(rs) == 1 && rs[0].Lo == 1 && rs[0].Hi == 1 {
		return types.IntLit(0), true
	}
	// The result has the sign of the dividend and is never bigger in
	// magnitude than either the dividend or the largest the divisor can
	// have, less one.
	var magnitude *big.Int
	if rs != nil {
		dmin, dmax := intBounds(rs)
		if dmin != nil && dmax != nil && dmin.Int64() != math.MinInt64 {
			m := new(big.Int).Abs(dmin)
			if a := new(big.Int).Abs(dmax); a.Cmp(m) > 0 {
				m = a
			}
			if m.Sign() > 0 {
				magnitude = m.Sub(m, big.NewInt(1))
			}
		}
	}
	var lmin, lmax *big.Int
	if ls != nil {
		lmin, lmax = intBounds(ls)
	}
	var rmin, rmax *big.Int
	switch {
	case lmax != nil && lmax.Sign() <= 0:
		rmax = new(big.Int)
	case magnitude == nil:
		rmax = lmax
	case lmax == nil:
		rmax = magnitude
	case lmax.Cmp(magnitude) < 0:
		rmax = lmax
	default:
		rmax = magnitude
	}
	switch {
	case lmin != nil && lmin.Sign() >= 0:
		rmin = new(big.Int)
	case magnitude == nil:
		rmin = lmin
	case lmin == nil:
		rmin = new(big.Int).Neg(magnitude)
	case lmin.Cmp(new(big.Int).Neg(magnitude)) > 0:
		rmin = lmin
	default:
		rmin = new(big.Int).Neg(magnitude)
	}
	return fromInterval(rmin, rmax), true
}

// literals lists the values of members that are each a single integer.
func literals(ms []types.Int) ([]int64, bool) {
	if ms == nil {
		return nil, false
	}
	var out []int64
	for _, m := range ms {
		if m.Lo != m.Hi {
			return nil, false
		}
		out = append(out, m.Lo)
	}
	return out, true
}

// intBounds is the lowest and the highest value of some members, nil for an
// open end (PHPStan's getIntegerBounds).
func intBounds(ms []types.Int) (min, max *big.Int) {
	openLo, openHi := false, false
	for i, m := range ms {
		lo, hi := lower(m), upper(m)
		if lo == nil {
			openLo = true
		} else if i == 0 || min == nil || lo.Cmp(min) < 0 {
			min = lo
		}
		if hi == nil {
			openHi = true
		} else if i == 0 || max == nil || hi.Cmp(max) > 0 {
			max = hi
		}
	}
	if openLo {
		min = nil
	}
	if openHi {
		max = nil
	}
	return min, max
}

// negated is -t for an operand that is integers, true, false or null, as
// PHPStan types unary minus: each literal negated (the last negative one
// is a float), a single range multiplied by -1; false where an operand is
// anything else. A union that holds a range otherwise is int: PHPStan
// leaves it as it was.
func negated(t types.Type) (types.Type, bool) {
	n, ok := asInteger(t)
	if !ok {
		return nil, false
	}
	ms := intMembers(n)
	if ms == nil {
		return types.TInt, true
	}
	if lits, ok := literals(ms); ok {
		var out []types.Type
		for _, v := range lits {
			if v == math.MinInt64 {
				out = append(out, types.TFloat)
			} else {
				out = append(out, types.IntLit(-v))
			}
		}
		return types.MakeUnion(out...), true
	}
	if len(ms) == 1 {
		return integerRangeMath(ms[0], token.Kind('*'), types.Int{Lo: -1, Hi: -1}), true
	}
	return types.TInt, true
}

// rangeResult is t, what the checker makes of `l op r` before ranges, or
// the range PHPStan computes where t is a plain int. e is the operation
// written, nil where it is not (arithOf): of PHP_INT_MAX or PHP_INT_MIN,
// which the checker reads as their 64-bit values and PHPStan as either of
// two (2147483647|9223372036854775807), no range is computed, since the
// one computed from one value is narrower than PHPStan's from both.
func rangeResult(op token.Kind, l, r, t types.Type, e ast.Node) types.Type {
	if !types.Equal(t, types.TInt) {
		return t
	}
	if left, right := operands(e); machineBound(left) || machineBound(right) {
		return t
	}
	if u, ok := rangeArith(op, l, r); ok {
		return u
	}
	return t
}

// unaryRange is `-t` or `+t` over an operand that is integers, true,
// false or null, as PHPStan types it: `+` is the number the operand is
// read as, `-` is negated.
func unaryRange(op token.Kind, t types.Type) (types.Type, bool) {
	if op == token.Kind('-') {
		return negated(t)
	}
	n, ok := asInteger(t)
	if !ok {
		return nil, false
	}
	return n, true
}

// arithNative is what PHP guarantees an arithmetic expression's value to
// be, as nativeOf and guaranteedOf ask it (phpType): nil where it is the
// type inferred.
type arithNative struct {
	native, guaranteed types.Type
}

// rangeOperator reports the operators whose result over integers is
// computed with ranges (rangeArith, modType, unaryRange).
func rangeOperator(op token.Kind) bool {
	switch op {
	case token.Kind('+'), token.Kind('-'), token.Kind('*'), token.Kind('%'):
		return true
	}
	return false
}

// intOnly reports a type whose every member is an integer.
func intOnly(t types.Type) bool {
	ms := types.Members(t)
	for _, m := range ms {
		if _, ok := m.(types.Int); !ok {
			return false
		}
	}
	return len(ms) > 0
}

// noteArithNative records what PHP guarantees of e, `left op right` (right
// nil for a unary operator) typed t, where t is an integer: the same
// arithmetic on what PHP guarantees of the operands, as PHPStan computes
// the native type of the expression from the native types of its
// operands. Over operands no docblock refines, nothing is recorded: the
// type inferred is certain.
func (x *fnCtx) noteArithNative(e ast.Expr, op token.Kind, left ast.Expr, l types.Type, right ast.Expr, r types.Type, t types.Type, env *state) {
	delete(x.arithNatives, e)
	if !intOnly(t) || right != nil && !rangeOperator(op) || machineBound(left) || machineBound(right) {
		return
	}
	var n arithNative
	for i, of := range []func(ast.Expr, *state) types.Type{x.nativeOf, x.guaranteedOf} {
		nl := of(left, env)
		var nr types.Type
		if right != nil {
			nr = of(right, env)
		}
		if nl == nil && nr == nil {
			continue
		}
		if nl == nil {
			nl = l
		}
		if nr == nil {
			nr = r
		}
		var u types.Type
		if right == nil {
			u = unaryOf(op, nl)
		} else {
			u = arithOf(op, nl, nr)
		}
		if types.Equal(u, t) {
			continue
		}
		if i == 0 {
			n.native = u
		} else {
			n.guaranteed = u
		}
	}
	if n.native == nil && n.guaranteed == nil {
		return
	}
	if x.arithNatives == nil {
		x.arithNatives = map[ast.Expr]arithNative{}
	}
	x.arithNatives[e] = n
}

// arithOf is l op r for `+`, `-`, `*` and `%` as binaryTypes types it, with
// nothing reported: what PHP computes from the types it guarantees of the
// operands. An operand that is no integer, true, false or null makes it a
// number of either kind, which decides nothing.
func arithOf(op token.Kind, l, r types.Type) types.Type {
	_, lok := asInteger(l)
	_, rok := asInteger(r)
	if op == token.Kind('%') {
		if t, ok := modType(l, r); ok && lok && rok {
			return t
		}
		return types.TInt
	}
	if !lok || !rok {
		return types.MakeUnion(types.TInt, types.TFloat)
	}
	if a, ok := types.IsIntLit(l); ok {
		if b, ok := types.IsIntLit(r); ok {
			var s int64
			switch op {
			case token.Kind('+'):
				s, ok = addInt(a, b)
			case token.Kind('-'):
				s, ok = subInt(a, b)
			default:
				s, ok = mulInt(a, b)
			}
			if !ok {
				return types.TFloat
			}
			return types.IntLit(s)
		}
	}
	return rangeResult(op, l, r, pastTheIntegers(op, l, r, types.TInt), nil)
}

// machineBound reports PHP_INT_MAX or PHP_INT_MIN written as an operand.
func machineBound(e ast.Expr) bool {
	if e == nil {
		return false
	}
	var n *ast.Name
	switch c := unparen(e).(type) {
	case *ast.ConstFetch:
		n = c.Name
	case *ast.Name:
		n = c
	}
	if n == nil || len(n.Parts) == 0 {
		return false
	}
	last := n.Parts[len(n.Parts)-1]
	return last == "PHP_INT_MAX" || last == "PHP_INT_MIN"
}

// unaryOf is `op t` for `-` and `+` as unary() types it, with nothing
// reported (arithOf).
func unaryOf(op token.Kind, t types.Type) types.Type {
	if lit, ok := types.IsIntLit(t); ok && op == token.Kind('-') {
		if lit == math.MinInt64 {
			return types.TFloat
		}
		return types.IntLit(-lit)
	}
	if u, ok := unaryRange(op, t); ok {
		return u
	}
	return types.MakeUnion(types.TInt, types.TFloat)
}

// arithNativeOf is what noteArithNative recorded of e, nil where nothing
// is: an expression other than integer arithmetic, or one over certain
// operands.
func (x *fnCtx) arithNativeOf(e ast.Expr, guaranteed bool) types.Type {
	n, ok := x.arithNatives[e]
	if !ok {
		return nil
	}
	if guaranteed {
		return n.guaranteed
	}
	return n.native
}

// holdsRange reports a type with an integer range among its members, one
// that is no single value.
func holdsRange(t types.Type) bool {
	for _, m := range types.Members(t) {
		if i, ok := m.(types.Int); ok && i.Lo != i.Hi {
			return true
		}
	}
	return false
}

// noteStepNative records n, what PHP guarantees of the value of a step or
// a compound assignment typed t, for phpType.
func (x *fnCtx) noteStepNative(e ast.Expr, n, t types.Type) {
	delete(x.arithNatives, e)
	if n == nil || types.Equal(n, t) {
		return
	}
	if x.arithNatives == nil {
		x.arithNatives = map[ast.Expr]arithNative{}
	}
	x.arithNatives[e] = arithNative{native: n, guaranteed: n}
}
