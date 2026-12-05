package types

import "strings"

// Narrowing helpers: given a type and a predicate outcome, compute the
// narrowed type. They are hierarchy-aware where class relations matter.

// Truthy removes the falsy values from t: null, false, 0, 0.0, ”, '0', [].
func Truthy(t Type) Type {
	return Map(t, func(m Type) Type {
		switch m := m.(type) {
		case Null:
			return TNever
		case Bool:
			return TTrue
		case BoolLit:
			if !m.V {
				return TNever
			}
		case Int:
			if m.Lo == 0 && m.Hi == 0 {
				return TNever
			}
			if m.Lo == 0 {
				return Int{1, m.Hi}
			}
			if m.Hi == 0 {
				return Int{m.Lo, -1}
			}
			if m.Lo < 0 && 0 < m.Hi {
				return MakeUnion(Int{m.Lo, -1}, Int{1, m.Hi})
			}
		case FloatLit:
			if m.V == 0 {
				return TNever
			}
		case StringLit:
			if m.V == "" || m.V == "0" {
				return TNever
			}
		case String:
			m.NonEmpty = true
			return m
		case Array:
			m.NonEmpty = true
			return m
		case Shape:
			return NonEmptyShape(m)
		case Mixed:
			return m
		}
		return m
	})
}

// NonEmptyShape is s where it holds an entry at least: never for a sealed
// shape with none, and a sealed shape whose one entry is optional has it,
// as PHPStan's non-empty `array{a?: int}` is `array{a: int}`. A list holds
// its first entry where it holds any: PHPStan's non-empty `list{0?: int,
// 1?: int}` is `list{0: int, 1?: int}`.
func NonEmptyShape(s Shape) Type {
	if shapeNonEmpty(s) || s.Unsealed {
		return s
	}
	switch {
	case len(s.Entries) == 0:
		return TNever
	case len(s.Entries) == 1 || s.List && s.Entries[0].IsInt && s.Entries[0].IntKey == 0:
		entries := append([]ShapeEntry(nil), s.Entries...)
		entries[0].Optional = false
		s.Entries = entries
	}
	return s
}

// Falsy keeps the falsy values of t.
func Falsy(t Type) Type {
	return Map(t, func(m Type) Type {
		switch m := m.(type) {
		case Null:
			return m
		case Bool:
			return TFalse
		case BoolLit:
			if m.V {
				return TNever
			}
			return m
		case Int:
			if m.Lo <= 0 && 0 <= m.Hi {
				return IntLit(0)
			}
			return TNever
		case Float:
			return FloatLit{0}
		case FloatLit:
			if m.V != 0 {
				return TNever
			}
			return m
		case StringLit:
			if m.V == "" || m.V == "0" {
				return m
			}
			return TNever
		case String:
			if m.Callable {
				return TNever // no function is named '' or '0', as PHPStan's callable-string is truthy
			}
			if m.NonEmpty {
				if m.Numeric {
					return StringLit{"0"}
				}
				return StringLit{"0"}
			}
			return MakeUnion(StringLit{""}, StringLit{"0"})
		case ClassString:
			return TNever
		case Array:
			if m.NonEmpty {
				return TNever
			}
			return Shape{}
		case Shape:
			if shapeNonEmpty(m) {
				return TNever
			}
			return Shape{}
		case Mixed:
			return MakeUnion(TNull, TFalse, IntLit(0), FloatLit{0}, StringLit{""}, StringLit{"0"}, Shape{})
		case Class, Object, ObjectShape, Static, This, EnumCase, Callable, Resource, Param, Unknown, Intersection, Iterable:
			if _, isIterable := m.(Iterable); isIterable {
				return Shape{}
			}
			if _, isCallable := m.(Callable); isCallable {
				return TNever
			}
			return TNever
		}
		return m
	})
}

