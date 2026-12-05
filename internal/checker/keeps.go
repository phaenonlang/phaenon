package checker

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/phaenonlang/phaenon/internal/ast"
	"github.com/phaenonlang/phaenon/internal/types"
)

// What PHP's own functions keep of their arguments.
//
// PHPStan types a call of many of PHP's string, length, count and random
// functions by its arguments, with return type extensions: strtolower() of
// a non-empty-string is a non-empty lowercase-string, strlen() of one is
// int<1, max>, random_int(1, 6) is int<1, 6>. keptType is the checker's
// reading of the same calls, rule by rule PHPStan's (StrCaseFunctions,
// Trim, StrRepeat, StrPad, Substr, ReplaceFunctions, NonEmptyStringFunctions,
// Strrev, StrvalFamily, Strlen, MbStrlen, Count, RandomInt), each held to
// what php does for the property it claims: a function said to keep a
// string non-empty never returns '' for a non-empty argument. Where
// PHPStan's claim is untrue of PHP, the rule here is the narrower one PHP
// bears out, and says why where it is made.
//
// A result is non-empty, numeric or a decimal-int-string only where it is
// never '0' (zeroUnless): the lattice reads a declared non-falsy-string as
// a non-empty-string, and would take strtolower('0') there, which PHPStan
// refuses. Until non-falsy-string is a type of its own, strtolower() of a
// non-empty-string is a lowercase-string and no more.
//
// What PHP guarantees of the result is not this type but the function's
// declared one, its function map's range where the overlay documents it
// (phpsOwnReturn, native.go): PHPStan types the call natively by its
// signature alone, so with treatPhpDocTypesAsCertain off a comparison of
// strtolower($s) with '' decides nothing, wherever $s got its refinement,
// from a docblock, a test or a literal, and neither does one of strlen('abc')
// with 3. A refinement kept here is the checker's reading of the call, as
// one of a docblock is.

// keptType is the type of a call of name, one of PHP's functions, from
// its arguments' types; ok false where no rule here applies, and ret, the
// signature's return type, stands. A call with a named, spread or
// placeholder argument is left to its signature.
func (x *fnCtx) keptType(name string, args *ast.ArgList, argType func(int) types.Type, ret types.Type) (types.Type, bool) {
	for _, a := range args.Args {
		if a.Name != nil || a.Unpack || a.Placeholder != nil || a.Value == nil {
			return nil, false
		}
	}
	n := len(args.Args)
	if at, ok := mbEncodingAt[name]; ok {
		if !namesUTF8(n, at, argType) {
			if name == "mb_strlen" && n >= 1 && onlyStringLits(argType(0)) {
				// A literal's length in an encoding the call does not
				// name is an int, as on main: PHPStan counts it in UTF-8
				// and generalises that literal to int as a template
				// argument, which int<0, max> would not be.
				return types.TInt, true
			}
			return nil, false
		}
		return mbFolded(name, n, argType)
	}
	switch name {
	case "strtolower", "strtoupper", "ucfirst", "lcfirst", "ucwords",
		"mb_strtolower", "mb_strtoupper", "mb_ucfirst", "mb_lcfirst", "mb_convert_case":
		// strtolower() and the others give '0' of '0' alone.
		return zeroUnless(neverZero(argType(0)))(caseConverted(name, n, argType))
	case "trim", "ltrim", "rtrim", "chop":
		// Bytes of the string: no '0' where it holds none.
		return zeroUnless(zeroFree(argType(0), false))(trimmed(name, n, argType))
	case "str_repeat":
		if n == 2 {
			return repeated(argType(0), argType(1))
		}
	case "str_pad":
		if n >= 2 {
			return padded(n, argType)
		}
	case "substr", "mb_substr":
		if n >= 2 {
			return zeroUnless(substrNeverZero(n, argType))(substring(name, n, argType))
		}
	case "str_replace", "str_ireplace":
		if n >= 3 {
			// A replacement of a byte or more, none of them '0', is in
			// the result wherever one was made, which is the subject
			// where none was.
			return zeroUnless(neverZero(argType(2)) && zeroFree(argType(1), true))(replaced(argType(2), argType(1)))
		}
	case "substr_replace":
		if n >= 3 {
			// The replacement is in the result.
			return zeroUnless(zeroFree(argType(1), true))(replaced(argType(0), argType(1)))
		}
	case "strtr":
		switch n {
		case 3:
			// Byte for byte: '0' is a '0' of the subject or one the
			// replacing bytes hold.
			return zeroUnless(neverZero(argType(0)) && zeroFree(argType(2), false))(replaced(argType(0), argType(2)))
		case 2:
			// The array's values replace its keys.
			if _, v, ok := types.IterableKV(argType(1), x.p()); ok && onlyArrays(argType(1)) {
				return zeroUnless(neverZero(argType(0)) && zeroFree(v, true))(replaced(argType(0), v))
			}
		}
	case "chr":
		// One byte, '0' of 48 and of what is 48 modulo 256.
		if n == 1 {
			return zeroUnless(chrNeverZero(argType(0)))(types.String{NonEmpty: true}, true)
		}
	case "htmlspecialchars", "htmlentities":
		// A byte that starts no character of the charset is dropped under
		// ENT_IGNORE, which PHP reads first, and makes the result '' unless
		// ENT_SUBSTITUTE writes U+FFFD for it: flags known at the call that
		// have ENT_SUBSTITUTE (8) and not ENT_IGNORE (4), as the default
		// flags do, keep a string non-empty in every charset.
		if n == 1 || n >= 2 && hasFlag(argType(1), 8) && lacksFlag(argType(1), 4) {
			return zeroUnless(neverZero(argType(0)))(keptNonEmpty(argType(0)))
		}
	case "addslashes", "addcslashes", "escapeshellarg", "preg_quote", "urlencode", "rawurlencode",
		"urldecode", "rawurldecode", "base64_encode", "bin2hex", "dirname", "date":
		// escapeshellcmd() is not among them: it drops a byte that starts
		// no character of the locale, and "\x80" comes back as ''.
		if n >= 1 {
			t, ok := keptNonEmpty(argType(0))
			switch name {
			case "base64_encode", "bin2hex":
				// Two bytes at least: four of base64 for one, two digits
				// for a byte. Non-empty of what PHPStan's conditional
				// return counts as a non-empty-string, which a
				// numeric-string is not: never more than PHPStan gives.
				return zeroUnless(writtenNonEmpty(argType(0)))(t, ok)
			case "escapeshellarg":
				// The quotes around the argument: two bytes at least.
				return t, ok
			case "addslashes", "addcslashes", "preg_quote", "urlencode", "rawurlencode":
				// They write more bytes, never fewer: '0' of '0' alone,
				// where urldecode('%30') and dirname('0/a') are '0'.
				return zeroUnless(neverZero(argType(0)))(t, ok)
			case "urldecode", "rawurldecode", "dirname":
				// Bytes of the string, '.' and what a '%' encodes.
				return zeroUnless(zeroFree(argType(0), false) && !holdsByte(argType(0), '%'))(t, ok)
			case "date":
				return zeroUnless(twoPieces(argType(0)))(t, ok)
			}
			return zeroMayStay(t, ok)
		}
	case "strrev", "str_shuffle":
		if n == 1 {
			return zeroUnless(neverZero(argType(0)))(reversed(name, argType(0)))
		}
	case "strval":
		if n == 1 {
			return zeroUnless(stringValueNeverZero(argType(0)))(stringValue(argType(0)))
		}
	case "intval":
		// An int is itself (StrvalFamilyFunctionReturnTypeExtension).
		if n == 1 {
			if _, _, ok := intSpan(argType(0)); ok {
				return argType(0), true
			}
		}
	case "sprintf", "vsprintf":
		if n >= 1 {
			_, written := args.Args[0].Value.(*ast.StringLit)
			return x.formatted(name, n, argType, written)
		}
	case "strlen", "mb_strlen":
		return length(name, n, argType)
	case "count", "sizeof":
		if n >= 1 {
			return x.counted(n, argType)
		}
	case "random_int", "mt_rand", "rand":
		return randomRange(name, n, argType)
	case "array_key_first", "array_key_last":
		if n == 1 {
			return listKey(argType(0), ret)
		}
	}
	return nil, false
}