// Intersect narrows t to the members compatible with target (the "then"
// branch of instanceof / is_*): members that are subtypes of target stay,
// members target is a subtype of become target, mixed becomes target, and
// the rest are dropped unless they could overlap (interfaces), in which
// case the intersection is kept.
func Intersect(t, target Type, h Hierarchy) Type {
	if IsMixed(t) {
		return target
	}
	var out []Type
	for _, m := range Members(t) {
		for _, tg := range Members(target) {
			if c, ok := m.(Callable); ok && !c.Closure {
				// is_array($callable): the array form; is_string: the name.
				switch tg.(type) {
				case Array, Shape:
					out = append(out, CallableArray)
					continue
				case String:
					out = append(out, String{Callable: true, NonEmpty: true})
					continue
				}
			}
			// A shape that names no method its class has is no callable,
			// though subtype takes it for one.
			if s, ok := m.(Shape); ok {
				if c, ok := tg.(Callable); ok && !c.Closure && callableShape(s, h) == certainlyNot {
					continue
				}
			}
			switch {
			case subtype(m, tg, h, 0):
				out = append(out, m)
			case subtype(tg, m, h, 0):
				out = append(out, tg)
			case overlap2(m, tg, h):
				out = append(out, MakeIntersection(m, tg))
			}
		}
	}
	return MakeUnion(out...)
}

// CallableArray is the array form of a callable: [$object|'Class', 'method'].
var CallableArray Type = Shape{List: true, Callable: true, Entries: []ShapeEntry{
	{IsInt: true, IntKey: 0, Type: MakeUnion(TObject, TString)},
	{IsInt: true, IntKey: 1, Type: TString},
}}

// callableForm is the meet of t with the callable c where t is a string,
// an array or an iterable, which a callable may be besides an object: what
// is_callable() leaves of t, as PHPStan meets them. ok is false for any
// other t. A Closure is an object and meets none of them.
//
//   - A string is a callable-string, the name of a function or of a static
//     method, which is never empty and never numeric: PHPStan has no
//     numeric callable-string, and no function's name is a number.
//   - A class-string stays one, marked callable (ClassString.Callable):
//     the name of a class that is a function's name too, PHPStan's
//     callable&class-string. A class with __invoke() makes its name no
//     callable; PHP calls a string as a function's name or as
//     'Class::method', which no class's name is.
//   - array<K, V> is the array form, [class-or-object, method], each entry
//     V met with what it holds; none where V holds no string to name the
//     method, as PHPStan has it (ArrayType::isCallable() asks V alone, not
//     K).
//   - A shape is the array form where its keys are 0 and 1, and none
//     otherwise (callableShapeForm).
//   - iterable<K, V> is the array form of its arrays, or a Traversable that
//     is callable.
func callableForm(t Type, c Callable) (Type, bool) {
	switch t.(type) {
	case String, ClassString, Array, Shape, Iterable:
	default:
		return nil, false
	}
	if c.Closure {
		return TNever, true
	}
	switch t := t.(type) {
	case String:
		if t.Numeric {
			return TNever, true
		}
		t.Callable, t.NonEmpty = true, true
		return t, true
	case Array:
		return callableArrayOf(t.Value), true
	case Shape:
		return callableShapeForm(t), true
	case Iterable:
		return MakeUnion(callableArrayOf(t.Value), Intersection{[]Type{traversableOf(t), c}}), true
	case ClassString:
		t.Callable = true
		return t, true
	}
	return t, true
}

// callableArrayOf is the array form of a callable whose entries are values
// of an array<K, V>: CallableArray's entries met with v, none where either
// is none.
func callableArrayOf(v Type) Type {
	form := CallableArray.(Shape)
	entries := make([]ShapeEntry, len(form.Entries))
	for i, e := range form.Entries {
		e.Type = MakeIntersection(v, e.Type)
		if isNever(e.Type) {
			return TNever
		}
		entries[i] = e
	}
	form.Entries = entries
	return form
}

// callableShapeForm is the shape s met with a callable: the array form,
// marked callable, where every key s names is 0 or 1 and a sealed s names
// both, and none otherwise, which is PHPStan's
// ConstantArrayType::findTypeAndMethodNames(). What the entries hold is not
// asked, as PHPStan does not ask it of the meet: `array{int, int}` met with
// a callable is `list{int, int}&callable` there.
func callableShapeForm(s Shape) Type {
	var first, second *ShapeEntry
	for i := range s.Entries {
		e := &s.Entries[i]
		switch {
		case e.IsInt && e.IntKey == 0:
			first = e
		case e.IsInt && e.IntKey == 1:
			second = e
		default:
			return TNever
		}
	}
	if !s.Unsealed && (first == nil || second == nil) {
		return TNever
	}
	var entries []ShapeEntry
	for _, e := range []*ShapeEntry{first, second} {
		if e != nil {
			entries = append(entries, *e)
		}
	}
	return Shape{Entries: entries, Unsealed: s.Unsealed, List: first != nil, Callable: true}
}

func isNever(t Type) bool {
	_, ok := t.(Never)
	return ok
}

// certainty is what is known of a value: that it is of a type, that it is
// not, or that it may be either.
type certainty int8

const (
	certainlyNot certainty = iota
	perhaps
	certainly
)

// CalledFrom is h for a test of a callable made in a body that runs in the
// scope of class, with $this where hasThis is set; class is empty where
// the scope is not known. A method that is not static, named by a class's
// name, is a callable only where PHP binds it $this: where the body has
// $this and its scope is the class named or a subclass of it
// (zend_is_callable_check_class()). And __call() answers a method the
// class lacks, named so, where $this is an object of the class. A
// comparison's own modes (acceptingBenevolent, phpstanShapes) are made
// around h, never inside it.
func CalledFrom(h Hierarchy, class string, hasThis bool) Hierarchy {
	return callingScope{Hierarchy: h, class: class, hasThis: hasThis}
}

// CalledFromTrait is CalledFrom for the body of a trait, which PHP runs in
// the scope of each class that uses it, users, and in which self, static
// and $this name the trait (design/checker.md, "A trait sees its users").
// A test there is answered in each user's scope, the trait's name read as
// the user's, and decided only where every user gives one answer: PHPStan
// analyses the body once in the context of each user. A trait no class
// uses decides nothing.
func CalledFromTrait(h Hierarchy, trait string, users []string, hasThis bool) Hierarchy {
	return callingScope{Hierarchy: h, class: trait, hasThis: hasThis, trait: true, users: users}
}

type callingScope struct {
	Hierarchy
	class   string
	hasThis bool
	// trait says class is a trait's, whose body runs in its users' scopes.
	trait bool
	users []string
}

// scopeOf is the scope CalledFrom gave h, ok false where it gave none.
func scopeOf(h Hierarchy) (scope callingScope, ok bool) {
	for {
		switch v := h.(type) {
		case callingScope:
			return v, true
		case acceptingBenevolent:
			h = v.Hierarchy
		case phpstanShapes:
			h = v.Hierarchy
		default:
			return callingScope{}, false
		}
	}
}

// callableShape is what is known of the shape s as a callable, read as
// PHPStan's ConstantArrayType::isCallable() reads it but where PHP says
// otherwise. A shape whose keys callableShapeForm refuses is none. Where
// the method is named by literals and the first entry is an object of one
// class, or a name of one, a literal or a class-string<C>, each method is
// looked up (callableTarget.method): s is a callable where each is one,
// none where none is, and uncertain otherwise, as a union of the arrays
// is. An optional entry or an unsealed shape leaves s uncertain at best,
// and so does a first entry or a method of any other type.
func callableShape(s Shape, h Hierarchy) certainty {
	if s.Callable {
		return certainly
	}
	form, ok := callableShapeForm(s).(Shape)
	if !ok {
		return certainlyNot
	}
	var first, method Type = TMixed, TMixed
	uncertain := form.Unsealed
	for _, e := range form.Entries {
		if e.IntKey == 0 {
			first = e.Type
		} else {
			method = e.Type
		}
		uncertain = uncertain || e.Optional
	}
	var names []string
	for _, m := range Members(method) {
		lit, ok := m.(StringLit)
		if !ok {
			return perhaps
		}
		names = append(names, lit.V)
	}
	target, ok := callableClass(first)
	if !ok || h == nil || !h.Exists(target.class) {
		return perhaps
	}
	all, none := true, true
	for _, name := range names {
		switch target.method(name, h) {
		case certainly:
			none = false
		case perhaps:
			all, none = false, false
		default:
			all = false
		}
	}
	switch {
	case none:
		return certainlyNot
	case all && !uncertain:
		return certainly
	}
	return perhaps
}