// zeroPossible is a rule's result where PHP may return '0', strtolower('0')
// is '0': the strings of t without what says non-empty, a numeric-string
// or a decimal-int-string included. The lattice reads a declared
// non-falsy-string as a non-empty-string, and would take '0' there; a
// result is non-empty only where it is never '0' (zeroUnless), until
// non-falsy-string is a type of its own. What says nothing of emptiness,
// lowercase-string, literal-string, stays. A literal is left as it is:
// a result that holds '0' among its literals is the signature's
// (holdsZero).
func zeroPossible(t types.Type) types.Type {
	return types.Map(t, func(m types.Type) types.Type {
		switch s := m.(type) {
		case types.String:
			s.NonEmpty, s.Numeric, s.DecimalInt = false, false, false
			return s
		}
		return m
	})
}

// zeroMayStay is zeroPossible of a rule's result.
func zeroMayStay(t types.Type, ok bool) (types.Type, bool) {
	if !ok {
		return t, ok
	}
	return zeroPossible(t), true
}

// zeroUnless is a rule's result where free says it is never '0', and
// zeroPossible of it otherwise. Each place that says free is held to php.
func zeroUnless(free bool) func(types.Type, bool) (types.Type, bool) {
	return func(t types.Type, ok bool) (types.Type, bool) {
		if free || !ok {
			return t, ok
		}
		return zeroPossible(t), true
	}
}

// holdsZero reports '0' among the members of a rule's result: a literal
// folded to '0', strtolower('0'), is the signature's string, as on main,
// which a declared non-falsy-string refuses.
func holdsZero(t types.Type) bool {
	for _, m := range types.Members(t) {
		if s, ok := m.(types.StringLit); ok && s.V == "0" {
			return true
		}
	}
	return false
}

// neverZero reports a string type '0' is no value of: literals other than
// '0'.
func neverZero(t types.Type) bool {
	ms := types.Members(t)
	for _, m := range ms {
		s, ok := m.(types.StringLit)
		if !ok || s.V == "0" {
			return false
		}
	}
	return len(ms) > 0
}

// onlyStringLits reports literal strings alone.
func onlyStringLits(t types.Type) bool {
	ms := types.Members(t)
	for _, m := range ms {
		if _, ok := m.(types.StringLit); !ok {
			return false
		}
	}
	return len(ms) > 0
}

// writtenNonEmpty reports strings each non-empty by a non-empty-string's
// refinement or a literal's bytes, a numeric-string not counted.
func writtenNonEmpty(t types.Type) bool {
	ms := types.Members(t)
	for _, m := range ms {
		switch m := m.(type) {
		case types.String:
			if !m.NonEmpty {
				return false
			}
		case types.StringLit:
			if m.V == "" {
				return false
			}
		default:
			return false
		}
	}
	return len(ms) > 0
}

// intNeverZero reports ints whose range holds no 0.
func intNeverZero(t types.Type) bool {
	ms := types.Members(t)
	for _, m := range ms {
		i, ok := m.(types.Int)
		if !ok || i.Lo <= 0 && 0 <= i.Hi {
			return false
		}
	}
	return len(ms) > 0
}

// stringValueNeverZero reports what strval() gives as no '0': a literal
// other than '0', an int whose range holds no 0, a class name.
func stringValueNeverZero(t types.Type) bool {
	ms := types.Members(t)
	for _, m := range ms {
		switch m := m.(type) {
		case types.StringLit:
			if m.V == "0" {
				return false
			}
		case types.Int:
			if m.Lo <= 0 && 0 <= m.Hi {
				return false
			}
		case types.ClassString:
		default:
			return false
		}
	}
	return len(ms) > 0
}

// chrNeverZero reports ints chr() makes no '0' of: each member a range
// with both bounds written, fewer than 256 values, none of them 48
// modulo 256 (chr(-208) and chr(304) are '0'). An open bound or a wider
// range is taken for holding 48, and nothing here subtracts what may wrap.
func chrNeverZero(t types.Type) bool {
	ms := types.Members(t)
	for _, m := range ms {
		i, ok := m.(types.Int)
		if !ok || i.Lo == math.MinInt64 || i.Hi == math.MaxInt64 || i.Hi < i.Lo || uint64(i.Hi)-uint64(i.Lo) >= 255 {
			return false
		}
		for v := i.Lo; ; v++ {
			if (v%256+256)%256 == 48 {
				return false
			}
			if v == i.Hi {
				break
			}
		}
	}
	return len(ms) > 0
}

// jsonNeverZero reports a value json_encode() writes as no '0': a string,
// written in quotes, an array, a bool, null, an int other than 0.
func jsonNeverZero(t types.Type) bool {
	ms := types.Members(t)
	for _, m := range ms {
		switch m := m.(type) {
		case types.String, types.StringLit, types.Array, types.Shape, types.Bool, types.BoolLit, types.Null:
		case types.Int:
			if m.Lo <= 0 && 0 <= m.Hi {
				return false
			}
		default:
			return false
		}
	}
	return len(ms) > 0
}

// substrNeverZero reports a substr() that is never '0': of a string that
// holds no byte '0', or from the start of one that is no '0' (neverZero)
// to its end or two bytes on.
func substrNeverZero(n int, argType func(int) types.Type) bool {
	if zeroFree(argType(0), false) {
		return true
	}
	if !neverZero(argType(0)) || !isConstInt(argType(1), 0) {
		return false
	}
	if n < 3 {
		return true
	}
	if _, isNull := argType(2).(types.Null); isNull {
		return true
	}
	lo, _, ok := intSpan(argType(2))
	return ok && lo >= 2
}

// holdsByte reports a literal string among t's members that holds b.
func holdsByte(t types.Type, b byte) bool {
	for _, m := range types.Members(t) {
		if s, ok := m.(types.StringLit); ok && strings.IndexByte(s.V, b) >= 0 {
			return true
		}
	}
	return false
}

// twoPieces reports date() formats, literals all, each of two pieces or
// more, a format character or one a backslash escapes: each piece prints
// a byte at least (every one-byte format does), so the result is never
// '0'.
func twoPieces(t types.Type) bool {
	ms := types.Members(t)
	for _, m := range ms {
		s, ok := m.(types.StringLit)
		if !ok {
			return false
		}
		pieces := 0
		for i := 0; i < len(s.V); i++ {
			if s.V[i] == '\\' {
				i++
				if i == len(s.V) {
					break
				}
			}
			pieces++
		}
		if pieces < 2 {
			return false
		}
	}
	return len(ms) > 0
}