// callableTarget is the first entry of a callable's array form: an object
// of class, or a name of it, byName then. A name is exact where it is the
// class's own, a literal or self::class, and not a class-string<C>, which
// may name a subclass; late is class-string<static>, which in a body with
// $this names the class of an object, never an abstract one.
type callableTarget struct {
	class               string
	byName, exact, late bool
}

// method is what is known of the target's method name as a callable.
//
//   - One the class has is a callable on an object. By a name it is one
//     where it is static and not abstract; an abstract one is none by the
//     class's own name, as PHP cannot call it, where PHPStan, which does
//     not ask, has it a callable; and a callable by static's name in a
//     body with $this. One that is not static is one by a name where PHP
//     binds it $this (CalledFrom), where PHPStan has it none: none in a
//     body without $this, one by the name of the body's class or of a
//     class it extends, and uncertain by a class-string that may name a
//     subclass or where the scope is not known.
//   - One the class lacks is a callable where PHP calls a magic method
//     for it: __call() for an object, and for a name where the body has
//     $this and runs in the class named or a subclass of it; __callStatic()
//     for a name. PHPStan counts neither and has the test always false. It
//     is uncertain where the body may have $this and that is not known,
//     and where a subclass may have the method, the class not being final.
//     It is none otherwise, a class final by its docblock included, as
//     PHPStan's ObjectType::hasMethod() reads @final.
//
// In a trait's body it is what the classes that use the trait answer
// (CalledFromTrait, byUsers). By a class-string it is never none, only
// uncertain: a class-string<C>
// comes from a docblock as a rule, which PHPStan does not take as certain,
// while an array built of it has no native type here (nativeOf), so that
// a test found false from it would be a finding PHPStan does not make.
// Where it is a callable, PHPStan takes the array for one as well.
func (t callableTarget) method(name string, h Hierarchy) certainty {
	scope, known := scopeOf(h)
	found := perhaps
	switch {
	case !known || !scope.trait:
		found = t.found(name, h, scope, known)
	case len(scope.users) > 0:
		found = t.byUsers(name, h, scope)
	}
	if found == certainlyNot && t.byName && !t.exact {
		return perhaps
	}
	return found
}

// byUsers is found in a trait's body: what each class that uses the trait
// answers in its own scope, the trait's name read as the class's, where
// every one gives the same answer, and uncertain where they differ.
func (t callableTarget) byUsers(name string, h Hierarchy, scope callingScope) certainty {
	var answer certainty
	for i, u := range scope.users {
		in := t
		if strings.EqualFold(t.class, scope.class) {
			in.class = u
		}
		a := in.found(name, h, callingScope{class: u, hasThis: scope.hasThis}, true)
		if i > 0 && a != answer {
			return perhaps
		}
		answer = a
	}
	return answer
}

// found is method as PHP answers it in scope (known where CalledFrom gave
// it), a class-string's none included.
func (t callableTarget) found(name string, h Hierarchy, scope callingScope, known bool) certainty {
	has, static, abstract := h.HasMethod(t.class, name)
	// A Closure is invoked through __invoke(), which its stub leaves out as
	// PHP's own class does.
	has = has || strings.EqualFold(t.class, "Closure") && strings.EqualFold(name, "__invoke")
	mayHaveThis := !known || scope.hasThis
	switch {
	case has && !t.byName:
		return certainly
	case has && static && !abstract:
		return certainly
	case has && static:
		switch {
		case t.exact:
			return certainlyNot
		case t.late && known && scope.hasThis:
			return certainly
		}
		return perhaps
	case has:
		switch {
		case !mayHaveThis || t.exact && abstract:
			return certainlyNot
		case abstract || !known || scope.class == "":
			return perhaps
		case !h.IsSubclassOf(scope.class, t.class):
			return certainlyNot
		case t.exact || h.IsFinalByKeyword(t.class):
			return certainly
		}
		return perhaps
	}
	// A method the class lacks. __call() answers any name on an object,
	// and by the class's name where the body has $this and runs in the
	// class named or in a subclass of it; __callStatic() answers any name
	// by the class's name. A subclass inherits both, so the answer holds
	// of a class that is not final too.
	if answers, _, _ := h.HasMethod(t.class, "__call"); answers {
		switch {
		case !t.byName:
			return certainly
		case known && scope.hasThis && scope.class != "" && h.IsSubclassOf(scope.class, t.class):
			return certainly
		case mayHaveThis:
			return perhaps
		}
	}
	if answers, _, _ := h.HasMethod(t.class, "__callStatic"); answers && t.byName {
		return certainly
	}
	if !h.IsFinal(t.class) {
		return perhaps
	}
	return certainlyNot
}

// callableClass is the first entry of a callable's array form read as a
// target: an object's class, or the class a literal or a class-string
// names.
func callableClass(t Type) (target callableTarget, ok bool) {
	switch t := t.(type) {
	case Class:
		return callableTarget{class: t.Name}, true
	case Static:
		if t.Of != nil {
			return callableTarget{class: t.Of.Name}, true
		}
	case This:
		if t.Of != nil {
			return callableTarget{class: t.Of.Name}, true
		}
	case EnumCase:
		return callableTarget{class: t.Class}, true
	case StringLit:
		return callableTarget{class: t.V, byName: true, exact: true}, true
	case ClassString:
		switch of := t.Of.(type) {
		case Class:
			return callableTarget{class: of.Name, byName: true}, true
		case Static:
			if of.Of != nil {
				return callableTarget{class: of.Of.Name, byName: true, late: true}, true
			}
		case This:
			if of.Of != nil {
				return callableTarget{class: of.Of.Name, byName: true, late: true}, true
			}
		}
	case Callable:
		if t.Closure {
			return callableTarget{class: "Closure"}, true
		}
	}
	return callableTarget{}, false
}

// takenForCallable reports a shape that fits target only by being taken
// for a callable it may not be: subtype accepts a two-entry list where a
// callable is expected, as PHPStan accepts `[$this, 'method']`, but a test
// for a callable takes away from it only what certainly is one.
func takenForCallable(m, target Type, h Hierarchy) bool {
	s, ok := m.(Shape)
	if !ok || callableShape(s, h) == certainly {
		return false
	}
	callables := false
	rest := Filter(target, func(t Type) bool {
		c, isCallable := t.(Callable)
		callables = callables || isCallable && !c.Closure
		return !isCallable
	})
	return callables && !subtype(m, rest, h, 0)
}