// zeroFree reports literal strings that hold no byte '0', none of them
// empty where nonEmpty is set.
func zeroFree(t types.Type, nonEmpty bool) bool {
	ms := types.Members(t)
	for _, m := range ms {
		s, ok := m.(types.StringLit)
		if !ok || strings.IndexByte(s.V, '0') >= 0 || nonEmpty && s.V == "" {
			return false
		}
	}
	return len(ms) > 0
}

// strFacts is what every member of a string type is: non-empty, numeric,
// lowercase as PHP's strtolower() leaves it, a literal-string; lits holds
// the values where every member is a literal.
type strFacts struct {
	nonEmpty, numeric, lower, literal bool
	lits                              []string
}

// stringFacts is what a string type is; ok false where a member is no
// string, or bytes.
func stringFacts(t types.Type) (strFacts, bool) {
	f := strFacts{nonEmpty: true, numeric: true, lower: true, literal: true}
	allLits := true
	ms := types.Members(t)
	for _, m := range ms {
		if types.IsTextBytes(m) {
			return strFacts{}, false
		}
		switch m := m.(type) {
		case types.StringLit:
			f.nonEmpty = f.nonEmpty && m.V != ""
			f.numeric = f.numeric && isNumericLit(m.V)
			f.lower = f.lower && asciiLower(m.V) == m.V
			f.lits = append(f.lits, m.V)
		case types.String:
			f.nonEmpty = f.nonEmpty && (m.NonEmpty || m.Numeric || m.DecimalInt)
			f.numeric = f.numeric && (m.Numeric || m.DecimalInt)
			f.lower = f.lower && m.Lowercase
			f.literal = f.literal && m.Literal
			allLits = false
		case types.ClassString:
			// A class's name: never empty, no number, in any case.
			f.numeric, f.lower, f.literal = false, false, false
			allLits = false
		default:
			return strFacts{}, false
		}
	}
	if len(ms) == 0 {
		return strFacts{}, false
	}
	if !allLits {
		f.lits = nil
	}
	return f, true
}

// stringType is the string a rule keeps: a numeric one, which is never
// empty, as the docblock's numeric-string is read.
func stringType(nonEmpty, numeric, lower, literal bool) types.Type {
	if numeric {
		return types.String{Numeric: true, Lowercase: lower, Literal: literal}
	}
	return types.String{NonEmpty: nonEmpty, Lowercase: lower, Literal: literal}
}

// stringLits is the union of the values, each a string literal.
func stringLits(vs []string) types.Type {
	out := make([]types.Type, len(vs))
	for i, v := range vs {
		out[i] = types.StringLit{V: v}
	}
	return types.MakeUnion(out...)
}

func isNumericLit(v string) bool {
	return types.IsSubtype(types.StringLit{V: v}, types.String{Numeric: true}, nil)
}

// asciiLower is PHP's strtolower(): A to Z, and no other byte, since PHP
// 8.2 whatever the locale.
func asciiLower(s string) string {
	return mapASCII(s, func(c byte) byte {
		if c >= 'A' && c <= 'Z' {
			return c + 'a' - 'A'
		}
		return c
	})
}

// asciiUpper is PHP's strtoupper().
func asciiUpper(s string) string {
	return mapASCII(s, upperByte)
}

func upperByte(c byte) byte {
	if c >= 'a' && c <= 'z' {
		return c - ('a' - 'A')
	}
	return c
}