// Subtract narrows t to the members not of type target (the "else" branch).
func Subtract(t, target Type, h Hierarchy) Type {
	if IsMixed(t) {
		return t
	}
	var out []Type
	for _, m := range Members(t) {
		if subtype(m, target, h, 0) && !takenForCallable(m, target, h) {
			continue
		}
		// bool minus true is false; int minus 0 splits the range.
		switch mm := m.(type) {
		case String:
			if lit, ok := target.(StringLit); ok && lit.V == "" && !mm.NonEmpty {
				mm.NonEmpty = true // `'' !== $s` leaves a non-empty-string
				out = append(out, mm)
				continue
			}
		case Bool:
			if subtype(TTrue, target, h, 0) {
				out = append(out, TFalse)
				continue
			}
			if subtype(TFalse, target, h, 0) {
				out = append(out, TTrue)
				continue
			}
		case Int:
			if lit, ok := IsIntLit(target); ok && mm.Lo <= lit && lit <= mm.Hi && mm.Lo != mm.Hi {
				if lit > mm.Lo {
					out = append(out, Int{mm.Lo, lit - 1})
				}
				if lit < mm.Hi {
					out = append(out, Int{lit + 1, mm.Hi})
				}
				continue
			}
		case Class:
			// Removing an enum case from its enum leaves the other cases;
			// the caller handles enums (needs the case list). Classes stay.
		}
		out = append(out, m)
	}
	return MakeUnion(out...)
}

// IterableKV returns the key and value types produced by iterating t.
// ok is false when t cannot be iterated at all.
func IterableKV(t Type, h Hierarchy) (key, value Type, ok bool) {
	var ks, vs []Type
	ok = true
	for _, m := range Members(t) {
		switch m := m.(type) {
		case Array:
			ks = append(ks, m.Key)
			vs = append(vs, m.Value)
		case Shape:
			for _, e := range m.Entries {
				ks = append(ks, shapeKeyType(e))
				vs = append(vs, e.Type)
			}
			if m.Unsealed {
				ks = append(ks, TArrayKey)
				vs = append(vs, TMixed)
			}
		case Iterable:
			ks = append(ks, m.Key)
			vs = append(vs, m.Value)
		case Mixed, Unknown:
			ks = append(ks, TMixed)
			vs = append(vs, TMixed)
		case Class:
			if h != nil {
				if k, v, found := h.IteratorArgs(m); found {
					ks = append(ks, k)
					vs = append(vs, v)
					continue
				}
				if !h.IsSubclassOf(m.Name, "Traversable") {
					ok = false
					continue
				}
			}
			k, v := classIterableKV(m)
			ks = append(ks, k)
			vs = append(vs, v)
		case Object, Param, Intersection, Static, This:
			ks = append(ks, TMixed)
			vs = append(vs, TMixed)
		default:
			ok = false
		}
	}
	if len(vs) == 0 {
		return TNever, TNever, ok
	}
	return MakeUnion(ks...), MakeUnion(vs...), ok
}

// ClassNames returns the class names of the object members of t (for member
// lookup). ok is false when t has non-object members (other than null when
// allowNull).
func ClassNames(t Type) []string {
	var names []string
	for _, m := range Members(t) {
		switch m := m.(type) {
		case Class:
			names = append(names, m.Name)
		case Static:
			if m.Of != nil {
				names = append(names, m.Of.Name)
			}
		case This:
			if m.Of != nil {
				names = append(names, m.Of.Name)
			}
		case EnumCase:
			names = append(names, m.Class)
		case Intersection:
			for _, x := range m.Types {
				if c, ok := x.(Class); ok {
					names = append(names, c.Name)
				}
			}
		case Param:
			if m.Bound != nil {
				names = append(names, ClassNames(m.Bound)...)
			}
		}
	}
	return names
}

// IsObjectLike reports whether every member of t is an object (or a type
// parameter bounded by one).
func IsObjectLike(t Type) bool {
	for _, m := range Members(t) {
		switch m := m.(type) {
		case Class, Object, Static, This, EnumCase, Intersection, Unknown, ObjectShape:
		case Callable:
			if !m.Closure {
				return false
			}
		case Param:
			if m.Bound == nil || !IsObjectLike(m.Bound) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// ClassArgs returns the type arguments of the single class member of t.
func ClassArgs(t Type) []Type {
	if c, ok := t.(Class); ok {
		return c.Args
	}
	return nil
}

// SameClass reports whether a and b name the same class.
func SameClass(a, b string) bool { return strings.EqualFold(a, b) }

// Lower is the canonical key of a class / function name.
func Lower(name string) string { return strings.ToLower(name) }