func mapASCII(s string, f func(byte) byte) string {
	b := []byte(s)
	for i, c := range b {
		b[i] = f(c)
	}
	return string(b)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// mapLits applies f to every literal of f's facts where each is valid
// UTF-8, as PHPStan folds a call of a string literal only then; ascii asks
// for literals of ASCII alone, for the mb_ functions, whose Unicode case
// mapping is mbstring's.
func mapLits(f strFacts, ascii bool, fn func(string) string) (types.Type, bool) {
	if len(f.lits) == 0 {
		return nil, false
	}
	out := make([]string, len(f.lits))
	for i, v := range f.lits {
		if !utf8.ValidString(v) || ascii && !isASCII(v) {
			return nil, false
		}
		out[i] = fn(v)
	}
	return stringLits(out), true
}

// caseConverted is strtolower() and its kin (StrCaseFunctionsReturnType-
// Extension): each keeps a non-empty or a numeric string what it is;
// strtolower(), mb_strtolower() and mb_convert_case() to lower case give a
// lowercase-string, lcfirst(), mb_lcfirst() and case folding keep one. A
// literal is converted: by PHP's ASCII rules for the byte functions, for
// ASCII alone for the mb_ ones. An mb_ function keeps anything only in
// UTF-8 named at the call (namesUTF8).
func caseConverted(name string, n int, argType func(int) types.Type) (types.Type, bool) {
	if n < 1 || name == "mb_convert_case" && n < 2 {
		return nil, false
	}
	f, ok := stringFacts(argType(0))
	if !ok {
		return nil, false
	}
	forceLower, keepLower := false, false
	var fold func(string) string
	ascii := strings.HasPrefix(name, "mb_")
	switch name {
	case "strtolower", "mb_strtolower":
		forceLower, fold = true, asciiLower
	case "strtoupper", "mb_strtoupper":
		fold = asciiUpper
	case "ucfirst", "mb_ucfirst":
		fold = func(s string) string { return ucfirst(s) }
	case "lcfirst", "mb_lcfirst":
		keepLower, fold = true, lcfirst
	case "ucwords":
		delims := " \t\r\n\f\v"
		if n >= 2 {
			d, ok := argType(1).(types.StringLit)
			if !ok || strings.Contains(d.V, "..") {
				break // a range of characters: not folded
			}
			delims = d.V
		}
		fold = func(s string) string { return ucwords(s, delims) }
	case "mb_convert_case":
		// MB_CASE_LOWER (1) and MB_CASE_LOWER_SIMPLE (5) give lower case,
		// and so do the foldings, MB_CASE_FOLD (3) and MB_CASE_FOLD_SIMPLE
		// (7), of a lowercase-string, as PHPStan has them.
		modes, ok := intLits(argType(1))
		if !ok {
			break
		}
		forceLower, keepLower = true, true
		upper := true
		for _, m := range modes {
			forceLower = forceLower && (m == 1 || m == 5)
			keepLower = keepLower && (m == 1 || m == 5 || m == 3 || m == 7)
			upper = upper && (m == 0 || m == 4)
		}
		switch {
		case forceLower:
			fold = asciiLower
		case upper:
			fold = asciiUpper
		}
	}
	if fold != nil {
		if t, ok := mapLits(f, ascii, fold); ok {
			return t, true
		}
	}
	lower := forceLower || keepLower && f.lower
	if !f.nonEmpty && !f.numeric && !lower {
		return nil, false
	}
	return stringType(f.nonEmpty, f.numeric, lower, false), true
}

// intLits is the values of an int type every member of which is one value.
func intLits(t types.Type) ([]int64, bool) {
	var out []int64
	for _, m := range types.Members(t) {
		v, ok := constInt(m)
		if !ok {
			return nil, false
		}
		out = append(out, v)
	}
	return out, len(out) > 0
}

func ucfirst(s string) string {
	if s == "" {
		return s
	}
	return string([]byte{upperByte(s[0])}) + s[1:]
}

func lcfirst(s string) string {
	if s == "" {
		return s
	}
	return asciiLower(s[:1]) + s[1:]
}

// ucwords is PHP's: the first byte upper-cased, and each byte that follows
// a delimiter as it stands once upper-cased itself.
func ucwords(s, delims string) string {
	if s == "" {
		return s
	}
	b := []byte(s)
	b[0] = upperByte(b[0])
	for i := 0; i+1 < len(b); i++ {
		if strings.IndexByte(delims, b[i]) >= 0 {
			b[i+1] = upperByte(b[i+1])
		}
	}
	return string(b)
}

// trimmed is trim(), ltrim(), rtrim() and chop() (TrimFunctionDynamic-
// ReturnTypeExtension, LtrimFunctionReturnTypeExtension): no string keeps
// its non-emptiness, trim(' ') is empty; a lowercase-string stays one; and a
// numeric-string stays one where the characters trimmed are written out
// with no digit among them. PHPStan reads a range ('a..z') as its
// characters written out too, but ' ..~' holds the digits, and
// trim('1', ' ..~') is empty: a list with a range keeps no number here.
func trimmed(name string, n int, argType func(int) types.Type) (types.Type, bool) {
	if n < 1 || n > 2 {
		return nil, false
	}
	f, ok := stringFacts(argType(0))
	if !ok {
		return nil, false
	}
	chars := " \n\r\t\v\x00"
	listed := false
	if n == 2 {
		lit, ok := argType(1).(types.StringLit)
		if !ok {
			if f.lower {
				return types.String{Lowercase: true}, true
			}
			return nil, false
		}
		chars, listed = lit.V, true
	}
	ranged := strings.Contains(chars, "..")
	if listed && !ranged { // PHPStan trims a literal where the characters are given
		left, right := name != "rtrim" && name != "chop", name != "ltrim"
		if t, ok := mapLits(f, false, func(s string) string { return trimBytes(s, chars, left, right) }); ok {
			return t, true
		}
	}
	if listed && !ranged && f.numeric && strings.IndexAny(chars, "0123456789") < 0 {
		return types.String{Numeric: true}, true
	}
	if f.lower {
		return types.String{Lowercase: true}, true
	}
	return nil, false
}

// trimBytes trims the bytes of set, byte by byte as PHP does.
func trimBytes(s, set string, left, right bool) string {
	i, j := 0, len(s)
	for left && i < j && strings.IndexByte(set, s[i]) >= 0 {
		i++
	}
	for right && j > i && strings.IndexByte(set, s[j-1]) >= 0 {
		j--
	}
	return s[i:j]
}

// repeated is str_repeat() (StrRepeatFunctionReturnTypeExtension): no
// repetition is the empty string, a non-empty string repeated at least
// once stays non-empty, and a literal-string or a lowercase-string stays
// one. A literal is repeated where the result is short; a numeric one
// stays numeric where it is written in digits alone. PHPStan reads a
// literal-string that is no literal as digits alone too, but " 1"
// repeated is no number. A count below zero throws a ValueError, which
// the signature's string is left to stand for.
func repeated(s, times types.Type) (types.Type, bool) {
	if isConstInt(times, 0) {
		return types.StringLit{V: ""}, true
	}
	f, ok := stringFacts(s)
	if !ok {
		return nil, false
	}
	lo, hi, ok := intSpan(times)
	if !ok || hi < 0 {
		return nil, false
	}
	if lo == hi && lo >= 1 && len(f.lits) > 0 {
		total := 0
		for _, v := range f.lits {
			total += len(v) * int(min(lo, 100))
		}
		if total < 100 {
			out := make([]string, len(f.lits))
			for i, v := range f.lits {
				out[i] = strings.Repeat(v, int(lo))
			}
			return zeroPossible(stringLits(out)), true
		}
	}
	nonEmpty := f.nonEmpty && lo >= 1
	digits := len(f.lits) > 0 && lo >= 1
	for _, v := range f.lits {
		digits = digits && v != "" && strings.Trim(v, "0123456789") == ""
	}
	if !nonEmpty && !f.literal && !f.lower {
		return nil, false
	}
	if lo >= 2 || neverZero(s) {
		// Two bytes at least, or the string once where it is no '0'.
		return stringType(nonEmpty, digits, f.lower, f.literal), true
	}
	return zeroPossible(stringType(nonEmpty, digits, f.lower, f.literal)), true
}

// intBounds is the least and the greatest value of an int type; ok false
// where a member is no int.
func intSpan(t types.Type) (lo, hi int64, ok bool) {
	lo, hi = math.MaxInt64, math.MinInt64
	ms := types.Members(t)
	for _, m := range ms {
		i, isInt := m.(types.Int)
		if !isInt {
			return 0, 0, false
		}
		lo, hi = min(lo, i.Lo), max(hi, i.Hi)
	}
	return lo, hi, len(ms) > 0
}

// padded is str_pad() (StrPadFunctionReturnTypeExtension): non-empty where
// the string is or the length asked for is at least 1; a literal-string
// and a lowercase-string stay one where what pads it is one as well, the
// default ' ' being both.
func padded(n int, argType func(int) types.Type) (types.Type, bool) {
	f, ok := stringFacts(argType(0))
	if !ok {
		return nil, false
	}
	lo, _, ok := intSpan(argType(1))
	nonEmpty := f.nonEmpty || ok && lo >= 1
	literal, lower := f.literal, f.lower
	if n >= 3 {
		p, ok := stringFacts(argType(2))
		if !ok {
			return nil, false
		}
		literal, lower = literal && p.literal, lower && p.lower
	}
	if !nonEmpty && !literal && !lower {
		return nil, false
	}
	if ok && lo >= 2 || f.nonEmpty && neverZero(argType(0)) {
		// Padded to two bytes at least, or a string that is no '0' with
		// what pads it beside it.
		return stringType(nonEmpty, false, lower, literal), true
	}
	return zeroPossible(stringType(nonEmpty, false, lower, literal)), true
}

// substring is substr() and mb_substr() (SubstrDynamicReturnTypeExtension)
// on PHP 8, where neither returns false: a lowercase-string stays one; a
// non-empty string stays non-empty from an offset below zero to its end
// or for a length of at least 1, and from offset 0 for a length of at
// least 1. PHPStan takes an offset below zero for any length, but
// substr('a', -1, 0) and substr('a', -3, -1) are empty. Literal bounds of a
// literal are taken, of ASCII alone for mb_substr().
func substring(name string, n int, argType func(int) types.Type) (types.Type, bool) {
	f, ok := stringFacts(argType(0))
	if !ok {
		return nil, false
	}
	offLo, offHi, ok := intSpan(argType(1))
	if !ok {
		return nil, false
	}
	var lenLo int64
	hasLen := n >= 3
	if hasLen {
		if _, isNull := argType(2).(types.Null); isNull {
			hasLen = false
		} else {
			lo, _, ok := intSpan(argType(2))
			if !ok {
				return nil, false
			}
			lenLo = lo
		}
	}
	if offLo == offHi {
		length, known := int64(0), true
		if hasLen {
			length, known = constInt(argType(2))
		}
		if known {
			if t, ok := mapLits(f, name == "mb_substr", func(s string) string { return phpSubstr(s, offLo, length, hasLen) }); ok {
				return t, true
			}
		}
	}
	nonEmpty := f.nonEmpty && (offHi <= -1 && (!hasLen || lenLo >= 1) || offLo == 0 && offHi == 0 && hasLen && lenLo >= 1)
	if !nonEmpty && !f.lower {
		return nil, false
	}
	return stringType(nonEmpty, false, f.lower, false), true
}

// phpSubstr is PHP 8's substr(): an offset past the end gives the empty
// string, one below zero counts from the end and stops at its start, a
// length below zero leaves as many bytes off the end.
func phpSubstr(s string, offset, length int64, hasLength bool) string {
	l := int64(len(s))
	if offset > l {
		return ""
	}
	if offset < 0 {
		offset = max(0, l+offset)
	}
	end := l
	if hasLength {
		if length < 0 {
			end = l + length
		} else if length < l-offset {
			end = offset + length
		}
	}
	if end <= offset {
		return ""
	}
	return s[offset:end]
}

// replaced is str_replace(), str_ireplace(), substr_replace() and strtr()
// of a string (ReplaceFunctionsDynamicReturnTypeExtension): non-empty where
// the subject and what replaces are, lowercase where both are. PHPStan
// takes the values of an array that replaces, but str_replace(['a', 'b'],
// ['x'], 'b') is empty: where the replacements run out PHP replaces with
// the empty string. Only a string that replaces, or strtr()'s array, whose
// every value replaces its own key, is read here.
func replaced(subject, replace types.Type) (types.Type, bool) {
	s, ok := stringFacts(subject)
	if !ok {
		return nil, false
	}
	r, ok := stringFacts(replace)
	if !ok {
		if _, isNever := replace.(types.Never); !isNever {
			return nil, false
		}
		r = strFacts{nonEmpty: true, lower: true} // strtr($s, []): nothing replaced
	}
	nonEmpty, lower := s.nonEmpty && r.nonEmpty, s.lower && r.lower
	if !nonEmpty && !lower {
		return nil, false
	}
	return stringType(nonEmpty, false, lower, false), true
}

// hasFlag reports flags known at the call, every value of which has the
// bit.
func hasFlag(t types.Type, bit int64) bool {
	vs, ok := intLits(t)
	for _, v := range vs {
		ok = ok && v&bit != 0
	}
	return ok
}

// lacksFlag reports flags known at the call, no value of which has the
// bit.
func lacksFlag(t types.Type, bit int64) bool {
	vs, ok := intLits(t)
	for _, v := range vs {
		ok = ok && v&bit == 0
	}
	return ok
}

// mbFolded is an mb_ function called in UTF-8 (namesUTF8): a literal of
// ASCII alone converted as the function without mb_ converts it,
// mb_strlen() of valid UTF-8 counted and of a non-empty string at least 1,
// and nothing of any other argument. A byte that is no UTF-8 becomes what
// mb_substitute_character() says, a setting of the whole program: with
// 'none', mb_strtolower("\x80", 'UTF-8') and mb_substr("\x80", 0, 1,
// 'UTF-8') are empty, with 0x41 mb_strtolower("\x80", 'UTF-8') is 'A'. A
// literal of valid UTF-8 holds no such byte, and mb_strlen() counts one
// under every setting.
func mbFolded(name string, n int, argType func(int) types.Type) (types.Type, bool) {
	var t types.Type
	ok := false
	switch name {
	case "mb_strlen":
		return length(name, n, argType)
	case "mb_substr":
		// With a length, an encoding follows it, which PHPStan does not
		// read the length of: mb_substr('Hello World', 0, 1, 'UTF-8') is
		// 'Hello World' there. The signature's string, as on main.
		if n >= 2 && (n < 3 || isNullType(argType(2))) {
			t, ok = substring(name, n, argType)
		}
	case "mb_convert_kana":
	default:
		t, ok = caseConverted(name, n, argType)
	}
	if !ok {
		return nil, false
	}
	for _, m := range types.Members(t) {
		if _, lit := m.(types.StringLit); !lit {
			return nil, false
		}
	}
	return t, true
}

// mbEncodingAt is the position of the encoding parameter of the mb_
// functions a rule here reads.
var mbEncodingAt = map[string]int{
	"mb_strtolower": 1, "mb_strtoupper": 1, "mb_ucfirst": 1, "mb_lcfirst": 1, "mb_strlen": 1,
	"mb_convert_case": 2, "mb_convert_kana": 2, "mb_substr": 3,
}

// namesUTF8 reports a call of an mb_ function that gives UTF-8 as its
// encoding, a literal PHP reads as UTF-8 ('UTF-8' or 'UTF8' in any case).
// What the rules here keep holds in UTF-8 and in no other encoding: in
// SJIS mb_strtolower("\x83A") keeps its A, in UCS-4 mb_strlen('a') is 0,
// and mb_strtolower('+') in UTF-7 and mb_strtolower('a') in BASE64 are
// empty. A call with no encoding, or null, takes mbstring's default, which a
// program sets with mb_internal_encoding() or the mbstring.internal_encoding
// and default_charset settings to any of those, so nothing is kept of it.
func namesUTF8(n, at int, argType func(int) types.Type) bool {
	if n <= at {
		return false
	}
	lit, ok := argType(at).(types.StringLit)
	if !ok {
		return false
	}
	switch strings.ToLower(lit.V) {
	case "utf-8", "utf8":
		return true
	}
	return false
}

// keptNonEmpty is a function that keeps a non-empty string non-empty and
// nothing else (NonEmptyStringFunctionsReturnTypeExtension and the
// function map's): an escape, an encoding or a decoding writes at least
// one byte for each it reads, dirname() of a path gives at least '.', and
// date() writes at least one byte for each of its format's. Each may give
// '0' of some argument, urldecode('%30') among them, and is non-empty only
// where the caller proves it is not (zeroUnless).
func keptNonEmpty(t types.Type) (types.Type, bool) {
	f, ok := stringFacts(t)
	if !ok || !f.nonEmpty {
		return nil, false
	}
	return types.String{NonEmpty: true}, true
}

// reversed is strrev() (StrrevFunctionReturnTypeExtension) and
// str_shuffle(): the same bytes, so non-empty and lowercase stay; a literal
// reversed is a literal.
func reversed(name string, t types.Type) (types.Type, bool) {
	f, ok := stringFacts(t)
	if !ok {
		return nil, false
	}
	if name == "strrev" && len(f.lits) > 0 {
		out := make([]string, len(f.lits))
		for i, v := range f.lits {
			b := []byte(v)
			for l, r := 0, len(b)-1; l < r; l, r = l+1, r-1 {
				b[l], b[r] = b[r], b[l]
			}
			out[i] = string(b)
		}
		return stringLits(out), true
	}
	if !f.nonEmpty && !f.lower {
		return nil, false
	}
	return stringType(f.nonEmpty, false, f.lower, false), true
}

// stringValue is strval() (StrvalFamilyFunctionReturnTypeExtension) of a
// string or an int: the string as it is, an int as (string) gives it, a
// decimal-int-string or the literal of its one value.
func stringValue(t types.Type) (types.Type, bool) {
	var out []types.Type
	for _, m := range types.Members(t) {
		switch m := m.(type) {
		case types.String, types.StringLit, types.ClassString:
			if types.IsTextBytes(m) {
				return nil, false
			}
			out = append(out, m)
		case types.Int:
			if lits, ok := intLiterals(m); ok {
				out = append(out, lits...)
			} else {
				out = append(out, types.TDecimalIntString)
			}
		default:
			return nil, false
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	return types.MakeUnion(out...), true
}

// shortRange is the most a range spans that PHPStan writes out value by
// value: int<1, 129> as '1'|…|'129', int<1, 200> as a decimal-int-string.
const shortRange = 128

// intLiterals is the decimal strings of a range that spans shortRange at
// most, as PHPStan writes them, so that a template argument inferred of
// them is the string PHPStan generalises them to.
func intLiterals(i types.Int) ([]types.Type, bool) {
	if i.Hi < i.Lo || uint64(i.Hi)-uint64(i.Lo) > shortRange {
		return nil, false
	}
	var out []types.Type
	for v := i.Lo; ; v++ {
		out = append(out, types.StringLit{V: strconv.FormatInt(v, 10)})
		if v == i.Hi {
			break
		}
	}
	return out, true
}

// formatted is sprintf() and vsprintf() of a format known at the call
// (SprintfFunctionDynamicReturnTypeExtension): a format that is one %s and
// nothing else gives the value it prints, one %d or %u a numeric-string;
// text around the conversions makes the result non-empty, and a format in
// lower case whose conversions are s, d, u, x, o and b gives a
// lowercase-string of values that are lowercase-strings. PHPStan takes
// any conversion of lowercase values but %c, yet sprintf('%e', '1e400') is
// 'INF'.
func (x *fnCtx) formatted(name string, n int, argType func(int) types.Type, written bool) (types.Type, bool) {
	format, ok := argType(0).(types.StringLit)
	if !ok {
		return nil, false
	}
	var values []types.Type
	if name == "sprintf" {
		for i := 1; i < n; i++ {
			values = append(values, argType(i))
		}
	} else if n == 2 {
		arr := argType(1)
		if sh, ok := arr.(types.Shape); ok && len(sh.Entries) > 0 && !sh.Entries[0].Optional && sh.Entries[0].IsInt && sh.Entries[0].IntKey == 0 && format.V == "%s" {
			arr = sh.Entries[0].Type // the first value is the one printed
			values = []types.Type{arr}
		} else if _, v, ok := types.IterableKV(arr, x.p()); ok {
			values = []types.Type{v}
		}
	}
	if len(values) == 0 {
		return nil, false
	}
	if name == "sprintf" {
		// Values PHPStan knows one by one are printed, as PHPStan prints
		// them: sprintf('%d', 5) is '5', and a template argument inferred
		// of it is the string PHPStan generalises it to.
		if t, ok := foldedFormat(format.V, values); ok {
			return t, true
		}
	}
	switch {
	case format.V == "%s" && len(values) == 1:
		if _, ok := stringFacts(values[0]); ok {
			return zeroPossible(values[0]), true
		}
	case singleInteger.MatchString(format.V):
		// sprintf('%d', 0) is '0', and so is sprintf('%d', 'a').
		return zeroUnless(intNeverZero(values[0]))(types.String{Numeric: true, Lowercase: true}, true)
	}
	parsed, ok := parsePrintf(format.V)
	if !ok {
		return nil, false // a ValueError
	}
	lower := asciiLower(format.V) == format.V
	for _, c := range parsed.convs {
		lower = lower && strings.IndexByte("sduxob", c.c) >= 0
	}
	nonEmptyValues := true
	for _, v := range values {
		f, ok := stringFacts(v)
		lower = lower && ok && f.lower
		nonEmptyValues = nonEmptyValues && ok && f.nonEmpty
	}
	nonEmpty := parsed.printsSomething(nonEmptyValues)
	if len(parsed.convs) == 1 && parsed.convs[0].c == 's' && singlePlaceholder.MatchString(format.V) {
		// A format that is one %s with no flag, '%5s', is the value to
		// PHPStan, whatever the width: non-empty of a non-empty value
		// alone, never more than PHPStan gives.
		nonEmpty = nonEmptyValues && (parsed.convs[0].prec == -1 || parsed.convs[0].prec >= 1)
	}
	if !nonEmpty && !lower {
		return nil, false
	}
	// Non-empty where the result is never '0': a width of two pads to two
	// bytes, text other than '0' is in the result, strings none of which
	// is '0' printed whole are none; and where main typed it non-empty, a
	// format written in the call that it read as text around its
	// conversions, which stays so (sprintf('%ld', 0) is '0').
	if parsed.widest() >= 2 || parsed.textNotZero || parsed.wholeStrings() && allNeverZero(values) || written && textAsReadBefore(format.V) {
		return types.String{NonEmpty: nonEmpty, Lowercase: lower}, true
	}
	return zeroPossible(types.String{NonEmpty: nonEmpty, Lowercase: lower}), true
}

// singlePlaceholder is a format PHPStan reads as one placeholder and its
// value (SprintfFunctionDynamicReturnTypeExtension).
var singlePlaceholder = regexp.MustCompile(`^%([0-9]*\$)?[0-9]*\.?[0-9]*[sbdeEfFgGhHouxX]$`)

// foldedFormat is sprintf() of a format of values each a literal string,
// an int or a short range of ints (intLiterals), printed (phpFormat) for
// each of their values, 129 results at most; ok false where one is not
// printed here.
func foldedFormat(format string, values []types.Type) (types.Type, bool) {
	sets := make([][]phpArg, len(values))
	combos := 1
	for i, v := range values {
		for _, m := range types.Members(v) {
			switch m := m.(type) {
			case types.StringLit:
				sets[i] = append(sets[i], phpArg{s: m.V})
			case types.Int:
				if m.Hi < m.Lo || uint64(m.Hi)-uint64(m.Lo) > shortRange {
					return nil, false
				}
				for k := m.Lo; ; k++ {
					sets[i] = append(sets[i], phpArg{isInt: true, i: k})
					if k == m.Hi {
						break
					}
				}
			default:
				return nil, false
			}
		}
		combos *= len(sets[i])
		if combos == 0 || combos > shortRange+1 {
			return nil, false
		}
	}
	var out []string
	args := make([]phpArg, len(sets))
	var each func(i int) bool
	each = func(i int) bool {
		if i == len(sets) {
			s, ok := phpFormat(format, args)
			out = append(out, s)
			return ok
		}
		for _, a := range sets[i] {
			args[i] = a
			if !each(i + 1) {
				return false
			}
		}
		return true
	}
	if !each(0) {
		return nil, false
	}
	return stringLits(out), true
}

// textAsReadBefore is how formatHasText read a format before it read it
// as PHP does: a conversion ends at its first letter, and any byte past
// it is text. "%ld" and "%'a0s" have text so read, and their results
// were non-empty; what was taken where a non-falsy-string is declared
// stays taken.
func textAsReadBefore(format string) bool {
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			return true
		}
		i++
		if i < len(format) && format[i] == '%' {
			return true
		}
		for i < len(format) && !isLetter(format[i]) {
			i++
		}
	}
	return false
}

// wholeStrings reports a format of %s conversions alone, with no width
// and no precision, and no text: sprintf('%01s', ”) is '0'.
func (f printfFormat) wholeStrings() bool {
	for _, c := range f.convs {
		if c.c != 's' || c.width != 0 || c.starWidth || c.prec != -1 {
			return false
		}
	}
	return !f.text && len(f.convs) > 0
}

// allNeverZero reports types none of which has '0' among its values
// (neverZero).
func allNeverZero(ts []types.Type) bool {
	for _, t := range ts {
		if !neverZero(t) {
			return false
		}
	}
	return true
}

// widest is the greatest width a conversion of the format pads to; %c,
// whose width PHP passes over (sprintf('%2c', 48) is '0'), pads to none.
func (f printfFormat) widest() int64 {
	var w int64
	for _, c := range f.convs {
		if c.c != 'c' {
			w = max(w, c.width)
		}
	}
	return w
}

var singleInteger = regexp.MustCompile(`^%[0-9]*[du]$`)

// printfFormat is a printf format as PHP's sprintf() reads it
// (php_formatted_print()): whether it prints a byte as written, one outside
// its conversions, '%%' or a conversion '%', and its other conversions.
type printfFormat struct {
	text bool
	// textNotZero is text with a byte other than '0', which is in every
	// result: no result is '0'.
	textNotZero bool
	convs       []printfConv
}

// printfConv is a conversion: its letter, the width written in digits (0
// for none or '*'), and the precision: -1 for none, -2 for '*', the digits
// written after '.' otherwise ('.' alone is 0).
type printfConv struct {
	c         byte
	width     int64
	prec      int64
	starWidth bool // a width of '*', an argument's
}

// printsSomething reports a format whose result is never empty: it prints
// text; or a conversion with a width, which pads; or a number in decimal,
// in exponent form or as a byte, each of which prints at least one byte of
// any value (%c of 0 a NUL); or one in hexadecimal, octal or binary with
// no precision, which PHP takes for the length of what it prints there:
// sprintf('%.5x', 255) is empty; or, where every value is a non-empty
// string, a %s with no precision or one of at least 1. sprintf('%.0s',
// 'a') is empty.
func (f printfFormat) printsSomething(nonEmptyValues bool) bool {
	if f.text {
		return true
	}
	for _, c := range f.convs {
		switch {
		case c.width >= 1:
			return true
		case c.c == 's':
			if nonEmptyValues && (c.prec == -1 || c.prec >= 1) {
				return true
			}
		case strings.IndexByte("oxXb", c.c) >= 0:
			if c.prec == -1 {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// parsePrintf reads format as PHP does: after '%', a letter is the
// conversion at once; anything else is an argument number and '$', then
// the flags '-', '+', ' ', '0' and "'" with the padding character after it,
// a width or '*' with its own argument number, '.' and a precision or '*',
// an 'l' PHP passes over, and the conversion. ok is false where PHP throws
// a ValueError whatever the arguments: an unknown conversion, one missing
// at the end, an argument number 0 or empty, a width or a precision past
// INT_MAX, a "'" with nothing after it.
func parsePrintf(format string) (printfFormat, bool) {
	var f printfFormat
	n := len(format)
	digits := func(i int) (int, int64, bool) { // the end of the digits at i, their value, whether below INT_MAX
		j := i
		for j < n && format[j] >= '0' && format[j] <= '9' {
			j++
		}
		v, err := strconv.ParseInt(format[i:j], 10, 64)
		return j, v, j == i || err == nil && v < math.MaxInt32
	}
	argnum := func(i int) (int, bool) { // past an argument number and its '$', if any
		j, v, fits := digits(i)
		if j >= n || format[j] != '$' {
			return i, true
		}
		if j == i || !fits || v <= 0 {
			return i, false
		}
		return j + 1, true
	}
	for i := 0; i < n; {
		if format[i] != '%' {
			f.text = true
			f.textNotZero = f.textNotZero || format[i] != '0'
			i++
			continue
		}
		i++
		if i < n && format[i] == '%' {
			f.text, f.textNotZero = true, true
			i++
			continue
		}
		conv := printfConv{prec: -1}
		if i >= n || !isLetter(format[i]) {
			var ok bool
			if i, ok = argnum(i); !ok {
				return f, false
			}
			for i < n {
				switch format[i] {
				case ' ', '0', '-', '+':
					i++
					continue
				case '\'':
					if n-i <= 1 {
						return f, false
					}
					i += 2
					continue
				}
				break
			}
			if i < n && format[i] == '*' {
				if i, ok = argnum(i + 1); !ok {
					return f, false
				}
				conv.starWidth = true
			} else {
				j, v, fits := digits(i)
				if !fits {
					return f, false
				}
				i, conv.width = j, v
			}
			if i < n && format[i] == '.' {
				i++
				if i < n && format[i] == '*' {
					if i, ok = argnum(i + 1); !ok {
						return f, false
					}
					conv.prec = -2
				} else {
					j, v, fits := digits(i)
					if !fits {
						return f, false
					}
					i, conv.prec = j, v
				}
			}
		}
		if i < n && format[i] == 'l' {
			i++
		}
		if i >= n {
			return f, false
		}
		switch c := format[i]; c {
		case 's', 'd', 'u', 'e', 'E', 'f', 'F', 'g', 'G', 'h', 'H', 'c', 'o', 'x', 'X', 'b':
			conv.c = c
			f.convs = append(f.convs, conv)
		case '%':
			f.text, f.textNotZero = true, true
		default:
			return f, false
		}
		i++
	}
	return f, true
}

func isLetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// length is strlen() and mb_strlen() (StrlenFunctionReturnTypeExtension,
// MbStrlenFunctionReturnTypeExtension): of a literal its length, the
// characters of valid UTF-8 for mb_strlen() in UTF-8 (namesUTF8); of a
// non-empty string at least 1.
func length(name string, n int, argType func(int) types.Type) (types.Type, bool) {
	if n < 1 || name == "strlen" && n != 1 {
		return nil, false
	}
	f, ok := stringFacts(argType(0))
	if !ok {
		return nil, false
	}
	if len(f.lits) > 0 {
		out := make([]types.Type, 0, len(f.lits))
		for _, v := range f.lits {
			if name == "strlen" {
				out = append(out, types.IntLit(int64(len(v))))
			} else if utf8.ValidString(v) {
				out = append(out, types.IntLit(int64(utf8.RuneCountInString(v))))
			} else {
				out = nil
				break
			}
		}
		if len(out) > 0 {
			return types.MakeUnion(out...), true
		}
	}
	if f.nonEmpty {
		return types.Int{Lo: 1, Hi: math.MaxInt64}, true
	}
	return nil, false
}

// counted is count() and sizeof() of an array (CountFunctionReturnType-
// Extension): the entries a shape holds, those that may be missing
// counted or not, at least 1 of a non-empty array, int<0, max> of any
// other. COUNT_RECURSIVE counts as COUNT_NORMAL where no value is an
// array, and gives at least 1 of a non-empty array otherwise. A Countable
// object is left to the signature.
func (x *fnCtx) counted(n int, argType func(int) types.Type) (types.Type, bool) {
	t := argType(0)
	if !onlyArrays(t) {
		return nil, false
	}
	normal := true
	if n >= 2 {
		mode := argType(1)
		normal = isConstInt(mode, 0)
		if !normal {
			if _, v, ok := types.IterableKV(t, x.p()); ok {
				normal = !types.Overlaps(v, types.TArray, x.p()) && !types.IsMixed(v)
			}
		}
	}
	if !normal {
		if certainlyHolds(t) {
			return types.Int{Lo: 1, Hi: math.MaxInt64}, true
		}
		return nil, false
	}
	var out []types.Type
	for _, m := range types.Members(t) {
		switch m := m.(type) {
		case types.Array:
			lo := int64(0)
			if m.NonEmpty {
				lo = 1
			}
			out = append(out, types.Int{Lo: lo, Hi: math.MaxInt64})
		case types.Shape:
			var required, all int64
			for _, e := range m.Entries {
				all++
				if !e.Optional {
					required++
				}
			}
			if m.Unsealed {
				all = math.MaxInt64
			}
			out = append(out, types.Int{Lo: required, Hi: all})
		}
	}
	return types.MakeUnion(out...), true
}

// randomRange is random_int(), mt_rand() and rand() of two ints
// (RandomIntFunctionReturnTypeExtension): a value from the least the first
// may be to the most the second may be; rand() takes them in either order.
// mt_rand() and rand() of none are int<0, max>. Bounds no value lies
// between make a ValueError, and the signature's int stands.
func randomRange(name string, n int, argType func(int) types.Type) (types.Type, bool) {
	if n == 0 && name != "random_int" {
		return types.Int{Lo: 0, Hi: math.MaxInt64}, true
	}
	if n != 2 {
		return nil, false
	}
	minLo, minHi, ok1 := intSpan(argType(0))
	maxLo, maxHi, ok2 := intSpan(argType(1))
	if !ok1 || !ok2 {
		return nil, false
	}
	lo, hi := minLo, maxHi
	if name == "rand" {
		lo, hi = min(minLo, maxLo), max(minHi, maxHi)
	}
	if lo > hi {
		return nil, false
	}
	return types.Int{Lo: lo, Hi: hi}, true
}

// listKey is array_key_first() and array_key_last() of a list: a key of a
// list is never below 0 (ArrayKeyDynamicReturnTypeExtension's
// int<0, max>), where the signature's K is the list's int.
func listKey(arr, ret types.Type) (types.Type, bool) {
	for _, m := range types.Members(arr) {
		if a, ok := m.(types.Array); !ok || !a.List {
			return nil, false
		}
	}
	return types.Map(ret, func(m types.Type) types.Type {
		if types.Equal(m, types.TInt) {
			return types.Int{Lo: 0, Hi: math.MaxInt64}
		}
		return m
	}), true
}

// phpArg is a value sprintf() prints: an int or a string.
type phpArg struct {
	isInt bool
	i     int64
	s     string
}

// phpFormat is PHP's sprintf() of format and args (php_formatted_print),
// for text, '%%' and the conversions s, d, u, c, o, x, X and b, of ints,
// and of strings for s; ok false for anything else, a float, a string
// read as a number, a width or a precision of '*', a precision of o, x or
// b, a missing argument or a ValueError, which is then not folded.
func phpFormat(format string, args []phpArg) (string, bool) {
	var out []byte
	n, cur := len(format), 0
	number := func(i int) (int, int, bool) { // the digits at i: past them, their value, whether below INT_MAX
		j := i
		for j < n && format[j] >= '0' && format[j] <= '9' {
			j++
		}
		v, err := strconv.ParseInt(format[i:j], 10, 64)
		return j, int(v), j > i && err == nil && v < math.MaxInt32
	}
	for i := 0; i < n; {
		if format[i] != '%' {
			out = append(out, format[i])
			i++
			continue
		}
		if i+1 < n && format[i+1] == '%' {
			out = append(out, '%')
			i += 2
			continue
		}
		i++
		left, padding, sign, expprec := false, byte(' '), false, false
		width, precision, argnum := 0, 0, -1
		if i < n && !isLetter(format[i]) {
			if j, v, ok := number(i); j < n && format[j] == '$' {
				if !ok || v <= 0 {
					return "", false
				}
				argnum, i = v-1, j+1
			}
			for ; i < n; i++ {
				switch c := format[i]; c {
				case ' ', '0':
					padding = c
					continue
				case '-':
					left = true
					continue
				case '+':
					sign = true
					continue
				case '\'':
					if n-i <= 1 {
						return "", false
					}
					i++
					padding = format[i]
					continue
				}
				break
			}
			if i < n && format[i] == '*' {
				return "", false
			}
			if j, v, ok := number(i); j > i {
				if !ok {
					return "", false
				}
				width, i = v, j
			}
			if i < n && format[i] == '.' {
				i++
				if i < n && format[i] == '*' {
					return "", false
				}
				if j, v, ok := number(i); j > i {
					if !ok {
						return "", false
					}
					precision, expprec, i = v, true, j
				}
			}
		}
		if i < n && format[i] == 'l' {
			i++
		}
		if i >= n {
			return "", false
		}
		conv := format[i]
		i++
		if argnum < 0 {
			argnum = cur
			cur++
		}
		if argnum >= len(args) {
			return "", false
		}
		a := args[argnum]
		switch conv {
		case 's':
			s := a.s
			if a.isInt {
				s = strconv.FormatInt(a.i, 10)
			}
			out = appendPadded(out, s, width, precision, padding, left, false, expprec, false)
		case 'd':
			if !a.isInt {
				return "", false
			}
			if left && padding == '0' {
				padding = ' ' // PHP pads no zeros to the right of an int
			}
			s := strconv.FormatUint(uint64(a.i), 10)
			if a.i < 0 {
				s = "-" + strconv.FormatUint(uint64(-(a.i+1))+1, 10)
			} else if sign {
				s = "+" + s
			}
			out = appendPadded(out, s, width, 0, padding, left, a.i < 0, false, sign)
		case 'u':
			if !a.isInt {
				return "", false
			}
			if left && padding == '0' {
				padding = ' '
			}
			out = appendPadded(out, strconv.FormatUint(uint64(a.i), 10), width, 0, padding, left, false, false, false)
		case 'c':
			if !a.isInt {
				return "", false
			}
			out = append(out, byte(a.i))
		case 'o', 'x', 'X', 'b':
			if !a.isInt || expprec {
				return "", false
			}
			base := map[byte]int{'o': 8, 'x': 16, 'X': 16, 'b': 2}[conv]
			s := strconv.FormatUint(uint64(a.i), base)
			if conv == 'X' {
				s = strings.ToUpper(s)
			}
			out = appendPadded(out, s, width, 0, padding, left, false, false, false)
		default:
			return "", false
		}
	}
	return string(out), true
}

// appendPadded is php_sprintf_appendstring: s cut to precision where one
// was written, padded to width on the side alignment leaves, a sign kept
// before zeros that pad on the left.
func appendPadded(out []byte, s string, width, precision int, padding byte, left, neg, expprec, sign bool) []byte {
	n := len(s)
	if expprec && precision < n {
		n = precision
	}
	pad := 0
	if width > n {
		pad = width - n
	}
	if !left {
		if (neg || sign) && padding == '0' && n > 0 {
			out = append(out, s[0])
			s, n = s[1:], n-1
		}
		for ; pad > 0; pad-- {
			out = append(out, padding)
		}
	}
	out = append(out, s[:n]...)
	for ; left && pad > 0; pad-- {
		out = append(out, padding)
	}
	return out
}
